//go:build testhooks

package docs

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type installCostRoom struct {
	t       *testing.T
	service *Service
	url     string
	id      string
	peer    *roomPeer
	renders func() []string
}

func newInstallCostRoom(t *testing.T) *installCostRoom {
	t.Helper()
	useCalloutKindUncreatable(t)
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	release := make(chan struct{})
	testcleanup.Add(t, func() { close(release) })
	service.BeforeSettleStartForTest(func(string) { <-release })
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, calloutsDocument)
	return &installCostRoom{
		t: t, service: service, url: server.URL, id: id,
		peer: newRoomPeer(t, service, id, 1, reuseAlice, nil), renders: countRenders(t),
	}
}

func (r *installCostRoom) typeAfter(before, text string) {
	r.t.Helper()
	r.peer.sync()
	at := r.peer.text(before)
	r.peer.send(func(tx *crdt.Transaction) { at.Insert(tx, len(before), text, nil) })
}

func (r *installCostRoom) connect(what string) {
	r.t.Helper()
	admitSocket(r.t, r.url, r.id, what)
}

func (r *installCostRoom) step(run func()) (rendered []string, whole []blockWorkWholeRow) {
	r.t.Helper()
	r.service.startBlockWork()
	from := len(r.renders())
	run()
	rendered = slices.Clone(r.renders()[from:])
	var work blockWorkJSON
	if err := json.Unmarshal(r.service.BlockWorkForTest(), &work); err != nil {
		r.t.Fatal(err)
	}
	return rendered, work.Whole
}

func (r *installCostRoom) wantNoRender(what string, run func()) {
	r.t.Helper()
	if rendered, _ := r.step(run); len(rendered) != 0 {
		r.t.Errorf("%s rendered %d documents whole, want none:\n%s", what, len(rendered), renderedList(rendered))
	}
}

func (r *installCostRoom) wantAgentEdit(stored string, op model.EditOp) {
	r.t.Helper()
	rendered, whole := r.step(func() {
		agentEditVersion(r.t, r.service, r.id, model.Actor{Kind: "session", ID: "agent"}, []model.EditOp{op})
	})
	if len(rendered) > 1 || len(rendered) == 1 && rendered[0] != stored {
		r.t.Errorf("the agent edit rendered whole, want at most its latest stored version %q once:\n%s", stored, renderedList(rendered))
	}
	if len(whole) < len(rendered) {
		r.t.Errorf("the agent edit rendered %d documents whole and its block work holds %+v", len(rendered), whole)
	}
	for _, row := range whole {
		if row.Cause != wholeCauseSchemaInstall && row.Cause != wholeCauseOwedIndex {
			r.t.Errorf("the agent edit made whole work at %s with the cause %q, want %q or %q", row.Site, row.Cause, wholeCauseSchemaInstall, wholeCauseOwedIndex)
		}
	}
}

// The first step after an install that respells a room's document, a read or a page that connects,
// renders the document whole once, with the cause schema install. The pages, the browser's edit and
// the agent's edit after it take that rendering: none of them renders the room's document whole.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv), and countRenders records every document render the process makes.
func TestTheFirstStepAfterAnInstallRendersTheRoomForEveryLaterStep(t *testing.T) {
	const typed = ", typed before the install"
	browserEdit := func(r *installCostRoom) {
		r.wantNoRender("the browser's edit", func() { r.typeAfter("Inside the first callout.", " Typed after the install.") })
	}
	agentEdit := func(r *installCostRoom, stored string) {
		r.wantAgentEdit(stored, model.EditOp{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, edited by an agent."})
	}
	for _, test := range []struct {
		name  string
		first func(r *installCostRoom)
		rest  func(r *installCostRoom, stored string)
	}{
		{"a read first", func(r *installCostRoom) {
			if _, _, err := r.service.TextWithBlocks(r.t.Context(), r.id); err != nil {
				r.t.Fatalf("read the room after the install: %v", err)
			}
		}, func(r *installCostRoom, stored string) {
			r.wantNoRender("the page that connects after the read", func() { r.connect("a page after the read") })
			agentEdit(r, stored)
			browserEdit(r)
		}},
		{"a page first", func(r *installCostRoom) { r.connect("the first page after the install") }, func(r *installCostRoom, stored string) {
			r.wantNoRender("the second page that connects", func() { r.connect("the second page after the install") })
			browserEdit(r)
			agentEdit(r, stored)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newInstallCostRoom(t)
			r.connect("a page before the install")
			stored := liveTree(t, r.service, r.id)
			r.typeAfter("Outside paragraph", typed)
			waitForLandedAppends(t, r.service, r.id)
			met := liveTree(t, r.service, r.id)
			before, err := documentMarkdown(met)
			if err != nil {
				t.Fatal(err)
			}
			installNow(t, r.service, pmdoctest.CalloutKindCreatableSince(t, 1))
			respelled, err := documentMarkdown(met)
			if err != nil || respelled == before || !strings.Contains(respelled, typed) {
				t.Fatalf("the installed schema renders the room's document as %q (%v), want another text than %q", respelled, err, before)
			}
			version, err := documentMarkdown(stored)
			if err != nil || version == respelled {
				t.Fatalf("the latest stored version renders as %q (%v), want another text than the room's document", version, err)
			}
			rendered, whole := r.step(func() { test.first(r) })
			if len(rendered) != 1 || rendered[0] != respelled {
				t.Errorf("the first step after the install rendered %d documents whole, want the room's document once:\n%s", len(rendered), renderedList(rendered))
			}
			if len(whole) != 1 || whole[0].Cause != wholeCauseSchemaInstall {
				t.Errorf("the block work of the first step holds the whole work %+v, want one whole render with the cause %q", whole, wholeCauseSchemaInstall)
			}
			test.rest(r, version)
			want, err := documentMarkdown(liveTree(t, r.service, r.id))
			if err != nil {
				t.Fatal(err)
			}
			if got, _, err := r.service.TextWithBlocks(t.Context(), r.id); err != nil || got != want {
				t.Errorf("after the steps the room reads as %q (%v), want its whole rendering %q", got, err, want)
			}
		})
	}
}
