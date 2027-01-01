//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type markReadGate struct {
	docs.API
	read    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *markReadGate) VerifyMark(ctx context.Context, artifactID string, kind docs.MarkKind, id string) (docs.Anchored, error) {
	anchored, err := g.API.VerifyMark(ctx, artifactID, kind, id)
	g.once.Do(func() {
		close(g.read)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	})
	return anchored, err
}

const browserMarkID = "m-browser"

func latestDocumentVersion(t *testing.T, rig *testserver.AnchorRig) (latest int) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(number) from artifact_versions where artifact_id = $1`, rig.Spec).Scan(&latest); err != nil {
		t.Fatalf("read the document's latest version: %v", err)
	}
	return latest
}

type markWritten struct {
	ID     string        `json:"id"`
	Anchor *model.Anchor `json:"anchor"`
}

func createFromABrowserMark(
	t *testing.T, kind docs.MarkKind, route string, body map[string]any, peerEdit func(*pmdoc.Node) error,
) (*testserver.AnchorRig, *apitest.SyncedPeer, string, markWritten) {
	t.Helper()
	rig, world := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}, apitest.AnchorEventSpec)
	apitest.WriteBrowserMark(t, rig.Database, rig.Documents, rig.Spec, docs.MarkSpec{
		Kind: kind, ID: browserMarkID, By: model.Actor{Kind: "user", ID: "alice"},
	}, "beta")
	held := rig.BlockID(t, "Alpha beta.")
	peer := rig.Peer(t)
	return rig, peer, held, createWhileAPeerEdits(t, rig, world, peer, route, body, peerEdit)
}

func createWhileAPeerEdits(
	t *testing.T, rig *testserver.AnchorRig, world *testserver.AsOfThreadWorld, peer *apitest.SyncedPeer, route string, body map[string]any, peerEdit func(*pmdoc.Node) error,
) markWritten {
	t.Helper()
	gate := &markReadGate{API: api.ServerDepsForTest(world.Served).Docs, read: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.release) })
	testcleanup.Add(t, release)
	api.ServerDepsForTest(world.Served).Docs = gate

	target := "/api/v1/issues/" + rig.Key + "/" + route
	created := apitest.StartJSONRequest(t, testwait.Context(t), rig.Handler, http.MethodPost, target, body)
	testwait.Receive(t, "the create to read the browser's mark", gate.read)
	peer.Edit(t, peerEdit)
	peer.Barrier(t)
	release()
	answer := testwait.Receive(t, "the create to answer once the peer's edit reached the room", created)
	if answer.Code != http.StatusCreated {
		t.Fatalf("POST %s from the browser's mark: status=%d body=%s", target, answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[markWritten](t, answer)
}

func TestACreateFromAMarkIDTakesTheBlockAPeerMovedTheMarkTo(t *testing.T) {
	t.Parallel()
	const moved = "later-half"
	anchor := map[string]any{"artifact": "spec", "mark_id": browserMarkID}
	for _, create := range []struct {
		name, route, table, event, refreshed string
		kind                                 docs.MarkKind
		body                                 map[string]any
	}{
		{name: "a comment", route: "comments", table: "comments", event: "comment.created", refreshed: "comment.anchor_refreshed",
			kind: docs.MarkComment, body: map[string]any{"body": "On beta.", "anchor": anchor}},
		{name: "an ask", route: "asks", table: "asks", event: "ask.opened", refreshed: "ask.anchor_refreshed",
			kind: docs.MarkAsk, body: map[string]any{"question": "Is beta right?", "anchor": anchor}},
	} {
		t.Run(create.name, func(t *testing.T) {
			rig, _, held, written := createFromABrowserMark(t, create.kind, create.route, create.body, func(tree *pmdoc.Node) error {
				return apitest.SplitPeerBlock(tree, "beta", moved)
			})

			if written.Anchor == nil || written.Anchor.BlockID == nil || *written.Anchor.BlockID != moved {
				t.Errorf("the 201 answer carries the anchor %+v, want block_id %q, the half the peer's split moved the mark to from %q",
					written.Anchor, moved, held)
			}
			if row, holds := rowAnchor(t, rig.Database, create.table, written.ID); !holds || row.BlockID == nil || *row.BlockID != moved {
				t.Errorf("the %s row holds %s, want block_id %q", create.table, row, moved)
			}
			for _, event := range eventAnchors(t, rig.Database, create.event, written.ID, 0) {
				if !event.carries || event.anchor.BlockID == nil || *event.anchor.BlockID != moved {
					t.Errorf("the %s event %d carries %s, want block_id %q", create.event, event.event, event.anchor, moved)
				}
			}
			requireAppendedBefore(t, rig.Database, written.ID, create.event, create.refreshed)
			if create.kind == docs.MarkAsk {
				rig.RequireRefreshNamesItsOpenedEvent(t, written.ID)
			}
		})
	}

	for _, create := range []struct {
		name, route, table string
		kind               docs.MarkKind
		body               map[string]any
	}{
		{"a comment whose words the peer tore", "comments", "comments", docs.MarkComment, map[string]any{"body": "On beta.", "anchor": anchor}},
		{"an ask whose words the peer tore", "asks", "asks", docs.MarkAsk, map[string]any{"question": "Is beta right?", "anchor": anchor}},
	} {
		t.Run(create.name, func(t *testing.T) {
			rig, _, held, written := createFromABrowserMark(t, create.kind, create.route, create.body, func(tree *pmdoc.Node) error {
				if err := apitest.SplitPeerBlock(tree, "ta", moved); err != nil {
					return err
				}
				index, later, err := apitest.PeerBlock(tree, "ta")
				if err != nil {
					return err
				}
				apitest.ReplaceChild(tree, index, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Between."}}}, later)
				return nil
			})
			var first, later, firstWords, laterWords string
			if err := rig.Database.Pool.QueryRow(context.Background(), `select coalesce(anchor #>> '{torn_parts,0,block_id}', ''), coalesce(anchor #>> '{torn_parts,0,words}', ''),
				coalesce(anchor #>> '{torn_parts,1,block_id}', ''), coalesce(anchor #>> '{torn_parts,1,words}', '') from `+create.table+` where id = $1`, written.ID).
				Scan(&first, &firstWords, &later, &laterWords); err != nil {
				t.Fatalf("read the record of the torn words: %v", err)
			}
			if first != held || firstWords != "be" || later != moved || laterWords != "ta" {
				t.Errorf("the %s row records %q in the block %q and %q in %q, want be in %q and ta in %q", create.table, firstWords, first, laterWords, later, held, moved)
			}
		})
	}

	t.Run("an ask whose words the peer tore back to those of the last version", func(t *testing.T) {
		rig, world := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true},
			"Intro.\n\nFirstword\n\nBetween.\n\nsecondword\n\nOutro.\n")
		first, second := rig.BlockID(t, "Firstword"), rig.BlockID(t, "secondword")
		marked := func(block *pmdoc.Node, text string) *pmdoc.Node {
			written := *block
			written.Children = []*pmdoc.Node{{Type: "text", Text: text, Marks: []pmdoc.Mark{{Type: string(docs.MarkAsk), Attrs: pmdoc.MarkAttrs{
				Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(browserMarkID), By: pmdoc.Some("user:alice")},
			}}}}}
			return &written
		}
		var between, later *pmdoc.Node
		peer := rig.Peer(t)
		peer.Edit(t, func(tree *pmdoc.Node) error {
			at, block, err := apitest.PeerBlock(tree, "Firstword")
			if err != nil {
				return err
			}
			if _, between, err = apitest.PeerBlock(tree, "Between."); err != nil {
				return err
			}
			if _, later, err = apitest.PeerBlock(tree, "secondword"); err != nil {
				return err
			}
			tree.Children = slices.Replace(tree.Children, at, at+3, marked(block, "Firstword secondword"))
			return nil
		})
		peer.Barrier(t)
		versions := latestDocumentVersion(t, rig)
		written := createWhileAPeerEdits(t, rig, world, peer, "asks", map[string]any{"question": "Is it right?", "anchor": anchor},
			func(tree *pmdoc.Node) error {
				at, block, err := apitest.PeerBlock(tree, "Firstword")
				if err != nil {
					return err
				}
				apitest.ReplaceChild(tree, at, marked(block, "Firstword"), between, marked(later, "secondword"))
				return nil
			})

		if now := latestDocumentVersion(t, rig); now != versions {
			t.Fatalf("control: the create took the document from version %d to %d, want no new version", versions, now)
		}
		var parts [4]string
		if err := rig.Database.Pool.QueryRow(context.Background(), `select coalesce(anchor #>> '{torn_parts,0,block_id}', ''), coalesce(anchor #>> '{torn_parts,0,words}', ''),
			coalesce(anchor #>> '{torn_parts,1,block_id}', ''), coalesce(anchor #>> '{torn_parts,1,words}', '') from asks where id = $1`, written.ID).
			Scan(&parts[0], &parts[1], &parts[2], &parts[3]); err != nil {
			t.Fatalf("read the record of the torn words: %v", err)
		}
		if want := [4]string{first, "Firstword", second, "secondword"}; parts != want {
			t.Errorf("the ask's row records %q, want %q", parts, want)
		}
		requireAnswerCarriesTheRowsAnchor(t, rig.Database, "the 201 answer", "asks", written.ID, written.Anchor)
	})

	t.Run("a comment whose block the peer deleted", func(t *testing.T) {
		rig, _, held, written := createFromABrowserMark(t, docs.MarkComment, "comments", map[string]any{"body": "On beta.", "anchor": anchor},
			func(tree *pmdoc.Node) error { return apitest.DropPeerBlock(tree, "Alpha ") })

		if row, holds := rowAnchor(t, rig.Database, "comments", written.ID); !holds || row.BlockID != nil || !row.Orphaned {
			t.Errorf("the comments row holds %s, want it orphaned and naming no block", row)
		}
		rig.RequireCleared(t, "after the create whose refresh cleared the block id", "comments", written.ID, held)
		requireAnswerCarriesTheRowsAnchor(t, rig.Database, "the 201 answer", "comments", written.ID, written.Anchor)
		requireEventCarriesTheRowsAnchor(t, rig.Database, "comment.created", anchoredEventWrite{table: "comments", id: written.ID})
		requireAppendedBefore(t, rig.Database, written.ID, "comment.created", "comment.anchor_refreshed")
		if cleared := rig.ClearEvents(t, written.ID); !slices.Contains(cleared, held) {
			t.Errorf("the comment's events record the clears %v, want one of %q", cleared, held)
		}
	})

	for _, create := range []struct {
		name, table, event, refreshed string
		kind                          docs.MarkKind
		body                          map[string]any
	}{
		{"a comment", "comments", "comment.created", "comment.anchor_refreshed", docs.MarkComment, map[string]any{"body": "On it.", "anchor": anchor}},
		{"an ask", "asks", "ask.opened", "ask.anchor_refreshed", docs.MarkAsk, map[string]any{"question": "Is it right?", "anchor": anchor}},
	} {
		t.Run(create.name+" whose block is in no version and which the peer deleted", func(t *testing.T) {
			const added = "added-block"
			rig, world := newAnchorEventRig(t, testserver.TestServerOptions{Settle: time.Hour, DocumentSocket: true}, apitest.AnchorEventSpec)
			peer := rig.Peer(t)
			peer.Edit(t, func(tree *pmdoc.Node) error {
				parsed, err := pmdoc.Parse("Added by the browser.\n")
				if err != nil {
					return err
				}
				block := parsed.Children[0]
				block.SetID(added)
				block.Children[0].Marks = []pmdoc.Mark{{Type: string(create.kind), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{
					ID: pmdoc.Some(browserMarkID), By: pmdoc.Some("user:alice"),
				}}}}
				tree.Children = append(tree.Children, block)
				return nil
			})
			peer.Barrier(t)
			versions := latestDocumentVersion(t, rig)
			written := createWhileAPeerEdits(t, rig, world, peer, create.table, create.body,
				func(tree *pmdoc.Node) error { return apitest.DropPeerBlock(tree, "Added by") })

			if now := latestDocumentVersion(t, rig); now != versions {
				t.Fatalf("control: the create took the document from version %d to %d, want no new version", versions, now)
			}
			if row, holds := rowAnchor(t, rig.Database, create.table, written.ID); !holds || row.BlockID != nil || !row.Orphaned {
				t.Errorf("the %s row holds %s, want it orphaned and naming no block", create.table, row)
			}
			rig.RequireCleared(t, "after the create whose refresh cleared the block id", create.table, written.ID, added)
			requireAnswerCarriesTheRowsAnchor(t, rig.Database, "the 201 answer", create.table, written.ID, written.Anchor)
			requireEventCarriesTheRowsAnchor(t, rig.Database, create.event, anchoredEventWrite{table: create.table, id: written.ID})
			requireAppendedBefore(t, rig.Database, written.ID, create.event, create.refreshed)
			if create.kind == docs.MarkAsk {
				rig.RequireRefreshNamesItsOpenedEvent(t, written.ID)
			}
		})
	}

	t.Run("an ask whose block the peer deleted, closed before the block comes back", func(t *testing.T) {
		var deleted *pmdoc.Node
		rig, peer, held, written := createFromABrowserMark(t, docs.MarkAsk, "asks", map[string]any{"question": "Is beta right?", "anchor": anchor},
			func(tree *pmdoc.Node) error {
				index, block, err := apitest.PeerBlock(tree, "Alpha ")
				if err != nil {
					return err
				}
				deleted = block
				apitest.ReplaceChild(tree, index)
				return nil
			})

		var stored, latest int
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select (select (anchor->>'version')::int from asks where id = $1),
				(select max(number) from artifact_versions where artifact_id = $2)
		`, written.ID, rig.Spec).Scan(&stored, &latest); err != nil {
			t.Fatalf("read the ask's stored anchor version and the document's latest version: %v", err)
		}
		if stored != latest || written.Anchor == nil || written.Anchor.Version != latest {
			t.Errorf("the ask's row stores anchor version %d and the 201 answer carries %+v, want version %d, the one the create's snapshot wrote",
				stored, written.Anchor, latest)
		}
		if row, holds := rowAnchor(t, rig.Database, "asks", written.ID); !holds || row.BlockID != nil || !row.Orphaned {
			t.Errorf("the asks row holds %s, want it orphaned and naming no block", row)
		}
		rig.RequireCleared(t, "after the create whose refresh cleared the block id", "asks", written.ID, held)
		requireEventCarriesTheRowsAnchor(t, rig.Database, "ask.opened", anchoredEventWrite{table: "asks", id: written.ID})
		requireAppendedBefore(t, rig.Database, written.ID, "ask.opened", "ask.anchor_refreshed")
		rig.RequireRefreshNamesItsOpenedEvent(t, written.ID)
		if cleared := rig.ClearEvents(t, written.ID); !slices.Contains(cleared, held) {
			t.Errorf("the ask's events record the clears %v, want one of %q", cleared, held)
		}

		rig.Post(t, "resolve the ask", "/api/v1/asks/"+written.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})
		peer.Edit(t, func(tree *pmdoc.Node) error {
			index, intro, err := apitest.PeerBlock(tree, "Intro")
			if err != nil {
				return err
			}
			apitest.ReplaceChild(tree, index, intro, deleted)
			return nil
		})
		peer.Barrier(t)
		rig.SettlePeerUpdates(t)
		placed := rig.BlockID(t, "Alpha beta.")
		if row, holds := rowAnchor(t, rig.Database, "asks", written.ID); !holds || row.BlockID == nil || *row.BlockID != placed {
			t.Errorf("after the block came back and the settlement ran, the closed ask's row holds %s, want block_id %q, the block holding its mark",
				row, placed)
		}
	})
}
