package keys

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

var packageFormat = fmt.Sprint("package/v", summary.Format)

type record struct {
	Format  string           `json:"format"`
	Shape   string           `json:"shape"`
	Summary *summary.Summary `json:"summary"`
}

const exportsFormat = "exports/v1"

type exportsRecord struct {
	Format string `json:"format"`
	Path   string `json:"path"`
	Data   []byte `json:"data,omitempty"`
	Failed string `json:"failed,omitempty"`
}

const keysetFormat = "binary/v4"

type keysetRecord struct {
	Format string    `json:"format"`
	Tests  []TestKey `json:"tests"`
	Groups []Group   `json:"groups,omitempty"`
}

type envelope struct {
	Key    string `json:"key"`
	Record any    `json:"record"`
}

func (r *run) keepRecord(ctx context.Context, key string, v any) {
	if r.e.Fresh {
		return
	}
	b, err := encode(envelope{Key: key, Record: v})
	if err == nil {
		err = r.e.Store.Put(ctx, key, b)
	}
	if err != nil {
		r.errs.Add(1)
	}
}

func (r *run) readRecord(ctx context.Context, key string, v any) bool {
	if r.e.Fresh {
		return false
	}
	b, ok, err := r.e.Store.Get(ctx, key)
	if err != nil {
		r.errs.Add(1)
		return false
	}
	env := envelope{Record: v}
	return ok && decode(b, &env) == nil && env.Key == key
}

func encode(v any) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(v); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decode(b []byte, v any) error {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	raw, err := store.ReadAll(zr)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

// soundRecord reports whether rec is the summary of the package at path whose files have shape.
func soundRecord(rec *record, path, shape string) bool {
	return rec.Format == packageFormat && rec.Shape == shape && rec.Summary != nil &&
		rec.Summary.Format == summary.Format && rec.Summary.Path == path
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
