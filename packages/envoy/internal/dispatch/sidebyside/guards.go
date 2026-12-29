package sidebyside

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// KindGuard is a route's valid request with a guard of it filled in: held with what the recorder has just
// read from its own server, and stale with the same value after another write changed what was read.
const KindGuard Kind = "a write guarded by what was just read"

// GuardHeld and GuardStale end a Detail of KindGuard, after the guard's name.
const (
	GuardHeld  = ", held"
	GuardStale = ", stale"
)

// GuardIfMatch is the one guard that is a header.
const GuardIfMatch = "If-Match"

const guardPrecondition = "precondition"

// guardNames matches a body member that names a state of what it writes: the caller read it there.
var guardNames = regexp.MustCompile(`^(` + guardPrecondition + `|delete_count|expected(_\w+)?|(\w+_)?(revision|version)|\w+_head|generation|if_\w+)$`)

// GuardsOf answers the guards that a write's declared body names, and If-Match where its valid request
// carries it, each once and in their order. A precondition is one of several guards, each a member of it.
func GuardsOf(valid Template, bodies ...*Object) []string {
	var guards []string
	add := func(name string) {
		if !slices.Contains(guards, name) {
			guards = append(guards, name)
		}
	}
	for _, body := range bodies {
		if body == nil {
			continue
		}
		for _, member := range body.Members {
			switch {
			case !guardNames.MatchString(member.Name):
			case member.Name == guardPrecondition && member.Object != nil:
				for _, by := range member.Object.Members {
					add(member.Name + "." + by.Name)
				}
			default:
				add(member.Name)
			}
		}
	}
	if valid.Header.Get(GuardIfMatch) != "" {
		add(GuardIfMatch)
	}
	return guards
}

// WithMembers answers the request with each of members set in its body, or as a field of its form: a text
// as it is, and any other value as JSON.
func (valid Template) WithMembers(members map[string]any) Template {
	if !isForm(valid) {
		return withBody(func(body map[string]any) {
			for name, value := range members {
				body[name] = value
			}
		})(valid)
	}
	return withForm(func(parts []formPart) []formPart {
		for name, value := range members {
			text, isText := value.(string)
			if !isText {
				text = string(encode(value))
			}
			parts = slices.DeleteFunc(parts, func(part formPart) bool { return part.name == name })
			parts = append(parts, formField(name, text))
		}
		return parts
	})(valid)
}

// WithText answers an upload with other text: that of its form's file, or its body's content.
func (valid Template) WithText(text string) Template {
	if !isForm(valid) {
		return valid.WithMembers(map[string]any{"content": text})
	}
	return withForm(func(parts []formPart) []formPart {
		for k := range parts {
			if strings.Contains(parts[k].header.Get("Content-Disposition"), "filename=") {
				parts[k].content = []byte(text)
			}
		}
		return parts
	})(valid)
}

// Text answers the text a member of the body or a field of the form holds, or "".
func (valid Template) Text(name string) string {
	text := ""
	if !isForm(valid) {
		var body map[string]json.RawMessage
		if json.Unmarshal(valid.Body, &body) == nil {
			_ = json.Unmarshal(body[name], &text)
		}
		return text
	}
	withForm(func(parts []formPart) []formPart {
		for _, part := range parts {
			if part.name == name {
				text = string(part.content)
			}
		}
		return parts
	})(valid)
	return text
}

// optionalDepth bounds the walk of a body whose declaration holds itself.
const optionalDepth = 6

// OptionalOf answers the parts of a request that a mount declares and does not require: each query key, each
// header its handler reads and each member of its body, a nested one by its dotted path.
func OptionalOf(query []QueryKey, headers []string, bodies ...*Object) []string {
	var parts []string
	for _, key := range query {
		if !key.Required {
			parts = append(parts, "query "+key.Name)
		}
	}
	for _, name := range headers {
		parts = append(parts, "header "+name)
	}
	var walk func(of *Object, within string, required bool, depth int)
	walk = func(of *Object, within string, required bool, depth int) {
		if of == nil || depth > optionalDepth {
			return
		}
		for _, member := range of.Members {
			always := required && member.Required
			if !always {
				parts = append(parts, "body "+within+member.Name)
			}
			walk(member.Object, within+member.Name+".", always, depth+1)
		}
	}
	for _, body := range bodies {
		walk(body, "", true, 1)
	}
	slices.Sort(parts)
	return slices.Compact(parts)
}
