package itemblocks

import (
	"fmt"
	"slices"
	"strings"
)

// TextVersion is the version of the text a set of vectors embeds for each passage, which decides
// the context that leads each of its windows (PassageContext). It is not store.TextVersions, the
// text an item held at a past time.
//
// Version 1 is the text of main: a document's passage under the document's name and its nearest
// heading, a comment's or a message's under its issue's title, an ask's part under its question,
// and a comment on a project document and a direct message under nothing. Version 2 names each
// passage's owner as well (RC1 of dispatch://INFRA-5538).
//
// The zero value is version 1, and a TextVersion holds 1 or 2 and nothing else: a number read
// from a setting or a stored row becomes one through TextVersionOf, which refuses any other.
type TextVersion struct{ two bool }

var (
	// TextOne is text version 1, the text of main.
	TextOne = TextVersion{}
	// TextTwo is text version 2, whose context names each passage's owner.
	TextTwo = TextVersion{two: true}
)

// TextVersionOf is the text version numbered number, 1 or 2; it refuses every other number.
func TextVersionOf(number int) (TextVersion, error) {
	switch number {
	case 1:
		return TextOne, nil
	case 2:
		return TextTwo, nil
	}
	return TextVersion{}, fmt.Errorf("text version %d: a text version is 1 or 2", number)
}

// Number is the version's number, 1 or 2, as a setting and a stored row write it.
func (v TextVersion) Number() int {
	if v.two {
		return 2
	}
	return 1
}

// OwnerKind is the kind of owner whose windows a context leads (WindowOwner).
type OwnerKind uint8

const (
	// DocumentOwner is a document: an issue's, its spec among them, or a project's.
	DocumentOwner OwnerKind = iota + 1
	// CommentOwner is a comment, on an issue or on a project document.
	CommentOwner
	// MessageOwner is a message, on an issue or sent directly.
	MessageOwner
	// AskOwner is an ask, on an issue or on a project document, whose windows hold its parts.
	AskOwner
)

// WindowOwner is what the context of one owner's windows is built from (PassageContext): the
// owner's kind and the records its context names. A field the owner has no value for is empty.
type WindowOwner struct {
	Kind OwnerKind
	// IssueKey and IssueTitle are the issue the owner stands on: a document's owner issue, or the
	// issue a comment, a message or an ask is written on. Both are empty for an owner on no issue:
	// a project's document, a comment or an ask on one, and a direct message.
	IssueKey, IssueTitle string
	// DocumentName is the document's name: a document's own, or that of the project document a
	// comment or an ask is written on.
	DocumentName string
	// ProjectKey is the project of the project document a comment or an ask is written on.
	ProjectKey string
	// Question is an ask's question, which gives each of its parts its meaning.
	Question string
}

// PassageContext is the context that leads the text of each window of owner at text version
// version (Windows, DocumentWindows). heading is the text of the nearest heading above a
// document's passage, empty before the first one. An item's windows all take one context, so
// heading is not read for an item.
//
// At version 1 it is the context of main, byte for byte: a document's name, then the heading (as
// DocumentWindows built it on main); the issue's title for a comment or a message, and nothing for
// one on no issue; the question for an ask's parts (as refs' itemWindowText reads them on main).
//
// At version 2 it names the owner. A document's passage takes its owner issue's key and title
// where the document has an owner issue, then the document's name and the heading, so a passage
// of a spec, which every issue names spec.md, stands under the issue it specifies. A comment or a
// message on an issue takes the issue's key and title. An ask's part on an issue takes the
// issue's key and title and then the question, and an ask's part on a project document takes the
// project's key and the document's name and then the question. A comment on a project document
// takes the document's name, and a direct message takes nothing.
//
// A key and the name it goes with are one line, "<key>: <name>" (ownerLine), and each part of the
// context stands a blank line from the next, as the context stands from the blocks (windowText).
// An owner of no kind above has no context.
func PassageContext(version TextVersion, owner WindowOwner, heading string) string {
	if !version.two {
		switch owner.Kind {
		case DocumentOwner:
			if heading == "" {
				return owner.DocumentName
			}
			return strings.TrimPrefix(owner.DocumentName+"\n\n"+heading, "\n\n")
		case CommentOwner, MessageOwner:
			return owner.IssueTitle
		case AskOwner:
			return owner.Question
		}
		return ""
	}
	issue := ownerLine(owner.IssueKey, owner.IssueTitle)
	switch owner.Kind {
	case DocumentOwner:
		return contextOf(issue, owner.DocumentName, heading)
	case CommentOwner:
		if issue != "" {
			return issue
		}
		return owner.DocumentName
	case MessageOwner:
		return issue
	case AskOwner:
		if issue != "" {
			return contextOf(issue, owner.Question)
		}
		return contextOf(ownerLine(owner.ProjectKey, owner.DocumentName), owner.Question)
	}
	return ""
}

// ownerLine is the line that names an owner by its key and its name, "<key>: <name>": an issue's
// key and title, or a project's key and the name of its document. A key with no name is the key
// alone, and no key is no line.
func ownerLine(key, name string) string {
	switch {
	case key == "":
		return ""
	case name == "":
		return key
	}
	return key + ": " + name
}

// contextOf is the parts of a context that hold anything, a blank line between each.
func contextOf(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), "\n\n")
}
