package envoyload

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

//go:embed testdata/results-v1.schema.json
var resultsSchemaFile []byte

const phasesMember = "/phases"

type recordSchemas struct{ record, phase *jsonschema.Schema }

var committedRecordSchemas = sync.OnceValues(func() (recordSchemas, error) {
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(resultsSchemaFile))
	if err != nil {
		return recordSchemas{}, err
	}
	const name = "urn:envoyload:results-v1"
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	if err := compiler.AddResource(name, document); err != nil {
		return recordSchemas{}, err
	}
	record, err := compiler.Compile(name)
	if err != nil {
		return recordSchemas{}, err
	}
	phase, err := compiler.Compile(name + "#/$defs/phase")
	return recordSchemas{record, phase}, err
})

// ReadEndRecord reads an end record as the judge takes it. It refuses one that gives a member twice, in
// the same letters or in others, or does not hold testdata/results-v1.schema.json, and its error names
// each field that the record lacks and the path of each value that is wrong, so that no clause reads a
// missing field as zero.
func ReadEndRecord(data []byte) (*EndRecord, error) {
	schemas, err := committedRecordSchemas()
	if err != nil {
		return nil, fmt.Errorf("the record's schema: %w", err)
	}
	reader := recordReader{decoder: json.NewDecoder(bytes.NewReader(data)), lacks: map[string]map[string]bool{}}
	reader.decoder.UseNumber()
	reader.element = func(path string, value any) bool {
		if path != phasesMember {
			return false
		}
		reader.validate(schemas.phase, "/phases/*", value)
		return true
	}
	value, err := reader.value("")
	if err == nil {
		if _, more := reader.decoder.Token(); !errors.Is(more, io.EOF) {
			err = errors.New("it holds more than one JSON value")
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the record does not read: %w", err)
	}
	reader.validate(schemas.record, "", value)
	if err := reader.err(); err != nil {
		return nil, err
	}
	var record EndRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return nil, err
	}
	return &record, nil
}

type recordReader struct {
	decoder *json.Decoder
	element func(path string, value any) (taken bool)
	lacks   map[string]map[string]bool
	wrong   []string
}

func (r *recordReader) value(path string) (any, error) {
	token, err := r.decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object, names := map[string]any{}, map[string]string{}
		for r.decoder.More() {
			key, err := r.decoder.Token()
			if err != nil {
				return nil, err
			}
			name, _ := key.(string)
			at := path + "/" + name
			value, err := r.value(at)
			if err != nil {
				return nil, err
			}
			// The decoder takes a name for a field in whatever letters it stands, and keeps the last value.
			folded := strings.ToLower(strings.ToUpper(name))
			if before, repeated := names[folded]; repeated && before == name {
				r.add(at + " is given twice")
			} else if repeated {
				r.add(at + " is given twice, once as " + before)
			}
			object[name], names[folded] = value, name
		}
		_, err := r.decoder.Token()
		return object, err
	case json.Delim('['):
		list := []any{}
		for i := 0; r.decoder.More(); i++ {
			value, err := r.value(path + "/" + strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			if !r.element(path, value) {
				list = append(list, value)
			}
		}
		_, err := r.decoder.Token()
		return list, err
	}
	return token, nil
}

func (r *recordReader) add(issue string) {
	if !slices.Contains(r.wrong, issue) {
		r.wrong = append(r.wrong, issue)
	}
}

func (r *recordReader) validate(schema *jsonschema.Schema, path string, value any) {
	var invalid *jsonschema.ValidationError
	if errors.As(schema.Validate(value), &invalid) {
		r.collect(path, invalid)
	}
}

func (r *recordReader) collect(root string, invalid *jsonschema.ValidationError) {
	if len(invalid.Causes) > 0 {
		for _, cause := range invalid.Causes {
			r.collect(root, cause)
		}
		return
	}
	var at strings.Builder
	at.WriteString(root)
	for _, step := range invalid.InstanceLocation {
		if _, err := strconv.Atoi(step); err == nil {
			step = "*"
		}
		at.WriteString("/" + step)
	}
	path := at.String()
	switch wrong := invalid.ErrorKind.(type) {
	case *kind.Required:
		if r.lacks[path] == nil {
			r.lacks[path] = map[string]bool{}
		}
		for _, field := range wrong.Missing {
			r.lacks[path][field] = true
		}
	case *kind.Type:
		if !slices.Equal(wrong.Want, []string{"null"}) {
			r.add(fmt.Sprintf("%s is of type %s, not %s", path, wrong.Got, strings.Join(wrong.Want, " or ")))
		}
	default:
		r.add(path + ": " + invalid.ErrorKind.LocalizedString(message.NewPrinter(language.English)))
	}
}

func (r *recordReader) err() error {
	var said []string
	if len(r.lacks) > 0 {
		var fields []string
		for _, path := range slices.Sorted(maps.Keys(r.lacks)) {
			fields = append(fields, fmt.Sprintf("%s lacks %s", orDefault(path, "/"), strings.Join(slices.Sorted(maps.Keys(r.lacks[path])), ", ")))
		}
		said = append(said, "an older harness wrote it, or a part of it is gone: "+strings.Join(fields, "; "))
	}
	if len(r.wrong) > 0 {
		said = append(said, joinIssues(r.wrong))
	}
	if len(said) == 0 {
		return nil
	}
	return fmt.Errorf("the record does not hold results-v1.schema.json, so no clause of it is judged: %s", strings.Join(said, "; "))
}
