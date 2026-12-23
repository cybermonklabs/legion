package specgraphtest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/testexec"
)

func PutTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for path, entry := range files {
		kind, value, _ := strings.Cut(entry, " ")
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		switch kind {
		case "file":
			err = os.WriteFile(full, []byte(value), 0o644)
		case "exec":
			err = testexec.WriteFile(full, []byte(value), 0o755)
		case "link":
			err = os.Symlink(value, full)
		default:
			t.Fatalf("an entry of kind %q", kind)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

var subjectRead = map[string]struct{ member, value, other string }{
	"production": {"deploy", "d1", "graph_tx"},
	"graph":      {"graph_tx", "tx1", "deploy"},
}

func As(fsys fs.FS, id, procedure, subject string) (fstest.MapFS, error) {
	out := fstest.MapFS{}
	err := fs.WalkDir(fsys, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, path)
		out[path] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("specgraphtest: %w", err)
	}
	written := func(document string) (string, error) { return writtenAs(document, procedure, subject) }
	if err := editJSON(out, "approved.json", func(v any) error { return editVersions(v, id, written) }); err != nil {
		return nil, err
	}
	specs, err := fs.Glob(out, "files/*/spec.yaml")
	if err != nil || len(specs) == 0 {
		return nil, fmt.Errorf("specgraphtest: no spec file under files/ (%v)", err)
	}
	for _, path := range specs {
		text := string(out[path].Data)
		marker := "\nid: " + id + "\n"
		at := strings.Index(text, marker)
		if at < 0 || strings.Index(text[at+len(marker):], marker) >= 0 {
			return nil, fmt.Errorf("specgraphtest: %s holds the document of %s other than once", path, id)
		}
		start := strings.LastIndex(text[:at], "---\n")
		if start < 0 {
			return nil, fmt.Errorf("specgraphtest: %s: the document of %s has no start", path, id)
		}
		end := len(text)
		if next := strings.Index(text[start+4:], "\n---\n"); next >= 0 {
			end = start + 4 + next + 1
		}
		document, err := writtenAs(text[start:end], procedure, subject)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out[path] = &fstest.MapFile{Data: []byte(text[:start] + document + text[end:])}
	}
	read, reads := subjectRead[subject]
	planted := subject == "code" && procedure != "program"
	if !reads && !planted {
		return out, nil
	}
	err = editJSON(out, "results.json", func(v any) error {
		results, ok := v.([]any)
		if !ok {
			return fmt.Errorf("it is no list")
		}
		for _, r := range results {
			switch r, ok := r.(map[string]any); {
			case !ok || r["check"] != id:
			case reads && r[read.other] != nil:
				delete(r, read.other)
				r[read.member] = read.value
			case planted && r["kind"] == "failing_example" && r["planted_on"] != nil:
				r["commit"] = r["planted_on"]
				delete(r, "planted_on")
				delete(r, "fault_paths")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func writtenAs(document, procedure, subject string) (string, error) {
	write := func(key, value string) error {
		prefix := key + ": "
		start := strings.Index(document, prefix)
		if start < 0 {
			return fmt.Errorf("specgraphtest: the document sets no %s", key)
		}
		end := strings.IndexByte(document[start:], '\n')
		if end < 0 {
			return fmt.Errorf("specgraphtest: the document's %s has no line end", key)
		}
		document = document[:start] + prefix + value + document[start+end:]
		return nil
	}
	if err := write("procedure", procedure); err != nil {
		return "", err
	}
	if err := write("subject", subject); err != nil {
		return "", err
	}
	if procedure != "program" {
		var kept []string
		inTest := false
		for line := range strings.Lines(document) {
			switch {
			case line == "test:\n":
				inTest = true
			case inTest && strings.HasPrefix(line, " "):
			default:
				inTest = false
				kept = append(kept, line)
			}
		}
		document = strings.Join(kept, "")
	}
	return document, nil
}

func editVersions(v any, id string, write func(string) (string, error)) error {
	file, _ := v.(map[string]any)
	nodes, _ := file["nodes"].([]any)
	found := false
	for _, n := range nodes {
		n, _ := n.(map[string]any)
		if n["id"] != id {
			continue
		}
		found = true
		versions, _ := n["versions"].([]any)
		for _, version := range versions {
			version, _ := version.(map[string]any)
			document, _ := version["document"].(string)
			written, err := write(document)
			if err != nil {
				return err
			}
			version["document"] = written
		}
	}
	if !found {
		return fmt.Errorf("it holds no node %q", id)
	}
	return nil
}

func editJSON(fsys fstest.MapFS, name string, change func(any) error) error {
	file, held := fsys[name]
	if !held {
		return fmt.Errorf("specgraphtest: the scenario has no %s", name)
	}
	dec := json.NewDecoder(bytes.NewReader(file.Data))
	dec.UseNumber()
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return fmt.Errorf("specgraphtest: %s: %w", name, err)
	}
	if err := change(tree); err != nil {
		return fmt.Errorf("specgraphtest: %s: %w", name, err)
	}
	data, err := json.Marshal(tree)
	if err != nil {
		return fmt.Errorf("specgraphtest: %s: %w", name, err)
	}
	fsys[name] = &fstest.MapFile{Data: data}
	return nil
}
