package goingapi

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Value is one value a call gives its route, as the row the person approves shows it: where it
// goes, the member or path parameter it fills, what that holds in a person's words, the value, the
// value in a person's words where a read of the record it names or its route's Choices give them,
// the type the route's schema gives it, the values that schema or those Choices allow where they
// list them, whether the person may change it at review, and whether its route's Heading names it,
// so the row shows it in its head.
type Value struct {
	In       string          `json:"in" enum:"path,body,query"`
	Name     string          `json:"name"`
	Label    string          `json:"label,omitempty"`
	Value    json.RawMessage `json:"value"`
	Shown    string          `json:"shown,omitempty"`
	Type     string          `json:"type,omitempty" enum:"string,integer,number,boolean,array"`
	Allowed  []any           `json:"allowed,omitempty"`
	Editable bool            `json:"editable"`
	Head     bool            `json:"head,omitempty"`
}

var (
	clauseEnd     = regexp.MustCompile(`[,:;.](\s|$)`)
	parenthetical = regexp.MustCompile(`\s*\([^()]*\)`)
)

// Says is what the operation does, in the words its route's description opens with: its first
// clause, without what it says in parentheses.
func (o Operation) Says() string {
	said := parenthetical.ReplaceAllString(o.Description, "")
	if end := clauseEnd.FindStringIndex(said); end != nil {
		said = said[:end[0]]
	}
	return strings.TrimSpace(said)
}

// Values are the values the call gives the operation: its path parameters, which the person
// never changes at review, then its body members by name but those the operation copies from the
// record its path names (Copied.Members), which only the server reads, then each query key the
// call sends, its own value or the route's default, in the order the route declares them; a body
// member the operation picks as null is none of them, as the row's head says it. A body
// member is editable where the route's schema gives it a type a value of the row can take, a
// string, a number, a boolean or a list of them, and it fills neither the member that picks the
// operation nor an earlier row's result (Refers, with the rows of needs, the earlier rows the call
// needs, that NeedsOf lets the member name); a query value where its schema gives it a type and no
// body member has its name. A body text of the shape $N that names none of those rows is the text
// itself, and the value shows it so. The body members of the write of a Part are those of its
// object, each named after the Part's member and a dot (Member).
func (c Catalogue) Values(operation Operation, call Call, path map[string]string, needs []int) []Value {
	var values []Value
	for _, name := range slices.Sorted(maps.Keys(path)) {
		raw, _ := json.Marshal(path[name])
		values = append(values, Value{In: "path", Name: name, Label: cmp.Or(operation.Word(name), c.Noun(operation.Pattern, name)), Value: raw, Type: "string", Head: operation.heads(name)})
	}
	var properties map[string]any
	var schema map[string]any
	if json.Unmarshal(operation.Body, &schema) == nil {
		properties, _ = c.Schema(schema)["properties"].(map[string]any)
	}
	members := operation.Members(call.Body)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		picked, picks := operation.Picks[name]
		if _, copied := operation.Copied.Members[name]; copied || picks && picked == nil {
			continue
		}
		raw, _ := json.Marshal(members[name])
		value := Value{In: "body", Name: operation.shownName(name), Label: operation.Word(name), Value: raw, Head: operation.heads(name)}
		if operation.Edits == EditOps && name == "ops" {
			value.Shown = opsWords(members[name])
		}
		if member, declared := properties[name].(map[string]any); declared {
			value.Type, value.Allowed = c.valueType(member)
		}
		if choice, held := operation.Choices[name]; held {
			chosen, _ := members[name].(string)
			value.Shown = choice.Values[chosen]
			if len(value.Allowed) == 0 {
				for _, allowed := range slices.Sorted(maps.Keys(choice.Values)) {
					value.Allowed = append(value.Allowed, allowed)
				}
			}
		}
		bound := NeedsOf(name, needs)
		if value.Shown == "" && literal(members[name], bound) {
			value.Shown = bodyWords(members[name], bound)
		}
		value.Editable = value.Type != "" && !picks && !Refers(members[name], bound)
		values = append(values, value)
	}
	for _, parameter := range operation.Query {
		sent, given := call.Query[parameter.Name]
		if !given {
			var fallback string
			fallback, given = operation.QueryDefaults[parameter.Name]
			sent = QueryValues{fallback}
		}
		if !given {
			continue
		}
		value := Value{In: "query", Name: parameter.Name, Label: operation.Word(parameter.Name)}
		var member map[string]any
		if json.Unmarshal(parameter.Schema, &member) == nil {
			value.Type, value.Allowed = c.valueType(member)
		}
		value.Value = queryValue(sent, value.Type)
		_, named := call.Body[parameter.Name]
		value.Editable = value.Type != "" && value.Type != "array" && !named
		values = append(values, value)
	}
	return values
}

// Sent are the values of Sending that the row shows: each but an empty list.
func (c Catalogue) Sent(operation Operation, shown json.RawMessage) []Value {
	return slices.DeleteFunc(c.Sending(operation, shown), func(value Value) bool { return string(value.Value) == "[]" })
}

// Sending are the values a write sends beside its call's body, one for each body member of
// Since.Sends by name: the value that shown, the members its Since read answered, holds for the
// member it names, and an empty list for a list member that the read left out, as a read leaves an
// empty list out. A list of records that each hold a name and a version says each name at its
// version. The person never changes one at review. Where the read holds no value of another
// kind, the value is null and says that the newest text of the record the write's path names is
// not saved as one yet.
func (c Catalogue) Sending(operation Operation, shown json.RawMessage) []Value {
	var members map[string]json.RawMessage
	_ = json.Unmarshal(shown, &members)
	var properties map[string]any
	var schema map[string]any
	if json.Unmarshal(operation.Body, &schema) == nil {
		properties, _ = c.Schema(schema)["properties"].(map[string]any)
	}
	var values []Value
	for _, name := range slices.Sorted(maps.Keys(operation.Since.Sends)) {
		value := Value{In: "body", Name: name, Label: operation.Word(name), Value: members[operation.Since.Sends[name]]}
		list := false
		if member, declared := properties[name].(map[string]any); declared {
			value.Type, _ = c.valueType(member)
			list = slices.Contains(schemaTypes(c.Schema(member)["type"]), "array")
		}
		switch {
		case (len(value.Value) == 0 || string(value.Value) == "null") && list:
			value.Value = json.RawMessage("[]")
		case len(value.Value) == 0 || string(value.Value) == "null":
			noun := "record"
			if named := placeholders(operation.Pattern); len(named) != 0 {
				noun = cmp.Or(operation.Word(named[len(named)-1]), c.Noun(operation.Pattern, named[len(named)-1]), noun)
			}
			value.Value = json.RawMessage("null")
			value.Shown = fmt.Sprintf("none: the %s's newest text is not saved as a %s yet", noun, cmp.Or(value.Label, name))
		case list:
			value.Shown = versionedWords(value.Value)
		}
		values = append(values, value)
	}
	return values
}

func versionedWords(raw json.RawMessage) string {
	var records []struct {
		Name    string `json:"name"`
		Version int    `json:"version"`
	}
	if json.Unmarshal(raw, &records) != nil {
		return ""
	}
	words := make([]string, len(records))
	for at, record := range records {
		if record.Name == "" || record.Version == 0 {
			return ""
		}
		words[at] = fmt.Sprintf("%s version %d", record.Name, record.Version)
	}
	return strings.Join(words, ", ")
}

// TakesList is whether the query key's schema takes a list, so a call may send the key more than
// once.
func (c Catalogue) TakesList(parameter Parameter) bool {
	var schema map[string]any
	if json.Unmarshal(parameter.Schema, &schema) != nil {
		return false
	}
	kind, _ := c.valueType(schema)
	return kind == "array"
}

func queryValue(sent QueryValues, kind string) json.RawMessage {
	if kind == "array" || len(sent) != 1 {
		raw, _ := json.Marshal(append([]string{}, sent...))
		return raw
	}
	var parsed any
	if kind != "string" && json.Unmarshal([]byte(sent[0]), &parsed) == nil {
		switch parsed.(type) {
		case float64:
			if kind == "integer" || kind == "number" {
				return json.RawMessage(sent[0])
			}
		case bool:
			if kind == "boolean" {
				return json.RawMessage(sent[0])
			}
		}
	}
	raw, _ := json.Marshal(sent[0])
	return raw
}

func (c Catalogue) valueType(schema map[string]any) (string, []any) {
	schema = c.Schema(schema)
	for _, key := range []string{"anyOf", "oneOf"} {
		if options, held := schema[key].([]any); held {
			for _, option := range options {
				if sub, isSchema := option.(map[string]any); isSchema {
					if kind, allowed := c.valueType(sub); kind != "" {
						return kind, allowed
					}
				}
			}
		}
	}
	allowed, _ := schema["enum"].([]any)
	for _, kind := range schemaTypes(schema["type"]) {
		switch kind {
		case "string", "integer", "number", "boolean":
			return kind, allowed
		case "array":
			items, _ := schema["items"].(map[string]any)
			if inner, _ := c.valueType(items); inner != "" && inner != "array" {
				return kind, nil
			}
		}
	}
	return "", nil
}

// NeedsOf is the rows of needs, the earlier rows a call needs, whose result a body member of the
// call may name: each of them for a member that names the parent or the blockers of an issue
// (parent, blocked_by, needs, needs_add, needs_remove), and none for any other member, such as a
// title, a spec or a comment's words, whose text $N is only the text.
func NeedsOf(member string, needs []int) []int {
	switch member {
	case "parent", "blocked_by", "needs", "needs_add", "needs_remove":
		return needs
	}
	return nil
}

// Refers is whether a body value of a call names the result of an earlier row of its plan: a
// text $N, or a list that holds one, where needs, the earlier rows the call needs whose result the
// value's member may name (NeedsOf), hold N. A text of that shape that needs does not name is only
// the text.
func Refers(value any, needs []int) bool {
	switch typed := value.(type) {
	case string:
		index, shaped := symbolic(typed)
		return shaped && slices.Contains(needs, index)
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return Refers(item, needs) })
	}
	return false
}

func symbolic(text string) (int, bool) {
	if len(text) < 2 || text[0] != '$' || strings.Trim(text[1:], "0123456789") != "" {
		return 0, false
	}
	index, err := strconv.Atoi(text[1:])
	return index, err == nil
}

func literal(value any, needs []int) bool {
	switch typed := value.(type) {
	case string:
		index, shaped := symbolic(typed)
		return shaped && !slices.Contains(needs, index)
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return literal(item, needs) })
	}
	return false
}

func bodyWords(value any, needs []int) string {
	switch typed := value.(type) {
	case string:
		if index, shaped := symbolic(typed); shaped && slices.Contains(needs, index) {
			return fmt.Sprintf("what change %d makes", index+1)
		}
		return typed
	case []any:
		items := make([]string, len(typed))
		for at, item := range typed {
			items[at] = bodyWords(item, needs)
		}
		return strings.Join(items, ", ")
	}
	raw, _ := json.Marshal(value)
	return valueWords(raw)
}

// Said is the row in words: what the operation does, or its route's Heading with the values it
// names, then each other value the call gives it by what it holds, a list as its items, a record as
// its members, an earlier change's record as what that change makes and an absent value as none, so
// the person reads no JSON.
func Said(operation Operation, values []Value) string {
	said, whole := headed(operation, values)
	parts := make([]string, 0, len(values))
	for _, value := range values {
		if value.Head && whole {
			continue
		}
		words := value.Shown
		if words == "" {
			words = valueWords(value.Value)
		}
		parts = append(parts, cmp.Or(value.Label, strings.ReplaceAll(value.Name, "_", " "))+" "+words)
	}
	switch {
	case len(parts) == 0:
		return said
	case said == "":
		return strings.Join(parts, "; ")
	}
	return said + ": " + strings.Join(parts, "; ")
}

// Unnamed is says, the words that Said gave values, with each path value in its own words and not
// in the name that a read gave its record (Value.Shown), so the words hold no text of that record.
// Words that Said did not give values come back unchanged.
func Unnamed(says string, values []Value) string {
	named := make([]string, 0, len(values))
	plain := make([]string, 0, len(values))
	for _, value := range values {
		if value.Head {
			continue
		}
		label := cmp.Or(value.Label, strings.ReplaceAll(value.Name, "_", " "))
		words := cmp.Or(value.Shown, valueWords(value.Value))
		named = append(named, label+" "+words)
		if value.In == "path" {
			words = valueWords(value.Value)
		}
		plain = append(plain, label+" "+words)
	}
	head, found := strings.CutSuffix(says, strings.Join(named, "; "))
	if len(values) == 0 || !found {
		return says
	}
	for _, value := range values {
		if value.Head && value.In == "path" && value.Shown != "" {
			head = strings.ReplaceAll(head, value.Shown, valueWords(value.Value))
		}
	}
	return head + strings.Join(plain, "; ")
}

func valueWords(raw json.RawMessage) string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	switch typed := value.(type) {
	case nil:
		return "none"
	case string:
		if index, shaped := symbolic(typed); shaped {
			return fmt.Sprintf("what change %d makes", index+1)
		}
		return typed
	case bool, float64:
		return fmt.Sprint(typed)
	case []any:
		if len(typed) == 0 {
			return "none"
		}
		items := make([]string, len(typed))
		for at, item := range typed {
			encoded, _ := json.Marshal(item)
			items[at] = valueWords(encoded)
		}
		return strings.Join(items, ", ")
	case map[string]any:
		members := make([]string, 0, len(typed))
		for _, name := range slices.Sorted(maps.Keys(typed)) {
			encoded, _ := json.Marshal(typed[name])
			members = append(members, strings.ReplaceAll(name, "_", " ")+" "+valueWords(encoded))
		}
		return "(" + strings.Join(members, ", ") + ")"
	}
	return string(raw)
}

func (o Operation) heads(name string) bool {
	return o.Heading != "" && strings.Contains(o.Heading, "{"+name+"}")
}

func headed(operation Operation, values []Value) (string, bool) {
	if operation.Heading == "" {
		return operation.Head(), false
	}
	head := operation.Heading
	for _, value := range values {
		head = strings.ReplaceAll(head, "{"+value.Name+"}", cmp.Or(value.Shown, valueWords(value.Value)))
	}
	if strings.ContainsAny(head, "{}") {
		return operation.Head(), false
	}
	return head, true
}
