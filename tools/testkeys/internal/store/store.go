// Package store keeps testkeys' records by key: in a local directory, in memory, or in the Bazel
// remote cache a CI job already runs. A key is the hex SHA-256 of what names the record, and a
// lookup that misses or fails reads as absent, so the caller analyses again: no failure of a store
// can make a test count as unchanged.
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

// Store gets and puts records by key. Get reports false for a record it does not hold.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Put(ctx context.Context, key string, value []byte) error
}

// Key hashes the parts that name a record, as WriteParts writes them.
func Key(parts ...string) string {
	h := sha256.New()
	WriteParts(h, parts...)
	return hex.EncodeToString(h.Sum(nil))
}

// WriteParts writes each part to h after its length, so no two lists of parts write the same bytes.
func WriteParts(h hash.Hash, parts ...string) {
	var n [8]byte
	for _, p := range parts {
		binary.LittleEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		_, _ = io.WriteString(h, p)
	}
}

// Open returns the store a flag names: "" for none, "http://host:port" for a bazel-remote cache,
// and any other value for a local directory.
func Open(spec string) (Store, error) {
	switch {
	case spec == "":
		return NewMemory(), nil
	case strings.HasPrefix(spec, "http://") || strings.HasPrefix(spec, "https://"):
		return NewRemote(spec), nil
	default:
		if err := os.MkdirAll(spec, 0o755); err != nil {
			return nil, err
		}
		return Dir(spec), nil
	}
}

// Memory holds records for the life of the process.
type Memory struct {
	mu      sync.Mutex
	records map[string][]byte
}

// NewMemory returns an empty Memory.
func NewMemory() *Memory {
	return &Memory{records: map[string][]byte{}}
}

// Get implements Store.
func (m *Memory) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.records[key]
	return v, ok, nil
}

// Put implements Store.
func (m *Memory) Put(_ context.Context, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records[key] = bytes.Clone(value)
	return nil
}

// Dir keeps each record in a file named by its key.
type Dir string

func (d Dir) path(key string) (string, error) {
	if raw, err := hex.DecodeString(key); err != nil || len(raw) != sha256.Size || strings.ToLower(key) != key {
		return "", fmt.Errorf("store key %q is not a hex SHA-256", key)
	}
	return filepath.Join(string(d), key[:2], key), nil
}

// Get implements Store.
func (d Dir) Get(_ context.Context, key string) ([]byte, bool, error) {
	p, err := d.path(key)
	if err != nil {
		return nil, false, err
	}
	v, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	return v, err == nil, err
}

// Put implements Store. A record appears whole or not at all.
func (d Dir) Put(_ context.Context, key string, value []byte) error {
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), key+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(value); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// Remote keeps records in a bazel-remote cache over its HTTP API. A record is the action cache entry
// of its key, an ActionResult with one output file that holds the record's bytes, since an
// ActionResult is the only form the action cache takes. Were those bytes a blob beside the entry, a
// read would cost bazel-remote three requests to the bucket behind it, and a write two uploads.
type Remote struct {
	base   string
	client *http.Client
}

// NewRemote returns the store of the bazel-remote cache whose HTTP address base is.
func NewRemote(base string) *Remote {
	return &Remote{base: strings.TrimSuffix(base, "/"), client: &http.Client{Timeout: 60 * time.Second}}
}

const outputName = "testkeys.record"

const maxRecord = 256 << 20

// ReadAll reads a record to its end, and fails past the size no record has, so a bad one in a
// shared store cannot use up the memory of the job that reads it.
func ReadAll(r io.Reader) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxRecord+1))
	if err == nil && len(b) > maxRecord {
		err = fmt.Errorf("a record is larger than %d bytes", maxRecord)
	}
	return b, err
}

// Get implements Store.
func (r *Remote) Get(ctx context.Context, key string) ([]byte, bool, error) {
	entry, ok, err := r.get(ctx, "/ac/"+key)
	if err != nil || !ok {
		return nil, false, err
	}
	file := field(entry, 2)
	value := field(file, 5)
	if string(field(field(file, 2), 1)) != hashOf(value) {
		return nil, false, fmt.Errorf("the entry of %s came back with other bytes", key)
	}
	return value, true, nil
}

// Put implements Store.
func (r *Remote) Put(ctx context.Context, key string, value []byte) error {
	return r.put(ctx, "/ac/"+key, actionResult(value))
}

func (r *Remote) get(ctx context.Context, path string) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+path, nil)
	if err != nil {
		return nil, false, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		body, err := ReadAll(resp.Body)
		return body, err == nil, err
	case http.StatusNotFound:
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("GET %s: %s", path, resp.Status)
	}
}

func (r *Remote) put(ctx context.Context, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, r.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.ContentLength = int64(len(body))
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("PUT %s: %s", path, resp.Status)
	}
	return nil
}

func hashOf(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func actionResult(value []byte) []byte {
	var digest []byte
	digest = protowire.AppendTag(digest, 1, protowire.BytesType)
	digest = protowire.AppendString(digest, hashOf(value))
	digest = protowire.AppendTag(digest, 2, protowire.VarintType)
	digest = protowire.AppendVarint(digest, uint64(len(value)))
	var file []byte
	file = protowire.AppendTag(file, 1, protowire.BytesType)
	file = protowire.AppendString(file, outputName)
	file = protowire.AppendTag(file, 2, protowire.BytesType)
	file = protowire.AppendBytes(file, digest)
	file = protowire.AppendTag(file, 5, protowire.BytesType)
	file = protowire.AppendBytes(file, value)
	var result []byte
	result = protowire.AppendTag(result, 2, protowire.BytesType)
	return protowire.AppendBytes(result, file)
}

// field is the first field of that number in a message, where it holds bytes, and nil where the
// message has none or cannot be read.
func field(message []byte, want protowire.Number) []byte {
	for len(message) > 0 {
		num, typ, n := protowire.ConsumeTag(message)
		if n < 0 {
			return nil
		}
		message = message[n:]
		if num == want && typ == protowire.BytesType {
			value, _ := protowire.ConsumeBytes(message)
			return value
		}
		if n = protowire.ConsumeFieldValue(num, typ, message); n < 0 {
			return nil
		}
		message = message[n:]
	}
	return nil
}
