package api

import (
	"context"
	"fmt"
	"hash"
	"strconv"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const eventDocumentsText = "An event of a comment's, an ask's or a message's text carries question_document: the id of the " +
	"document a #id in that text resolves against for the caller, or null where it resolves against none for the " +
	"caller. A comment's event that quotes the question of the ask it replies to also carries ask_question_document, " +
	"the ask's document for the caller. Neither member is stored or carried by the live feed."

func scopeCacheReader(ctx context.Context, who model.Actor) model.Actor {
	if who.Viewer == nil {
		if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried && lazy.read.Load() && lazy.err == nil {
			who.Viewer = &lazy.viewer
		}
	}
	return who
}

func scopeReadArgument(ctx context.Context, who model.Actor) ([]byte, error) {
	var credential []byte
	if who.Viewer == nil {
		if lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried {
			if lazy.read.Load() {
				if lazy.err != nil {
					return nil, lazy.err
				}
				who.Viewer = &lazy.viewer
			} else {
				var err error
				credential, err = access.CredentialArgument(lazy.caller)
				if err != nil {
					return nil, err
				}
			}
		}
		if credential == nil && who.Viewer == nil && who.Credential == nil {
			if caller, carried := ctx.Value(resolvedCallerKey{}).(resolvedCaller); carried {
				if caller.err != nil {
					return nil, caller.err
				}
				var err error
				credential, err = access.CredentialArgument(caller.actor)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	return refs.ScopeReaderArg(who, credential)
}

func scopeReaderKey(ctx context.Context, who model.Actor) (string, error) {
	argument, err := scopeReadArgument(ctx, who)
	if err != nil {
		return "", err
	}
	return string(argument), nil
}

func readerCredential(who model.Actor) string {
	author, _ := graphstore.ActingCredentialBytes(who)
	if who.Viewer != nil && !access.SeesEveryRow(*who.Viewer) {
		return string(author) + "|" + string(access.VisibilityArgument(*who.Viewer))
	}
	return string(author)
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
