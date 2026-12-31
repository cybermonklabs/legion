package docs

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type scopeRig struct {
	t        *testing.T
	database *store.Store
	service  *Service
	tracer   *statementTracer
	registry *metrics.Registry
	spec     string
	version  int
}

func (t *statementTracer) since(mark int) []tracedTrip {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.trips[mark:])
}

func specWith(ids ...string) string {
	var markdown strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&markdown, ":::ask{#%s urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\n", id)
	}
	return markdown.String() + "The end.\n"
}

func newScopeRig(t *testing.T, ids ...string) (*scopeRig, map[string]string) {
	t.Helper()
	database := storetest.Open(t)
	seedBlockIndexProject(t, database)
	rig := &scopeRig{t: t, database: database, tracer: &statementTracer{}, registry: metrics.New(), version: 1}
	rig.service = New(Deps{
		Store: storetest.TracedStore(t, database, rig.tracer), Events: events.NewBroker(), Origins: testOrigins,
		Settle: time.Hour, Metrics: rig.registry,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, rig.service)
		_ = rig.service.Shutdown(testwait.Context(t))
	})
	rig.spec = createRawSpec(t, database, specWith(ids...))
	asks := map[string]string{}
	for _, id := range ids {
		asks[id] = settleQuestion(t, database, rig.spec, id, "Ship it?")
	}
	rig.takeMark()
	return rig, asks
}

func (r *scopeRig) writeVersion(markdown string) {
	r.t.Helper()
	r.version++
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, created_at, authors)
		values ($1, $2, $3, $4, '[{"kind":"user","id":"alice"}]')
	`, r.spec, r.version, markdown, refsGrammarWritten); err != nil {
		r.t.Fatalf("write version %d of the spec: %v", r.version, err)
	}
}

func (r *scopeRig) comment(body string) string {
	r.t.Helper()
	id := createRawComment(r.t, r.database, body)
	r.indexItem("comment", id)
	return id
}

func (r *scopeRig) indexItem(kind, id string) {
	r.t.Helper()
	ctx := context.Background()
	owed := refs.Owed{Queue: refs.RefsGrammarOwed, Kind: kind, ID: id}
	if err := r.database.Pool.QueryRow(ctx, `select enqueued_at from refs_grammar_owed where kind = $1 and id = $2::uuid`,
		kind, id).Scan(&owed.EnqueuedAt); err != nil {
		r.t.Fatalf("read the mark of %s %s: %v", kind, id, err)
	}
	if indexed, err := r.service.reindexOwed(ctx, owed); err != nil || !indexed {
		r.t.Fatalf("index %s %s as its writer does = %v, %v", kind, id, indexed, err)
	}
}

func (r *scopeRig) mark() (refs.Owed, bool) {
	r.t.Helper()
	owed, err := refs.ListOwed(context.Background(), r.database.Pool, refs.RefsGrammarOwed, 100)
	if err != nil {
		r.t.Fatalf("list the owed texts: %v", err)
	}
	for _, source := range owed {
		if source.Kind == "scope" && source.ID == r.spec {
			return source, true
		}
	}
	return refs.Owed{}, false
}

func (r *scopeRig) takeMark() []string {
	r.t.Helper()
	source, owed := r.mark()
	if !owed {
		r.t.Fatal("the spec's scope is not owed, want a mark to take")
	}
	since := r.tracer.mark()
	if settled, err := r.service.reindexOwedText(context.Background(), source); err != nil || !settled {
		r.t.Fatalf("take the mark of the scope = %v, %v, want it settled", settled, err)
	}
	var sent []string
	for _, trip := range r.tracer.since(since) {
		for _, statement := range trip.statements {
			sent = append(sent, statement.sql)
		}
	}
	return sent
}

func (r *scopeRig) owe(kind string, ids ...string) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(), `
		insert into refs_grammar_owed (kind, id) select $1, unnest($2::uuid[]) on conflict (kind, id) do nothing`, kind, ids); err != nil {
		r.t.Fatalf("owe %s %v: %v", kind, ids, err)
	}
}

func (r *scopeRig) takeEveryMark() {
	r.t.Helper()
	ctx := context.Background()
	owed, err := refs.ListOwed(ctx, r.database.Pool, refs.RefsGrammarOwed, 100)
	if err != nil {
		r.t.Fatalf("list the owed texts: %v", err)
	}
	for _, source := range owed {
		if _, err := r.service.reindexOwedText(ctx, source); err != nil {
			r.t.Fatalf("take the mark of %s %s: %v", source.Kind, source.ID, err)
		}
	}
}

func (r *scopeRig) takeMarkAsTheReleaseBefore() {
	r.t.Helper()
	ctx := context.Background()
	source, owed := r.mark()
	if !owed {
		r.t.Fatal("the spec's scope is not owed, want a mark for the release before to take")
	}
	counters := r.service.scopes
	r.service.scopes = scopeMetrics{}
	defer func() { r.service.scopes = counters }()
	overtaken, err := r.service.reindexScope(ctx, r.spec, refs.ScopeChange{WholeBecause: "the release before always does"})
	if err != nil || overtaken {
		r.t.Fatalf("index the scope as the release before = %v, %v", overtaken, err)
	}
	if settled, err := refs.SettleOwed(ctx, r.database.Pool, source); err != nil || !settled {
		r.t.Fatalf("settle the mark as the release before = %v, %v", settled, err)
	}
}

func (r *scopeRig) asksNamedBy(comment string) []string {
	r.t.Helper()
	var asks []string
	for _, ref := range refsFrom(r.t, r.database, "comment", comment) {
		if ref.ToKind == "ask" {
			asks = append(asks, ref.ToID)
		}
	}
	return asks
}

func (r *scopeRig) wantAsk(comment, ask, why string) {
	r.t.Helper()
	if asks := r.asksNamedBy(comment); len(asks) != 1 || asks[0] != ask {
		r.t.Fatalf("%s: the comment names asks %v, want %s alone", why, asks, ask)
	}
}

func (r *scopeRig) wantNoAsk(comment, why string) {
	r.t.Helper()
	if asks := r.asksNamedBy(comment); len(asks) != 0 {
		r.t.Fatalf("%s: the comment names asks %v, want none", why, asks)
	}
}

type scopeCounts struct{ unchanged, changed, whole, sources int }

func (r *scopeRig) wantCounted(want scopeCounts) {
	r.t.Helper()
	text := string(r.registry.Text(scopePassesCounter, scopeSourcesCounter))
	const firstSettlement = 1
	for _, line := range []string{
		fmt.Sprintf(`%s{outcome="unchanged"} %d`, scopePassesCounter, want.unchanged),
		fmt.Sprintf(`%s{outcome="changed"} %d`, scopePassesCounter, want.changed),
		fmt.Sprintf(`%s{outcome="whole"} %d`, scopePassesCounter, want.whole+firstSettlement),
		fmt.Sprintf(`%s %d`, scopeSourcesCounter, want.sources),
	} {
		if !strings.Contains(text, line+"\n") {
			r.t.Fatalf("the counters read\n%s\nwant the line %s", text, line)
		}
	}
}

func sourceStatements(statements []string) []string {
	var found []string
	for _, statement := range statements {
		if strings.Contains(statement, "advisory") || strings.Contains(statement, "comments") || strings.Contains(statement, "messages") {
			found = append(found, statement)
		}
	}
	return found
}

func TestAVersionWithTheSameQuestionsReadsAndLocksNothingOfItsScope(t *testing.T) {
	t.Parallel()
	rig, asks := newScopeRig(t, "q1", "q2")
	comment := rig.comment("Answered by #q1, see #18671.")
	for n := range 20 {
		rig.comment(fmt.Sprintf("See #%d and #q2.", 18000+n))
	}

	rig.writeVersion(specWith("q1", "q2") + "\nOne more line.\n")
	sent := rig.takeMark()

	if touched := sourceStatements(sent); len(touched) != 0 {
		t.Fatalf("the worker sent %d statements for sources of a scope whose questions stayed, want none; the first:\n%s", len(touched), touched[0])
	}
	if len(sent) > 4 {
		t.Fatalf("the worker sent %d statements for a scope whose questions stayed, want at most 4:\n%s", len(sent), strings.Join(sent, "\n---\n"))
	}
	rig.wantAsk(comment, asks["q1"], "after a version with the same questions")
	rig.wantCounted(scopeCounts{unchanged: 1})
}

func TestARenamedQuestionIndexesOnlyTheCommentsThatNameIt(t *testing.T) {
	t.Parallel()
	rig, asks := newScopeRig(t, "q1", "q2")
	old := rig.comment("Answered by #q2.")
	next := rig.comment("Answered by #q3.")
	kept := rig.comment("Answered by #q1.")
	number := rig.comment("Merged as #18671.")
	rig.wantAsk(old, asks["q2"], "before the rename")
	rig.wantNoAsk(next, "before the rename")

	rig.writeVersion(specWith("q1", "q3"))
	renamed := settleQuestion(t, rig.database, rig.spec, "q3", "Ship it?")
	rig.takeMark()

	rig.wantNoAsk(old, "after the rename")
	rig.wantAsk(next, renamed, "after the rename")
	rig.wantAsk(kept, asks["q1"], "after the rename")
	rig.wantNoAsk(number, "after the rename")
	rig.wantCounted(scopeCounts{changed: 1, sources: 2})
}

func TestAChangeInTheFirstOfThreeVersionsReachesItsComment(t *testing.T) {
	t.Parallel()
	rig, _ := newScopeRig(t, "q1")
	comment := rig.comment("Answered by #q2.")

	rig.writeVersion(specWith("q1", "q2"))
	ask := settleQuestion(t, rig.database, rig.spec, "q2", "Ship it?")
	rig.writeVersion(specWith("q1", "q2") + "\nOne more line.\n")
	rig.writeVersion(specWith("q1", "q2") + "\nTwo more lines.\n")
	rig.takeMark()

	rig.wantAsk(comment, ask, "after three versions")
	rig.wantCounted(scopeCounts{changed: 1, sources: 1})
}

func TestAQuestionThatLeftAndCameBackReachesACommentWrittenBetween(t *testing.T) {
	t.Parallel()
	for _, between := range []struct {
		name string
		step func(*scopeRig)
	}{
		{"before one take of the mark", func(*scopeRig) {}},
		{"with a take by the release before", (*scopeRig).takeMarkAsTheReleaseBefore},
	} {
		t.Run(between.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newScopeRig(t, "q1", "q2")
			rig.writeVersion(specWith("q1"))
			comment := rig.comment("Answered by #q2.")
			rig.wantNoAsk(comment, "while the spec lacks the question")
			between.step(rig)

			rig.writeVersion(specWith("q1", "q2"))
			rig.takeMark()

			rig.wantAsk(comment, asks["q2"], "once the question is back")
			rig.wantCounted(scopeCounts{changed: 1, sources: 1})
		})
	}
}

func TestAQuestionThatCameAndLeftIsNoLongerNamed(t *testing.T) {
	t.Parallel()
	rig, _ := newScopeRig(t, "q1")
	rig.writeVersion(specWith("q1", "q2"))
	ask := settleQuestion(t, rig.database, rig.spec, "q2", "Ship it?")
	comment := rig.comment("Answered by #q2.")
	rig.wantAsk(comment, ask, "while the spec holds the question")

	rig.writeVersion(specWith("q1"))
	rig.takeMark()

	rig.wantNoAsk(comment, "once the question is gone")
}

func TestAQuestionThatLeftAfterItsAskCameIsNoLongerNamed(t *testing.T) {
	t.Parallel()
	for _, later := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d versions later", later), func(t *testing.T) {
			t.Parallel()
			rig, _ := newScopeRig(t, "q1")
			rig.writeVersion(specWith("q1", "q2"))
			rig.takeMark()
			ask := settleQuestion(t, rig.database, rig.spec, "q2", "Ship it?")
			comment := rig.comment("Answered by #q2.")
			rig.wantAsk(comment, ask, "while the spec holds the question")

			for n := range later {
				rig.writeVersion(specWith("q1") + strings.Repeat("\nOne more line.\n", n))
			}
			rig.takeMark()

			rig.wantNoAsk(comment, "once the question is gone")
		})
	}
}

// TestAThreadOfAMovedAskIsReadInItsNewScope moves an ask of another document into the spec, as
// issueRestore.moveRows does. Its thread names a question of each document. Where the spec holds a copy
// of the ask, the ask's name leads to it before and after, so no question of the spec changes.
func TestAThreadOfAMovedAskIsReadInItsNewScope(t *testing.T) {
	t.Parallel()
	for _, copied := range []bool{false, true} {
		t.Run(fmt.Sprintf("copied %t", copied), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, asks := newScopeRig(t, "q1")
			notes := createOwedDocument(t, rig.database, rig.service, "CORE-1", "", "notes", specWith("moved", "q9"), "")
			moved := settleQuestion(t, rig.database, notes, "moved", "Ship it?")
			other := settleQuestion(t, rig.database, notes, "q9", "Ship it?")
			if copied {
				rig.writeVersion(fmt.Sprintf(":::ask{#moved urgency=\"med\" multiple=\"false\" state=\"open\" copied_from=%q}\nShip it?\n:::\n\n", moved) + specWith("q1"))
			}
			thread := rig.comment("See #q1 and #q9.")
			reply := rig.comment("As #q1 and #q9 say.")
			if _, err := rig.database.Pool.Exec(ctx, `
				update comments set ask_id = case when id = $1::uuid then $3::uuid end, reply_to = case when id = $2::uuid then $1::uuid end
				where id in ($1::uuid, $2::uuid)`, thread, reply, moved); err != nil {
				t.Fatalf("put the comments in the ask's thread: %v", err)
			}
			rig.owe("comment", thread, reply)
			rig.takeEveryMark()
			rig.wantAsk(thread, other, "while the ask is in the other document")
			rig.wantAsk(reply, other, "while the ask is in the other document")

			if _, err := rig.database.Pool.Exec(ctx, `update asks set block_id = 'moved', block_artifact_id = $2::uuid where id = $1::uuid`,
				moved, rig.spec); err != nil {
				t.Fatalf("move the ask into the spec: %v", err)
			}
			rig.writeVersion(specWith("moved", "q1"))
			rig.takeEveryMark()

			rig.wantAsk(thread, asks["q1"], "once the ask is in the spec")
			rig.wantAsk(reply, asks["q1"], "once the ask is in the spec")
		})
	}
}

func TestAShortNameOfTwoChangedQuestionsIsReadAgain(t *testing.T) {
	t.Parallel()
	first, second := "1a2b3c4d-0001", "1a2b3c4d-0002"
	rig, asks := newScopeRig(t, "q1", first)
	comment := rig.comment("Answered by #1a2b3c4d.")
	rig.wantAsk(comment, asks[first], "while one question has the short name")

	rig.writeVersion(specWith("q1", second))
	renamed := settleQuestion(t, rig.database, rig.spec, second, "Ship it?")
	rig.takeMark()

	rig.wantAsk(comment, renamed, "once the question's name changed")
}

func TestADocumentWithNoSettledQuestionsIsIndexedWholeOnce(t *testing.T) {
	t.Parallel()
	rig, asks := newScopeRig(t, "q1")
	rig.comment("Answered by #q1.")
	rig.comment("Merged as #18671.")
	rig.comment("Names nothing.")
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from document_scope_questions`); err != nil {
		t.Fatalf("forget the settled questions: %v", err)
	}
	comment := createRawComment(t, rig.database, "And by #q1.")

	rig.writeVersion(specWith("q1"))
	rig.takeMark()
	rig.wantAsk(comment, asks["q1"], "after the whole scope")
	rig.wantCounted(scopeCounts{whole: 1, sources: 3})

	rig.writeVersion(specWith("q1"))
	rig.takeMark()
	rig.wantCounted(scopeCounts{unchanged: 1, whole: 1, sources: 3})
}

func TestMoreVersionsThanTheBoundIndexTheWholeScopeOnce(t *testing.T) {
	t.Parallel()
	rig, asks := newScopeRig(t, "q1", "q2")
	rig.writeVersion(specWith("q1"))
	comment := rig.comment("Answered by #q2.")
	for range refs.ScopeVersionBound {
		rig.writeVersion(specWith("q1", "q2"))
	}
	rig.takeMark()

	rig.wantAsk(comment, asks["q2"], "after more versions than the bound")
	rig.wantCounted(scopeCounts{whole: 1, sources: 1})
}

func (r *scopeRig) demote(number int, text, next string, sum [32]byte) {
	r.t.Helper()
	var id string
	if err := r.database.Pool.QueryRow(context.Background(),
		`select id::text from artifact_versions where artifact_id = $1 and number = $2`, r.spec, number).Scan(&id); err != nil {
		r.t.Fatalf("read version %d: %v", number, err)
	}
	if tag, err := r.database.Pool.Exec(context.Background(), versions.DemoteStatement,
		id, number+1, string(versions.Encode(next, text)), sum[:], len(text)); err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("demote version %d = %v, %v", number, tag, err)
	}
}

func TestAPackedVersionBetweenIsCompared(t *testing.T) {
	t.Parallel()
	without := specWith("q1")
	for _, stored := range []struct {
		name string
		sum  [32]byte
		want scopeCounts
	}{
		{"its text is read", sha256.Sum256([]byte(without)), scopeCounts{changed: 1, sources: 1}},
		{"its text can't be read", sha256.Sum256([]byte("another text")), scopeCounts{whole: 1, sources: 2}},
	} {
		t.Run(stored.name, func(t *testing.T) {
			t.Parallel()
			rig, asks := newScopeRig(t, "q1", "q2")
			rig.writeVersion(without)
			comment := rig.comment("Answered by #q2.")
			rig.comment("Answered by #q1.")
			rig.writeVersion(specWith("q1", "q2"))
			rig.demote(2, without, specWith("q1", "q2"), stored.sum)
			rig.takeMark()

			rig.wantAsk(comment, asks["q2"], "once the question is back")
			rig.wantCounted(stored.want)
		})
	}
}

func TestAnAskWhoseOptionOrAnswerNamesAChangedQuestionIsReadAgain(t *testing.T) {
	t.Parallel()
	const answer = `{"user":"alice","at":"2026-12-31T10:00:00Z","text":"Follow #q2.","selected":[]}`
	for _, row := range []struct {
		name, options string
		answer        *string
		held          bool
	}{
		{name: "an option", options: `[{"label":"Follow #q2"},{"label":"Wait"}]`},
		{name: "an answer", options: `[]`, answer: new(answer)},
		{name: "an answer to a question of the document", options: `[]`, answer: new(answer), held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig, asks := newScopeRig(t, "q1", "q2")
			var block, document *string
			kept := []string{"q1"}
			if row.held {
				kept = append(kept, "q3")
				rig.writeVersion(specWith("q1", "q3", "q2"))
				block, document = new("q3"), &rig.spec
			}
			var ask string
			if err := rig.database.Pool.QueryRow(ctx, `
				insert into asks (issue_key, author, question, block_id, block_artifact_id, options, answer, state)
				values ('CORE-1', '{"kind":"user","id":"alice"}', 'Ship it?', $1, $2::uuid, $3::jsonb, $4::jsonb,
					case when $4::jsonb is null then 'open' else 'answered' end)
				returning id::text`, block, document, row.options, row.answer).Scan(&ask); err != nil {
				t.Fatalf("store the ask: %v", err)
			}
			reconcileBlockIndex(t, rig.service, "")
			linked := func() (to []string) {
				if err := rig.database.Pool.QueryRow(ctx, `
					select coalesce(array_agg(to_id), '{}') from ask_block_refs where ask_id = $1::uuid and to_kind = 'ask'`, ask).Scan(&to); err != nil {
					t.Fatalf("read the links of the ask's parts: %v", err)
				}
				return to
			}
			if to := linked(); !slices.Equal(to, []string{asks["q2"]}) {
				t.Fatalf("the ask's parts lead to %v while the spec holds q2, want %s", to, asks["q2"])
			}

			rig.writeVersion(specWith(kept...))
			rig.takeMark()

			if to := linked(); len(to) != 0 {
				t.Fatalf("the ask's parts lead to %v once q2 is gone, want nowhere", to)
			}
		})
	}
}

func TestAnAskWithThousandsOfOptionsIsSettledInOneLook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, asks := newScopeRig(t, "q1")
	var ask string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, options, state)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'Ship it?',
			jsonb_agg(jsonb_build_object('label', case n when 3000 then '#q1' else '#ffff' || lpad(n::text, 4, '0') end) order by n), 'open'
		from generate_series(1, 3000) n
		returning id::text`).Scan(&ask); err != nil {
		t.Fatalf("store the ask: %v", err)
	}
	reconcileBlockIndex(t, rig.service, "")
	links := func() (to []string) {
		if err := rig.database.Pool.QueryRow(ctx, `
			select coalesce(array_agg(to_id), '{}') from ask_block_refs where ask_id = $1::uuid and to_kind = 'ask'`, ask).Scan(&to); err != nil {
			t.Fatalf("read the links of the ask's options: %v", err)
		}
		return to
	}
	if to := links(); !slices.Equal(to, []string{asks["q1"]}) {
		t.Fatalf("the options lead to %v while the spec holds q1, want %s", to, asks["q1"])
	}

	added := make([]string, 20_000)
	for i := range added {
		added[i] = fmt.Sprintf("n%d", i)
	}
	rig.writeVersion(specWith(added...))
	rig.takeMark()

	if to := links(); len(to) != 0 {
		t.Fatalf("the options lead to %v once q1 is gone, want nowhere", to)
	}
}

func TestAnAskOfASettledQuestionReachesItsComment(t *testing.T) {
	t.Parallel()
	rig, asks := newScopeRig(t, "q1")
	rig.writeVersion(specWith("q1", "q2"))
	comment := rig.comment("Answered by #q2.")
	kept := rig.comment("Answered by #q1.")
	rig.takeMark()
	rig.wantNoAsk(comment, "before the question has its ask")

	ask := settleQuestion(t, rig.database, rig.spec, "q2", "Ship it?")
	rig.takeMark()

	rig.wantAsk(comment, ask, "once the question has its ask")
	rig.wantAsk(kept, asks["q1"], "once the other question has its ask")
	rig.wantCounted(scopeCounts{changed: 2, sources: 2})
}

func TestACopiedQuestionReachesTheCommentsThatNameIt(t *testing.T) {
	t.Parallel()
	rig, asks := newScopeRig(t, "q1", "q2")
	comment := rig.comment("Answered by #q9.")
	kept := rig.comment("Answered by #q1.")
	copyOf := func(id string) string {
		return fmt.Sprintf(":::ask{#q9 urgency=\"med\" multiple=\"false\" state=\"open\" copied_from=%q}\nShip it?\n:::\n\n", asks[id])
	}

	rig.writeVersion(copyOf("q1") + specWith("q1", "q2"))
	rig.takeMark()
	rig.wantAsk(comment, asks["q1"], "once the spec holds a copy")

	rig.writeVersion(copyOf("q2") + specWith("q1", "q2"))
	between := rig.comment("And by #q9.")
	rig.wantAsk(between, asks["q2"], "while the copy has another source")
	rig.writeVersion(copyOf("q1") + specWith("q1", "q2"))
	rig.takeMark()
	rig.wantAsk(between, asks["q1"], "once the copy has its first source again")
	rig.wantAsk(kept, asks["q1"], "once the copy has its first source again")
	rig.wantCounted(scopeCounts{changed: 2, sources: 3})
}

func TestAVersionStoredAsAFileLeavesTheQuestionsAsTheyWere(t *testing.T) {
	t.Parallel()
	rig, asks := newScopeRig(t, "q1")
	rig.version++
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, created_at, authors)
		values ($1, $2, 'a file', 'application/pdf', 6, encode(sha256('a file'), 'hex'), $3, '[{"kind":"user","id":"alice"}]')
	`, rig.spec, rig.version, refsGrammarWritten); err != nil {
		t.Fatalf("write a version stored as a file: %v", err)
	}
	comment := rig.comment("Answered by #q1.")
	rig.wantAsk(comment, asks["q1"], "while the latest version is a file")

	rig.writeVersion(specWith("q1"))
	rig.writeVersion(specWith("q1") + "\nOne more line.\n")
	rig.takeMark()

	rig.wantAsk(comment, asks["q1"], "once the latest version is text again")
	rig.wantCounted(scopeCounts{unchanged: 1})
}
