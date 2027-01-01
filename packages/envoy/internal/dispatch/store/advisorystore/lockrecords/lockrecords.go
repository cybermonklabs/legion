// Package lockrecords reads the lock-order records that test binaries write, for tests alone. It
// imports no package of the registry, so the registry's own tests and the tests of its callers can
// both read the records as advisorystore.Record.
package lockrecords

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Read reads every record file (*.jsonl) of dir, one JSON value of T a line, and names the test
// binaries that wrote one (the base name before the -<pid> of each file).
func Read[T any](dir string) ([]T, map[string]bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, nil, err
	}
	var records []T
	binaries := map[string]bool{}
	for _, path := range files {
		name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		if i := strings.LastIndexByte(name, '-'); i > 0 {
			binaries[name[:i]] = true
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 64<<10), 4<<20)
		for n := 1; scanner.Scan(); n++ {
			var r T
			if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
				_ = f.Close()
				return nil, nil, fmt.Errorf("%s:%d: %w", path, n, err)
			}
			records = append(records, r)
		}
		err = scanner.Err()
		_ = f.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return records, binaries, nil
}
