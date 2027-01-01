package goingapi

import (
	"strings"
)

const (
	anchorHeading = "heading:"
	calledRunes   = 60
)

var personWords = map[string]string{
	"assignee": "assignee", "branch": "branch", "description": "description", "labels": "labels", "label": "label",
	"name": "name", "options": "options", "owner": "owner", "parent": "parent", "priority": "priority",
	"project": "project", "question": "question", "reason": "reason", "status": "status", "summary": "summary",
	"title": "title", "urgency": "urgency", "verdict": "verdict", "visibility": "visibility", "words": "words",
	"due_date": "due date", "blocked_by": "blocked by",
}

var pathNouns = map[string]string{"issues": "issue", "projects": "project"}

// Head is what the operation does in a person's words, with the record its path names left for the
// row to name after it: the words its route declares, else the words its description opens with.
func (o Operation) Head() string {
	if o.Row != "" {
		return o.Row
	}
	return o.Says()
}

// Word is what a member or a path value of the operation holds, in a person's words: the word its
// route declares, else the member's own name where that is a word a person uses, else "".
func (o Operation) Word(member string) string {
	if word := o.Words[member]; word != "" {
		return word
	}
	return personWords[member]
}

// Lists is every read of the catalogue that lists the records the path pattern record names
// ("/api/v2/artifacts/{id}"), by the name of each.
func (c Catalogue) Lists(record string) []Operation {
	var lists []Operation
	for _, operation := range c.operations {
		if !operation.Writes() && operation.Of == record {
			lists = append(lists, operation)
		}
	}
	return lists
}

// ListsOf is every read of the catalogue that lists records of the noun, so a path value that a
// route names by that word is found among them.
func (c Catalogue) ListsOf(noun string) []Operation {
	var lists []Operation
	for _, operation := range c.operations {
		if !operation.Writes() && noun != "" && operation.Noun == noun {
			lists = append(lists, operation)
		}
	}
	return lists
}

// Noun is what the value of one placeholder of a path pattern names, in a person's words: the noun
// of the reads that list such records, else an issue or a project by the segment before it, else "".
func (c Catalogue) Noun(pattern, placeholder string) string {
	segments := strings.Split(pattern, "/")
	for at, segment := range segments {
		if segment != "{"+placeholder+"}" {
			continue
		}
		for _, list := range c.Lists(strings.Join(segments[:at+1], "/")) {
			return list.Noun
		}
		if at > 0 {
			return pathNouns[segments[at-1]]
		}
	}
	return ""
}

func opsWords(ops any) string {
	listed, isList := ops.([]any)
	if !isList || len(listed) == 0 {
		return ""
	}
	words := make([]string, 0, len(listed))
	for _, op := range listed {
		said := opWords(op)
		if said == "" {
			return ""
		}
		words = append(words, said)
	}
	return strings.Join(words, "; ")
}

func opWords(op any) string {
	members, isRecord := op.(map[string]any)
	if !isRecord {
		return ""
	}
	text := func(name string) string {
		value, _ := members[name].(string)
		return value
	}
	switch text("op") {
	case "replace":
		if text("find") == "" {
			return ""
		}
		return "in place of “" + text("find") + "”: “" + text("with") + "”"
	case "insert":
		if text("markdown") == "" {
			return ""
		}
		return anchorWords(text("after"), text("before")) + ": “" + text("markdown") + "”"
	}
	return ""
}

func anchorWords(after, before string) string {
	anchor, side := after, "after"
	if anchor == "" {
		anchor, side = before, "before"
	}
	switch {
	case anchor == "start":
		return "at the start"
	case anchor == "end":
		return "at the end"
	case strings.HasPrefix(anchor, "block:"):
		return side + " one of its blocks"
	case strings.HasPrefix(anchor, anchorHeading):
		return side + " the heading “" + strings.TrimPrefix(anchor, anchorHeading) + "”"
	}
	return side + " “" + anchor + "”"
}

// Called is what a person calls one record that list lists: "the spec" for a record with a slug,
// followed by "of" and of where of is not empty, else its label, quoted and cut, else "".
func Called(list Operation, item map[string]any, of string) string {
	return called(list, item, of, calledRunes)
}

func called(list Operation, item map[string]any, of string, most int) string {
	if slug, _ := item["slug"].(string); strings.TrimSpace(slug) != "" {
		called := "the " + strings.ReplaceAll(strings.TrimSpace(slug), "-", " ")
		if of != "" {
			called += " of " + of
		}
		return called
	}
	label, _ := MemberAt(item, list.Label).(string)
	if label = Cut(label, most); label == "" {
		return ""
	}
	return "“" + label + "”"
}

// Cut is words with each run of white space made one space and, where they are longer than most
// runes, cut after the last whole word that fits, without the punctuation that ends it, and
// followed by "…"; a first word longer than most runes is cut where it reaches most. Words are
// never cut where most is 0.
func Cut(words string, most int) string {
	words = strings.Join(strings.Fields(words), " ")
	held := []rune(words)
	if most <= 0 || len(held) <= most {
		return words
	}
	kept := held[:most]
	for at := most - 1; held[most] != ' ' && at > 0; at-- {
		if kept[at] == ' ' {
			kept = kept[:at]
			break
		}
	}
	return strings.TrimRight(string(kept), " ,;:") + "…"
}

// CalledAt is what a person calls the record item, which the path pattern record names, as the
// reads that list such records show it, of the issue or the project it belongs to; "" where no read
// lists such records.
func (c Catalogue) CalledAt(record string, item map[string]any) string {
	return c.calledAt(record, item, calledRunes)
}

// QuotedAt is what CalledAt is, with the record's label in full and never cut: the words of a
// record that a person answers, such as the question of an ask, shown word for word.
func (c Catalogue) QuotedAt(record string, item map[string]any) string {
	return c.calledAt(record, item, 0)
}

func (c Catalogue) calledAt(record string, item map[string]any, most int) string {
	lists := c.Lists(record)
	if len(lists) == 0 {
		return ""
	}
	of, _ := item["issue_key"].(string)
	if of == "" {
		of, _ = item["project"].(string)
	}
	return called(lists[0], item, of, most)
}

// MemberAt is the member of item that name names, where a name of members joined by dots names a
// member of a member ("kind.id").
func MemberAt(item map[string]any, name string) any {
	held, rest, nested := strings.Cut(name, ".")
	if !nested {
		return item[name]
	}
	inner, isRecord := item[held].(map[string]any)
	if !isRecord {
		return nil
	}
	return MemberAt(inner, rest)
}
