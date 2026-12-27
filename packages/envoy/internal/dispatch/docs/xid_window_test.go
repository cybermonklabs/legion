//go:build !race

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // The xid tracer measures settlement alone in the process.
func TestXidWindowSettlementVersionWrite(t *testing.T) {
	checkXidWindowSettlementVersionWrite(t, false)
}

//nolint:paralleltest // The xid tracer measures settlement alone in the process.
func TestXidWindowClosedIssueSettlementVersionWrite(t *testing.T) {
	checkXidWindowSettlementVersionWrite(t, true)
}

func checkXidWindowSettlementVersionWrite(t *testing.T, closed bool) {
	t.Helper()
	ctx := t.Context()
	tracer := xidwindowtest.NewXidTracer()
	database := storetest.TracedStore(t, storetest.Open(t), tracer)
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down document service: %v", err)
		}
	})

	const anchoredAsks = 20
	const oldText, newText = "Revision token r0", "Revision token r1"
	spec, quotes := xidwindowtest.XidSpec("DOC", 1)
	stride := len(quotes) / 24
	if len(spec) < 40000 || stride == 0 {
		t.Fatalf("UNKNOWN: the representative document has %d bytes and %d quotes", len(spec), len(quotes))
	}
	artifact := createDocument(t, database, "# First")
	seedServiceText(t, service, artifact, spec)
	anchorQuotes := make([]string, 0, anchoredAsks)
	for index := range anchoredAsks {
		quote := quotes[index*stride]
		seedAnchoredAsk(t, service, artifact, fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1), quote, quote)
		anchorQuotes = append(anchorQuotes, quote)
	}
	settleCurrentGeneration(t, service, artifact)
	before, markdown, _ := latestDocumentVersion(t, database, artifact)
	if !strings.Contains(markdown, oldText) || strings.Contains(markdown, newText) {
		t.Fatalf("UNKNOWN: seed version %d does not contain just the original revision token", before)
	}
	if owed, err := settlementPending(ctx, database.Pool, artifact); err != nil || owed {
		t.Fatalf("UNKNOWN: the seed still owes a settlement: owed=%t error=%v", owed, err)
	}
	approval := openStoredApprovalAsk(t, database, artifact, before)

	editor := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifact, 1, editor, replaceRun(oldText, newText))
	generation := roomGeneration(t, service, artifact)
	if owed, actor, err := readOwedSettlement(ctx, database.Pool, artifact); err != nil || !owed || actor == nil || !actor.SameAs(editor) {
		t.Fatalf("UNKNOWN: the durable browser edit owes settlement=%t as %+v, error=%v, want %s", owed, actor, err, editor.ID)
	}
	if closed {
		if _, err := database.Pool.Exec(ctx, `
			insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
			values ($1, $2::integer - 1, $2, '["alice@example.com"]', null, null)
			on conflict (artifact_id) do update set from_version = excluded.from_version, to_version = excluded.to_version,
				editors = excluded.editors, last_editor = null, due_at = null
		`, artifact, before); err != nil {
			t.Fatalf("hold the edit notice for the current version: %v", err)
		}
		if result, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-1'`); err != nil || result.RowsAffected() != 1 {
			t.Fatalf("close DOC-1 in the database with the room still resident: %v, %v", result, err)
		}
		if notices := editNoticeRows(t, database, artifact, true); notices != 1 {
			t.Fatalf("held edit notices = %d, want one for closed settlement to remove", notices)
		}
	}
	lastEvent := latestEventID(t, database)

	var outcome settleOutcome
	report := tracer.Measure(t, database.Pool, func() {
		outcome = service.settleRoomWithin(xidwindowtest.MarkXid(ctx), artifact, generation, false)
	})
	if outcome.err != nil || outcome.next != settleEnded {
		t.Fatalf("settlement returned %+v", outcome)
	}
	after, markdown, authors := latestDocumentVersion(t, database, artifact)
	if after != before+1 || !strings.Contains(markdown, newText) || strings.Contains(markdown, oldText) {
		t.Fatalf("settlement left version %d, want version %d holding %q in place of %q", after, before+1, newText, oldText)
	}
	if !slices.ContainsFunc(authors, editor.SameAs) {
		t.Errorf("version %d authors = %+v, want credit for %s", after, authors, editor.ID)
	}
	if owed, err := settlementPending(ctx, database.Pool, artifact); err != nil || owed {
		t.Errorf("settlement left owed=%t, error=%v, want no pending settlement", owed, err)
	}
	var anchors int
	if err := database.Pool.QueryRow(ctx, `
		select count(distinct anchor->>'quote') from asks
		where issue_key = 'DOC-1' and state = 'open' and anchor->>'artifact_id' = $1
		  and anchor->>'mark_id' = id::text and not coalesce((anchor->>'orphaned')::boolean, false)
		  and anchor->>'quote' = any($2::text[])
	`, artifact, anchorQuotes).Scan(&anchors); err != nil || anchors != anchoredAsks {
		t.Errorf("settlement kept %d open anchors with their original quotes, error=%v, want %d", anchors, err, anchoredAsks)
	}
	requireXidSettlementEvents(t, database, artifact, approval, before, after, lastEvent, editor, closed)

	kept := keptClosedEditSource(t, service, artifact)
	if closed {
		if kept == nil || !kept.SameAs(editor) {
			t.Errorf("closed settlement kept edit source %+v, want %s", kept, editor.ID)
		}
		if notices := editNoticeRows(t, database, artifact, false); notices != 0 {
			t.Errorf("closed settlement left %d edit notices, want none", notices)
		}
	} else {
		if kept != nil {
			t.Errorf("open settlement kept closed edit source %+v, want none", kept)
		}
		if notice, named := readEditNotice(t, service, artifact); !named || notice.to != after || !notice.lastEditor.SameAs(editor) {
			t.Errorf("open settlement left edit notice %+v, want version %d and editor %s", notice, after, editor.ID)
		}
	}

	if len(report.Windows) != 1 {
		t.Fatalf("UNKNOWN: settlement produced %d xid windows, want one: %v", len(report.Windows), report.Err())
	}
	window := report.Windows[0]
	statements := window.Statements
	if len(statements) < 2 {
		t.Fatalf("UNKNOWN: no settlement event batch and COMMIT in %s", window.Detail())
	}
	batch := strings.ToLower(strings.TrimSpace(statements[len(statements)-2].SQL))
	end := strings.ToLower(strings.TrimSpace(statements[len(statements)-1].SQL))
	batchEndsInSeal := strings.HasSuffix(batch, "select public.graph_tx_seal()")
	if len(statements) >= 3 && end == "commit" && !strings.Contains(batch, "insert into events") && batchEndsInSeal {
		previous := strings.ToLower(statements[len(statements)-3].SQL)
		if strings.Contains(previous, "insert into events") && !strings.Contains(previous, "select public.graph_tx_seal()") {
			t.Errorf("event batch lacked the seal and a separate graph tail ran before COMMIT: %s", window.Detail())
		}
	}
	if !strings.Contains(batch, "insert into events") || !batchEndsInSeal || end != "commit" {
		t.Errorf("settlement event batch was not the last write with the graph seal immediately before COMMIT: %s", window.Detail())
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidBatchedWindow)
	t.Logf("closed=%t wrote version %d from %d with %s on a %d-byte document with %d anchored asks\n%s",
		closed, after, before, editor.ID, len(spec), anchors, window.Detail())
}

func requireXidSettlementEvents(t *testing.T, database *store.Store, artifact, approval string, before, after int, lastEvent int64, editor model.Actor, closed bool) {
	t.Helper()
	wantTypes := []string{"ask.edited", "artifact.version"}
	wantApprovalVersion := after
	if closed {
		wantTypes = []string{"artifact.version"}
		wantApprovalVersion = before
	}
	appended := eventsAfter(t, database, lastEvent)
	var types []string
	for _, event := range appended {
		types = append(types, event.kind)
		if !event.actor.SameAs(editor) || closed && event.notify {
			t.Errorf("closed=%t settlement appended %s as %+v with notify=%t, want %s and no notification if closed",
				closed, event.kind, event.actor, event.notify, editor.ID)
		}
	}
	if !slices.Equal(types, wantTypes) {
		t.Errorf("closed=%t settlement appended %v, want %v", closed, types, wantTypes)
	}
	if actor := versionEventActor(t, database, artifact, after); !actor.SameAs(editor) {
		t.Errorf("artifact.version for %s version %d names %+v, want %s", artifact, after, actor, editor.ID)
	}
	if !closed && (len(appended) == 0 || appended[0].id != approval) {
		t.Errorf("open settlement appended %+v, want an ask.edited for approval %s before artifact.version", appended, approval)
	}
	var approvalVersion, requestedVersion int
	if err := database.Pool.QueryRow(t.Context(), `
		select (approval->'documents'->0->>'version')::int, (approval->'documents'->0->>'requested_version')::int
		from asks where id = $1 and state = 'open'
	`, approval).Scan(&approvalVersion, &requestedVersion); err != nil {
		t.Fatalf("read open approval %s: %v", approval, err)
	}
	if approvalVersion != wantApprovalVersion || requestedVersion != before {
		t.Errorf("closed=%t approval names version %d and requested version %d, want %d and %d",
			closed, approvalVersion, requestedVersion, wantApprovalVersion, before)
	}
}
