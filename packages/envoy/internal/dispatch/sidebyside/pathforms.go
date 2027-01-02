package sidebyside

import (
	"net/url"
	"slices"
	"strconv"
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

// PathValue is the sort of value that a path holds in a segment. Each has forms of its own beside those of any text.
type PathValue string

const (
	PathText   PathValue = "text"
	PathID     PathValue = "id"
	PathNumber PathValue = "number"
)

type pathForm struct {
	name  string
	of    PathValue
	write func(value string) string
}

func inHexadecimal(value string) string {
	number, _ := strconv.ParseUint(value, 10, 64)
	return "0x" + strconv.FormatUint(number, 16)
}

func within(added string) func(string) string {
	return func(value string) string { return value[:len(value)/2] + added + value[len(value)/2:] }
}

var pathForms = []pathForm{
	{"in upper case", PathID, strings.ToUpper},
	{"with no dashes", PathID, func(value string) string { return strings.ReplaceAll(value, "-", "") }},
	{"in braces", PathID, func(value string) string { return "{" + value + "}" }},
	{"after urn:uuid:", PathID, func(value string) string { return "urn:uuid:" + value }},
	{"one character short", PathID, func(value string) string { return value[:len(value)-1] }},
	{"one character longer", PathID, func(value string) string { return value + "0" }},
	{"with a plus before it", PathNumber, func(value string) string { return "+" + value }},
	{"with a zero before it", PathNumber, func(value string) string { return "0" + value }},
	{"with a fraction", PathNumber, func(value string) string { return value + ".5" }},
	{"in hexadecimal", PathNumber, inHexadecimal},
	{"below zero", PathNumber, func(value string) string { return "-" + value }},
	{"zero in its place", PathNumber, func(string) string { return "0" }},
	{"a number past 64 bits in its place", PathNumber, func(string) string { return "99999999999999999999" }},
	{"with a blank after it", PathText, func(value string) string { return value + " " }},
	{"with a slash in it", PathText, within("/")},
	{"with a NUL character in it", PathText, within("\x00")},
	{"with a byte in it that is no UTF-8", PathText, within("\xff")},
	{"of 70000 characters", PathText, func(value string) string { return value + strings.Repeat("x", max(0, LongText-len(value))) }},
}

// PathForms names the forms of a value of the sort of, those of any text among them.
func PathForms(of PathValue) []string {
	var names []string
	for _, form := range pathForms {
		if form.of == PathText || form.of == of {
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
