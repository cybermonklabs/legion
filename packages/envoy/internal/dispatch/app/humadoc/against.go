package humadoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// statedDocument is what Against reads of an OpenAPI document. Its info says which version of the
// API it states, and is not compared: its prose tells how the document is made.
type statedDocument struct {
	Info struct {
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]json.RawMessage            `json:"paths"`
	Components map[string]map[string]json.RawMessage `json:"components"`
	// operations are those of each path, by method.
	operations map[string]map[string]json.RawMessage
}

// Against names each difference between base and head, two documents of one version, that moving a
// route to a module may not make. Every operation has to keep each of its values, its schemas in what
// a client reads of them (routing.OperationDiff), and each entry of /api/v1 its bytes too. A
// component schema has to stay the same in what a client reads (routing.ClientShapeDiff), but in
// /api/v2 at a place that places lists. What only one of the two holds is a difference, unless it is a
// schema that no operation reaches.
//
// The error is for a document that cannot be compared.
func Against(base, head []byte, places []string) ([]string, error) {
	was, err := readStated(base)
	if err != nil {
		return nil, fmt.Errorf("the base document: %w", err)
	}
	is, err := readStated(head)
	if err != nil {
		return nil, fmt.Errorf("the head document: %w", err)
	}
	if was.Info.Version != is.Info.Version {
		return nil, fmt.Errorf("the base document states version %s of the API, and the head document version %s", was.Info.Version, is.Info.Version)
	}
	keepsBytes := was.Info.Version == "1"
	if keepsBytes {
		places = nil
	}

	var differences []string
	compare := func(name string, before, after json.RawMessage, diff func(before, after []byte) []string) {
		switch {
		case before == nil:
			differences = append(differences, name+": only the head document states it")
		case after == nil:
			differences = append(differences, name+": only the base document states it")
		default:
			for _, difference := range diff(before, after) {
				if !strings.HasPrefix(difference, ":") {
					difference = " at " + difference
				}
				differences = append(differences, name+difference)
			}
		}
	}
	for _, path := range names(was.Paths, is.Paths) {
		ofPath := len(differences)
		for _, method := range names(was.operations[path], is.operations[path]) {
			name, before, after, held := strings.ToUpper(method)+" "+path, was.operations[path][method], is.operations[path][method], len(differences)
			compare(name, before, after, routing.OperationDiff)
			if keepsBytes && len(differences) == held && !bytes.Equal(compact(before), compact(after)) {
				differences = append(differences, name+": its bytes differ, and its values do not")
			}
		}
		before, after := was.Paths[path], is.Paths[path]
		if keepsBytes && len(differences) == ofPath && before != nil && after != nil && !bytes.Equal(compact(before), compact(after)) {
			differences = append(differences, path+": its operations stand in another order")
		}
	}
	reachedBefore, reachedAfter := was.reached(), is.reached()
	for _, section := range names(was.Components, is.Components) {
		for _, name := range names(was.Components[section], is.Components[section]) {
			before, after := was.Components[section][name], is.Components[section][name]
			if section != "schemas" {
				compare("the component "+section+"/"+name, before, after, routing.OperationDiff)
				continue
			}
			if before == nil && !reachedAfter[name] || after == nil && !reachedBefore[name] {
				continue
			}
			compare("the schema "+name, before, after, func(before, after []byte) []string { return unlisted(name, before, after, places) })
		}
	}
	return differences, nil
}

// DocumentVersion is the version of the API that an OpenAPI document states, 1 or 2.
func DocumentVersion(encoded []byte) (int, error) {
	read, err := readStated(encoded)
	if err != nil {
		return 0, err
	}
	return int(read.Info.Version[0] - '0'), nil
}

func readStated(encoded []byte) (statedDocument, error) {
	var read statedDocument
	if err := json.Unmarshal(encoded, &read); err != nil {
		return read, err
	}
	if read.Info.Version != "1" && read.Info.Version != "2" {
		return read, fmt.Errorf("its info names version %q of the API: the versions are 1 and 2", read.Info.Version)
	}
	if len(read.Paths) == 0 {
		return read, errors.New("it states no path")
	}
	read.operations = make(map[string]map[string]json.RawMessage, len(read.Paths))
	for path, entry := range read.Paths {
		var operations map[string]json.RawMessage
		if err := json.Unmarshal(entry, &operations); err != nil {
			return read, fmt.Errorf("its path %s: %w", path, err)
		}
		read.operations[path] = operations
	}
	return read, nil
}

func names[V any](a, b map[string]V) []string {
	all := slices.AppendSeq(slices.Collect(maps.Keys(a)), maps.Keys(b))
	slices.Sort(all)
	return slices.Compact(all)
}

func compact(encoded []byte) []byte {
	var written bytes.Buffer
	if err := json.Compact(&written, encoded); err != nil {
		panic(err) // a member of a document that was read is JSON
	}
	return written.Bytes()
}

// reached names each component schema that an operation refers to, itself or through another schema.
func (d statedDocument) reached() map[string]bool {
	reached := map[string]bool{}
	var follow func(encoded json.RawMessage)
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if name, named := referenced(value); named && !reached[name] {
				reached[name] = true
				if schema := d.Components["schemas"][name]; schema != nil {
					follow(schema)
				}
			}
			for _, member := range value {
				walk(member)
			}
		case []any:
			for _, member := range value {
				walk(member)
			}
		}
	}
	follow = func(encoded json.RawMessage) {
		var value any
		if err := json.Unmarshal(encoded, &value); err != nil {
			panic(err) // as in compact
		}
		walk(value)
	}
	for _, operations := range d.operations {
		for _, operation := range operations {
			follow(operation)
		}
	}
	return reached
}
