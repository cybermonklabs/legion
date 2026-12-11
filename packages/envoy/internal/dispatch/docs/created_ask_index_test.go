package docs

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Only ReadAskOpening's newly minted ids have known initial state. An unregistered id, even one
// with no stored row, and an ask that already exists must keep both reads. The opening itself
// reads the fleet before the measured planning, as a create reads it before its owner lock.
func TestOnlyACreatedAsksMintedIDSkipsItsPriorIndexReads(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"created", "unregistered", "stored"} {
		t.Run(state, func(t *testing.T) {
			service, _ := newTestService(t)
			ctx := t.Context()
			trace := &storetest.StatementRecorder{}
			pool := storetest.Traced(t, service.store.Pool, trace, nil)
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			at, err := ledger.Now(joined)
			if err != nil {
				t.Fatal(err)
			}
			id := uuid.NewString()
			switch state {
			case "created":
				opening, err := ledger.ReadAskOpening(joined, mustPrepareSeed(t, ":::ask{#q1}\nWhich owner?\n:::\n"))
				if err != nil {
					t.Fatal(err)
				}
				id = opening.ids[0]
			case "stored":
				if _, err := tx.Exec(ctx, `
					insert into asks (id, issue_key, author, question)
					values ($1::uuid, 'DOC-1', '{"kind":"user","id":"alice"}', 'Which owner?')
				`, id); err != nil {
					t.Fatal(err)
				}
			}
			ask := model.Ask{ID: id, Author: model.Actor{Kind: "user", ID: "alice"}, Question: "Which owner?"}
			reader := refs.NewReader(joined, tx, ask.Author, "ask", id, testOrigins)
			before := len(trace.Statements())
			if _, _, err := planAskReferences(joined, tx, reader, id, ask.Question); err != nil {
				t.Fatal(err)
			}
			parts, _, err := planAskPartIndex(joined, tx, reader, ask, at)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, held := parts.Block("b1"); !held {
				t.Fatal("the first question has no b1; the initial part counter must be 1")
			}
			statements := trace.Statements()[before:]
			for _, fragment := range []string{
				"select to_kind, to_id from refs where from_kind = $1",
				"from asks i left join ask_block_state s",
			} {
				sent := slices.ContainsFunc(statements, func(sql string) bool {
					return strings.Contains(oneLineSQL(sql), fragment)
				})
				if want := state != "created"; sent != want {
					t.Errorf("%s read %q sent = %t, want %t\n%s", state, fragment, sent, want, strings.Join(statements, "\n"))
				}
			}
		})
	}
}

// Two plans of one newly minted ask must read the first plan's records. Retaining the unchanged
// question keeps b1; the new option takes b2, and the reference plan remembers the first target.
func TestACreatedAsksSecondPlanKeepsTheFirstPlansState(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	opening, err := ledger.ReadAskOpening(joined, mustPrepareSeed(t, ":::ask{#q1}\nWhich owner?\n:::\n"))
	if err != nil {
		t.Fatal(err)
	}
	id := opening.ids[0]
	at, err := ledger.Now(joined)
	if err != nil {
		t.Fatal(err)
	}
	ask := model.Ask{ID: id, Author: model.Actor{Kind: "user", ID: "alice"}, Question: "Which owner?"}
	reader := refs.NewReader(joined, tx, ask.Author, "ask", id, testOrigins)
	first, _, err := planAskPartIndex(joined, tx, reader, ask, at)
	if err != nil {
		t.Fatal(err)
	}
	ask.Options = []model.AskOption{{Label: "Alice"}}
	second, prior, err := planAskPartIndex(joined, tx, reader, ask, at)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(prior, first.Held()) {
		t.Fatal("the second part plan did not read the first plan's state")
	}
	for _, block := range []string{"b1", "b2"} {
		if _, _, held := second.Block(block); !held {
			t.Errorf("the second plan has no %s; want the kept question and the new option", block)
		}
	}
	if _, err := planReplacement(joined, tx, "ask", id, []text.Ref{{Kind: "issue", IssueKey: "DOC-1", ID: "DOC-1"}}, nil); err != nil {
		t.Fatal(err)
	}
	replacement, err := planReplacement(joined, tx, "ask", id, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(replacement.Changed(), []refs.Target{{Kind: "issue", ID: "DOC-1"}}) {
		t.Fatalf("the second reference plan changed %v, want the first plan's DOC-1 reference removed", replacement.Changed())
	}
}

func TestACreatedSpecsDeferredIndexReusesItsPreLockFleetRead(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.blockIndexBound = 1
	registerProcessOwingExcerptsByRow(t, service.store)
	trace := &storetest.StatementRecorder{}
	pool := storetest.Traced(t, service.store.Pool, trace, nil)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	prepared := mustPrepareSeed(t, "First paragraph.\n\nSecond paragraph.\n")
	before := len(trace.Statements())
	if _, err := ledger.ReadAskOpening(joined, prepared); err != nil {
		t.Fatal(err)
	}
	fleetReads := func(statements []string) int {
		count := 0
		for _, sql := range statements {
			if strings.Contains(oneLineSQL(sql), "from server_processes") {
				count++
			}
		}
		return count
	}
	if count := fleetReads(trace.Statements()[before:]); count != 1 || !ledger.excerptFleetRead || !ledger.excerptsByRow {
		t.Fatalf("pre-lock fleet reads = %d, cached=%t by-row=%t; want one read and the older process's rule", count, ledger.excerptFleetRead, ledger.excerptsByRow)
	}
	id := uuid.NewString()
	ledger.RegisterPendingArtifact(id, refs.DocumentAddress{RefKey: "DOC-1/new", IssueKey: "DOC-1", Project: "DOC"})
	markdown, err := service.SeedText(joined, id, prepared, model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	version, err := ledger.QueueVersion(joined, id, markdown, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	before = len(trace.Statements())
	if _, _, err := ledger.IndexCreatedSpec(joined, id, version, markdown, nil); err != nil {
		t.Fatal(err)
	}
	if count := fleetReads(trace.Statements()[before:]); count != 0 {
		t.Fatalf("the deferred create index read the fleet %d more times, want its pre-lock reading reused", count)
	}
}
