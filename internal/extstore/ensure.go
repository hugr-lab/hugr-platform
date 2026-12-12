package extstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"
)

// Signer signs a digest with the platform's key - tresor's sign, by the key the groups trust - and names that key.
type Signer interface {
	Sign(ctx context.Context, digest [32]byte) (signature []byte, key Key, err error)
}

// Request is an extension asked for: by a node (its own duckdb and platform), or by the configuration.
type Request struct {
	Name     string
	Source   string
	Version  string
	DuckDB   string
	Platform string
	// Update: a replacement is asked for (CLUSTER UPDATE); a conflict makes it the next set's
	Update bool
	// By is who asked: a pod, or the configuration
	By string
}

// Outcome of an ensure.
type Outcome string

// The outcomes, as the node API answers them (spec 021).
const (
	Present     Outcome = "present"     // 200
	Stored      Outcome = "stored"      // 200: fetched, verified, re-signed and written
	NextSet     Outcome = "next_set"    // 200: an update for the next set; it applies at the node's next start
	Conflict    Outcome = "conflict"    // 409: the set holds another source or version
	Untrusted   Outcome = "untrusted"   // 403: a source the platform does not trust
	Failed      Outcome = "failed"      // 502: the fetch or the verification failed
	Unavailable Outcome = "unavailable" // 503: tresor or the store cannot be reached now: try again
)

// Result of an ensure: the outcome, the entry when there is one, and a reason a person reads (a fixed sentence and
// names, never a credential).
type Result struct {
	Outcome Outcome
	Entry   *Entry
	Reason  string
	// Fetched: this call fetched (for the audit's extension.fetch); the time it took
	Fetched bool
	Took    time.Duration
}

// FetchEvent is one fetch's outcome, for the audit and the source's status.
type FetchEvent struct {
	Request Request
	Outcome string // stored, refused or failed
	Reason  string
	Entry   *Entry
	Took    time.Duration
}

// Ensurer fills the store: one fetch per key at a time.
type Ensurer struct {
	Store *Store
	// OnFetch is told every fetch's outcome; nil tells nobody
	OnFetch func(FetchEvent)
	Now     func() time.Time

	flight singleflight.Group
}

// Env is what an ensure fetches with, as the platform says now: its trusted sources, how to reach them, and the key
// that signs.
type Env struct {
	Sources map[string]Source
	Fetcher *Fetcher
	Signer  Signer
}

func (e *Ensurer) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// Ensure the extension in `set` (and, when it is added, in every set of `others` - the sets in use of that duckdb
// version - that holds no such entry): present, fetched, or, for an update that conflicts, staged for the next set.
func (e *Ensurer) Ensure(ctx context.Context, env Env, req Request, set string, others []string) Result {
	have, err := e.Store.Entry(set, req.Platform, req.Name)
	if err != nil {
		return Result{Outcome: Unavailable, Reason: "the store cannot be read now"}
	}
	if have != nil && have.Same(req.Source, req.Version) {
		return Result{Outcome: Present, Entry: have}
	}
	if have != nil && !req.Update {
		return Result{Outcome: Conflict, Entry: have, Reason: fmt.Sprintf("the platform's set holds %s from %s at %s",
			have.Name, have.Source, versionOf(*have))}
	}
	src, ok := env.Sources[req.Source]
	if !ok {
		return Result{Outcome: Untrusted, Reason: fmt.Sprintf("the platform does not trust the source %q", req.Source)}
	}
	key := strings.Join([]string{req.DuckDB, req.Platform, req.Name, req.Source, req.Version}, "\x00")
	v, _, _ := e.flight.Do(key, func() (any, error) {
		start := e.now()
		data, entry, res := e.obtain(ctx, env, src, req)
		res.Took = e.now().Sub(start)
		return fetched{data: data, entry: entry, res: res}, nil
	})
	f := v.(fetched)
	if f.res.Outcome != Stored {
		return f.res
	}
	res := f.res
	res.Entry, res.Fetched = &f.entry, true
	if have != nil { // an update: the next set's
		if err := e.Store.Stage(Pending{Entry: f.entry, DuckDB: req.DuckDB, Asked: e.now().UTC(), By: req.By},
			f.data); err != nil {
			return Result{Outcome: Unavailable, Reason: "the store cannot be written now"}
		}
		res.Outcome = NextSet
		return res
	}
	// every caller writes the sets it was asked for (a write is the same bytes, and renamed into place); a set that
	// holds the name already keeps what it holds: a set in use only grows
	for _, s := range append([]string{set}, others...) {
		if cur, err := e.Store.Entry(s, req.Platform, req.Name); err != nil || cur != nil {
			continue
		}
		_ = e.Store.Put(s, f.entry, f.data)
	}
	cur, err := e.Store.Entry(set, req.Platform, req.Name)
	switch {
	case err != nil || cur == nil:
		return Result{Outcome: Unavailable, Reason: "the store cannot be written now"}
	case !cur.Same(req.Source, req.Version):
		return Result{Outcome: Conflict, Entry: cur, Reason: fmt.Sprintf("the platform's set holds %s from %s at %s",
			cur.Name, cur.Source, versionOf(*cur))}
	}
	return res
}

// fetched is one fetch's result, shared by the callers of its key
type fetched struct {
	data  []byte
	entry Entry
	res   Result
}

func versionOf(e Entry) string {
	if e.Version != "" {
		return e.Version
	}
	return e.FooterVersion
}

// obtain fetches, verifies as duckdb's INSTALL does, re-signs and checks the result: the signed bytes and the entry.
func (e *Ensurer) obtain(ctx context.Context, env Env, src Source, req Request) ([]byte, Entry, Result) {
	fail := func(outcome Outcome, eventOutcome, reason string) ([]byte, Entry, Result) {
		if e.OnFetch != nil {
			e.OnFetch(FetchEvent{Request: req, Outcome: eventOutcome, Reason: reason})
		}
		return nil, Entry{}, Result{Outcome: outcome, Reason: reason}
	}
	keys, err := env.Fetcher.Keys(ctx, src)
	var cred *ErrCredential
	switch {
	case errors.As(err, &cred):
		return fail(Unavailable, "failed", "the source's credential is not readable: "+cred.Err.Error())
	case err != nil:
		return fail(Failed, "failed", err.Error())
	}
	data, err := env.Fetcher.Fetch(ctx, src, req.Name, req.Version, req.DuckDB, req.Platform)
	switch {
	case errors.As(err, &cred):
		return fail(Unavailable, "failed", "the source's credential is not readable: "+cred.Err.Error())
	case errors.Is(err, errNotFound):
		return fail(Failed, "failed", fmt.Sprintf("the source %s serves no %s%s for duckdb %s on %s", src.Name,
			req.Name, versionSuffix(req.Version), req.DuckDB, req.Platform))
	case err != nil:
		return fail(Failed, "failed", err.Error())
	}
	footer, err := ParseFooter(data)
	if err != nil {
		return fail(Failed, "refused", "the file: "+err.Error())
	}
	if err := footer.CheckTarget(req.DuckDB, req.Platform); err != nil {
		return fail(Failed, "refused", "the file is "+err.Error())
	}
	sourceKey, err := Verify(data, keys)
	if err != nil {
		return fail(Failed, "refused", "the file's signature is made by none of the source's keys")
	}
	signature, platformKey, err := env.Signer.Sign(ctx, Digest(data))
	if err != nil {
		return fail(Unavailable, "failed", "the platform's key does not sign now: "+err.Error())
	}
	signed, err := Resign(data, signature)
	if err != nil {
		return fail(Unavailable, "failed", "the platform's signature: "+err.Error())
	}
	if _, err := Verify(signed, []Key{platformKey}); err != nil {
		return fail(Unavailable, "failed", "the platform's signature does not verify with its key")
	}
	sum := sha256.Sum256(signed)
	entry := Entry{Name: req.Name, Platform: req.Platform, Source: req.Source, Version: req.Version,
		FooterVersion: footer.Version, SourceKey: sourceKey, SignedBy: platformKey.Fingerprint,
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(signed)), FetchedAt: e.now().UTC()}
	if e.OnFetch != nil {
		e.OnFetch(FetchEvent{Request: req, Outcome: "stored", Entry: &entry})
	}
	return signed, entry, Result{Outcome: Stored}
}

func versionSuffix(v string) string {
	if v == "" {
		return ""
	}
	return " " + v
}

// Resign a set's entries with the key the signer names now (a rotation): each file verified first with the key that
// signed it, so nothing but the platform's own signature is replaced.
func ResignSet(ctx context.Context, store *Store, signer Signer, from string, to string, trusted []Key,
	signing string) error {
	entries, err := store.Entries(from)
	if err != nil {
		return err
	}
	for _, en := range entries {
		if en.SignedBy == signing {
			continue // signed by the key already
		}
		data, err := store.File(from, en)
		if err != nil {
			return err
		}
		if _, err := Verify(data, trusted); err != nil {
			return fmt.Errorf("%s for %s: the stored file does not verify with the platform's keys", en.Name, en.Platform)
		}
		signature, key, err := signer.Sign(ctx, Digest(data))
		if err != nil {
			return err
		}
		signed, err := Resign(data, signature)
		if err != nil {
			return err
		}
		if _, err := Verify(signed, []Key{key}); err != nil {
			return errors.New("the platform's signature does not verify with its key")
		}
		sum := sha256.Sum256(signed)
		en.SignedBy, en.SHA256 = key.Fingerprint, hex.EncodeToString(sum[:])
		if err := store.Put(to, en, signed); err != nil {
			return err
		}
	}
	return nil
}
