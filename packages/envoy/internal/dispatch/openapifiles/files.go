package openapifiles

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

func Directory(path string) string { return strings.TrimSuffix(path, ".json") }

func encode(value any) ([]byte, error) {
	data, err := json.MarshalIndent(value, "", "  ")
	return append(data, '\n'), err
}

func Split(data []byte) (map[string][]byte, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	var paths map[string]json.RawMessage
	if err := json.Unmarshal(document["paths"], &paths); err != nil {
		return nil, err
	}
	var components map[string]map[string]json.RawMessage
	if err := json.Unmarshal(document["components"], &components); err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	put := func(name string, value any) error {
		rendered, err := encode(value)
		if err == nil {
			files[name] = rendered
		}
		return err
	}
	for name, value := range paths {
		if err := put(filepath.Join("paths", url.PathEscape(name)+".json"), value); err != nil {
			return nil, err
		}
	}
	for section, entries := range components {
		for name, value := range entries {
			if err := put(filepath.Join("components", url.PathEscape(section), url.PathEscape(name)+".json"), value); err != nil {
				return nil, err
			}
		}
		components[section] = map[string]json.RawMessage{}
	}
	metadata, err := json.Marshal(components)
	if err != nil {
		return nil, err
	}
	document["components"] = metadata
	document["paths"] = json.RawMessage(`{}`)
	if err := put("metadata.json", document); err != nil {
		return nil, err
	}
	return files, nil
}

// Entries reads the committed entry files of the document that path names, by their names under its
// Directory.
func Entries(path string) (map[string][]byte, error) {
	directory := Directory(path)
	files := make(map[string][]byte)
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if filepath.Ext(path) != ".json" {
			return fmt.Errorf("unexpected OpenAPI entry %s", path)
		}
		name, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		files[name], err = os.ReadFile(path)
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, ok := files["metadata.json"]; !ok {
		return nil, fmt.Errorf("%s has no metadata.json", directory)
	}
	return files, nil
}

func Check(path string, data []byte) error {
	want, err := Split(data)
	if err != nil {
		return err
	}
	got, err := Entries(path)
	if err != nil {
		return err
	}
	var stale []string
	for name, expected := range want {
		if !bytes.Equal(got[name], expected) {
			entry := filepath.Join(Directory(path), name)
			stale = append(stale, "STALE|"+entry)
			for _, line := range strings.Split(strings.TrimSuffix(string(expected), "\n"), "\n") {
				stale = append(stale, "E|"+line)
			}
			stale = append(stale, "END|"+entry)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			stale = append(stale, "GONE|"+filepath.Join(Directory(path), name))
		}
	}
	if len(stale) > 0 {
		return fmt.Errorf("stale entries:\n%s", strings.Join(stale, "\n"))
	}
	return nil
}

func Write(path string, data []byte) error {
	files, err := Split(data)
	if err != nil {
		return err
	}
	directory := Directory(path)
	if _, err := os.Stat(directory); err == nil {
		old, err := Entries(path)
		if err != nil {
			return err
		}
		for name := range old {
			if _, ok := files[name]; !ok {
				if err := os.Remove(filepath.Join(directory, name)); err != nil {
					return err
				}
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	for name, rendered := range files {
		destination := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(destination, rendered, 0o644); err != nil {
			return err
		}
	}
	return nil
}
