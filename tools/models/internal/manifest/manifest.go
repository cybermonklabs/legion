// Package manifest loads and validates the model catalog without running any model checker.
package manifest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
)

const Path = "tests/models/manifest.json"
const readsPath = "tests/models/reads.txt"

// Error is a manifest refusal, distinct from a missing prerequisite or an output failure.
type Error struct{ message string }

func (e *Error) Error() string { return e.message }

// Manifest retains the original fields and their order; it adds no optional field that was absent.
// Do not write the effective defaults back into this document.
type Manifest struct {
	document object
	models   []any
	root     string
}

func (m Manifest) Len() int { return len(m.models) }

type object struct {
	keys   []string
	values map[string]any
}

func (o object) get(key string) any     { return o.values[key] }
func (o object) has(key string) bool    { _, ok := o.values[key]; return ok }
func (o object) text(key string) string { s, _ := o.get(key).(string); return s }
func (o object) obj(key string) object  { v, _ := o.get(key).(object); return v }
func (o *object) put(key string, v any) {
	if !o.has(key) {
		o.keys = append(o.keys, key)
	}
	o.values[key] = v
}

func newObject() object { return object{values: make(map[string]any)} }

func decode(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		o := newObject()
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			value, err := decode(d)
			if err != nil {
				return nil, err
			}
			o.put(key.(string), value)
		}
		_, err = d.Token()
		return o, err
	case json.Delim('['):
		var items []any
		for d.More() {
			value, err := decode(d)
			if err != nil {
				return nil, err
			}
			items = append(items, value)
		}
		_, err = d.Token()
		return items, err
	default:
		return t, nil
	}
}

func read(root string) (Manifest, error) {
	data, err := ReadSource(filepath.Join(root, Path))
	if err != nil {
		return Manifest{}, &Error{"manifest: " + err.Error()}
	}
	// Check the syntax before descending, including JSON's depth limit and trailing data.
	var raw json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return Manifest{}, &Error{"manifest: " + err.Error()}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := decode(d)
	if err != nil {
		return Manifest{}, &Error{"manifest: " + err.Error()}
	}
	v := validator{prefix: "manifest: "}
	document, err := v.fields(value, "", "schema models", "")
	if err != nil {
		return Manifest{}, err
	}
	if document.get("schema") != json.Number("1") {
		return Manifest{}, v.error("schema", "expected 1")
	}
	models, ok := document.get("models").([]any)
	if !ok {
		return Manifest{}, v.error("models", "expected an array")
	}
	return Manifest{document: document, models: models, root: root}, nil
}

var rootMarkers = [...]string{"tools/go.mod", ToolRows}

// Root walks up from the working directory. A checkout made with git archive need not hold .git.
func Root(start string) (string, error) {
	start, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		// Use checkout markers rather than the manifest, so a missing manifest is still a manifest error.
		if fileKind(filepath.Join(dir, rootMarkers[0]), "file") && fileKind(filepath.Join(dir, rootMarkers[1]), "file") {
			return dir, nil
		}
		if filepath.Dir(dir) == dir {
			return "", fmt.Errorf("cannot find repository root from %s", start)
		}
	}
}

func Load(ctx context.Context, root string) (Manifest, error) {
	return load(ctx, root, nil)
}

func load(ctx context.Context, root string, record func(string)) (Manifest, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return Manifest{}, errors.New("missing prerequisite: git is not on PATH")
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return Manifest{}, err
	}
	m, err := read(root)
	if err != nil {
		return Manifest{}, err
	}
	ids := make(set)
	for i, item := range m.models {
		model, ok := item.(object)
		v := modelValidator(i, model)
		v.root, v.git, v.record = resolved, git, record
		if !ok {
			return Manifest{}, v.error("model", "expected an object")
		}
		if err := v.unique(model.get("id"), ids, "id", modelIDPattern); err != nil {
			return Manifest{}, err
		}
		if err := v.model(ctx, model); err != nil {
			return Manifest{}, err
		}
	}
	return m, nil
}

func modelValidator(i int, model object) validator {
	name := model.text("id")
	if name == "" || strings.ContainsAny(name, "()") || strings.ContainsFunc(name, unicode.IsSpace) {
		name = "?"
	}
	return validator{prefix: fmt.Sprintf("manifest: models[%d] (%s).", i, name)}
}

// List writes the raw manifest as JSON or prints the settings with effective TLC timeouts.
func (m Manifest) List(w io.Writer, asJSON bool) error {
	var out bytes.Buffer
	if asJSON {
		var compact bytes.Buffer
		writeJSON(&compact, m.document)
		if err := json.Indent(&out, compact.Bytes(), "", "  "); err != nil {
			return err
		}
		out.WriteByte('\n')
	} else {
		for _, item := range m.models {
			model := item.(object)
			fmt.Fprintf(&out, "%s (%s): %s\n", model.text("id"), model.text("kind"), model.text("dir"))
			for _, key := range model.keys {
				value := model.get(key)
				if key == "depths" && model.text("kind") == "quint" {
					value = effectiveDepths(model.obj(key))
				}
				fmt.Fprintf(&out, "  %s: ", key)
				writeJSON(&out, value)
				out.WriteByte('\n')
			}
			if !model.has("go_tests") {
				out.WriteString("  go_tests: []\n")
			}
		}
	}
	_, err := out.WriteTo(w)
	return err
}

func clone(o object) object {
	copy := newObject()
	for _, key := range o.keys {
		copy.put(key, o.get(key))
	}
	return copy
}

func effectiveDepths(depths object) object {
	result := clone(depths)
	for _, name := range depths.keys {
		depth := depths.obj(name)
		if !depth.has("exhaustive") && !depth.has("faults") {
			continue
		}
		depth = clone(depth)
		if depth.has("exhaustive") {
			bounds := clone(depth.obj("exhaustive"))
			overrides := newObject()
			for _, kind := range tlcKinds {
				overrides.put(kind, tlcTimeout(bounds, kind))
			}
			bounds.put("timeout", tlcDefault(bounds))
			bounds.put("timeouts", overrides)
			depth.put("exhaustive", bounds)
		}
		if depth.has("faults") {
			depth.put("faults", effectiveFaults(depth))
		}
		result.put(name, depth)
	}
	return result
}

// effectiveFaults fills a fault module's omitted samples and steps from its depth's simulate bounds.
func effectiveFaults(depth object) object {
	module := clone(depth.obj("faults"))
	for _, key := range []string{"samples", "steps"} {
		if !module.has(key) {
			module.put(key, depth.obj("simulate").get(key))
		}
	}
	return module
}

// Use json.dumps's separators and ASCII escapes, preserving key order at every level.
func writeJSON(w *bytes.Buffer, value any) {
	switch v := value.(type) {
	case object:
		w.WriteByte('{')
		for i, key := range v.keys {
			if i > 0 {
				w.WriteString(", ")
			}
			writeJSON(w, key)
			w.WriteString(": ")
			writeJSON(w, v.get(key))
		}
		w.WriteByte('}')
	case []any:
		w.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				w.WriteString(", ")
			}
			writeJSON(w, item)
		}
		w.WriteByte(']')
	case string:
		w.WriteByte('"')
		for _, r := range v {
			switch {
			case r > 0xffff:
				a, b := utf16.EncodeRune(r)
				fmt.Fprintf(w, `\u%04x\u%04x`, a, b)
			case r >= 0x7f:
				fmt.Fprintf(w, `\u%04x`, r)
			case r == '\\' || r == '"':
				w.WriteByte('\\')
				w.WriteRune(r)
			case r == '\t':
				w.WriteString(`\t`)
			case r == '\r':
				w.WriteString(`\r`)
			case r == '\n':
				w.WriteString(`\n`)
			case r == '\f':
				w.WriteString(`\f`)
			case r == '\b':
				w.WriteString(`\b`)
			case r < ' ':
				fmt.Fprintf(w, `\u%04x`, r)
			default:
				w.WriteRune(r)
			}
		}
		w.WriteByte('"')
	case nil:
		w.WriteString("null")
	default:
		fmt.Fprint(w, v)
	}
}

type set map[string]bool

type pattern struct {
	raw    string
	regexp *regexp.Regexp
}

func fullMatch(s string) pattern { return pattern{s, regexp.MustCompile(`^(?:` + s + `)$`)} }

func (p pattern) matches(value any) bool {
	s, ok := value.(string)
	return ok && p.regexp.MatchString(s)
}

// OneLine collapses whitespace in a diagnostic.
func OneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// RegularFile reports whether path resolves to a regular file.
func RegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func fileKind(path, kind string) bool {
	if kind == "file" {
		return RegularFile(path)
	}
	info, err := os.Stat(path)
	return err == nil && (kind == "path" || kind == "directory" && info.IsDir())
}
