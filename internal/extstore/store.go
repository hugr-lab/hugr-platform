package extstore

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The node's side of the store (hugr-node spec 056): the repository every node creates, and the discovery folder its
// prefix is. Every .info names them, so a node's INSTALL x FROM platform is a no-op on the store's file.
const (
	RepositoryName = "platform"
	RepositoryDir  = "/var/lib/hugr-node/repository"
	ExtensionsDir  = "/var/lib/hugr-node/extensions"
)

// Store is the extension store on its volume, the operator's to write:
//
//	sets/<id>/<duckdb>/<platform>/repositories/platform/<name>.duckdb_extension[.info]   what a group mounts
//	meta/<id>/set.json, meta/<id>/entries/<platform>/<name>.json                       the set and its manifest
//	staging/<key>/{extension, entry.json}                                              an update fetched for a next set
//	pending/<key>.json                                                                 that update, asked for
//
// A file is written to a temporary name and renamed, so a node never reads half of one; a set only grows, and a
// replacement is a new set.
type Store struct {
	Root string
	Now  func() time.Time
}

// SetMeta is a set's record.
type SetMeta struct {
	ID      string    `json:"id"`
	DuckDB  string    `json:"duckdb"`
	From    string    `json:"from,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	Created time.Time `json:"created"`
}

// Entry is an extension in a set: its provenance (the manifest's entry).
type Entry struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Source   string `json:"source"`
	// Version is the one asked for ("" none: the source's build for the duckdb version)
	Version       string    `json:"version,omitempty"`
	FooterVersion string    `json:"footer_version"`
	SourceKey     string    `json:"source_key"`
	SignedBy      string    `json:"signed_by"`
	SHA256        string    `json:"sha256"`
	Size          int64     `json:"size"`
	FetchedAt     time.Time `json:"fetched_at"`
}

// Same says whether the entry is what was asked: the same source, and the version asked (none matches any).
func (e Entry) Same(source, version string) bool {
	return e.Source == source && (version == "" || version == e.Version || version == e.FooterVersion)
}

var setID = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,96}$`)

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SetDir is a set's directory, relative to the volume: what a group's pods mount (subPath).
func SetDir(id string) string { return "sets/" + id }

func (s *Store) setPath(id string) (string, error) {
	if !setID.MatchString(id) || id == "." || id == ".." {
		return "", fmt.Errorf("%q is not a set", id)
	}
	return filepath.Join(s.Root, "sets", id), nil
}

// NewSetID names a set: its duckdb version, when it was made, and a random suffix.
func (s *Store) NewSetID(duckdb string) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s-%s", duckdb, s.now().UTC().Format("20060102150405"), hex.EncodeToString(b[:]))
}

// CreateSet makes a set for a duckdb version: empty, or holding what `from` holds (hard links where the volume allows,
// otherwise copies).
func (s *Store) CreateSet(duckdb, from, reason string) (SetMeta, error) {
	meta := SetMeta{ID: s.NewSetID(duckdb), DuckDB: duckdb, From: from, Reason: reason, Created: s.now().UTC()}
	dir, err := s.setPath(meta.ID)
	if err != nil {
		return SetMeta{}, err
	}
	if err := os.MkdirAll(filepath.Join(dir, duckdb), 0o755); err != nil {
		return SetMeta{}, err
	}
	if from != "" {
		src, err := s.setPath(from)
		if err != nil {
			return SetMeta{}, err
		}
		if err := linkTree(src, dir); err != nil {
			return SetMeta{}, fmt.Errorf("set %s from %s: %w", meta.ID, from, err)
		}
		if err := linkTree(filepath.Join(s.Root, "meta", from, "entries"),
			filepath.Join(s.Root, "meta", meta.ID, "entries")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return SetMeta{}, err
		}
	}
	if err := s.writeJSON(filepath.Join(s.Root, "meta", meta.ID, "set.json"), meta); err != nil {
		return SetMeta{}, err
	}
	return meta, nil
}

// linkTree hard-links (or copies) every file of src into dst
func linkTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		if err := os.Link(path, target); err == nil || errors.Is(err, fs.ErrExist) {
			return nil
		}
		return copyFile(path, target)
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := filepath.Join(filepath.Dir(dst), ".tmp-"+filepath.Base(dst))
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// Sets of the store, oldest first.
func (s *Store) Sets() ([]SetMeta, error) {
	dirs, err := os.ReadDir(filepath.Join(s.Root, "meta"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SetMeta
	for _, d := range dirs {
		var m SetMeta
		if err := readJSON(filepath.Join(s.Root, "meta", d.Name(), "set.json"), &m); err == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out, nil
}

// Set's record.
func (s *Store) Set(id string) (SetMeta, error) {
	if _, err := s.setPath(id); err != nil {
		return SetMeta{}, err
	}
	var m SetMeta
	err := readJSON(filepath.Join(s.Root, "meta", id, "set.json"), &m)
	return m, err
}

// Entry of a set (nil when it holds none of that name for the platform).
func (s *Store) Entry(set, platform, name string) (*Entry, error) {
	if !part.MatchString(platform) || !part.MatchString(name) {
		return nil, errors.New("not a platform or a name")
	}
	var e Entry
	err := readJSON(filepath.Join(s.Root, "meta", set, "entries", platform, name+".json"), &e)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

// Entries of a set, by platform and name.
func (s *Store) Entries(set string) ([]Entry, error) {
	root := filepath.Join(s.Root, "meta", set, "entries")
	var out []Entry
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		var e Entry
		if err := readJSON(path, &e); err == nil {
			out = append(out, e)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Platform != out[j].Platform {
			return out[i].Platform < out[j].Platform
		}
		return out[i].Name < out[j].Name
	})
	return out, err
}

// Put writes an extension (signed by the platform) into a set: the file, its .info, then its manifest entry. A file
// that is there already is replaced only in a set being made (a set in use only grows: Add).
func (s *Store) Put(set string, e Entry, data []byte) error {
	meta, err := s.Set(set)
	if err != nil {
		return fmt.Errorf("set %s: %w", set, err)
	}
	if !part.MatchString(e.Platform) || !part.MatchString(e.Name) {
		return errors.New("not a platform or a name")
	}
	dir := filepath.Join(s.Root, "sets", set, meta.DuckDB, e.Platform, "repositories", RepositoryName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(dir, e.Name+".duckdb_extension")
	info := Info{RepositoryURL: RepositoryDir, RepositoryName: RepositoryName, DuckDB: meta.DuckDB,
		Platform: e.Platform, Name: e.Name, Version: e.FooterVersion, Fingerprint: e.SignedBy}
	// the .info first, then the file: duckdb finds an extension by its file, and reads the .info beside it
	if err := writeAtomic(base+".info", info.Bytes()); err != nil {
		return err
	}
	if err := writeAtomic(base, data); err != nil {
		return err
	}
	return s.writeJSON(filepath.Join(s.Root, "meta", set, "entries", e.Platform, e.Name+".json"), e)
}

// File reads an extension of a set.
func (s *Store) File(set string, e Entry) ([]byte, error) {
	meta, err := s.Set(set)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(filepath.Join(s.Root, "sets", set, meta.DuckDB, e.Platform, "repositories", RepositoryName,
		e.Name+".duckdb_extension"))
}

// Drop removes an entry from a set being made (a replacement): its file, its .info and its manifest entry.
func (s *Store) Drop(set, platform, name string) error {
	meta, err := s.Set(set)
	if err != nil {
		return err
	}
	if !part.MatchString(platform) || !part.MatchString(name) {
		return errors.New("not a platform or a name")
	}
	base := filepath.Join(s.Root, "sets", set, meta.DuckDB, platform, "repositories", RepositoryName,
		name+".duckdb_extension")
	for _, path := range []string{base, base + ".info",
		filepath.Join(s.Root, "meta", set, "entries", platform, name+".json")} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// FetchRecord is a source's last fetch, kept on the volume: any replica fetches, the leader writes the status.
type FetchRecord struct {
	At      time.Time `json:"at"`
	Outcome string    `json:"outcome"`
	Reason  string    `json:"reason,omitempty"`
}

// RecordFetch keeps a source's last fetch.
func (s *Store) RecordFetch(source string, r FetchRecord) error {
	if !part.MatchString(source) {
		return errors.New("not a source's name")
	}
	return s.writeJSON(filepath.Join(s.Root, "sources", source+".json"), r)
}

// LastFetch of a source (nil before its first).
func (s *Store) LastFetch(source string) *FetchRecord {
	if !part.MatchString(source) {
		return nil
	}
	var r FetchRecord
	if readJSON(filepath.Join(s.Root, "sources", source+".json"), &r) != nil {
		return nil
	}
	return &r
}

// RemoveSet removes a set and its record.
func (s *Store) RemoveSet(id string) error {
	dir, err := s.setPath(id)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.Root, "meta", id)); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// Pending is an update a node asked for: fetched, verified and signed into staging, for the next set.
type Pending struct {
	Entry  Entry     `json:"entry"`
	DuckDB string    `json:"duckdb"`
	Asked  time.Time `json:"asked"`
	By     string    `json:"by"`
}

func stagingKey(duckdb, platform, name string) string {
	sum := sha256.Sum256([]byte(duckdb + "\x00" + platform + "\x00" + name))
	return hex.EncodeToString(sum[:12])
}

// Stage keeps an update's file for the next set, and records it pending: the latest one asked for a name wins.
func (s *Store) Stage(p Pending, data []byte) error {
	key := stagingKey(p.DuckDB, p.Entry.Platform, p.Entry.Name)
	if err := writeAtomic(filepath.Join(s.Root, "staging", key, "extension"), data); err != nil {
		return err
	}
	return s.writeJSON(filepath.Join(s.Root, "pending", key+".json"), p)
}

// PendingUpdates are the updates asked for a duckdb version, with their staged files' reader.
func (s *Store) PendingUpdates(duckdb string) ([]Pending, error) {
	files, err := os.ReadDir(filepath.Join(s.Root, "pending"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Pending
	for _, f := range files {
		var p Pending
		if readJSON(filepath.Join(s.Root, "pending", f.Name()), &p) == nil && p.DuckDB == duckdb {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Asked.Before(out[j].Asked) })
	return out, nil
}

// Staged is a pending update's file.
func (s *Store) Staged(p Pending) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.Root, "staging", stagingKey(p.DuckDB, p.Entry.Platform, p.Entry.Name),
		"extension"))
}

// Done drops a pending update once a set holds it.
func (s *Store) Done(p Pending) error {
	key := stagingKey(p.DuckDB, p.Entry.Platform, p.Entry.Name)
	if err := os.Remove(filepath.Join(s.Root, "pending", key+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.RemoveAll(filepath.Join(s.Root, "staging", key))
}

func (s *Store) writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, append(data, '\n'))
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// writeAtomic writes through a temporary file in the same directory and renames it into place
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-"+filepath.Base(path)+"-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, path)
}
