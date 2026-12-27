package keys

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

const recordFormat = 4

type record struct {
	Format  int              `json:"format"`
	Shape   string           `json:"shape"`
	Summary *summary.Summary `json:"summary"`
}

type exportsRecord struct {
	Format int    `json:"format"`
	Path   string `json:"path"`
	Data   []byte `json:"data,omitempty"`
	Failed string `json:"failed,omitempty"`
}

// keysetRecord is the keys of one binary's tests.
type keysetRecord struct {
	Format int       `json:"format"`
	Tests  []TestKey `json:"tests"`
	Groups []Group   `json:"groups,omitempty"`
}

// envelope is what every record of this package is written in: the key it was stored under, and
// the record itself. keepRecord writes one and readRecord reads one, and a record whose key is
// not the key the run asked for is absent rather than believed — so a record of another question
// of the same kind, an older one under a newer key among them, answers nothing. Every kind goes
// through those two functions, so a kind added later cannot be left out of the check.
//
// A record carrying the right key and false content is believed: what stands between the store
// and a forged record is who may write the store, not the record.
type envelope struct {
	Key    string          `json:"key"`
	Record json.RawMessage `json:"record"`
}

// keepRecord writes one record under the key it answers.
func (r *run) keepRecord(ctx context.Context, key string, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		r.errs.Add(1)
		return
	}
	b, err := encode(envelope{Key: key, Record: raw})
	if err != nil {
		r.errs.Add(1)
		return
	}
	r.put(ctx, key, b)
}

// readRecord gives the run the record stored under one key, and says whether there was one to
// give: a record that does not decode, or that names another key, is none.
func (r *run) readRecord(ctx context.Context, key string, v any) bool {
	b, ok := r.get(ctx, key)
	if !ok {
		return false
	}
	var env envelope
	if err := decode(b, &env); err != nil || env.Key != key {
		return false
	}
	return json.Unmarshal(env.Record, v) == nil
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

// soundRecord says whether a package record is of the package the run asked about and of a format
// it still reads. Which question it answers is the envelope's to say.
func soundRecord(rec *record, path string) bool {
	return rec.Format == recordFormat && rec.Shape != "" && rec.Summary != nil &&
		rec.Summary.Format == summary.Format && rec.Summary.Path == path
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
