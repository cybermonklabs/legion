//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const legStart = 50 * time.Millisecond

type crossProjectLegCase struct {
	database *store.Store
	embedder *apitest.CrossProjectEmbedder
	srv      *api.ServerForTest
	clock    *clocktest.Fake
	project  string
	source   string
	offered  string
}

func newCrossProjectLegCase(t *testing.T, project, other string) *crossProjectLegCase {
	t.Helper()
	embedder := apitest.NewCrossProjectEmbedder()
	for _, text := range apitest.CrossProjectQueryTexts() {
		embedder.Vectors[text] = apitest.QueryVector()
	}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	testserver.CrossProjectAsker(t, handler, database, embedder, project)
	apitest.CreateSuggestionProject(t, handler, other)
	owner := apitest.CreateSearchIssue(t, handler, other, "Backlog runbook", "What to do when the backlog grows.")
	offered := testserver.SeedAnsweredQuestion(t, handler, database, embedder, owner,
		"When the backlog grows, which store do we empty first?",
		"Empty the page store first; the index store costs more to rebuild.", 0.9, 2)
	apitest.ProcessAllPending(t, database, embedder)
	clock := clocktest.New(checkStart)
	srv := testserver.DirectServer(deps)
	api.ServerDepsForTest(srv).Clock = clock
	return &crossProjectLegCase{
		database: database, embedder: embedder, srv: srv, clock: clock, project: project, offered: offered,
		source: apitest.SeedRelatedTitles(t, database, project, []string{"Ledger close checklist"})[0],
	}
}

func (c *crossProjectLegCase) check(question bool) <-chan *displaymodel.Suggestions {
	fixture := testserver.CrossProjectInput(c.project)
	input := *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
		Project:  fixture.Project,
		Text:     fixture.Text,
		Title:    fixture.Title,
		Viewer:   fixture.Viewer,
		Question: question,
		Record:   true,
		Source: *searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{
			Kind: "issue", IssueKey: c.source, Actor: model.Actor{Kind: "user", ID: "alice"},
		}),
	})
	answered := make(chan *displaymodel.Suggestions, 1)
	go func() {
		answered <- api.ServerRelatedCheckForTest(c.srv, core.WithHeldViewerForTest(context.Background(), apitest.EveryProjectViewer), input)
	}()
	return answered
}

func (c *crossProjectLegCase) startLeg(t *testing.T) <-chan *displaymodel.Suggestions {
	t.Helper()
	called, release := c.embedder.Hold()
	testcleanup.Add(t, release)
	answered := c.check(true)
	testwait.Receive(t, "the check's call of the embedder", called)
	c.clock.Advance(legStart)
	release()
	return answered
}

type crossProjectLegGate struct {
	reached chan struct{}
	answer  chan error
}

func (c *crossProjectLegCase) gate(t *testing.T) *crossProjectLegGate {
	gate := &crossProjectLegGate{reached: make(chan struct{}, 1), answer: make(chan error, 1)}
	(*api.ServerBeforeCrossProjectReadForTest(c.srv)) = func(context.Context) error {
		gate.reached <- struct{}{}
		return <-gate.answer
	}
	testcleanup.Add(t, func() {
		select {
		case gate.answer <- errors.New("the case ended with the leg held"):
		default:
		}
	})
	return gate
}

type crossProjectLegRecord struct {
	ms      *int
	dropped *bool
	reason  *string
}

func (r crossProjectLegRecord) String() string {
	return fmt.Sprintf("cross_project_ms %s, cross_project_dropped %s, cross_project_drop_reason %s",
		nullOr(r.ms), nullOr(r.dropped), nullOr(r.reason))
}

func nullOr[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprint(*value)
}

func samePointee[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

func (c *crossProjectLegCase) requireLeg(t *testing.T, want crossProjectLegRecord) {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(), `
		select cross_project_ms, cross_project_dropped, cross_project_drop_reason
		  from related_checks where source_issue_key = $1`, c.source)
	if err != nil {
		t.Fatalf("read the check's related_checks row: %v", err)
	}
	defer rows.Close()
	var got []crossProjectLegRecord
	for rows.Next() {
		var row crossProjectLegRecord
		if err := rows.Scan(&row.ms, &row.dropped, &row.reason); err != nil {
			t.Fatalf("scan the check's related_checks row: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the check's related_checks row: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("the check of %s left %d related_checks rows (%v), want one", c.source, len(got), got)
	}
	if row := got[0]; !samePointee(row.ms, want.ms) || !samePointee(row.dropped, want.dropped) || !samePointee(row.reason, want.reason) {
		t.Fatalf("the check's related_checks row records %s, want %s", row, want)
	}
}

// The related-item check of a question records its cross-project leg in its related_checks row:
// the leg's own time from its start to its answer, or to the end of the check's wait for it,
// whether the check's answer carries nothing of it, and why. Each case's check runs on a fake
// clock the case moves, so each time is exact: a leg that answers 120 ms after it started is
// recorded at 120 ms and not dropped; a leg whose read fails 80 ms after it started at 80 ms,
// read_failed; a leg the grace ends while it reads, or while it still waits for a meaning-search
// slot, at the whole grace, grace_ended or slot_wait. A check whose write is not a question runs
// no leg, and a question's check whose meaning stage falls back to keywords waits for none, so
// each records null in all three.
//
// The leg starts once the embedding answers, legStart after the check's start, so a time read
// from the check's start would read legStart more. The leg's read is held where it holds its slot
// (server.BeforeCrossProjectReadForAPI) until the case lets it run on or fail. The leg that waits for
// a slot waits behind a later question that asked for a place before it, as one edit's later
// questions take places in the order they ask (TestRelatedLegQueuedBehindLaterQuestionsSaysItWaitedForASlot).
//
// The store's refusal of the leg's connection mark, no_connection, is no case here: both marks are
// taken on the one meaning context one after the other, and a refusal of the first ends the
// meaning stage before the leg's is asked for.
func TestADroppedCrossProjectLegIsRecordedWithItsReasonAndTime(t *testing.T) {
	t.Parallel()
	graceEnd := checkStart.Add(legStart + searchkit.CrossProjectGraceForTest)
	const answeredAfter, failedAfter = 120 * time.Millisecond, 80 * time.Millisecond

	t.Run("a leg that answers inside its grace", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGIN", "LEGINO")
		gate := c.gate(t)
		answered := c.startLeg(t)
		testwait.Receive(t, "the leg to come to its read", gate.reached)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", graceEnd)
		c.clock.Advance(answeredAfter)
		gate.answer <- nil
		suggestions := testwait.Receive(t, "the check's answer once its leg answered", answered)
		if ids := apitest.CrossProjectItemIDs(suggestions.OtherProjects); !slices.Equal(ids, []string{c.offered}) {
			t.Fatalf("the check offered %v of the other project, want %s, what its leg answered", ids, c.offered)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(answeredAfter.Milliseconds())), dropped: new(false)})
	})

	t.Run("a leg whose read fails", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGFAIL", "LEGFAILO")
		gate := c.gate(t)
		answered := c.startLeg(t)
		testwait.Receive(t, "the leg to come to its read", gate.reached)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", graceEnd)
		c.clock.Advance(failedAfter)
		gate.answer <- errors.New("the other projects' read failed")
		suggestions := testwait.Receive(t, "the check's answer once its leg failed", answered)
		if suggestions.Search != searchkit.RelatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(failedAfter.Milliseconds())), dropped: new(true), reason: new("read_failed")})
	})

	t.Run("a leg its grace ends while it reads", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGCUT", "LEGCUTO")
		gate := c.gate(t)
		answered := c.startLeg(t)
		testwait.Receive(t, "the leg to come to its read", gate.reached)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", graceEnd)
		c.clock.Set(graceEnd)
		suggestions := testwait.Receive(t, "the check's answer once its clock reached the grace", answered)
		if suggestions.Search != searchkit.RelatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(searchkit.CrossProjectGraceForTest.Milliseconds())), dropped: new(true), reason: new("grace_ended")})
	})

	t.Run("a leg its grace ends while it waits for a slot", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGSLOT", "LEGSLOTO")
		if fill := searchkit.ServerMeaningVectorsFillOnForTest(c.srv.Server, t.Context(), c.database.Pool); fill != core.FillDone {
			t.Fatalf("the fill of meaning_vectors reads %v, want done: the check below counts one read of its clock for this state", fill)
		}
		var reads atomic.Int64
		api.ServerDepsForTest(c.srv).Clock = clocktest.WithNow(c.clock, func() time.Time {
			at := c.clock.Now()
			reads.Add(1)
			return at
		})
		places := core.MeaningSlotsRelatedWorkOfForTest(api.ServerMeaningSearchSlotsForTest(c.srv))
		if err := places.Acquire(t.Context(), 2); err != nil {
			t.Fatalf("hold two internal places for the earlier questions: %v", err)
		}
		called, release := c.embedder.Hold()
		testcleanup.Add(t, release)
		answered := c.check(true)
		testwait.Receive(t, "the check's call of the embedder, in the last internal place", called)
		testwait.Until(t, "the keyword stage's answer, the check's fourth read of its clock after its start, its stages' start and its meaning stage's read of the fill", func() (int64, bool) {
			read := reads.Load()
			return read, read >= 4
		})
		later := make(chan error, 1)
		go func() { later <- places.Acquire(t.Context(), 1) }()
		apitest.WaitUntil(t, "the later question to wait for a place", func() bool { return placeIsQueued(places) })
		release()
		if err := testwait.Receive(t, "the later question's place, once the stage gave its own back", later); err != nil {
			t.Fatalf("the later question took no place once the stage answered: %v", err)
		}
		apitest.WaitUntil(t, "the leg to wait for a place", func() bool { return placeIsQueued(places) })
		slotGrace := checkStart.Add(searchkit.CrossProjectGraceForTest)
		c.clock.AwaitArmedAt(t, "the check's grace for its leg", slotGrace)
		c.clock.Set(slotGrace)
		suggestions := testwait.Receive(t, "the check's answer once its clock reached the grace", answered)
		places.Release(3)
		if suggestions.Search != searchkit.RelatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{ms: new(int(searchkit.CrossProjectGraceForTest.Milliseconds())), dropped: new(true), reason: new("slot_wait")})
	})

	t.Run("a question's check whose meaning stage falls back to keywords", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGBACK", "LEGBACKO")
		api.ServerDepsForTest(c.srv).Embedder = shortQueryEmbedder{Embedder: api.ServerDepsForTest(c.srv).Embedder}
		suggestions := testwait.Receive(t, "the check's answer", c.check(true))
		if suggestions.Search != searchkit.RelatedKeywordsOnly || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by keywords alone with nothing of the other project", suggestions)
		}
		if rows := readRelatedCheckRows(t, c.database, "source_issue_key = $1", c.source); len(rows) != 1 ||
			rows[0].Reason == nil || *rows[0].Reason != searchkit.RelatedReasonMeaningFailed {
			t.Fatalf("related_checks = %+v, want one row whose reason is %s", rows, searchkit.RelatedReasonMeaningFailed)
		}
		c.requireLeg(t, crossProjectLegRecord{})
	})

	t.Run("a write that is not a question", func(t *testing.T) {
		t.Parallel()
		c := newCrossProjectLegCase(t, "LEGNONE", "LEGNONEO")
		suggestions := testwait.Receive(t, "the check's answer", c.check(false))
		if suggestions.Search != searchkit.RelatedMeaningAndKeywords || len(suggestions.OtherProjects) != 0 {
			t.Fatalf("suggestions = %+v, want a search by meaning and keywords with nothing of the other project", suggestions)
		}
		c.requireLeg(t, crossProjectLegRecord{})
	})
}

type shortQueryEmbedder struct{ embed.Embedder }

func (e shortQueryEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if inputType != embed.InputQuery {
		return e.Embedder.Embed(ctx, texts, inputType)
	}
	vectors := make([][]float32, len(texts))
	for index := range texts {
		vectors[index] = []float32{1, 0, 0}
	}
	return vectors, nil
}
