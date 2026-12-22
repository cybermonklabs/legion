package api

import (
	"fmt"
	"hash"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Every read that gives a page the text of a comment, an ask or a message names, beside the
// text, the document a `#id` in it resolves against for the read's reader (model.TextScope, written
// as question_document by model.NamedDocument), so the page reads that document's question map
// and never the text's source to learn it. The document is refs.ScopeOf's for that reader, and
// the read names it inside a statement it already sends (refs.ScopeColumn), so no read sends a
// statement or makes a round trip more for it. This file holds what those reads share beyond
// refs: the reader a reader-specific answer is validated and kept under, and the SQL that names a
// text's document for a reader bound at any placeholder (readerSQL).

// eventDocumentsText is what the description of each HTTP read of an event log says of the
// documents its events name.
const eventDocumentsText = "An event of a comment's, an ask's or a message's text carries question_document: the id of the " +
	"document a #id in that text resolves against for the caller, or null where it resolves against none for the " +
	"caller. A comment's event that quotes the question of the ask it replies to also carries ask_question_document, " +
	"the ask's document for the caller. Neither member is stored or carried by the live feed."

// readerCredential is the reader a reader-specific answer is validated and kept under: the acting
// credential as every visibility predicate binds it (graphstore.ActingCredentialBytes, the bytes
// of refs.VisibilityArg), "" for a reader that proves no author, which every such predicate reads
// as nobody's.
func readerCredential(who model.Actor) string {
	if credential, proved := graphstore.ActingCredentialBytes(who); proved {
		return string(credential)
	}
	return ""
}

// writeReader writes into a comment list's validator's hash the line that makes it who's own,
// who's credential: a validator one reader was given then matches no other reader's answer, so a
// borrowed one is answered neither 304 nor the bytes kept for its first reader (listAnswers keys
// an answer by its validator). What a comment's document is decided from moves the list's own
// watermark (commentListStamp), which the validator hashes beside it.
func writeReader(hash hash.Hash, who model.Actor) {
	_, _ = fmt.Fprintf(hash, "reader=%q\n", readerCredential(who))
}

// writeReaderScopes writes into an event log's validator's hash the two lines that make it who's
// own: who's credential (writeReader), and scopes, the evidence the validator's basis statement
// read of every input of the scope of each text the answer holds (eventScopeEvidence), so a change
// to anything a text's document is decided from - a node's visibility a write with no event moved
// among them - moves the validator, whether the answer named that document or not.
func writeReaderScopes(hash hash.Hash, who model.Actor, scopes string) {
	writeReader(hash, who)
	_, _ = fmt.Fprintf(hash, "scopes=%s\n", scopes)
}

// readerSQL is SQL of a read's statement that reads its reader's credential at one placeholder,
// as render writes it for that placeholder ("$2"): the scope columns of an ask
// (askReaderScopeColumn) and an event log's select list with its events' scope columns
// (eventScopedSelect). Each placeholder is rendered once, at the first read that binds its reader
// there, and every later read takes the same text, so a read renders none of it and every
// statement that carries it is one text from one read to the next, as pgx caches a prepared
// statement by its text. Any placeholder renders: a read binds its reader after the arguments its
// own code chose (a /api/v2 page's filters among them), so the placeholders are few and the
// entries kept are as few.
type readerSQL struct {
	render func(param string) string
	// rendered is the text at each placeholder rendered so far, by its number.
	rendered sync.Map
}

// newReaderSQL is the readerSQL render writes.
func newReaderSQL(render func(param string) string) *readerSQL {
	return &readerSQL{render: render}
}

// at is the SQL for the reader bound at $n.
func (sql *readerSQL) at(n int) string {
	if text, ok := sql.rendered.Load(n); ok {
		return text.(string)
	}
	text, _ := sql.rendered.LoadOrStore(n, sql.render("$"+strconv.Itoa(n)))
	return text.(string)
}
