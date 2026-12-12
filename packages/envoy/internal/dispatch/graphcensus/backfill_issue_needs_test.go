package graphcensus

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people the conversion's tests write as, and the author of a seed's filler events.
var (
	needsAlice  = model.Actor{Kind: "user", ID: "alice"}
	needsBob    = model.Actor{Kind: "user", ID: "bob"}
	needsCarol  = model.Actor{Kind: "user", ID: "carol"}
	needsDave   = model.Actor{Kind: "user", ID: "dave"}
	needsSeeder = model.Actor{Kind: "system", ID: "dispatch-seed"}
)

// needsHistory writes issues, their blocked_by rows, their state events and their needs tuples as
// the writers of each release write them, on a migrated database and this process's event broker,
// so every event takes its issue's owner lock and its next seq as an append does
// (events.Broker.QueueAppend). This package cannot run the API, so each write names the writer
// whose rows and event it writes.
type needsHistory struct {
	database *store.Store
	broker   *events.Broker
}

func newNeedsHistory(t *testing.T, database *store.Store, projects ...string) needsHistory {
	t.Helper()
	for _, project := range projects {
		if _, err := database.Pool.Exec(context.Background(),
			`insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict do nothing`, project); err != nil {
			t.Fatalf("create project %s: %v", project, err)
		}
	}
	return needsHistory{database: database, broker: events.NewBroker()}
}

// issueKeyParts is the project and the number an issue key names.
func issueKeyParts(t *testing.T, key string) (string, int) {
	t.Helper()
	cut := strings.LastIndex(key, "-")
	if cut < 0 {
		t.Fatalf("%s is no issue key", key)
	}
	number, err := strconv.Atoi(key[cut+1:])
	if err != nil {
		t.Fatalf("%s is no issue key: %v", key, err)
	}
	return key[:cut], number
}

// needsWrite is one write of an issue's dependency list: the type of the event it appends, the
// list its rows and its payload hold after it, the changed list its payload carries (nil carries
// none, as a payload before the list existed), its actor, and the needs tuples it states under its
// own event, by target, true asserting and false retracting: a write of this release states them
// (api's planIssueNeeds), and a write of the release before states none (nil).
type needsWrite struct {
	event   string
	targets []string
	changed []string
	by      model.Actor
	stated  map[string]bool
}

// createdFields is the changed list of an issue.created whose dependency list is targets: the
// fields it sets from nothing (api's issueChangedFields against its unsetIssue), blocked_by among
// them where it names any.
func createdFields(targets []string) []string {
	fields := []string{"title", "status", "rank"}
	if len(targets) > 0 {
		fields = append(fields, "blocked_by")
	}
	return fields
}

// write commits one write of issue's dependency list in a transaction of its own (writeIn) and
// answers its event.
func (h needsHistory) write(t *testing.T, issue string, write needsWrite) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := h.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the %s of %s: %v", write.event, issue, err)
	}
	defer tx.Rollback(ctx)
	event := h.writeIn(t, ctx, tx, issue, write)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s of %s: %v", write.event, issue, err)
	}
	return event
}

// writeIn writes, in tx, one write of issue's dependency list as the issue writers write it: for an
// issue.created the issue's row; its blocked_by rows replaced by write.targets; its event, whose
// payload is the issue as the write leaves it (model.NewIssueEventPayload) with write.changed as
// its changed list, appended by the broker, which takes the issue's owner lock; and the needs
// tuples write.stated names, caused by that event, signed by its actor and dated at its time. It
// answers the event.
func (h needsHistory) writeIn(t *testing.T, ctx context.Context, tx pgx.Tx, issue string, write needsWrite) model.Event {
	t.Helper()
	project, number := issueKeyParts(t, issue)
	if write.event == issueCreated {
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, $3, $4, '{"kind":"user","id":"alice"}', 'U')
		`, issue, project, number, "Issue "+issue); err != nil {
			t.Fatalf("write the row of %s: %v", issue, err)
		}
	}
	replaceNeedsRows(t, ctx, tx, issue, write.targets)
	payload := model.NewIssueEventPayload(model.Issue{
		Key: issue, Project: project, Number: number, Title: "Issue " + issue, Status: "todo",
		BlockedBy: slices.Clone(write.targets),
	}, model.ReferenceChanges{})
	payload.Changed = write.changed
	event, err := h.broker.Append(ctx, tx, model.Event{IssueKey: new(issue), Type: write.event, Actor: write.by, Payload: payload})
	if err != nil {
		t.Fatalf("append the %s of %s: %v", write.event, issue, err)
	}
	if len(write.stated) > 0 {
		var stated []graphstore.Tuple
		for _, target := range slices.Sorted(maps.Keys(write.stated)) {
			stated = append(stated, needsTupleOf(issue, target, write.stated[target], event.CreatedAt, write.by))
		}
		if err := graphstore.Caused(ctx, tx, graphstore.PlanUncaused(nil, stated), event.ID); err != nil {
			t.Fatalf("state the needs tuples of the %s of %s: %v", write.event, issue, err)
		}
	}
	return event
}

// replaceNeedsRows replaces, in tx, issue's blocked_by rows with one row for each of targets.
func replaceNeedsRows(t *testing.T, ctx context.Context, tx pgx.Tx, issue string, targets []string) {
	t.Helper()
	if _, err := tx.Exec(ctx, `delete from issue_links where issue_key = $1 and kind = 'blocked_by'`, issue); err != nil {
		t.Fatalf("delete the blocked_by rows of %s: %v", issue, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key)
		select $1, 'blocked_by', target from unnest($2::text[]) as target
	`, issue, targets); err != nil {
		t.Fatalf("write the blocked_by rows of %s: %v", issue, err)
	}
}

// needsTupleOf is the needs tuple out of issue to target, asserting or retracting, dated at and
// signed by by, at the sentinel until a cause is given it.
func needsTupleOf(issue, target string, asserted bool, at time.Time, by model.Actor) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: graphstore.KindIssue, FromID: issue, Kind: graphstore.TupleNeeds,
		ToKind: graphstore.KindIssue, ToID: target, At: at, Who: by, Asserted: asserted,
	}
}

// row writes issue's row and its blocked_by rows, one for each of targets, and appends no event, as
// the seed writes an issue and its links (cmd/dispatch-seed's writeIssues and writeIssueLinks,
// before they stated any tuple).
func (h needsHistory) row(t *testing.T, issue string, targets []string) {
	t.Helper()
	ctx := context.Background()
	project, number := issueKeyParts(t, issue)
	tx, err := h.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the row of %s: %v", issue, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, $4, '{"kind":"system","id":"dispatch-seed"}', 'U')
	`, issue, project, number, "Issue "+issue); err != nil {
		t.Fatalf("write the row of %s: %v", issue, err)
	}
	replaceNeedsRows(t, ctx, tx, issue, targets)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the row of %s: %v", issue, err)
	}
}

// links replaces issue's blocked_by rows with targets and appends no event: a change no build's
// request makes, which a hand edit of the table or a restore of an older dump leaves.
func (h needsHistory) links(t *testing.T, issue string, targets []string) {
	t.Helper()
	ctx := context.Background()
	tx, err := h.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the rows of %s: %v", issue, err)
	}
	defer tx.Rollback(ctx)
	replaceNeedsRows(t, ctx, tx, issue, targets)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the rows of %s: %v", issue, err)
	}
}

// legacy appends to issue's log, through the broker and in a transaction of its own, an event of
// type kind by alice whose payload is payload as it stands, and writes no row: a payload of a
// shape no writer of this release makes, each caller naming the historical shape it stands for.
func (h needsHistory) legacy(t *testing.T, issue, kind string, payload any) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := h.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the %s of %s: %v", kind, issue, err)
	}
	defer tx.Rollback(ctx)
	event, err := h.broker.Append(ctx, tx, model.Event{IssueKey: new(issue), Type: kind, Actor: needsAlice, Payload: payload})
	if err != nil {
		t.Fatalf("append the %s of %s: %v", kind, issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s of %s: %v", kind, issue, err)
	}
	return event
}

// titleOnly is the payload of a title-only snapshot of issue, {key, title, primary_artifact_id}, as
// textversionstest.WrittenIssue.Event writes an issue's event: a state event whose payload holds no
// dependency list at all.
func titleOnly(issue string) map[string]any {
	return map[string]any{"key": issue, "title": "Issue " + issue, "primary_artifact_id": "00000000-0000-4000-8000-0000000000aa"}
}

// forget deletes event from its issue's log, as a reset or a partial restore of the log leaves it.
func (h needsHistory) forget(t *testing.T, event model.Event) {
	t.Helper()
	if tag, err := h.database.Pool.Exec(context.Background(), `delete from events where id = $1`, event.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("forget event %d: %d rows, %v", event.ID, tag.RowsAffected(), err)
	}
}

// state appends one needs tuple out of issue to target, caused by cause (graphstore.NoEvent for the
// sentinel), dated at and signed by by, in a transaction of its own: a tuple a writer stated
// earlier, whose cause and time the test chooses.
func (h needsHistory) state(t *testing.T, issue, target string, asserted bool, cause int64, at time.Time, by model.Actor) {
	t.Helper()
	tuple := needsTupleOf(issue, target, asserted, at, by)
	tuple.SourceEvent = cause
	writeTestTuples(t, h.database, nil, []graphstore.Tuple{tuple})
}

// nodes writes the node of every issue, as backfill-graph-store's object pass writes it
// (backfillObjectNodes), which the conversion requires.
func (h needsHistory) nodes(t *testing.T) {
	t.Helper()
	if _, err := backfillObjectNodes(context.Background(), h.database); err != nil {
		t.Fatalf("write the issues' nodes: %v", err)
	}
}

// storedNeeds is one needs tuple out of an issue as the store holds it: its target, whether it
// asserts, its cause, who signed it and its time.
type storedNeeds struct {
	target   string
	asserted bool
	cause    int64
	by       model.Actor
	at       time.Time
}

// newestTupleSeq is the seq of the newest tuple the store holds, 0 where it holds none.
func newestTupleSeq(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from graph_tuples`).Scan(&seq); err != nil {
		t.Fatalf("read the newest tuple: %v", err)
	}
	return seq
}

// needsSince reads the needs tuples out of issue to an issue that the store appended past seq
// after, in the order it appended them.
func needsSince(t *testing.T, database *store.Store, issue string, after int64) []storedNeeds {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_id, asserted, source_event, who, at from graph_tuples
		where seq > $1 and from_kind = $2 and from_id = $3 and kind = $4 and to_kind = $2
		order by seq
	`, after, graphstore.KindIssue, issue, graphstore.TupleNeeds)
	if err != nil {
		t.Fatalf("read the needs tuples out of %s: %v", issue, err)
	}
	var stored []storedNeeds
	var read storedNeeds
	var who []byte
	if _, err := pgx.ForEachRow(rows, []any{&read.target, &read.asserted, &read.cause, &who, &read.at}, func() error {
		each := read
		if err := json.Unmarshal(who, &each.by); err != nil {
			return err
		}
		stored = append(stored, each)
		return nil
	}); err != nil {
		t.Fatalf("read the needs tuples out of %s: %v", issue, err)
	}
	return stored
}

// requireNeeds holds the needs tuples out of issue the store appended past seq after to want, one
// for each target, compared in target order: each with want's target, sign, cause and signer, and
// dated at want's time where want names one, or else inside [from, to].
func requireNeeds(t *testing.T, database *store.Store, issue string, after int64, from, to time.Time, want []storedNeeds) {
	t.Helper()
	got := needsSince(t, database, issue, after)
	byTarget := func(a, b storedNeeds) int { return strings.Compare(a.target, b.target) }
	slices.SortStableFunc(got, byTarget)
	want = slices.Clone(want)
	slices.SortStableFunc(want, byTarget)
	if len(got) != len(want) {
		t.Errorf("the conversion appended %d needs tuple(s) out of %s, %+v, want %d, %+v", len(got), issue, got, len(want), want)
		return
	}
	for index, stored := range got {
		expected := want[index]
		dated := expected.at.IsZero() && !stored.at.Before(from) && !stored.at.After(to) ||
			!expected.at.IsZero() && stored.at.Equal(expected.at)
		if stored.target != expected.target || stored.asserted != expected.asserted || stored.cause != expected.cause ||
			stored.by.Kind != expected.by.Kind || stored.by.ID != expected.by.ID || !dated {
			t.Errorf("the conversion appended %+v out of %s, want %+v (dated inside [%s, %s] where it names no time)",
				stored, issue, expected, from, to)
		}
	}
}

// causedNeeds is the tuple a conversion states of target under event: signed by its actor and
// dated at its time.
func causedNeeds(target string, asserted bool, event model.Event) storedNeeds {
	return storedNeeds{target: target, asserted: asserted, cause: event.ID, by: event.Actor, at: event.CreatedAt}
}

// zeroNeeds is the tuple a conversion states of target under the sentinel, signed by
// issueNeedsActor and dated at the moment it looked, at where the test knows it, zero otherwise.
func zeroNeeds(target string, asserted bool, at time.Time) storedNeeds {
	return storedNeeds{target: target, asserted: asserted, cause: graphstore.NoEvent, by: issueNeedsActor, at: at}
}

// needsLine is the report's line of kind.
func needsLine(t *testing.T, report IssueNeedsReport, kind string) KindBackfill {
	t.Helper()
	for _, line := range report.Kinds {
		if line.Kind == kind {
			return line
		}
	}
	t.Fatalf("the conversion reports no %s line: %+v", kind, report)
	return KindBackfill{}
}

// needsRun is what one run of BackfillIssueNeeds answered.
type needsRun struct {
	report IssueNeedsReport
	err    error
}

// startNeedsRun runs BackfillIssueNeeds on a pool of one connection, off the test's goroutine, and
// answers that connection's backend and the channel its answer arrives on.
func startNeedsRun(t *testing.T, database *store.Store) (uint32, <-chan needsRun) {
	t.Helper()
	runner := storetest.SingleConnection(t, database)
	var pid uint32
	if err := runner.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the conversion's backend: %v", err)
	}
	answered := make(chan needsRun, 1)
	go func() {
		report, err := BackfillIssueNeeds(context.Background(), runner, io.Discard)
		answered <- needsRun{report: report, err: err}
	}()
	return pid, answered
}

// needsConversion is what one conversion of one issue answered (convertIssueNeeds).
type needsConversion struct {
	done issueNeedsDone
	err  error
}

// startNeedsConversion converts issue on a pool of one connection, off the test's goroutine, and
// answers that connection's backend and the channel its answer arrives on.
func startNeedsConversion(t *testing.T, database *store.Store, issue string) (uint32, <-chan needsConversion) {
	t.Helper()
	runner := storetest.SingleConnection(t, database)
	var pid uint32
	if err := runner.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the conversion's backend: %v", err)
	}
	answered := make(chan needsConversion, 1)
	go func() {
		done, err := convertIssueNeeds(context.Background(), runner, issue, clock.Real())
		answered <- needsConversion{done: done, err: err}
	}()
	return pid, answered
}

// The conversion states the dependencies a build of the release before wrote with no tuple, from
// the issues' own logs. Over issues SEED-1 to SEED-3, which wait on nothing, and these, each
// written as that release writes it (needsHistory) and given its node as backfill-graph-store's
// object pass writes it:
//
//   - SEED-11, created waiting on SEED-1 by alice, then SEED-2 added by bob and SEED-3 by carol: each
//     dependency is asserted under the event that added it, signed by its writer and dated at its
//     time;
//   - SEED-12, created waiting on SEED-1 by a write of this release, which stated the tuple, and its
//     list then cleared by dave through the release before: the dependency is retracted under the
//     clear, and an issue that holds no row is visited;
//   - SEED-13, created with a title-only payload; SEED-14, a title-only update between its create and
//     the update that adds SEED-1; SEED-15, created with a blocked_by of null; and SEED-16, created
//     with a payload of {}: each then adds SEED-1 with an update naming blocked_by. A payload with
//     no list breaks the chain, so each reads unproven, under the sentinel; read as an empty list,
//     as the issues shadow reads it, the update would read as the event that added SEED-1;
//   - SEED-17, the seed's rows with no issue.created and two filler events carrying its links,
//     changing its status and its rank: unproven; and SEED-18, the seed's rows alone: eventless;
//   - SEED-19, whose log lost the update that added SEED-2 between its create and an update naming
//     blocked_by, and SEED-20, whose log lost its newest event: a gap anywhere after the event that
//     would prove a cause makes every target unproven;
//   - SEED-21, whose update adds SEED-1 with a changed list that names no blocked_by: unproven; and
//   - SEED-22, created waiting on SEED-1, whose rows then took SEED-2 with no event: SEED-1 under its
//     create, SEED-2 under the sentinel as a lost log (the last valid payload is not the rows).
//
// Two runs started together, while the test holds the deployment's dependency lock, take turns
// on every issue's locks: together they append each key once, the one that converts it counts it
// and its tuple, the other reads it equal, and no tuple under the sentinel is stated twice. A third
// run, a restart, appends nothing, a tuple under the sentinel included, and reads every key equal.
// Each line counts as many keys as the store's own append count says it appended.
func TestNeedsSeedAndConversion(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	h := newNeedsHistory(t, database, "SEED")
	const a, b, c = "SEED-1", "SEED-2", "SEED-3"
	create := func(issue string, targets []string, by model.Actor) model.Event {
		return h.write(t, issue, needsWrite{event: issueCreated, targets: targets, changed: createdFields(targets), by: by})
	}
	update := func(issue string, targets, changed []string, by model.Actor) model.Event {
		return h.write(t, issue, needsWrite{event: "issue.updated", targets: targets, changed: changed, by: by})
	}
	for _, target := range []string{a, b, c} {
		create(target, nil, needsAlice)
	}
	want := map[string][]storedNeeds{}

	first := create("SEED-11", []string{a}, needsAlice)
	second := update("SEED-11", []string{a, b}, []string{"blocked_by"}, needsBob)
	third := update("SEED-11", []string{a, b, c}, []string{"blocked_by"}, needsCarol)
	want["SEED-11"] = []storedNeeds{causedNeeds(a, true, first), causedNeeds(b, true, second), causedNeeds(c, true, third)}

	h.write(t, "SEED-12", needsWrite{event: issueCreated, targets: []string{a}, changed: createdFields([]string{a}), by: needsAlice,
		stated: map[string]bool{a: true}})
	cleared := update("SEED-12", nil, []string{"blocked_by"}, needsDave)
	want["SEED-12"] = []storedNeeds{causedNeeds(a, false, cleared)}

	h.row(t, "SEED-13", nil)
	h.legacy(t, "SEED-13", issueCreated, titleOnly("SEED-13"))
	update("SEED-13", []string{a}, []string{"blocked_by"}, needsBob)
	create("SEED-14", nil, needsAlice)
	h.legacy(t, "SEED-14", "issue.updated", titleOnly("SEED-14"))
	update("SEED-14", []string{a}, []string{"blocked_by"}, needsBob)
	// A payload built from an issue with no list of its own, not through model.NewIssueEventPayload,
	// whose blocked_by encodes as null: what a fixture that hands the broker a bare issue writes.
	h.row(t, "SEED-15", nil)
	h.legacy(t, "SEED-15", issueCreated, model.IssueEventPayload{
		Issue:   model.Issue{Key: "SEED-15", Project: "SEED", Number: 15, Title: "Issue SEED-15", Status: "todo"},
		Changed: createdFields(nil),
	})
	update("SEED-15", []string{a}, []string{"blocked_by"}, needsBob)
	// A payload of {}, which fixtures of the event log write for an event whose payload they do not read.
	h.row(t, "SEED-16", nil)
	h.legacy(t, "SEED-16", issueCreated, map[string]any{})
	update("SEED-16", []string{a}, []string{"blocked_by"}, needsBob)
	h.row(t, "SEED-17", []string{a})
	update("SEED-17", []string{a}, []string{"status"}, needsSeeder)
	update("SEED-17", []string{a}, []string{"rank"}, needsSeeder)
	for _, issue := range []string{"SEED-13", "SEED-14", "SEED-15", "SEED-16", "SEED-17"} {
		want[issue] = []storedNeeds{zeroNeeds(a, true, time.Time{})}
	}
	h.row(t, "SEED-18", []string{a})
	want["SEED-18"] = []storedNeeds{zeroNeeds(a, true, time.Time{})}

	// The update that names blocked_by is written as the update after the create would be, had
	// the lost update never been: with the gap passed over it would read as the event that added
	// SEED-2, and the create as the one that added SEED-1.
	create("SEED-19", []string{a}, needsAlice)
	lost := update("SEED-19", []string{a, b}, []string{"blocked_by"}, needsBob)
	update("SEED-19", []string{a, b}, []string{"blocked_by"}, needsCarol)
	h.forget(t, lost)
	want["SEED-19"] = []storedNeeds{zeroNeeds(a, true, time.Time{}), zeroNeeds(b, true, time.Time{})}
	create("SEED-20", []string{a}, needsAlice)
	h.forget(t, update("SEED-20", []string{a}, []string{"title"}, needsBob))
	want["SEED-20"] = []storedNeeds{zeroNeeds(a, true, time.Time{})}
	// A changed list that contradicts the payloads, which no writer of this release makes.
	create("SEED-21", nil, needsAlice)
	update("SEED-21", []string{a}, []string{"title"}, needsBob)
	want["SEED-21"] = []storedNeeds{zeroNeeds(a, true, time.Time{})}
	logged := create("SEED-22", []string{a}, needsAlice)
	h.links(t, "SEED-22", []string{a, b})
	want["SEED-22"] = []storedNeeds{causedNeeds(a, true, logged), zeroNeeds(b, true, time.Time{})}
	h.nodes(t)

	// The keys each line converts once over the two runs, and every key of the issues.
	converted := map[string]int64{
		needsCaused: 5, needsEventless: 1, needsLogLost: 1, needsUnproven: 9,
		needsUnorderable: 0, needsSuperseded: 0, needsInverted: 0,
	}
	const keys, issues = 16, 15

	before := newestTupleSeq(t, database)
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the deployment's dependency lock: %v", err)
	}
	t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
	if err := store.LockDeploymentIssueDependencies(ctx, hold); err != nil {
		t.Fatalf("hold the deployment's dependency lock: %v", err)
	}
	from := time.Now()
	firstPID, firstAnswer := startNeedsRun(t, database)
	secondPID, secondAnswer := startNeedsRun(t, database)
	// Registered after the runs' pools, so it runs before their closes, which wait for the runs.
	t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
	for _, run := range []struct {
		pid      uint32
		answered <-chan needsRun
	}{{firstPID, firstAnswer}, {secondPID, secondAnswer}} {
		if answer, early := storetest.WaitForQueuedBehind(t, hold, run.pid, run.answered); early {
			t.Fatalf("a run answered before it queued behind the deployment's dependency lock: %+v", answer)
		}
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("let go of the deployment's dependency lock: %v", err)
	}
	runs := []needsRun{
		testwait.Receive(t, "the first run to finish", firstAnswer),
		testwait.Receive(t, "the second run to finish", secondAnswer),
	}
	to := time.Now()
	for index, run := range runs {
		if run.err != nil || len(run.report.Refused) > 0 {
			t.Fatalf("run %d failed (%v) or refused %+v", index+1, run.err, run.report.Refused)
		}
		for _, line := range run.report.Kinds {
			if !line.Complete || line.Remaining != 0 {
				t.Errorf("run %d reports %+v, want it complete with nothing remaining", index+1, line)
			}
			if line.Kind != needsIssues && line.Kind != needsEqual && line.Rows != line.Tuples {
				t.Errorf("run %d counts %d key(s) on %s and the store appended %d tuple(s) for them: each converted key is one tuple",
					index+1, line.Rows, line.Kind, line.Tuples)
			}
		}
	}
	for kind, count := range converted {
		firstLine, secondLine := needsLine(t, runs[0].report, kind), needsLine(t, runs[1].report, kind)
		if firstLine.Rows+secondLine.Rows != count || firstLine.Tuples+secondLine.Tuples != count {
			t.Errorf("the two runs together convert %d key(s) on %s and append %d tuple(s), want %d of each",
				firstLine.Rows+secondLine.Rows, kind, firstLine.Tuples+secondLine.Tuples, count)
		}
	}
	if equal := needsLine(t, runs[0].report, needsEqual).Rows + needsLine(t, runs[1].report, needsEqual).Rows; equal != keys {
		t.Errorf("the two runs together read %d key(s) equal, want %d: each key the one converts the other reads equal", equal, keys)
	}
	if visited := needsLine(t, runs[0].report, needsIssues).Rows + needsLine(t, runs[1].report, needsIssues).Rows; visited != 2*issues {
		t.Errorf("the two runs together converted %d issue(s), want %d: each converts every issue", visited, 2*issues)
	}
	for issue, stated := range want {
		requireNeeds(t, database, issue, before, from.Add(-time.Millisecond), to.Add(time.Millisecond), stated)
	}
	for _, issue := range []string{a, b, c} {
		requireNeeds(t, database, issue, before, from, to, nil)
	}

	restarted := newestTupleSeq(t, database)
	again, err := BackfillIssueNeeds(ctx, database, io.Discard)
	if err != nil || len(again.Refused) > 0 {
		t.Fatalf("run the conversion again: %v, refused %+v", err, again.Refused)
	}
	for _, line := range again.Kinds {
		wantRows := int64(0)
		switch line.Kind {
		case needsIssues:
			wantRows = issues
		case needsEqual:
			wantRows = keys
		}
		if line.Rows != wantRows || line.Tuples != 0 || line.Skipped != 0 || !line.Complete {
			t.Errorf("the run again reports %+v, want %d row(s), no tuple and complete", line, wantRows)
		}
	}
	if newest := newestTupleSeq(t, database); newest != restarted {
		t.Errorf("the run again appended tuples up to seq %d past %d, want none: an equal key, a tuple under the sentinel included, appends nothing",
			newest, restarted)
	}
}

// A conversion appends no history at or below a cause the store already holds, and states a key
// under the sentinel only over a newest tuple it supersedes. Each row of the decisions that meets a
// tuple, rows 7 to 12, is written twice, once whose newest tuple asserts what the rows no longer
// hold and once whose newest tuple retracts what the rows hold, each on an issue of its own waiting
// or having waited on OVER-1, and one run takes them all with its clock two hours on (observed):
//
//   - row 7, a newest tuple at the sentinel (OVER-11, OVER-12): the rows' state under the sentinel,
//     though each issue's log proves the clear or the add that set it; with the clock behind the
//     newest tuple's time (OVER-13) the issue refuses, since a tuple at the moment it looked would
//     be dated before it;
//   - row 8, a newest tuple whose cause is an event no log holds (OVER-14) or another issue's
//     (OVER-15): refused;
//   - row 9, an issue the release before cleared after a tuple asserted its dependency under its
//     create (OVER-16 to OVER-18), and one it made wait after a tuple retracted the dependency
//     (OVER-19 to OVER-21): the rows' state under the clear or the add, signed and dated as it, where
//     the newest tuple is dated a minute before it or at its very time, and under the sentinel at
//     the moment the run looked, naming the clear or the add, where the newest tuple is dated a minute
//     after it;
//   - row 11, an issue whose newest caused tuple a title-only payload and then a valid one newer in
//     owner order and agreeing with the rows exactly follow (OVER-22, OVER-23): under the sentinel,
//     named as superseded;
//   - row 12, an issue whose rows a hand edit changed after the caused tuple's own event (OVER-24,
//     OVER-25), and one whose newer valid payload is not exactly the rows, which took OVER-2 by hand
//     (OVER-26, OVER-27): refused.
//
// Row 10, a proven cause at or below the newest tuple's, is each written by a write that commits
// while the conversion of its issue waits behind it for the issue's owner lock: the newest tuple,
// caused by that write's own event, retracts a dependency the rows hold (LATE-11) or asserts one they
// do not (LATE-12), and the conversion refuses it, appending nothing. Before that write LATE-11
// reads as a dependency to assert under its create and LATE-12 as one to retract under its clear, so
// a conversion that read before its locks, or that read the newest tuples as CurrentOut does, the
// asserting ones alone, appends one of those, and the test fails on it.
func TestNeedsNoHistoricalOverwrite(t *testing.T) {
	t.Run("rows 7, 8, 9, 11 and 12", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		h := newNeedsHistory(t, database, "OVER")
		const target, other = "OVER-1", "OVER-2"
		create := func(issue string, targets []string, by model.Actor) model.Event {
			return h.write(t, issue, needsWrite{event: issueCreated, targets: targets, changed: createdFields(targets), by: by})
		}
		update := func(issue string, targets []string, by model.Actor) model.Event {
			return h.write(t, issue, needsWrite{event: "issue.updated", targets: targets, changed: []string{"blocked_by"}, by: by})
		}
		stating := func(issue, event string, targets []string, stated map[string]bool) model.Event {
			changed := []string{"blocked_by"}
			if event == issueCreated {
				changed = createdFields(targets)
			}
			return h.write(t, issue, needsWrite{event: event, targets: targets, changed: changed, by: needsAlice, stated: stated})
		}
		targetCreated := create(target, nil, needsAlice)
		create(other, nil, needsAlice)
		observed := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
		earlier := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
		const missingEvent = 987654321

		type overwriteCase struct {
			issue   string
			want    []storedNeeds
			refused string
			zero    *IssueNeedsZero
		}
		var cases []overwriteCase

		create("OVER-11", []string{target}, needsAlice)
		update("OVER-11", nil, needsBob)
		h.state(t, "OVER-11", target, true, graphstore.NoEvent, earlier, needsSeeder)
		cases = append(cases, overwriteCase{issue: "OVER-11", want: []storedNeeds{zeroNeeds(target, false, observed)}})
		create("OVER-12", nil, needsAlice)
		update("OVER-12", []string{target}, needsBob)
		h.state(t, "OVER-12", target, false, graphstore.NoEvent, earlier, needsSeeder)
		cases = append(cases, overwriteCase{issue: "OVER-12", want: []storedNeeds{zeroNeeds(target, true, observed)}})
		create("OVER-13", []string{target}, needsAlice)
		update("OVER-13", nil, needsBob)
		h.state(t, "OVER-13", target, true, graphstore.NoEvent, observed.Add(time.Hour), needsSeeder)
		cases = append(cases, overwriteCase{issue: "OVER-13", refused: refusedClockBehind})

		create("OVER-14", nil, needsAlice)
		h.state(t, "OVER-14", target, true, missingEvent, earlier, needsAlice)
		cases = append(cases, overwriteCase{issue: "OVER-14", refused: refusedUnorderedCause})
		create("OVER-15", []string{target}, needsAlice)
		h.state(t, "OVER-15", target, false, targetCreated.ID, earlier, needsAlice)
		cases = append(cases, overwriteCase{issue: "OVER-15", refused: refusedUnorderedCause})

		for number, offset := range map[int]time.Duration{16: -time.Minute, 17: 0, 18: time.Minute} {
			issue := "OVER-" + strconv.Itoa(number)
			created := create(issue, []string{target}, needsAlice)
			cleared := update(issue, nil, needsCarol)
			h.state(t, issue, target, true, created.ID, cleared.CreatedAt.Add(offset), needsAlice)
			if offset > 0 {
				cases = append(cases, overwriteCase{issue: issue, want: []storedNeeds{zeroNeeds(target, false, observed)},
					zero: &IssueNeedsZero{Kind: needsInverted, Issue: issue, Target: target, Asserted: false, Cause: cleared.ID}})
				continue
			}
			cases = append(cases, overwriteCase{issue: issue, want: []storedNeeds{causedNeeds(target, false, cleared)}})
		}
		for number, offset := range map[int]time.Duration{19: -time.Minute, 20: 0, 21: time.Minute} {
			issue := "OVER-" + strconv.Itoa(number)
			created := create(issue, nil, needsAlice)
			added := update(issue, []string{target}, needsCarol)
			h.state(t, issue, target, false, created.ID, added.CreatedAt.Add(offset), needsAlice)
			if offset > 0 {
				cases = append(cases, overwriteCase{issue: issue, want: []storedNeeds{zeroNeeds(target, true, observed)},
					zero: &IssueNeedsZero{Kind: needsInverted, Issue: issue, Target: target, Asserted: true, Cause: added.ID}})
				continue
			}
			cases = append(cases, overwriteCase{issue: issue, want: []storedNeeds{causedNeeds(target, true, added)}})
		}

		stating("OVER-22", issueCreated, []string{target}, map[string]bool{target: true})
		h.legacy(t, "OVER-22", "issue.updated", titleOnly("OVER-22"))
		update("OVER-22", nil, needsBob)
		cases = append(cases, overwriteCase{issue: "OVER-22", want: []storedNeeds{zeroNeeds(target, false, observed)},
			zero: &IssueNeedsZero{Kind: needsSuperseded, Issue: "OVER-22", Target: target, Asserted: false}})
		stating("OVER-23", issueCreated, []string{target}, map[string]bool{target: true})
		stating("OVER-23", "issue.updated", nil, map[string]bool{target: false})
		h.legacy(t, "OVER-23", "issue.updated", titleOnly("OVER-23"))
		update("OVER-23", []string{target}, needsBob)
		cases = append(cases, overwriteCase{issue: "OVER-23", want: []storedNeeds{zeroNeeds(target, true, observed)},
			zero: &IssueNeedsZero{Kind: needsSuperseded, Issue: "OVER-23", Target: target, Asserted: true}})

		stating("OVER-24", issueCreated, []string{target}, map[string]bool{target: true})
		h.links(t, "OVER-24", nil)
		cases = append(cases, overwriteCase{issue: "OVER-24", refused: refusedRowsAlone})
		stating("OVER-25", issueCreated, []string{target}, map[string]bool{target: true})
		stating("OVER-25", "issue.updated", nil, map[string]bool{target: false})
		h.links(t, "OVER-25", []string{target})
		cases = append(cases, overwriteCase{issue: "OVER-25", refused: refusedRowsAlone})
		stating("OVER-26", issueCreated, []string{target}, map[string]bool{target: true})
		h.legacy(t, "OVER-26", "issue.updated", titleOnly("OVER-26"))
		update("OVER-26", nil, needsBob)
		h.links(t, "OVER-26", []string{other})
		cases = append(cases, overwriteCase{issue: "OVER-26", refused: refusedRowsAlone})
		stating("OVER-27", issueCreated, []string{target}, map[string]bool{target: true})
		stating("OVER-27", "issue.updated", nil, map[string]bool{target: false})
		h.legacy(t, "OVER-27", "issue.updated", titleOnly("OVER-27"))
		update("OVER-27", []string{target}, needsBob)
		h.links(t, "OVER-27", []string{target, other})
		cases = append(cases, overwriteCase{issue: "OVER-27", refused: refusedRowsAlone})
		h.nodes(t)

		before := newestTupleSeq(t, database)
		report, err := backfillIssueNeedsAt(ctx, database, io.Discard, clocktest.New(observed))
		if err != nil {
			t.Fatalf("convert the issues: %v", err)
		}
		refusedIssues := 0
		for _, overwrite := range cases {
			var refusals []IssueNeedsRefusal
			for _, refusal := range report.Refused {
				if refusal.Issue == overwrite.issue {
					refusals = append(refusals, refusal)
				}
			}
			switch {
			case overwrite.refused == "" && len(refusals) > 0:
				t.Errorf("the conversion refused %s: %+v, want it converted", overwrite.issue, refusals)
			case overwrite.refused != "":
				refusedIssues++
				if len(refusals) != 1 || refusals[0].Target != target || refusals[0].Reason != overwrite.refused {
					t.Errorf("the conversion refused %s with %+v, want its dependency on %s refused for %s alone",
						overwrite.issue, refusals, target, overwrite.refused)
				}
			}
			requireNeeds(t, database, overwrite.issue, before, observed, observed, overwrite.want)
			if overwrite.zero != nil && !slices.Contains(report.Zeros, *overwrite.zero) {
				t.Errorf("the conversion names %+v among its zeros, and not %+v", report.Zeros, *overwrite.zero)
			}
		}
		if len(report.Zeros) != 4 {
			t.Errorf("the conversion names %d zero(s), %+v, want the two inverted and the two superseded keys", len(report.Zeros), report.Zeros)
		}
		for _, line := range []KindBackfill{
			{Kind: needsCaused, Rows: 4, Tuples: 4},
			{Kind: needsUnorderable, Rows: 2, Tuples: 2},
			{Kind: needsInverted, Rows: 2, Tuples: 2},
			{Kind: needsSuperseded, Rows: 2, Tuples: 2},
			{Kind: needsLogLost, Skipped: 2},
		} {
			line.Remaining, line.Complete = int64(refusedIssues), false
			if got := needsLine(t, report, line.Kind); got != line {
				t.Errorf("the conversion reports %+v, want %+v", got, line)
			}
		}
	})

	t.Run("row 10, from a write that commits while the conversion waits for the issue's owner lock", func(t *testing.T) {
		ctx := context.Background()
		database := storetest.Open(t)
		h := newNeedsHistory(t, database, "LATE")
		const target = "LATE-1"
		h.write(t, target, needsWrite{event: issueCreated, changed: createdFields(nil), by: needsAlice})
		created := h.write(t, "LATE-11", needsWrite{event: issueCreated, targets: []string{target},
			changed: createdFields([]string{target}), by: needsAlice})
		h.write(t, "LATE-12", needsWrite{event: issueCreated, targets: []string{target},
			changed: createdFields([]string{target}), by: needsAlice, stated: map[string]bool{target: true}})
		cleared := h.write(t, "LATE-12", needsWrite{event: "issue.updated", changed: []string{"blocked_by"}, by: needsBob})
		h.nodes(t)

		for _, late := range []struct {
			issue    string
			targets  []string
			asserted bool
			proven   model.Event
		}{
			{"LATE-11", []string{target}, false, created},
			{"LATE-12", nil, true, cleared},
		} {
			after := newestTupleSeq(t, database)
			// The newer write keeps the issue's list and states a tuple the rows contradict, under its
			// own event, which a writer whose tuple and rows went apart leaves.
			write, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the newer write of %s: %v", late.issue, err)
			}
			t.Cleanup(func() { _ = write.Rollback(context.Background()) })
			newer := h.writeIn(t, ctx, write, late.issue, needsWrite{event: "issue.updated", targets: late.targets,
				changed: []string{"title"}, by: needsCarol, stated: map[string]bool{target: late.asserted}})
			pid, answered := startNeedsConversion(t, database, late.issue)
			// Registered after the conversion's pool, so it runs before its close, which waits for it.
			t.Cleanup(func() { _ = write.Rollback(context.Background()) })
			if answer, early := storetest.WaitForQueuedBehind(t, write, pid, answered); early {
				t.Fatalf("the conversion of %s answered before it queued behind the newer write: %+v", late.issue, answer)
			}
			if err := write.Commit(ctx); err != nil {
				t.Fatalf("commit the newer write of %s: %v", late.issue, err)
			}
			answer := testwait.Receive(t, "the conversion of "+late.issue, answered)
			if answer.err != nil {
				t.Fatalf("convert %s: %v", late.issue, answer.err)
			}
			want := IssueNeedsRefusal{Issue: late.issue, Target: target, Reason: refusedOlderCause,
				LatestSeq: int64(newer.Seq), CauseSeq: int64(late.proven.Seq)}
			if answer.done.committed || len(answer.done.refused) != 1 || answer.done.refused[0] != want {
				t.Errorf("the conversion of %s committed %t and refused %+v, want it to refuse %+v", late.issue,
					answer.done.committed, answer.done.refused, want)
			}
			stored := needsSince(t, database, late.issue, after)
			if len(stored) != 1 || stored[0].cause != newer.ID || stored[0].asserted != late.asserted {
				t.Errorf("the store holds %+v out of %s past seq %d, want the newer write's own tuple alone: the conversion appended history below it",
					stored, late.issue, after)
			}
		}
	})
}

// needsDependencyHold is one dependency lock the lock-step test holds in a transaction of its own
// while the conversion runs: a project's, or the deployment's.
type needsDependencyHold struct {
	name string
	tx   pgx.Tx
}

func holdNeedsDependency(t *testing.T, database *store.Store, name string, lock func(context.Context, pgx.Tx) error) needsDependencyHold {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of %s: %v", name, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := lock(ctx, tx); err != nil {
		t.Fatalf("hold %s: %v", name, err)
	}
	return needsDependencyHold{name: name, tx: tx}
}

// followTheDependencyLocks lets go of each of dependency once the run on backend pid queues behind
// it, in the order dependency lists them, and fails where the run queues first behind another
// still held, a later dependency lock or a row of holds, a step of the store's lock order. Each
// time the run queues it reads the tables the run's transaction holds a lock on, which must hold
// none of the tables the conversion reads under its locks: a read before them is a read a write
// that commits while it waits passes. The store's lock order (lockstep.Follow) has no step for a
// dependency lock, which every write of an issue's dependency list takes before any owner lock.
func followTheDependencyLocks(t *testing.T, database *store.Store, pid uint32, answered <-chan backfillAnswer,
	dependency []needsDependencyHold, holds []*lockstep.Hold) {
	t.Helper()
	ctx := context.Background()
	for index, want := range dependency {
		behind := testwait.Until(t, "the conversion to queue behind "+want.name, func() (string, bool) {
			select {
			case answer := <-answered:
				t.Fatalf("the conversion answered (%v) while %s was held: it never took that lock", answer.err, want.name)
			default:
			}
			for _, held := range dependency[index:] {
				queued, err := storetest.QueuedBehind(ctx, held.tx, pid)
				if err != nil {
					t.Fatalf("read what the conversion waits on: %v", err)
				}
				if queued {
					return held.name, true
				}
			}
			for _, hold := range holds {
				if hold.Released() {
					continue
				}
				queued, err := storetest.QueuedBehind(ctx, hold.Tx, pid)
				if err != nil {
					t.Fatalf("read what the conversion waits on: %v", err)
				}
				if queued {
					return hold.Name, true
				}
			}
			return "none of the holds", false
		})
		if behind != want.name {
			t.Fatalf("the conversion queued behind %s while %s was still held: it takes %s before %s, out of the order every write of an issue's dependency list takes",
				behind, want.name, behind, want.name)
		}
		locked := lockstep.TablesLockedBy(t, ctx, database, pid)
		t.Logf("the conversion waits behind %s, holding locks on %v", want.name, locked)
		for _, table := range []string{"issues", "issue_links", "graph_nodes", "graph_tuples", "events"} {
			if slices.Contains(locked, table) {
				t.Errorf("the conversion holds a lock on %s while it waits behind %s: it read %s before its locks", table, want.name, table)
			}
		}
		if err := want.tx.Rollback(ctx); err != nil {
			t.Fatalf("let go of %s: %v", want.name, err)
		}
	}
}

// requireTheIssueNeedsBatchLockOrder holds writeIssueNeeds to its steps. CCKH-1 was created waiting
// on KLVN-1 by a build of the release before, which stated no tuple, so its conversion asserts that
// one dependency under its issue.created. The two projects' dependency locks are taken in lock id
// order, KLVN before CCKH (store.ProjectsInLockOrder, as docs' TestProjectsInLockOrderFollowsTheLockID
// reads that pair), the other way round from their keys, so a conversion that took them in key order
// queues behind CCKH's first; then the deployment's dependency lock; then the issue's owner lock,
// before which it has read nothing of the store, the rows or the log; and then the tuple append,
// held by the same tuple written in a transaction left open, the same repeat key. It writes no node
// and no projection row and appends no event, so it never queues behind the two issues' node rows,
// CCKH-1's blocked_by row or either project's row, each held for the whole run. The test follows the
// conversion of CCKH-1 alone: the dependency locks first (followTheDependencyLocks), which the
// store's lock order has no step for, then every other step (lockstep.Follow). It then reads the
// one tuple the conversion appended, so the run it followed is the one that committed.
func requireTheIssueNeedsBatchLockOrder(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	h := newNeedsHistory(t, database, "CCKH", "KLVN")
	h.write(t, "KLVN-1", needsWrite{event: issueCreated, changed: createdFields(nil), by: needsAlice})
	created := h.write(t, "CCKH-1", needsWrite{event: issueCreated, targets: []string{"KLVN-1"},
		changed: createdFields([]string{"KLVN-1"}), by: needsBob})
	h.nodes(t)
	var ordered []string
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		ordered, err = store.ProjectsInLockOrder(ctx, tx, []string{"CCKH", "KLVN"})
		return err
	}); err != nil {
		t.Fatalf("read the projects' lock order: %v", err)
	}
	if !slices.Equal(ordered, []string{"KLVN", "CCKH"}) {
		t.Fatalf("store.ProjectsInLockOrder orders CCKH and KLVN as %v, want KLVN first: the test needs a lock order other than the keys'", ordered)
	}

	dependency := []needsDependencyHold{
		holdNeedsDependency(t, database, "project KLVN's dependency lock", func(ctx context.Context, tx pgx.Tx) error {
			return store.LockProjectIssueDependencies(ctx, tx, "KLVN")
		}),
		holdNeedsDependency(t, database, "project CCKH's dependency lock", func(ctx context.Context, tx pgx.Tx) error {
			return store.LockProjectIssueDependencies(ctx, tx, "CCKH")
		}),
		holdNeedsDependency(t, database, "the deployment's dependency lock", store.LockDeploymentIssueDependencies),
	}
	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{
		Name: "issue CCKH-1's owner lock", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: "CCKH-1",
		Statement: lockstep.OwnerLockStatement,
		Unlocked:  []string{"issue_links", "graph_nodes", "graph_tuples", "events"},
	}, store.IssueOwner("CCKH-1"))
	stated := needsTupleOf("CCKH-1", "KLVN-1", true, created.CreatedAt, created.Actor)
	stated.SourceEvent = created.ID
	tuple := holdWrite(t, database, &lockstep.Hold{
		Name: "the needs tuple of CCKH-1's dependency", Step: lockstep.StepTuple, Taken: true,
		Statement: "insert into graph_tuples (",
	}, nil, []graphstore.Tuple{stated})
	holds := []*lockstep.Hold{owner, tuple}
	for _, issue := range []string{"CCKH-1", "KLVN-1"} {
		holds = append(holds, lockstep.HoldRow(t, database, &lockstep.Hold{Name: "issue " + issue + "'s node row", Step: lockstep.StepNode},
			`select 1 from graph_nodes where kind = $1 and id = $2 for update`, graphstore.KindIssue, issue))
	}
	holds = append(holds, lockstep.HoldRow(t, database, &lockstep.Hold{Name: "CCKH-1's blocked_by row", Step: lockstep.StepProjection},
		`select 1 from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = $2 for update`, "CCKH-1", "KLVN-1"))
	for _, project := range []string{"CCKH", "KLVN"} {
		holds = append(holds, lockstep.HoldRow(t, database, &lockstep.Hold{Name: "project " + project + "'s row", Step: lockstep.StepEvent},
			`select 1 from projects where key = $1 for update`, project))
	}

	before := newestTupleSeq(t, database)
	// The conversion's answer is written before its error is sent, and read only after Follow has
	// received that error and returned.
	var done issueNeedsDone
	pid, answered := startRun(t, database, func(ctx context.Context, database *store.Store) (BackfillReport, error) {
		var err error
		done, err = convertIssueNeeds(ctx, database, "CCKH-1", clock.Real())
		return BackfillReport{}, err
	})
	// Registered after the run's pool, so a failure lets go of every hold before that pool's close
	// waits for the run.
	t.Cleanup(func() {
		for _, held := range dependency {
			_ = held.tx.Rollback(context.Background())
		}
		for _, hold := range holds {
			hold.Release()
		}
	})
	followTheDependencyLocks(t, database, pid, answered, dependency, holds)
	finished := make(chan error, 1)
	go func() { finished <- (<-answered).err }()
	lockstep.Follow(t, database, "the conversion's writeIssueNeeds", pid, finished, holds)

	if !done.committed || len(done.refused) > 0 || done.keys[needsCaused] != 1 || done.appended[needsCaused] != 1 {
		t.Errorf("the conversion of CCKH-1 committed %t, refused %+v, decided %v and appended %v, want its one dependency appended under its create",
			done.committed, done.refused, done.keys, done.appended)
	}
	requireNeeds(t, database, "CCKH-1", before, time.Time{}, time.Time{}, []storedNeeds{causedNeeds("KLVN-1", true, created)})
}

// readyNeedsConversion writes, in project, an issue <project>-1 and an issue <project>-2 that a
// build of the release before created waiting on it and stated no tuple of, each with the node its
// create writes (graphstore.IssueNode), so the conversion of <project>-2 asserts that one dependency
// under its issue.created and appends nothing else. retracting has a write of this release create
// <project>-2 waiting on <project>-1, stating the tuple, and the release before then clear its list,
// so the conversion retracts the dependency under the clear instead. It writes no other issue's
// node, since the database may hold rows of other drives. It answers <project>-2.
func readyNeedsConversion(t *testing.T, database *store.Store, project string, retracting bool) string {
	t.Helper()
	h := newNeedsHistory(t, database, project)
	target, waiting := project+"-1", project+"-2"
	h.write(t, target, needsWrite{event: issueCreated, changed: createdFields(nil), by: needsAlice})
	create := needsWrite{event: issueCreated, targets: []string{target}, changed: createdFields([]string{target}), by: needsAlice}
	if retracting {
		create.stated = map[string]bool{target: true}
	}
	h.write(t, waiting, create)
	if retracting {
		h.write(t, waiting, needsWrite{event: "issue.updated", changed: []string{"blocked_by"}, by: needsBob})
	}
	now := time.Now().UTC()
	writeTestTuples(t, database, []graphstore.Node{
		graphstore.IssueNode(target, project, needsAlice, now), graphstore.IssueNode(waiting, project, needsAlice, now),
	}, nil)
	return waiting
}

// requireNeedsConverted converts issue (convertIssueNeeds) and fails unless it committed, refused
// nothing, and appended asserted needs assertions and retracted needs retractions out of issue.
func requireNeedsConverted(t *testing.T, database *store.Store, issue string, asserted, retracted int) {
	t.Helper()
	after := newestTupleSeq(t, database)
	done, err := convertIssueNeeds(context.Background(), database, issue, clock.Real())
	if err != nil || !done.committed || len(done.refused) > 0 {
		t.Fatalf("convert %s: committed %t, refused %+v, %v", issue, done.committed, done.refused, err)
	}
	var gotAsserted, gotRetracted int
	for _, stored := range needsSince(t, database, issue, after) {
		if stored.asserted {
			gotAsserted++
		} else {
			gotRetracted++
		}
	}
	if gotAsserted != asserted || gotRetracted != retracted {
		t.Errorf("the conversion of %s appended %d needs assertion(s) and %d retraction(s), want %d and %d",
			issue, gotAsserted, gotRetracted, asserted, retracted)
	}
}
