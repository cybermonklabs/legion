package generate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

func isForm(valid Template) bool {
	kind, _, err := mime.ParseMediaType(valid.Type)
	return err == nil && kind == "multipart/form-data"
}

func decodeObject(body []byte) (map[string]any, error) {
	if len(body) == 0 {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil, fmt.Errorf("the body is no JSON object: %w", err)
	}
	return object, nil
}

func encode(value any) []byte {
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic("encode a decoded JSON value: " + err.Error())
	}
	return bytes.TrimSpace(text.Bytes())
}

type place struct {
	steps  []Member
	object *Object
	held   bool
}

func (p place) pointer() string {
	var at strings.Builder
	for _, step := range p.steps {
		at.WriteString("/" + step.Name)
		if step.List {
			at.WriteString("/0")
		}
	}
	return at.String()
}

func placesOf(object *Object, value any, held bool, steps []Member) []place {
	if object == nil {
		return nil
	}
	places := []place{{steps: steps, object: object, held: held}}
	members, _ := value.(map[string]any)
	for _, member := range object.Members {
		inner := members[member.Name]
		if list, lists := inner.([]any); lists && member.List {
			inner = nil
			if len(list) > 0 {
				inner = list[0]
			}
		}
		_, isObject := inner.(map[string]any)
		places = append(places, placesOf(member.Object, inner, isObject, append(slices.Clone(steps), member))...)
	}
	return places
}

func objectAt(body map[string]any, steps []Member) map[string]any {
	for _, step := range steps {
		if step.List {
			list, _ := body[step.Name].([]any)
			if len(list) == 0 {
				list = []any{map[string]any{}}
			}
			if _, isObject := list[0].(map[string]any); !isObject {
				list[0] = map[string]any{}
			}
			body[step.Name] = list
			body = list[0].(map[string]any)
			continue
		}
		inner, isObject := body[step.Name].(map[string]any)
		if !isObject {
			inner = map[string]any{}
			body[step.Name] = inner
		}
		body = inner
	}
	return body
}

func withBody(change func(body map[string]any)) func(Template) Template {
	return func(valid Template) Template {
		body, err := decodeObject(valid.Body)
		if err != nil {
			return valid
		}
		change(body)
		valid.Body, valid.Type = encode(body), jsonType
		return valid
	}
}

func unknownMemberAt(steps []Member) func(Template) Template {
	return withBody(func(body map[string]any) {
		objectAt(body, steps)[undeclaredName] = map[string]any{"deep": []any{json.Number("1")}}
	})
}

type formPart struct {
	header  map[string][]string
	name    string
	content []byte
}

func withForm(change func(parts []formPart) []formPart) func(Template) Template {
	return func(valid Template) Template {
		_, params, err := mime.ParseMediaType(valid.Type)
		if err != nil {
			return valid
		}
		reader := multipart.NewReader(bytes.NewReader(valid.Body), params["boundary"])
		var parts []formPart
		for {
			part, err := reader.NextRawPart()
			if err != nil {
				break
			}
			content, err := io.ReadAll(part)
			if err != nil {
				return valid
			}
			parts = append(parts, formPart{header: part.Header, name: part.FormName(), content: content})
		}
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary(params["boundary"]); err != nil {
			return valid
		}
		for _, part := range change(parts) {
			into, err := writer.CreatePart(part.header)
			if err != nil {
				return valid
			}
			if _, err := into.Write(part.content); err != nil {
				return valid
			}
		}
		if err := writer.Close(); err != nil {
			return valid
		}
		valid.Body = body.Bytes()
		return valid
	}
}

func formField(name, value string) formPart {
	return formPart{header: map[string][]string{"Content-Disposition": {`form-data; name="` + name + `"`}}, name: name, content: []byte(value)}
}

var unknownField = withForm(func(parts []formPart) []formPart {
	return append(parts, formField(undeclaredName, "1"))
})

func (g *generator) body() {
	noBody := ""
	switch g.of.Body {
	case BodyNone:
		noBody = "it takes no body"
	case BodyBytes:
		noBody = "its body is bytes, of which it declares no member"
	}
	g.requiredKeys()
	switch {
	case noBody != "":
		g.cannot(sidebyside.KindUnknownMember, "", noBody)
		if g.of.Body == BodyBytes || !g.reads() {
			g.add(sidebyside.KindPastLimit, "", g.pastLimit())
		} else {
			g.cannot(sidebyside.KindPastLimit, "", noBody)
		}
	case isForm(g.valid):
		g.add(sidebyside.KindUnknownMember, "/", unknownField)
		for _, field := range g.members() {
			if field.Required {
				g.add(sidebyside.KindMissingMember, "/"+field.Name, withForm(func(parts []formPart) []formPart {
					return slices.DeleteFunc(parts, func(part formPart) bool { return part.name == field.Name })
				}))
			}
		}
		g.add(sidebyside.KindPastLimit, "", g.pastLimit())
	default:
		g.jsonBody()
	}
	if !slices.ContainsFunc(g.variants, func(v Variant) bool { return v.Kind == sidebyside.KindMissingMember }) {
		g.cannot(sidebyside.KindMissingMember, "", "it declares no required member or query key that the valid request holds")
	}
}

func (g *generator) members() []Member {
	if g.of.Members == nil {
		return nil
	}
	return g.of.Members.Members
}

func (g *generator) requiredKeys() {
	for _, key := range g.of.Query {
		if key.Required {
			g.add(sidebyside.KindMissingMember, "?"+key.Name, dropKey(key.Name))
		}
	}
}

func (g *generator) jsonBody() {
	body, err := decodeObject(g.valid.Body)
	if err != nil {
		g.cannot(sidebyside.KindUnknownMember, "", "its valid body is no JSON object")
		g.cannot(sidebyside.KindPastLimit, "", "its valid body is no JSON object")
		return
	}
	places := placesOf(g.of.Members, body, true, nil)
	if len(places) == 0 {
		places = []place{{held: true}}
	}
	for _, at := range places {
		detail := at.pointer()
		if detail == "" {
			detail = "/"
		}
		g.add(sidebyside.KindUnknownMember, detail, unknownMemberAt(at.steps))
		if at.object == nil || !at.held {
			continue
		}
		object := objectAt(body, at.steps)
		for _, member := range at.object.Members {
			if _, sent := object[member.Name]; member.Required && sent {
				g.add(sidebyside.KindMissingMember, at.pointer()+"/"+member.Name, withBody(func(body map[string]any) {
					delete(objectAt(body, at.steps), member.Name)
				}))
			}
		}
	}
	g.add(sidebyside.KindPastLimit, "", g.pastLimit())
}

func (g *generator) pastLimit() func(Template) Template {
	return func(valid Template) Template {
		pad := &sidebyside.Pad{Count: g.of.BodyLimit, Filler: " "}
		switch {
		case isForm(valid):
			pad.Filler = "a"
			at := max(bytes.Index(valid.Body, []byte(`filename="`)), 0)
			if end := bytes.Index(valid.Body[at:], []byte("\r\n\r\n")); end >= 0 {
				pad.At = at + end + len("\r\n\r\n")
			}
		case g.of.Body == BodyBytes:
			pad.Filler = "a"
		default:
			if len(valid.Body) == 0 {
				valid.Body, valid.Type = []byte("{}"), jsonType
			}
			pad.At = bytes.IndexByte(valid.Body, '{') + 1
		}
		pad.Count++
		valid.Pad = pad
		return valid
	}
}

func (g *generator) longestText() (at []Member, name string, found bool) {
	body, err := decodeObject(g.valid.Body)
	if err != nil || g.of.Body == BodyNone || isForm(g.valid) {
		return nil, "", false
	}
	places := placesOf(g.of.Members, body, true, nil)
	if len(places) == 0 {
		places = []place{{held: true}}
	}
	longest, words := "", false
	for _, held := range places {
		if !held.held {
			continue
		}
		object := objectAt(body, held.steps)
		for _, member := range slices.Sorted(maps.Keys(object)) {
			text, isText := object[member].(string)
			several := strings.Contains(strings.TrimSpace(text), " ")
			if !isText || text == "" || !several && (words || len(held.steps) > 0) {
				continue
			}
			if several && !words || len(text) > len(longest) {
				at, name, longest, words = held.steps, member, text, several
			}
		}
	}
	return at, name, name != ""
}

func (g *generator) longText() {
	steps, name, found := g.longestText()
	if !found {
		g.cannot(sidebyside.KindLongText, "", "its valid body holds no text")
		return
	}
	g.add(sidebyside.KindLongText, place{steps: steps}.pointer()+"/"+name, func(valid Template) Template {
		body, err := decodeObject(valid.Body)
		if err != nil {
			return valid
		}
		const end = "\u0001"
		object := objectAt(body, steps)
		text, _ := object[name].(string)
		object[name] = text + end
		marked, escaped := encode(body), encode(end)
		escaped = escaped[1 : len(escaped)-1]
		at := bytes.LastIndex(marked, escaped)
		valid.Body, valid.Type = slices.Concat(marked[:at], marked[at+len(escaped):]), jsonType
		valid.Pad = &sidebyside.Pad{At: at, Count: longText / int64(len(" word")), Filler: " word"}
		return valid
	})
}

func (g *generator) oddValues() {
	const why = "it declares no member of a JSON body"
	before := len(g.variants)
	body, err := decodeObject(g.valid.Body)
	if err != nil || g.of.Body == BodyNone || isForm(g.valid) || len(g.members()) == 0 {
		g.cannot(sidebyside.KindOddValue, "", why)
		return
	}
	for _, at := range placesOf(g.of.Members, body, true, nil) {
		if !at.held {
			continue
		}
		for _, member := range at.object.Members {
			for _, odd := range oddOf(member) {
				g.oddValue(at.steps, member.Name, string(encode(odd)), odd)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(body)) {
		if _, isText := body[name].(string); isText && !slices.ContainsFunc(g.members(), func(member Member) bool { return member.Name == name }) {
			for _, odd := range oddOf(Member{Name: name}) {
				g.oddValue(nil, name, string(encode(odd)), odd)
			}
		}
	}
	if steps, name, found := g.longestText(); found {
		for _, said := range slices.Sorted(maps.Keys(g.of.OddTexts)) {
			g.oddValue(steps, name, "("+said+")", g.of.OddTexts[said])
		}
	}
	if len(g.variants) == before {
		g.cannot(sidebyside.KindOddValue, "", "each member of its body is true or false")
	}
}

func (g *generator) oddValue(steps []Member, name, said string, odd any) {
	g.add(sidebyside.KindOddValue, place{steps: steps}.pointer()+"/"+name+" "+said, withBody(func(body map[string]any) {
		objectAt(body, steps)[name] = odd
	}))
}

func oddOf(member Member) []any {
	var odd []any
	switch {
	case member.Object != nil:
		odd = []any{map[string]any{}}
	case member.Type == "integer":
		odd = []any{json.Number("-1")}
	case member.Type == "boolean":
		return nil
	case member.List:
		odd = []any{"zz none"}
	default:
		return []any{" ", "zz none"}
	}
	if member.List {
		return []any{odd}
	}
	return odd
}
