package sidebyside

import (
	"net/url"
	"slices"
	"strings"
)

// PathForm is another form of the value in one segment of a target's path. The record holds it beside
// the valid target: each side gives the row that the value names an id of its own, so the run first puts
// that id into the target and then writes it in the form.
type PathForm struct {
	Segment int    `json:"segment"`
	Form    string `json:"form"`
}

// LongText is the length of a generated text that is longer than any route takes.
const LongText = 70_000

type pathForm struct {
	name  string
	ofID  bool
	write func(value string) string
}

func within(added string) func(string) string {
	return func(value string) string { return value[:len(value)/2] + added + value[len(value)/2:] }
}

var pathForms = []pathForm{
	{"in upper case", true, strings.ToUpper},
	{"with no dashes", true, func(value string) string { return strings.ReplaceAll(value, "-", "") }},
	{"in braces", true, func(value string) string { return "{" + value + "}" }},
	{"after urn:uuid:", true, func(value string) string { return "urn:uuid:" + value }},
	{"one character short", true, func(value string) string { return value[:len(value)-1] }},
	{"one character longer", true, func(value string) string { return value + "0" }},
	{"with a blank after it", false, func(value string) string { return value + " " }},
	{"with a slash in it", false, within("/")},
	{"with a NUL character in it", false, within("\x00")},
	{"with a byte in it that is no UTF-8", false, within("\xff")},
	{"of 70000 characters", false, func(value string) string { return value + strings.Repeat("x", max(0, LongText-len(value))) }},
}

// PathForms names the forms of a value, and where the value is an id those of an id too.
func PathForms(id bool) []string {
	var names []string
	for _, form := range pathForms {
		if id || !form.ofID {
			names = append(names, form.name)
		}
	}
	return names
}

// Of answers target with the value in its segment written in the form, and target itself where f is nil.
func (f *PathForm) Of(target string) string {
	if f == nil {
		return target
	}
	at := slices.IndexFunc(pathForms, func(form pathForm) bool { return form.name == f.Form })
	path, query, asks := strings.Cut(target, "?")
	segments := strings.Split(path, "/")
	segments[f.Segment] = url.PathEscape(pathForms[at].write(f.In(target)))
	if path = strings.Join(segments, "/"); asks {
		path += "?" + query
	}
	return path
}

// In answers the value that target holds in the segment, and nothing where f is nil.
func (f *PathForm) In(target string) string {
	if f == nil {
		return ""
	}
	path, _, _ := strings.Cut(target, "?")
	value, _ := url.PathUnescape(strings.Split(path, "/")[f.Segment])
	return value
}
