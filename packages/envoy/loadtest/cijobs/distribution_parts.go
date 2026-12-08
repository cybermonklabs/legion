package cijobs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// DataPart binds the raw compressed file bytes, in manifest order. Paths are
// relative basenames so an immutable inventory can move with its evidence.
type DataPart struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Rows   int    `json:"rows"`
	SHA256 string `json:"sha256"`
}

type dataParts struct {
	dir, prefix string
	target      int64
	file        *os.File
	gzip        *gzip.Writer
	raw         int64
	rows        int
	parts       []DataPart
}

func newDataParts(dir, prefix string, target int64) *dataParts {
	if target <= 0 || target > DefaultPartBytes {
		target = DefaultPartBytes
	}
	// Split by uncompressed bytes, conservatively below the compressed target;
	// even incompressible rows and the gzip trailer remain below the hard limit.
	return &dataParts{dir: dir, prefix: prefix, target: target, parts: []DataPart{}}
}
func (w *dataParts) add(row any) error {
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if int64(len(raw))+65536 > MaxPartBytes {
		return errors.New("one evidence row exceeds the 25 MiB artifact limit")
	}
	if w.file != nil && w.raw+int64(len(raw))+min(int64(65536), w.target/16) > w.target && w.rows > 0 {
		if err := w.close(); err != nil {
			return err
		}
	}
	if w.file == nil {
		f, err := os.CreateTemp(w.dir, ".ci-evidence-*")
		if err != nil {
			return err
		}
		w.file = f
		if err = f.Chmod(0600); err != nil {
			return err
		}
		w.gzip, err = gzip.NewWriterLevel(f, gzip.BestSpeed)
		if err != nil {
			return err
		}
	}
	if _, err = w.gzip.Write(raw); err != nil {
		return err
	}
	w.raw += int64(len(raw))
	w.rows++
	return nil
}
func (w *dataParts) abort() {
	if w.gzip != nil {
		_ = w.gzip.Close()
	}
	if w.file != nil {
		path := w.file.Name()
		_ = w.file.Close()
		_ = os.Remove(path)
	}
	w.file, w.gzip = nil, nil
}
func (w *dataParts) close() error {
	if w.file == nil {
		return nil
	}
	path := w.file.Name()
	defer os.Remove(path)
	if err := w.gzip.Close(); err != nil {
		return err
	}
	if err := w.file.Sync(); err != nil {
		return err
	}
	if err := w.file.Close(); err != nil {
		return err
	}
	n, sum, err := partDigest(path)
	if err != nil {
		return err
	}
	if n > MaxPartBytes {
		return errors.New("compressed evidence part exceeds 25 MiB")
	}
	name := fmt.Sprintf("%s-%05d-%s.jsonl.gz", w.prefix, len(w.parts)+1, sum)
	dest := filepath.Join(w.dir, name)
	// Content addressing keeps prior raw parts immutable across later calibration.
	if err := os.Link(path, dest); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		n2, sum2, e := partDigest(dest)
		if e != nil {
			return e
		}
		if n2 != n || sum2 != sum {
			return errors.New("existing evidence file has different bytes")
		}
	}
	w.parts = append(w.parts, DataPart{name, n, w.rows, sum})
	w.file, w.gzip = nil, nil
	w.rows, w.raw = 0, 0
	return nil
}
func (w *dataParts) finish() ([]DataPart, error) {
	err := w.close()
	if err != nil {
		w.abort()
	}
	return w.parts, err
}

func strictDataRow(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("evidence row has trailing JSON")
	}
	return nil
}
func walkDataParts(dir string, parts []DataPart, visit func(json.RawMessage) error) error {
	seen := map[string]bool{}
	for _, part := range parts {
		if filepath.Base(part.Path) != part.Path || part.Path == "." || strings.ContainsAny(part.Path, "/\\") || seen[part.Path] || part.Bytes <= 0 || part.Bytes > MaxPartBytes || part.Rows <= 0 {
			return errors.New("invalid or repeated evidence part")
		}
		seen[part.Path] = true
		path := filepath.Join(dir, part.Path)
		n, sum, err := partDigest(path)
		if err != nil {
			return err
		}
		if n != part.Bytes || sum != part.SHA256 {
			return fmt.Errorf("part %s bytes or sha256 differ", part.Path)
		}
		if err := walkDataFile(path, part.Rows, visit); err != nil {
			return fmt.Errorf("part %s: %w", part.Path, err)
		}
	}
	return nil
}
func walkDataFile(path string, want int, visit func(json.RawMessage) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	g, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer g.Close()
	scanner := bufio.NewScanner(g)
	scanner.Buffer(make([]byte, 65536), int(MaxPartBytes))
	n := 0
	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			return errors.New("empty JSONL row")
		}
		if err := visit(scanner.Bytes()); err != nil {
			return err
		}
		n++
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if n != want {
		return fmt.Errorf("row count %d differs from %d", n, want)
	}
	return nil
}
