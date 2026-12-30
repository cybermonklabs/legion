package comparison

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// written is a JSON value as its text holds it: a scalar's literal, or a container's members in their
// order, each with the name it is written under, and the white space around them.
type written struct {
	literal string
	names   []string
	members []written
	space   []string
}

// readWritten reads a text that DecodeJSON accepts.
func readWritten(text []byte) written {
	r := &writtenReader{text: text}
	lead := r.space()
	value := r.value()
	return written{members: []written{value}, space: []string{lead, r.space()}}
}

type writtenReader struct {
	text []byte
	at   int
}

func (r *writtenReader) space() string {
	from := r.at
	for r.at < len(r.text) && strings.IndexByte(" \t\r\n", r.text[r.at]) >= 0 {
		r.at++
	}
	return string(r.text[from:r.at])
}

func (r *writtenReader) scalar() string {
	from := r.at
	if r.text[r.at] == '"' {
		for r.at++; r.text[r.at] != '"'; r.at++ {
			if r.text[r.at] == '\\' {
				r.at++
			}
		}
		r.at++
		return string(r.text[from:r.at])
	}
	for r.at < len(r.text) && strings.IndexByte(" \t\r\n,]}", r.text[r.at]) < 0 {
		r.at++
	}
	return string(r.text[from:r.at])
}

func (r *writtenReader) value() written {
	open := r.text[r.at]
	if open != '{' && open != '[' {
		return written{literal: r.scalar()}
	}
	r.at++
	of := written{literal: string(open), space: []string{r.space()}}
	for r.text[r.at] != '}' && r.text[r.at] != ']' {
		if r.text[r.at] == ',' {
			r.at++
			of.space = append(of.space, r.space())
		}
		if open == '{' {
			of.names = append(of.names, r.scalar())
			of.space = append(of.space, r.space())
			r.at++
			of.space = append(of.space, r.space())
		}
		of.members = append(of.members, r.value())
		of.space = append(of.space, r.space())
	}
	r.at++
	return of
}

// writing compares how two JSON texts are written, once their values are compared: the order of the
// members, a member that stands twice, the white space, and how a text writes a string. It passes over
// each place that named holds, where the values differ already.
func writing(prefix string, left, right []byte, named map[string]bool, differ func(where, l, r string)) {
	if bytes.Equal(left, right) {
		return
	}
	of := writingOf{prefix: prefix, named: named, differ: differ}
	l, r := readWritten(left), readWritten(right)
	of.spaces("", l, r)
	of.compare("", l.members[0], r.members[0])
}

type writingOf struct {
	prefix string
	named  map[string]bool
	differ func(where, l, r string)
}

func (w writingOf) say(pointer, what, left, right string) {
	w.differ(strings.TrimSpace(w.prefix+pointer)+" ("+what+")", left, right)
}

func (w writingOf) spaces(pointer string, left, right written) {
	if len(left.space) != len(right.space) {
		return
	}
	for k := range left.space {
		if left.space[k] != right.space[k] {
			w.say(pointer, "its white space", strconv.Quote(left.space[k]), strconv.Quote(right.space[k]))
			return
		}
	}
}

func (w writingOf) compare(pointer string, left, right written) {
	if w.named[strings.TrimSpace(w.prefix+pointer)] {
		return
	}
	switch {
	case left.literal == "{" && right.literal == "{":
		w.spaces(pointer, left, right)
		w.object(pointer, left, right)
	case left.literal == "[" && right.literal == "[":
		w.spaces(pointer, left, right)
		for k := range min(len(left.members), len(right.members)) {
			w.compare(pointer+"/"+strconv.Itoa(k), left.members[k], right.members[k])
		}
	case strings.HasPrefix(left.literal, `"`) && strings.HasPrefix(right.literal, `"`):
		if !sameLiteral(left.literal, right.literal) {
			w.say(pointer, "how its text is written", left.literal, right.literal)
		}
	}
}

func (w writingOf) object(pointer string, left, right written) {
	l, r := left.byName(), right.byName()
	for _, of := range l {
		at := pointer + PointerStep(of.name)
		k := slices.IndexFunc(r, func(other membersOf) bool { return other.name == of.name })
		if k < 0 {
			continue
		}
		if len(of.at) != len(r[k].at) {
			w.say(at, "how many times it stands", strconv.Itoa(len(of.at)), strconv.Itoa(len(r[k].at)))
			continue
		}
		for n := range of.at {
			mine, theirs := of.at[n], r[k].at[n]
			if left.names[mine] != right.names[theirs] {
				w.say(at, "how its name is written", left.names[mine], right.names[theirs])
			}
			if n < len(of.at)-1 {
				if was, is := left.members[mine].text(), right.members[theirs].text(); was != is {
					w.say(at, "a member that a later one of its name replaces", was, is)
				}
				continue
			}
			w.compare(at, left.members[mine], right.members[theirs])
		}
	}
	both := func(of, other []membersOf) []string {
		var names []string
		for _, member := range of {
			if slices.ContainsFunc(other, func(o membersOf) bool { return o.name == member.name }) {
				names = append(names, member.name)
			}
		}
		return names
	}
	if mine, theirs := both(l, r), both(r, l); !slices.Equal(mine, theirs) {
		w.say(pointer, "the order of its members", fmt.Sprintf("%q", mine), fmt.Sprintf("%q", theirs))
	}
}

type membersOf struct {
	name string
	at   []int
}

func (of written) byName() []membersOf {
	var found []membersOf
	at := map[string]int{}
	for k, literal := range of.names {
		name := unquoted(literal)
		if _, held := at[name]; !held {
			at[name] = len(found)
			found = append(found, membersOf{name: name})
		}
		found[at[name]].at = append(found[at[name]].at, k)
	}
	return found
}

func (of written) text() string {
	if len(of.members) == 0 && of.literal != "{" && of.literal != "[" {
		return sidebyside.Generated.ReplaceAllString(of.literal, "*")
	}
	var text strings.Builder
	text.WriteString(of.literal)
	for k, member := range of.members {
		if of.names != nil {
			text.WriteString(of.names[k] + ":")
		}
		text.WriteString(member.text() + ",")
	}
	return text.String()
}

func unquoted(literal string) string {
	var text string
	_ = json.Unmarshal([]byte(literal), &text)
	return text
}

// sameLiteral is whether two strings, which are equal or matched, are written by one encoder: a matched
// id or time holds nothing an encoder escapes, so the text around it is written alike.
func sameLiteral(left, right string) bool {
	l, r := unquoted(left), unquoted(right)
	if l == r {
		return left == right
	}
	for _, escapes := range []bool{true, false} {
		if left == encoded(l, escapes) && right == encoded(r, escapes) {
			return true
		}
	}
	return sidebyside.Generated.ReplaceAllString(left, "*") == sidebyside.Generated.ReplaceAllString(right, "*")
}

func encoded(text string, escapeHTML bool) string {
	var into bytes.Buffer
	encoder := json.NewEncoder(&into)
	encoder.SetEscapeHTML(escapeHTML)
	_ = encoder.Encode(text)
	return strings.TrimSuffix(into.String(), "\n")
}
