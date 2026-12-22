// The demo's checker (spec 004): SQL on a node as a principal. It takes the principal's token from the IdP by client
// credentials (its secret read from a file, never an argument) and runs a statement through Flight SQL on a node
// behind a port-forward, the TLS name the node's. Rows go to stdout as tab-separated text; a refusal goes to stderr
// with exit code 1. The token is never printed. With -hold the call keeps the node's cookie and leaves its session
// open, as a driver's connection does; with -console it calls the console's API (spec 003) instead. With -steps it is a
// service's pool (duckdb-acl spec 223): one session of the principal's runs each step's statement as the step names -
// itself, or a user of -act whose token it sends as x-acl-act-as - and prints one line per step.
//
//	check -token-url https://127.0.0.1:<port>/realms/hugr/protocol/openid-connect/token -token-host keycloak.idp.svc \
//	      -client demo-analyst-a -secret-file <file> -node 127.0.0.1:<port> -server-name hugr-node-a.hugr.svc \
//	      -ca ca.crt -sql 'SELECT count(*) FROM orders'
//
// An IdP in the cluster is reached through a port-forward (-token-host its TLS name, the run's CA); one outside it
// (Entra) directly, by the system's roots, with the -scope it asks for.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/flight"
	"github.com/apache/arrow-go/v18/arrow/flight/flightsql"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

func main() {
	var (
		tokenURL   = flag.String("token-url", "", "the IdP's token endpoint, reached through a port-forward")
		tokenHost  = flag.String("token-host", "", "the IdP's TLS name behind a port-forward (empty: the IdP is reached directly)")
		scope      = flag.String("scope", "", "the scope the IdP asks for, if any")
		client     = flag.String("client", "", "the principal's client id")
		secretFile = flag.String("secret-file", "", "the file holding the client's secret")
		tokenFile  = flag.String("token-file", "", "instead of -client: the file holding the principal's own token - a "+
			"ServiceAccount's (spec 031), a person's signed in elsewhere (spec 033)")
		node        = flag.String("node", "", "the node's Flight address, reached through a port-forward")
		serverName  = flag.String("server-name", "", "the node's TLS name (its group's certificate)")
		caFile      = flag.String("ca", "", "the run's CA")
		sql         = flag.String("sql", "", "the statement")
		hold        = flag.Bool("hold", false, "keep the node's cookie and leave the session open: a client's own session")
		timezone    = flag.String("timezone", "", "the client's own zone, set on its session before the statement (Flight's SetSessionOptions)")
		traceparent = flag.String("traceparent", "", "the W3C trace the statement's calls are sent with (spec 035)")
		wait        = flag.Duration("timeout", 60*time.Second, "how long the statement may take (a node that starts for it: longer)")
		consoleURL  = flag.String("console", "", "instead of -sql: a console API URL (spec 003), reached through a port-forward")
		method      = flag.String("method", "GET", "the console call's method")
		body        = flag.String("body", "", "the console call's JSON body")
		door        = flag.String("door", "", "with -console (its origin): the doors' secret read through the console's "+
			"/tresor, its minted token then the bearer of the console's me (spec 009)")
		traceFile = flag.String("trace-file", "", "with -console: where the answer's traceresponse goes (spec 022)")
		stepsFile = flag.String("steps", "", "instead of -sql: a file of steps, `<who>\\t<sql>` a line (who: pool, or a "+
			"user of -act), or `wait\\t<path>` - the next step waits for the file")
		users = actors{}
	)
	flag.Var(users, "act", "with -steps: a user the pool acts for, `name=client:secret-file`, or name=:token-file with "+
		"the user's own token (repeated)")
	user := flag.String("user", "", "with -sql: a native user, signed in with -password-file by the door itself")
	passwordFile := flag.String("password-file", "", "the native user's password")
	flag.Parse()
	idp := tokenRequest{user: *user, passwordFile: *passwordFile, url: *tokenURL, host: *tokenHost, client: *client, secretFile: *secretFile, tokenFile: *tokenFile,
		scope: *scope}
	var err error
	switch {
	case *door != "":
		err = doorThroughTresor(idp, *consoleURL, *door, *serverName, *caFile)
	case *consoleURL != "":
		err = console(idp, *consoleURL, *method, *body, *serverName, *caFile, *traceFile)
	case *stepsFile != "":
		err = steps(idp, users, *node, *serverName, *caFile, *stepsFile, *wait)
	default:
		err = run(idp, *node, *serverName, *caFile, *sql, *hold, *timezone, *traceparent, *wait)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, redact(err.Error()))
		os.Exit(1)
	}
}

var jwt = regexp.MustCompile(`eyJ[A-Za-z0-9._-]*`)

// redact blanks a token wherever it stands in a message: quoted, after a "=", inside a word
func redact(text string) string { return jwt.ReplaceAllString(text, "<token>") }

// tokenRequest: where and as whom the principal's token is asked for
type tokenRequest struct {
	url, host, client, secretFile, scope string
	tokenFile                            string // the token itself, nothing is asked for
	user, passwordFile                   string // a native user: the door gives the token, for its password
}

func run(idp tokenRequest, node, serverName, caFile, sql string, hold bool, timezone, traceparent string,
	wait time.Duration) error {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("the CA file holds no certificate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	var token string
	if idp.user == "" {
		if token, err = clientCredentials(ctx, idp, pool); err != nil {
			return fmt.Errorf("the principal's token: %w", err)
		}
	}
	creds := credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12})
	// without the cookie each call is a session of its own, closed after it (duckdb-acl spec 050); with it the DoGet
	// seats the session the node keeps until its idle timeout - nothing here closes it
	// a client's zone is its session's: the cookie keeps the session the option was set on
	var middleware []flight.ClientMiddleware
	if hold || timezone != "" {
		middleware = append(middleware, flight.NewClientCookieMiddleware())
	}
	conn, err := flightsql.NewClient(node, nil, middleware, grpc.WithTransportCredentials(creds))
	if err != nil {
		return err
	}
	defer conn.Close()
	if idp.user != "" {
		password, err := os.ReadFile(idp.passwordFile)
		if err != nil {
			return err
		}
		// judged by the node alone: this password never goes to an IdP (duckdb-acl spec 206)
		ctx, err = conn.Client.AuthenticateBasicToken(metadata.AppendToOutgoingContext(ctx, "x-acl-sign-in", "native"),
			idp.user, strings.TrimSpace(string(password)))
		if err != nil {
			return fmt.Errorf("the native user's sign-in: %w", err)
		}
	} else {
		ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	}
	if traceparent != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "traceparent", traceparent)
	}
	if timezone != "" {
		// a session option needs a session the node keeps: the first call's answer carries its cookie (duckdb-acl
		// spec 050), as a driver's first call does
		if _, err := conn.GetSessionOptions(ctx, &flight.GetSessionOptionsRequest{}); err != nil {
			return err
		}
		options, err := flight.NewSessionOptionValues(map[string]any{"TimeZone": timezone})
		if err != nil {
			return err
		}
		set, err := conn.SetSessionOptions(ctx, &flight.SetSessionOptionsRequest{SessionOptions: options})
		if err != nil {
			return err
		}
		if refused, ok := set.GetErrors()["TimeZone"]; ok {
			return fmt.Errorf("the node refused the session's TimeZone: %s", refused.GetValue())
		}
	}
	info, err := conn.Execute(ctx, sql)
	if err != nil {
		return err
	}
	for _, endpoint := range info.Endpoint {
		reader, err := conn.DoGet(ctx, endpoint.Ticket)
		if err != nil {
			return err
		}
		for reader.Next() {
			record := reader.RecordBatch()
			for row := 0; row < int(record.NumRows()); row++ {
				cells := make([]string, record.NumCols())
				for col := range cells {
					column := record.Column(col)
					if column.IsNull(row) {
						cells[col] = "NULL"
						continue
					}
					cells[col] = valueString(column, row)
				}
				fmt.Println(strings.Join(cells, "\t"))
			}
		}
		if err := reader.Err(); err != nil {
			reader.Release()
			return err
		}
		reader.Release()
	}
	return nil
}

// console calls the console's API as the principal (spec 003): the answer's body to stdout, a refusal's to stderr with
// exit code 1; the token is the bearer and never printed.
func console(idp tokenRequest, target, method, body, serverName, caFile, traceFile string) error {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("the CA file holds no certificate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	token, err := clientCredentials(ctx, idp, pool)
	if err != nil {
		return fmt.Errorf("the principal's token: %w", err)
	}
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	httpClient := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12,
		RootCAs: pool, ServerName: serverName}}}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("the console answered %d: %s", resp.StatusCode, strings.TrimSpace(string(answer)))
	}
	if strings.Contains(string(answer), token) {
		return errors.New("the console's answer carries the token")
	}
	if traceFile != "" {
		if err := os.WriteFile(traceFile, []byte(resp.Header.Get("Traceresponse")), 0o600); err != nil {
			return err
		}
	}
	fmt.Println(strings.TrimSpace(string(answer)))
	return nil
}

// doorThroughTresor reads the doors' secret as the principal through the console's /tresor (spec 009): its token must be
// one tresor minted for the principal - not the principal's own - and the console's Authorization header the same
// token; then the console's me with that token, its answer to stdout. No token is printed.
func doorThroughTresor(idp tokenRequest, origin, name, serverName, caFile string) error {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("the CA file holds no certificate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	own, err := clientCredentials(ctx, idp, pool)
	if err != nil {
		return fmt.Errorf("the principal's token: %w", err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12,
		RootCAs: pool, ServerName: serverName}}}
	get := func(target, token string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("%s answered %d: %s", req.URL.Path, resp.StatusCode, redact(strings.TrimSpace(string(answer))))
		}
		return answer, nil
	}
	raw, err := get(strings.TrimRight(origin, "/")+"/tresor/v1/secrets/"+url.PathEscape(name), own)
	if err != nil {
		return err
	}
	var secret struct {
		Type   string                     `json:"type"`
		Params map[string]json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(raw, &secret); err != nil {
		return errors.New("the doors' secret is no JSON object")
	}
	minted := stringParam(secret.Params["token"])
	var headers struct {
		Value map[string]string `json:"value"`
	}
	_ = json.Unmarshal(secret.Params["extra_http_headers"], &headers)
	switch {
	case secret.Type != "quack":
		return fmt.Errorf("the doors' secret is of type %q, not quack", secret.Type)
	case minted == "":
		return errors.New("the doors' secret carries no token")
	case minted == own:
		return errors.New("the doors' token is the principal's own, not one tresor minted")
	case headers.Value["Authorization"] != "Bearer "+minted:
		return errors.New("the doors' Authorization header is not the minted token")
	}
	me, err := get(strings.TrimRight(origin, "/")+"/api/v1/console/me", minted)
	if err != nil {
		return fmt.Errorf("the console with the minted token: %w", err)
	}
	if strings.Contains(string(me), minted) || strings.Contains(string(me), own) {
		return errors.New("the console's answer carries a token")
	}
	fmt.Println(strings.TrimSpace(string(me)))
	return nil
}

// actors: the users a pool acts for, by name - each a client of the IdP and its secret's file
type actors map[string]tokenRequest

func (a actors) String() string { return "" }

func (a actors) Set(value string) error {
	name, rest, ok := strings.Cut(value, "=")
	client, file, ok2 := strings.Cut(rest, ":")
	if !ok || !ok2 || name == "" || name == "pool" || name == "wait" || file == "" {
		return fmt.Errorf("-act %q: name=client:secret-file", value)
	}
	if client == "" {
		a[name] = tokenRequest{tokenFile: file}
		return nil
	}
	a[name] = tokenRequest{client: client, secretFile: file}
	return nil
}

// steps is a service's pool (duckdb-acl spec 223): ONE session of the principal - its first call, which runs no
// statement, gets the node's cookie, and every later call carries it - runs each step's statement as itself or, with
// the user's token as x-acl-act-as, as that user. A line per step: `<n> <who>: <rows joined by " | ">` or
// `<n> <who>: refused: <the refusal's first line>`. The first line is `pool: <sub>`, the pool's subject (a claim, never
// the token). A token is never printed; a refusal is a step's answer, not the run's failure.
func steps(idp tokenRequest, users actors, node, serverName, caFile, file string, wait time.Duration) error {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("the CA file holds no certificate")
	}
	script, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	token, err := clientCredentials(ctx, idp, pool)
	if err != nil {
		return fmt.Errorf("the pool's token: %w", err)
	}
	tokens := map[string]string{}
	for name, user := range users {
		user.url, user.host, user.scope = idp.url, idp.host, idp.scope
		if tokens[name], err = clientCredentials(ctx, user, pool); err != nil {
			return fmt.Errorf("%s's token: %w", name, err)
		}
	}
	fmt.Printf("pool: %s\n", subjectOf(token))
	creds := credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12})
	conn, err := flightsql.NewClient(node, nil, []flight.ClientMiddleware{flight.NewClientCookieMiddleware()},
		grpc.WithTransportCredentials(creds))
	if err != nil {
		return err
	}
	defer conn.Close()
	base := metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
	// the header is refused on a call without a session (duckdb-acl spec 223): the session first, as a driver's
	// first call opens it
	if _, err := conn.GetSessionOptions(base, &flight.GetSessionOptionsRequest{}); err != nil {
		return err
	}
	for n, line := range strings.Split(strings.TrimSpace(string(script)), "\n") {
		who, text, ok := strings.Cut(line, "\t")
		if !ok {
			return fmt.Errorf("step %d: <who>\\t<sql>", n+1)
		}
		if who == "wait" {
			for {
				if _, err := os.Stat(text); err == nil {
					break
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("step %d: %s never appeared", n+1, text)
				case <-time.After(500 * time.Millisecond):
				}
			}
			continue
		}
		// a person's token is read again at each step: whoever runs the check renews the file, as a driver renews its token
		if idp.tokenFile != "" {
			if token, err = clientCredentials(ctx, idp, pool); err != nil {
				return fmt.Errorf("step %d: the token: %w", n+1, err)
			}
			base = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
		}
		call := base
		if who != "pool" {
			user, ok := tokens[who]
			if !ok {
				return fmt.Errorf("step %d: no user %q (-act)", n+1, who)
			}
			call = metadata.AppendToOutgoingContext(base, "x-acl-act-as", user)
		}
		rows, err := collect(call, conn, text)
		if err != nil {
			fmt.Printf("%d %s: refused: %s\n", n+1, who, strings.SplitN(redact(err.Error()), "\n", 2)[0])
			continue
		}
		fmt.Printf("%d %s: %s\n", n+1, who, strings.Join(rows, " | "))
	}
	return nil
}

// collect runs a statement and answers its rows, each tab-separated
func collect(ctx context.Context, conn *flightsql.Client, sql string) ([]string, error) {
	info, err := conn.Execute(ctx, sql)
	if err != nil {
		return nil, err
	}
	var rows []string
	for _, endpoint := range info.Endpoint {
		reader, err := conn.DoGet(ctx, endpoint.Ticket)
		if err != nil {
			return nil, err
		}
		for reader.Next() {
			record := reader.RecordBatch()
			for row := 0; row < int(record.NumRows()); row++ {
				cells := make([]string, record.NumCols())
				for col := range cells {
					if record.Column(col).IsNull(row) {
						cells[col] = "NULL"
						continue
					}
					cells[col] = valueString(record.Column(col), row)
				}
				rows = append(rows, strings.Join(cells, "\t"))
			}
		}
		err = reader.Err()
		reader.Release()
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// subjectOf is a token's sub claim - a claim, read without verifying (the node verifies the token)
func subjectOf(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Sub string `json:"sub"`
	}
	_ = json.Unmarshal(payload, &claims)
	return claims.Sub
}

// stringParam is a tresor parameter's string: bare, or typed ({"type": "VARCHAR", "value": ...})
func stringParam(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var typed struct {
		Value string `json:"value"`
	}
	_ = json.Unmarshal(raw, &typed)
	return typed.Value
}

func valueString(column arrow.Array, row int) string {
	return column.ValueStr(row)
}

// clientCredentials: the principal's token by its client's secret; the secret is read from its file only
func clientCredentials(ctx context.Context, idp tokenRequest, pool *x509.CertPool) (string, error) {
	if idp.tokenFile != "" {
		own, err := os.ReadFile(idp.tokenFile)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(own)), nil
	}
	secret, err := os.ReadFile(idp.secretFile)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {idp.client},
		"client_secret": {strings.TrimSpace(string(secret))}}
	if idp.scope != "" {
		form.Set("scope", idp.scope)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, idp.url, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if idp.host != "" { // the cluster's IdP behind a port-forward: the run's CA, its own name
		config.RootCAs, config.ServerName = pool, idp.host
	}
	httpClient := &http.Client{Transport: &http.Transport{TLSClientConfig: config, Proxy: http.ProxyFromEnvironment}}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var answer struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return "", fmt.Errorf("the IdP answered %d, not JSON: %w", resp.StatusCode, err)
	}
	if answer.AccessToken == "" {
		return "", fmt.Errorf("the IdP answered %d %s", resp.StatusCode, answer.Error)
	}
	return answer.AccessToken, nil
}
