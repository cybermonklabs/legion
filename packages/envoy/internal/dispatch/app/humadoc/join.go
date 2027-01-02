package humadoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Join is the document of the two parts: rendered, which the route table's emitter writes for its
// rows, with the operations, schemas and refusal codes of part in it. A document that part adds no
// operation to keeps its bytes. It refuses an operation that both parts state, two operations with one
// id, from which a client takes the name of a call, and a schema that both hold with a difference a
// client reads, but for one at a place that places lists (a schema's name and the JSON pointer in it).
// A schema that both hold is written once: as the rows have it where no client reads a difference, so a
// part that moves to operations leaves it as it stands in the document, and else from part.
//
// The server adds write_recipients to what a write answers, so a type that a write of one part and a
// read of the other answer has that member in one part alone. The document states it for both, as
// one emitter of all the routes would.
//
// Every other member keeps its place and its value's bytes, since encoding a decoded value again
// would write its strings with other escapes. Paths and schemas stay sorted by their keys.
func Join(rendered []byte, part Part, places []string) ([]byte, error) {
	if len(part.Paths) == 0 {
		return rendered, nil
	}
	document, err := readObject(rendered)
	if err != nil {
		return nil, fmt.Errorf("read the route table's document: %w", err)
	}
	paths, err := document.object("paths")
	if err != nil {
		return nil, err
	}
	components, err := document.object("components")
	if err != nil {
		return nil, err
	}
	schemas, err := components.object("schemas")
	if err != nil {
		return nil, err
	}

	named, err := operationsByID(paths)
	if err != nil {
		return nil, err
	}

	var refused []string
	for _, path := range slices.Sorted(maps.Keys(part.Paths)) {
		item, err := paths.object(path)
		if err != nil {
			return nil, err
		}
		for _, method := range slices.Sorted(maps.Keys(part.Paths[path])) {
			if item.member(method) != nil {
				refused = append(refused, fmt.Sprintf("%s %s is a row of the route table and a module's operation", method, path))
				continue
			}
			id, err := operationID(part.Paths[path][method])
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, path, err)
			}
			if other, taken := named[id]; taken && id != "" {
				refused = append(refused, fmt.Sprintf("%s %s has the operation id %s, which %s has", method, path, id, other))
			}
			named[id] = method + " " + path
			item.set(method, part.Paths[path][method])
		}
		slices.SortStableFunc(item.members, func(a, b member) int {
			return slices.Index(methodOrder, a.name) - slices.Index(methodOrder, b.name)
		})
		paths.set(path, item.encode())
	}
	for _, name := range slices.Sorted(maps.Keys(part.Schemas)) {
		stated := part.Schemas[name]
		if held := schemas.member(name); held != nil {
			before, inRows := withoutRecipients(held.value)
			after, inPart := withoutRecipients(stated)
			if inRows == inPart {
				before, after = held.value, stated
			}
			differences := routing.ClientShapeDiff(before, after)
			for _, difference := range unlisted(name, differences, places) {
				refused = append(refused, fmt.Sprintf("both parts hold the schema %s, and they differ at %s", name, difference))
			}
			if inRows && !inPart || inRows == inPart && len(differences) == 0 {
				continue
			}
		}
		schemas.set(name, stated)
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("the two parts of the document cannot be joined:\n\t%s", strings.Join(refused, "\n\t"))
	}

	if len(part.RefusalCodes) > 0 {
		codes, err := components.object(refusalCodesMember)
		if err != nil {
			return nil, err
		}
		for name, status := range part.RefusalCodes {
			encoded, err := json.Marshal(status)
			if err != nil {
				return nil, fmt.Errorf("write the status of %s: %w", name, err)
			}
			codes.set(name, encoded)
		}
		codes.sort()
		components.set(refusalCodesMember, codes.encode())
	}
	paths.sort()
	schemas.sort()
	components.set("schemas", schemas.encode())
	document.set("paths", paths.encode())
	document.set("components", components.encode())
	var joined bytes.Buffer
	if err := json.Indent(&joined, document.encode(), "", "  "); err != nil {
		return nil, fmt.Errorf("write the joined document: %w", err)
	}
	joined.WriteByte('\n')
	return joined.Bytes(), nil
}

const refusalCodesMember = "x-refusal-codes"

var methodOrder = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

func operationsByID(paths *object) (map[string]string, error) {
	named := map[string]string{}
	for _, path := range paths.members {
		var item map[string]json.RawMessage
		if err := json.Unmarshal(path.value, &item); err != nil {
			return nil, fmt.Errorf("read the path %s: %w", path.name, err)
		}
		for _, method := range methodOrder {
			if item[method] == nil {
				continue
			}
			id, err := operationID(item[method])
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", method, path.name, err)
			}
			named[id] = method + " " + path.name
		}
	}
	return named, nil
}

func operationID(operation json.RawMessage) (string, error) {
	var stated struct {
		OperationID string `json:"operationId"`
	}
	if err := json.Unmarshal(operation, &stated); err != nil {
		return "", fmt.Errorf("read its operation id: %w", err)
	}
	return stated.OperationID, nil
}

func withoutRecipients(schema json.RawMessage) (rest json.RawMessage, had bool) {
	var read map[string]any
	if err := json.Unmarshal(schema, &read); err != nil {
		return schema, false
	}
	properties, _ := read["properties"].(map[string]any)
	if _, had = properties[routing.RecipientsMember]; !had {
		return schema, false
	}
	delete(properties, routing.RecipientsMember)
	rest, err := json.Marshal(read)
	if err != nil {
		panic(err)
	}
	return rest, true
}

func unlisted(name string, differences, places []string) []string {
	var left []string
	for _, difference := range differences {
		if pointer, _, _ := strings.Cut(difference, ":"); !slices.Contains(places, name+pointer) {
			left = append(left, name+difference)
		}
	}
	return left
}

type object struct {
	members []member
}

type member struct {
	name  string
	value json.RawMessage
}

func readObject(encoded []byte) (*object, error) {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return nil, fmt.Errorf("it is no JSON object: %v", err)
	}
	read := &object{}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		read.members = append(read.members, member{name: name.(string), value: value})
	}
	return read, nil
}

func (o *object) member(name string) *member {
	for index := range o.members {
		if o.members[index].name == name {
			return &o.members[index]
		}
	}
	return nil
}

func (o *object) object(name string) (*object, error) {
	held := o.member(name)
	if held == nil {
		return &object{}, nil
	}
	read, err := readObject(held.value)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return read, nil
}

func (o *object) set(name string, value json.RawMessage) {
	if held := o.member(name); held != nil {
		held.value = value
		return
	}
	o.members = append(o.members, member{name: name, value: value})
}

func (o *object) sort() {
	slices.SortFunc(o.members, func(a, b member) int { return strings.Compare(a.name, b.name) })
}

func (o *object) encode() json.RawMessage {
	var written bytes.Buffer
	written.WriteByte('{')
	for index, member := range o.members {
		if index > 0 {
			written.WriteByte(',')
		}
		name, err := json.Marshal(member.name)
		if err != nil {
			panic(err)
		}
		written.Write(name)
		written.WriteByte(':')
		written.Write(member.value)
	}
	written.WriteByte('}')
	return written.Bytes()
}
