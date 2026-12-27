package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

// notNow is what SQL Server's clients try again after: the database is not available at the moment (the front's answer
// while a group's node starts)
const notNow = 40613

// tdsRun runs the statement through the TDS door (spec 037), as SQL Server's clients do: with the principal's token,
// or - user named - with a native user's login and password. A refusal carries the server's error number. With again,
// a sign-in answered "not available now" is tried again until the wait is over, as a driver with connect retries does.
func tdsRun(idp tokenRequest, address, serverName, caFile, statement, user string, strict, again bool, wait time.Duration) error {
	pem, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("the CA file holds no certificate")
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	config := msdsn.Config{Host: host, Port: port, Protocols: []string{"tcp"}, AppName: "demo-check",
		Encryption: msdsn.EncryptionRequired, HostInCertificateProvided: true,
		TLSConfig: &tls.Config{RootCAs: pool, ServerName: serverName, MinVersion: tls.VersionTLS12}}
	if strict {
		config.Encryption = msdsn.EncryptionStrict
		config.TLSConfig.NextProtos = []string{"tds/8.0"}
	}
	var connector *mssql.Connector
	if user != "" {
		password, err := os.ReadFile(idp.secretFile)
		if err != nil {
			return err
		}
		config.User, config.Password = user, strings.TrimSpace(string(password))
		connector = mssql.NewConnectorConfig(config)
	} else {
		connector, err = mssql.NewSecurityTokenConnector(config, func(ctx context.Context) (string, error) {
			return clientCredentials(ctx, idp, pool)
		})
		if err != nil {
			return err
		}
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	db.SetMaxOpenConns(1)
	refusals := 0
	for {
		err := db.PingContext(ctx)
		if err == nil {
			break
		}
		var refused mssql.Error
		if !errors.As(err, &refused) {
			return err
		}
		if !again || refused.Number != notNow {
			return fmt.Errorf("error %d: %w", refused.Number, err)
		}
		refusals++
		select {
		case <-ctx.Done():
			return fmt.Errorf("error %d, %d times: %w", refused.Number, refusals, err)
		case <-time.After(3 * time.Second):
		}
	}
	if again {
		fmt.Fprintf(os.Stderr, "signed in after %d refusals\n", refusals)
	}
	rows, err := db.QueryContext(ctx, statement)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	for rows.Next() {
		cells := make([]sql.NullString, len(columns))
		into := make([]any, len(columns))
		for i := range cells {
			into[i] = &cells[i]
		}
		if err := rows.Scan(into...); err != nil {
			return err
		}
		line := make([]string, len(cells))
		for i, cell := range cells {
			line[i] = "NULL"
			if cell.Valid {
				line[i] = cell.String
			}
		}
		fmt.Println(strings.Join(line, "\t"))
	}
	return rows.Err()
}
