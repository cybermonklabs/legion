package api

import (
	"fmt"
	"hash"
	"strconv"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const eventDocumentsText = "An event of a comment's, an ask's or a message's text carries question_document: the id of the " +
	"document a #id in that text resolves against for the caller, or null where it resolves against none for the " +
	"caller. A comment's event that quotes the question of the ask it replies to also carries ask_question_document, " +
	"the ask's document for the caller. Neither member is stored or carried by the live feed."

func readerCredential(who model.Actor) string {
	if credential, proved := graphstore.ActingCredentialBytes(who); proved {
		return string(credential)
	}
	return ""
}

func writeReader(hash hash.Hash, who model.Actor) {
	_, _ = fmt.Fprintf(hash, "reader=%q\n", readerCredential(who))
}

func writeReaderScopes(hash hash.Hash, who model.Actor, scopes string) {
	writeReader(hash, who)
	_, _ = fmt.Fprintf(hash, "scopes=%s\n", scopes)
}

type readerSQL struct {
	render   func(param string) string
	rendered sync.Map
}

func newReaderSQL(render func(param string) string) *readerSQL {
	return &readerSQL{render: render}
}

func (sql *readerSQL) at(n int) string {
	if text, ok := sql.rendered.Load(n); ok {
		return text.(string)
	}
	text, _ := sql.rendered.LoadOrStore(n, sql.render("$"+strconv.Itoa(n)))
	return text.(string)
}
