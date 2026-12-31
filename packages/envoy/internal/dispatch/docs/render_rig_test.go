package docs

import (
	"context"
	"errors"
	"math/rand/v2"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var markOn = map[string]any{}

var formattingMarks = []string{"strong", "emphasis", "strike_through"}

type roomCommit int

const (
	serviceWrite roomCommit = iota
	noOrigin
)

func writeInRoom(t *testing.T, service *Service, artifactID, made string, kind roomCommit, prepare func(fragment *crdt.YXmlFragment) func(*crdt.Transaction)) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		change := prepare(doc.GetXmlFragment(fragmentName))
		if change == nil {
			return
		}
		if kind == noOrigin {
			doc.Transact(change)
			return
		}
		wrapped, release := service.serviceTransact(transact)
		defer release()
		wrapped(change)
	})
	if err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		t.Fatalf("write %s into the room: %v", made, err)
	}
}

func marksAt(text *crdt.YXmlText, index int) crdt.Attributes {
	at := 0
	marks := crdt.Attributes{}
	for _, run := range text.ToDelta() {
		marks = run.Attributes
		inserted, ok := run.Insert.(string)
		if !ok {
			at++
		} else {
			at += len(inserted)
		}
		if at > index {
			break
		}
	}
	return marks
}

func markedRunOf(rng *rand.Rand, text *crdt.YXmlText) (at, run int, ok bool) {
	var runs [][2]int
	for _, delta := range text.ToDelta() {
		length := 1
		if inserted, isText := delta.Insert.(string); isText {
			length = len(inserted)
		}
		if len(delta.Attributes) > 0 {
			runs = append(runs, [2]int{at, length})
		}
		at += length
	}
	if len(runs) == 0 {
		return 0, 0, false
	}
	found := runs[rng.IntN(len(runs))]
	return found[0], found[1], true
}

func applyOps(service *Service, artifactID string, actor model.Actor, ops ...model.EditOp) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, ops, actor, nil)
		return err
	}
}

var (
	reuseAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	reuseAlice = model.Actor{Kind: "user", ID: "alice"}
	reuseBob   = model.Actor{Kind: "user", ID: "bob"}
)
