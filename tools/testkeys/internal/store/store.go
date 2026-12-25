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

// Remote keeps records in a bazel-remote cache over its HTTP API. A record's bytes go in the
// content-addressed store under their own SHA-256, and the action cache entry of its key names
// them as the one output file of an ActionResult, the only form bazel-remote's action cache takes.
// bazel-remote serves that entry only while the blob it names is present.
type Remote struct {
	base   string
	client *http.Client
}

// NewRemote returns the store of the bazel-remote cache whose HTTP address base is.
func NewRemote(base string) *Remote {
	return &Remote{base: strings.TrimSuffix(base, "/"), client: &http.Client{Timeout: 60 * time.Second}}
}

const outputName = "testkeys.record"

// Get implements Store.
func (r *Remote) Get(ctx context.Context, key string) ([]byte, bool, error) {
	entry, ok, err := r.get(ctx, "/ac/"+key)
	if err != nil || !ok {
		return nil, false, err
	}
	digest, size, err := outputDigest(entry)
	if err != nil {
		return nil, false, fmt.Errorf("action cache entry %s: %w", key, err)
	}
	value, ok, err := r.get(ctx, "/cas/"+digest)
	if err != nil || !ok {
		return nil, false, err
	}
	sum := sha256.Sum256(value)
	if int64(len(value)) != size || hex.EncodeToString(sum[:]) != digest {
		return nil, false, fmt.Errorf("blob %s came back with other bytes", digest)
	}
	return value, true, nil
}

// Put implements Store.
func (r *Remote) Put(ctx context.Context, key string, value []byte) error {
	sum := sha256.Sum256(value)
	digest := hex.EncodeToString(sum[:])
	if err := r.put(ctx, "/cas/"+digest, value); err != nil {
		return err
	}
	return r.put(ctx, "/ac/"+key, actionResult(digest, int64(len(value))))
}

// Blob returns the cache's content-addressed blob of a SHA-256 digest, checked against it, such
// as a file of a test result that Bazel uploaded.
func (r *Remote) Blob(ctx context.Context, digest string) ([]byte, bool, error) {
	b, ok, err := r.get(ctx, "/cas/"+digest)
	if err != nil || !ok {
		return nil, false, err
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != digest {
		return nil, false, fmt.Errorf("blob %s holds other bytes", digest)
	}
	return b, true, nil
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
		body, err := io.ReadAll(resp.Body)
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

func actionResult(digest string, size int64) []byte {
	var d []byte
	d = protowire.AppendTag(d, 1, protowire.BytesType)
	d = protowire.AppendString(d, digest)
	d = protowire.AppendTag(d, 2, protowire.VarintType)
	d = protowire.AppendVarint(d, uint64(size))
	var file []byte
	file = protowire.AppendTag(file, 1, protowire.BytesType)
	file = protowire.AppendString(file, outputName)
	file = protowire.AppendTag(file, 2, protowire.BytesType)
	file = protowire.AppendBytes(file, d)
	var result []byte
	result = protowire.AppendTag(result, 2, protowire.BytesType)
	return protowire.AppendBytes(result, file)
}

func outputDigest(entry []byte) (string, int64, error) {
	for len(entry) > 0 {
		num, typ, n := protowire.ConsumeTag(entry)
		if n < 0 {
			return "", 0, protowire.ParseError(n)
		}
		entry = entry[n:]
		if num != 2 || typ != protowire.BytesType {
			n = protowire.ConsumeFieldValue(num, typ, entry)
			if n < 0 {
				return "", 0, protowire.ParseError(n)
			}
			entry = entry[n:]
			continue
		}
		file, n := protowire.ConsumeBytes(entry)
		if n < 0 {
			return "", 0, protowire.ParseError(n)
		}
		entry = entry[n:]
		if digest, size, ok := fileDigest(file); ok {
			return digest, size, nil
		}
	}
	return "", 0, errors.New("names no " + outputName)
}

func fileDigest(file []byte) (string, int64, bool) {
	var name, digest string
	var size int64
	for len(file) > 0 {
		num, typ, n := protowire.ConsumeTag(file)
		if n < 0 {
			return "", 0, false
		}
		file = file[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, n := protowire.ConsumeString(file)
			if n < 0 {
				return "", 0, false
			}
			name, file = v, file[n:]
		case num == 2 && typ == protowire.BytesType:
			v, n := protowire.ConsumeBytes(file)
			if n < 0 {
				return "", 0, false
			}
			file = file[n:]
			digest, size = digestOf(v)
		default:
			n = protowire.ConsumeFieldValue(num, typ, file)
			if n < 0 {
				return "", 0, false
			}
			file = file[n:]
		}
	}
	return digest, size, name == outputName && len(digest) == 64
}

func digestOf(d []byte) (string, int64) {
	var hash string
	var size int64
	for len(d) > 0 {
		num, typ, n := protowire.ConsumeTag(d)
		if n < 0 {
			return "", 0
		}
		d = d[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, n := protowire.ConsumeString(d)
			if n < 0 {
				return "", 0
			}
			hash, d = v, d[n:]
		case num == 2 && typ == protowire.VarintType:
			v, n := protowire.ConsumeVarint(d)
			if n < 0 {
				return "", 0
			}
			size, d = int64(v), d[n:]
		default:
			n = protowire.ConsumeFieldValue(num, typ, d)
			if n < 0 {
				return "", 0
			}
			d = d[n:]
		}
	}
	return hash, size
}
