package model

import (
	"encoding/json"
)

// TextScope is the document one read named for the `#id`s of one comment's, ask's or message's
// text, for the reader of that read: the scope refs.ScopeColumn answered beside the text's row,
// by refs.ScopeOf's rules and that reader's visibility. It is metadata of one answer to one
// reader, so no stored row, event payload or frame of the bus carries it (`json:"-"` wherever it
// stands); a read shape writes it as its question_document member (NamedDocument).
//
// Written as a member it takes the three states a client reads: absent where no read named it
// (IsZero, read by `omitzero`), JSON null where the read named none, and the document's id as a
// string otherwise. It is a comparable value, so a read shape that embeds it compares as it did.
type TextScope struct {
	Named    bool
	Document string
}

// ScopeNamed is the scope a read answered for one text: document, the value of a scope column,
// nil where the column answered none.
func ScopeNamed(document *string) TextScope {
	if document == nil {
		return TextScope{Named: true}
	}
	return TextScope{Named: true, Document: *document}
}

// IsZero reports that no read named the scope, which `omitzero` leaves out of the object.
func (s TextScope) IsZero() bool {
	return !s.Named
}

// MarshalJSON writes a named scope: the document's id, or null where the read named none.
func (s TextScope) MarshalJSON() ([]byte, error) {
	if s.Document == "" {
		return []byte("null"), nil
	}
	return json.Marshal(s.Document)
}

// UnmarshalJSON reads a member a read wrote as named: null is none, a string the document's id.
// An absent member is never read, so it stays the zero value, not named.
func (s *TextScope) UnmarshalJSON(data []byte) error {
	var document *string
	if err := json.Unmarshal(data, &document); err != nil {
		return err
	}
	*s = ScopeNamed(document)
	return nil
}

// JSONSchemaBytes is the schema of the member (the OpenAPI reflector's RawExposer): the
// document's id or null. Absence is the member's json tag's to say.
func (TextScope) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type":["string","null"]}`), nil
}

// InlineJSONSchema writes the text scope at the member that holds it.
func (TextScope) InlineJSONSchema() {}

// NamedDocument is the question_document member of a read shape that carries the text of a
// comment, an ask or a message: the id of the document a `#id` in that text resolves against for
// the reader of the read (TextScope), JSON null where it resolves against none for that reader.
// It is absent where no read named it - a write's answer, and an answer of a build before this
// member - so its three states are the three a client reads: a document, none, or not named. A
// read shape embeds it last, so the members before it keep their order.
type NamedDocument struct {
	QuestionDocument TextScope `json:"question_document,omitzero"`
}

// NamedDocumentOf is scope as a read shape writes it: absent where no read named it, null where
// the read named none, and the document's id otherwise.
func NamedDocumentOf(scope TextScope) NamedDocument {
	return NamedDocument{QuestionDocument: scope}
}

// ScopedEvent is an event as a list of events answers it, beside the documents that its texts are read in.
type ScopedEvent struct {
	Event
	NamedDocument
	AskQuestionDocument TextScope `json:"ask_question_document,omitzero"`
}
