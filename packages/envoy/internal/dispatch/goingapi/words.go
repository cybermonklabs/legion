package goingapi

import (
	"strings"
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
