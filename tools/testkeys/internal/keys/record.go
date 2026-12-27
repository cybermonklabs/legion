package keys

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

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

// keysetRecord is the keys of one binary's tests. Binary is the key it was stored under, so that
// a record of another binary, or one that names no binary at all, is seen and made again.
type keysetRecord struct {
	Format int       `json:"format"`
	Binary string    `json:"binary"`
	Tests  []TestKey `json:"tests"`
	Groups []Group   `json:"groups,omitempty"`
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

func decodeRecord(b []byte, path string) (*record, error) {
	var r record
	if err := decode(b, &r); err != nil {
		return nil, err
	}
	if r.Format != recordFormat || r.Shape == "" || r.Summary == nil || r.Summary.Format != summary.Format || r.Summary.Path != path {
		return nil, fmt.Errorf("record of %s has another format or package", path)
	}
	return &r, nil
}

func hashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
