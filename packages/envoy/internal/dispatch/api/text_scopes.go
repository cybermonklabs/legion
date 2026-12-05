package api

import (
	"fmt"
	"hash"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Every read that gives a page the text of a comment, an ask or a message names, beside the
// text, the document a `#id` in it resolves against for the read's reader (model.TextScope, written
// as question_document by model.NamedDocument), so the page reads that document's question map
// and never the text's source to learn it. The document is refs.ScopeOf's for that reader, and
// the read names it inside a statement it already sends (refs.ScopeColumn), so no read sends a
// statement or makes a round trip more for it. This file holds what those reads share beyond
// refs: the reader a reader-specific answer is validated and kept under, and the scope of the
// block a reply answers.

// eventDocumentsText is what the description of each HTTP read of an event log says of the
// documents its events name.
const eventDocumentsText = "An event of a comment's, an ask's or a message's text carries question_document: the id of the " +
	"document a #id in that text resolves against for the caller, or null where it resolves against none for the " +
	"caller. A comment's event that quotes the question of the ask it replies to also carries ask_question_document, " +
	"the ask's document for the caller. Neither member is stored or carried by the live feed."

// readerCredential is the reader a reader-specific answer is validated and kept under: the
// credential every visibility predicate binds for who (refs.VisibilityArg), "" for a reader that
// proves no author, which every such predicate reads as nobody's.
func readerCredential(who model.Actor) string {
	credential, _ := refs.VisibilityArg(who).([]byte)
	return string(credential)
}

// writeReaderScopes writes into a validator's hash the two lines that make it who's own: who's
// credential, and scopes, the evidence the validator's basis statement read of every input of
// the scope of each text the answer holds (refs.CommentListScopeEvidence, eventScopeEvidence).
// A validator one reader was given then matches no other reader's answer, so a borrowed one is
// answered neither 304 nor the bytes kept for its first reader (listAnswers keys an answer by its
// validator), and a change to anything a text's document is decided from - a node's visibility a
// write with no event moved among them - moves the validator, whether the answer named that
// document or not.
func writeReaderScopes(hash hash.Hash, who model.Actor, scopes string) {
	_, _ = fmt.Fprintf(hash, "reader=%q\nscopes=%s\n", readerCredential(who), scopes)
}

// replyBlockScopeColumn is the document the excerpt of the block a reply answers resolves
// against, for the reader whose credential param binds: the scope of the item that holds the
// block (refs.ScopeColumnByKind), whose kind and id the node id in column, the reply's
// replies_to_block, names as '<item kind>/<item id>#<block id>' (refs.ReplyBlocks). It is null for
// a reply that names no block.
func replyBlockScopeColumn(column, param string) string {
	return refs.ScopeColumnByKind(`split_part(`+column+`, '/', 1)`,
		store.CastableUUID(`split_part(split_part(`+column+`, '/', 2), '#', 1)`), param)
}
