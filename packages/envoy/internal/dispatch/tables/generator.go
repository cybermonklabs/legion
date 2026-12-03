package tables

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Derived contains the table record fields computed from the catalog.
type Derived struct {
	Triggers  []Trigger `yaml:"triggers"`
	Functions []string  `yaml:"functions"`
	WrittenBy []string  `yaml:"written_by"`
}

// WriteDerived creates an incomplete record for table, or replaces just the generated
// fields of an existing record. It does not load or re-encode the hand fields.
func WriteDerived(dir, table string, derived Derived, create bool) error {
	if !filepath.IsLocal(table) || filepath.Base(table) != table || table == "." {
		return fmt.Errorf("table %q cannot be used as a record file name", table)
	}
	name := filepath.Join(dir, table+".yaml")
	if err := writeDerived(name, table, derived, create); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func writeDerived(name, table string, derived Derived, create bool) error {
	if create {
		data, err := marshalRecordYAML(struct {
			Table   string `yaml:"table"`
			Owner   string `yaml:"owner"`
			Derived `yaml:",inline"`
		}{table, "TODO", derived})
		if err != nil {
			return err
		}
		file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return errors.Join(err, file.Close())
	}
	before, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	after, err := rewriteDerived(before, table, derived)
	if err != nil {
		return err
	}
	if bytes.Equal(before, after) {
		return nil
	}
	return os.WriteFile(name, after, 0o644)
}

func rewriteDerived(before []byte, table string, derived Derived) ([]byte, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(before))
	var doc, extra yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return nil, err
	}
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("expected one YAML document")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode || root.Style&yaml.FlowStyle != 0 || len(root.Content) == 0 {
		return nil, fmt.Errorf("expected a block mapping to preserve hand-written fields")
	}
	lines := strings.SplitAfter(string(before), "\n")
	eol := "\n"
	if strings.HasSuffix(lines[0], "\r\n") {
		eol = "\r\n"
	}
	indent := strings.Repeat(" ", root.Column-1)
	end := len(lines)
	for i := root.Content[len(root.Content)-2].Line; i < len(lines); i++ {
		if line := strings.TrimSpace(lines[i]); !strings.HasPrefix(lines[i], " ") && (line == "..." || strings.HasPrefix(line, "... #")) {
			end = i
			break
		}
	}
	fields := []string{"triggers", "functions", "written_by"}
	values := []any{derived.Triggers, derived.Functions, derived.WrittenBy}
	seen := map[string]bool{}
	var out bytes.Buffer
	out.Grow(len(before))
	pos := 0
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		if key.Kind != yaml.ScalarNode || key.Column != root.Column || seen[key.Value] {
			return nil, fmt.Errorf("line %d: expected one block entry for %q", key.Line, key.Value)
		}
		seen[key.Value] = true
		if key.Value == "table" && value.Value != table {
			return nil, fmt.Errorf("table field is %q, want %q", value.Value, table)
		}
		for j, field := range fields {
			if key.Value != field {
				continue
			}
			start, stop := key.Line-1, end
			if i+2 < len(root.Content) {
				stop = root.Content[i+2].Line - 1
			}
			// Keep blank lines and top-level comments between fields.
			for stop > start+1 && isYAMLGap(lines[stop-1], len(indent)) {
				stop--
			}
			for _, line := range lines[pos:start] {
				out.WriteString(line)
			}
			if err := emitDerivedField(&out, field, values[j], indent, eol); err != nil {
				return nil, err
			}
			pos = stop
		}
	}
	if !seen["table"] {
		return nil, fmt.Errorf("record does not name table %q", table)
	}
	for _, line := range lines[pos:end] {
		out.WriteString(line)
	}
	for i, field := range fields {
		if seen[field] {
			continue
		}
		if out.Bytes()[out.Len()-1] != '\n' {
			out.WriteString(eol)
		}
		if err := emitDerivedField(&out, field, values[i], indent, eol); err != nil {
			return nil, err
		}
	}
	for _, line := range lines[end:] {
		out.WriteString(line)
	}
	return out.Bytes(), nil
}

func isYAMLGap(line string, indent int) bool {
	trimmed := strings.TrimLeft(line, " \t")
	return strings.TrimSpace(trimmed) == "" || len(line)-len(trimmed) <= indent && strings.HasPrefix(trimmed, "#")
}

func emitDerivedField(out *bytes.Buffer, field string, value any, indent, eol string) error {
	encoded, err := marshalRecordYAML(map[string]any{field: value})
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(encoded), "\n"), "\n") {
		out.WriteString(indent)
		out.WriteString(line)
		out.WriteString(eol)
	}
	return nil
}

func marshalRecordYAML(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
