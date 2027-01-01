//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refsindex"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPreventedByAppendedWhileItsCheckIsMarkedGoneIsNotLeftStanding(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPremortemRig(t)
	ctx := context.Background()
	premortem := rig.Invoke(rig.Spec, graphstore.LensKindPreMortem, "alice", nil)
	written := rig.Post("/risks", map[string]any{
		"lens": premortem.Address, "heading": "A job runs twice.", "early_warning": "Two drainers.", "prevention": "One drainer.",
	}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("write the risk: status=%d body=%s", written.Code, written.Body.String())
	}
	risk := apitest.DecodeBody[issues.RiskWrittenForTest](t, written)

	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index pass: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	owner := events.OwnerRows{}
	owner.Add(rig.OtherIssue, "")
	if err := events.LockOwnerRows(ctx, tx, owner); err != nil {
		t.Fatalf("take the owner lock of the check's document: %v", err)
	}
	const kept = "A paragraph the next version keeps."
	_, won, stated, err := refsindex.IndexBlocks(ctx, tx, versions.HeadForm, rig.OtherIssueDocumentID, 2, time.Now().UTC(), kept+"\n",
		[]pmdoc.BlockOffset{{ID: "kept", Type: "paragraph", From: 0, To: len(kept)}}, nil, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		t.Fatalf("index version 2 of the check's document: %v", err)
	}
	if !won {
		t.Fatal("the index of version 2 lost the revision fence, so it marked nothing gone")
	}
	if err := graphstore.Caused(ctx, tx, stated, graphstore.NoEvent); err != nil {
		t.Fatalf("append what version 2 stated: %v", err)
	}
	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, refs.BlockNodeKind, rig.OtherIssueCheckNode); err != nil || !held || node.State != graphstore.StateGone {
		t.Fatalf("inside the pass the check %s reads %+v (held %t, %v), want it gone", rig.OtherIssueCheckNode, node, held, err)
	}

	var pass uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pass); err != nil {
		t.Fatalf("read the index pass's backend: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- rig.Post(apitest.NodePath(risk.Address, "pointers"), map[string]any{
			"kind": graphstore.TuplePreventedBy, "action": "append", "to": rig.OtherIssueCheck,
		}, "alice")
	}()
	var appended *httptest.ResponseRecorder
	apitest.WaitUntil(t, "the append to "+rig.OtherIssueCheck+" waiting on the index pass, or answering", func() bool {
		select {
		case appended = <-answered:
			return true
		default:
		}
		var waiting bool
		if err := rig.Database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))
		`, int64(pass)).Scan(&waiting); err != nil {
			t.Fatalf("read what waits on the index pass: %v", err)
		}
		return waiting
	})
	if appended != nil {
		t.Errorf("the append to %s answered %d %s while the index pass marking it gone was still open, want it held at the owner lock of the check's document",
			rig.OtherIssueCheck, appended.Code, appended.Body.String())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index pass: %v", err)
	}
	if appended == nil {
		appended = testwait.Receive(t, "the append to "+rig.OtherIssueCheck+" to answer after the index pass's commit", answered)
	}

	if node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, rig.Database.Pool, refs.BlockNodeKind, rig.OtherIssueCheckNode); err != nil || !held || node.State != graphstore.StateGone {
		t.Fatalf("after the pass committed the check %s reads %+v (held %t, %v), want it gone", rig.OtherIssueCheckNode, node, held, err)
	}
	if held := rig.Current(graphstore.KindRisk, risk.ID, graphstore.TuplePreventedBy); len(held) != 0 {
		t.Errorf("after the index pass marked %s gone, the risk %s is prevented by %v, a check no version holds "+
			"(the append answered %d)", rig.OtherIssueCheck, risk.Address, held, appended.Code)
	}
	apitest.RequireRefusedNaming(t, "the append to "+rig.OtherIssueCheck+", a check the index pass marked gone", appended,
		http.StatusNotFound, "NOT_FOUND", rig.OtherIssueCheck, rig.Issue)
}
