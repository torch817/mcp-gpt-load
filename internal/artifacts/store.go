// Package artifacts stores bounded, operator-owned files: secret exports,
// generated reports and configuration snapshots.
//
// Secret artifacts are never readable through MCP tools or resources. Only the
// local CLI (`gpt-load-mcp artifact get <id>`) can read a payload, and only
// from the same OS account that owns the store.
package artifacts

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var idPattern = regexp.MustCompile(`^(secret|config|report|snapshot)-[0-9a-f]{24}$`)

// Kind classifies an artifact.
type Kind string

const (
	KindSecret   Kind = "secret"
	KindConfig   Kind = "config"
	KindReport   Kind = "report"
	KindSnapshot Kind = "snapshot"
)

type Meta struct {
	ID          string    `json:"id"`
	Kind        Kind      `json:"kind"`
	Operation   string    `json:"operation"`
	Instance    string    `json:"instance,omitempty"`
	Source      string    `json:"source,omitempty"`
	Bytes       int64     `json:"bytes"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
	ContentType string    `json:"content_type"`
	// Redacted marks artifacts that never contained raw secrets.
	Redacted bool   `json:"redacted"`
	Note     string `json:"note,omitempty"`
}

func (m Meta) Secret() bool { return m.Kind == KindSecret }

type file struct {
	Meta    Meta   `json:"meta"`
	Payload string `json:"payload_base64"`
}

type Store struct {
	root     string
	ttl      time.Duration
	maxBytes int64
	now      func() time.Time
}

type Options struct {
	Root     string
	TTL      time.Duration
	MaxBytes int64
}

func New(opts Options) (*Store, error) {
	if opts.Root == "" {
		return nil, errors.New("artifact root is required")
	}
	abs, err := filepath.Abs(opts.Root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("create artifact root: %w", err)
	}
	if err := os.Chmod(abs, 0o700); err != nil {
		return nil, err
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = 16 << 20
	}
	return &Store{root: abs, ttl: ttl, maxBytes: maxBytes, now: time.Now}, nil
}

// Root returns the absolute artifact root.
func (s *Store) Root() string { return s.root }

func newID(kind Kind) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand unavailable")
	}
	return string(kind) + "-" + hex.EncodeToString(b[:])
}

func (s *Store) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", errors.New("invalid artifact id")
	}
	p := filepath.Join(s.root, id+".json")
	if filepath.Dir(p) != s.root {
		return "", errors.New("invalid artifact path")
	}
	return p, nil
}

// Put writes a new artifact. It never overwrites an existing id.
func (s *Store) Put(kind Kind, payload []byte, meta Meta) (Meta, error) {
	if kind != KindSecret && kind != KindConfig && kind != KindReport && kind != KindSnapshot {
		return Meta{}, fmt.Errorf("unknown artifact kind %q", kind)
	}
	if int64(len(payload)) > s.maxBytes {
		return Meta{}, fmt.Errorf("artifact exceeds %d byte limit", s.maxBytes)
	}
	meta.ID = newID(kind)
	meta.Kind = kind
	meta.Bytes = int64(len(payload))
	sum := sha256.Sum256(payload)
	meta.SHA256 = hex.EncodeToString(sum[:])
	now := s.now().UTC()
	meta.CreatedAt = now
	meta.ExpiresAt = now.Add(s.ttl)
	if meta.ContentType == "" {
		meta.ContentType = "application/octet-stream"
	}
	p, err := s.path(meta.ID)
	if err != nil {
		return Meta{}, err
	}
	encoded, err := json.Marshal(file{Meta: meta, Payload: base64.StdEncoding.EncodeToString(payload)})
	if err != nil {
		return Meta{}, err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Meta{}, fmt.Errorf("create artifact: %w", err)
	}
	if _, err := f.Write(encoded); err != nil {
		f.Close()
		os.Remove(p)
		return Meta{}, err
	}
	if err := f.Close(); err != nil {
		return Meta{}, err
	}
	return meta, nil
}

func (s *Store) readFile(id string) (Meta, []byte, error) {
	p, err := s.path(id)
	if err != nil {
		return Meta{}, nil, err
	}
	info, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return Meta{}, nil, ErrNotFound
		}
		return Meta{}, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return Meta{}, nil, errors.New("artifact path is not a regular file")
	}
	if info.Size() > s.maxBytes*2+4096 {
		return Meta{}, nil, errors.New("artifact file is larger than the configured limit")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return Meta{}, nil, err
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		return Meta{}, nil, errors.New("artifact metadata is corrupt")
	}
	if f.Meta.ID != id {
		return Meta{}, nil, errors.New("artifact id mismatch")
	}
	if s.now().UTC().After(f.Meta.ExpiresAt) {
		_ = os.Remove(p)
		return Meta{}, nil, ErrNotFound
	}
	payload, err := base64.StdEncoding.DecodeString(f.Payload)
	if err != nil {
		return Meta{}, nil, errors.New("artifact payload is corrupt")
	}
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != f.Meta.SHA256 {
		return Meta{}, nil, errors.New("artifact checksum mismatch")
	}
	return f.Meta, payload, nil
}

var ErrNotFound = errors.New("artifact not found")

// Meta returns metadata without the payload.
func (s *Store) Meta(id string) (Meta, error) {
	m, _, err := s.readFile(id)
	return m, err
}

// Get returns the payload. Callers must be the local CLI: no MCP tool path may
// call this for a secret artifact.
func (s *Store) Get(id string) (Meta, []byte, error) { return s.readFile(id) }

// List returns live artifacts, newest first.
func (s *Store) List() ([]Meta, error) {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []Meta
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if !idPattern.MatchString(name) || e.IsDir() {
			continue
		}
		m, _, err := s.readFile(name)
		if err != nil {
			continue
		}
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

// Delete removes an artifact idempotently.
func (s *Store) Delete(id string) error {
	p, err := s.path(id)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// PutText is a convenience for reports and configuration documents.
func (s *Store) PutText(kind Kind, contentType string, payload []byte, meta Meta) (Meta, error) {
	meta.ContentType = contentType
	return s.Put(kind, payload, meta)
}
