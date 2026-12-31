package graphcensus

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/pgdsn"
)

// StoredKind is one kind of tuple a writer of the store appends: the kind of the node the tuple is
// out of, and the tuple's own kind.
type StoredKind struct{ From, Kind string }

// StoreDrive is one run of writers of the store whose tuples TestTheSizingCountsEveryTupleTheWritersAppend
// reads off graph_tuples (writeTheStore). It is exported, with its fields, for this package's
// external test (imported_drives_test.go), which drives the sites of the API and the document
// service.
type StoreDrive struct {
	// Name is the drive as a failure names it: the site it drives, and what it drives that site
	// over where the test drives one site twice.
	Name string
	// Sites are the sites of the register of the store's writers
	// (graphstoretest.StoreWriteCallSites) whose real code the drive runs: the site Name names, and
	// every listed site that one runs in turn.
	Sites []string
	// Database is the database the drive writes, which its tuples are read off.
	Database *store.Store
	// Ready writes what the drive needs and waits for everything it wrote to land, before the
	// highest tuple is read, so nothing it writes is read as the drive's. Nil readies nothing.
	Ready func(*testing.T)
	// Drive runs the writers, and answers once everything they write has committed.
	Drive func(*testing.T)
	// Counts is, for each kind of tuple the drive appends, the terms of the sizing that count it.
	// Every kind the drive appends must be here, and every kind here must be one it appended.
	Counts map[StoredKind][]string
}

// ImportedDrives builds the drives this package's external test package runs on one rig: the
// API's and the document service's. Its value is set by this package's external test package as
// it starts (imported_drives_test.go), and writeTheStore runs the drives it builds beside its own;
// while it is nil, every site only those drives run is listed and not driven, and the test fails
// naming it.
var ImportedDrives func(*testing.T) []StoreDrive

// requireEveryListedSiteDriven fails on every site the register of the store's writers lists that
// no drive runs, naming it, so a site added to the register is a site this test drives before it
// passes; and on every site a drive says it runs that the register does not list.
func requireEveryListedSiteDriven(t *testing.T, drives []StoreDrive) {
	t.Helper()
	listed := graphstoretest.StoreWriteCallSites()
	driven := map[string][]string{}
	for _, drive := range drives {
		for _, site := range drive.Sites {
			driven[site] = append(driven[site], drive.Name)
		}
	}
	for _, site := range slices.Sorted(maps.Keys(listed)) {
		if len(driven[site]) == 0 {
			t.Errorf("the register of the store's writers (graphstoretest.StoreWriteCallSites) lists %s, and no drive of this test runs it: drive its real code here and read off graph_tuples what it appends, so a kind it appends cannot go uncounted",
				site)
		}
	}
	for _, site := range slices.Sorted(maps.Keys(driven)) {
		if _, ok := listed[site]; !ok {
			t.Errorf("%s says it runs %s, which the register of the store's writers (graphstoretest.StoreWriteCallSites) does not list",
				strings.Join(driven[site], " and "), site)
		}
	}
}

// The drives of graphstore's own writers, each run on its own over an input of this test's: the
// queued forms of the writers of the people and agents Dispatch records (QueueAuthored,
// QueueReached, QueueSessionRecorded), and the cause of a node write held for it (Caused over
// QueueNodes). Each runs as a batch of its own (store.RunWrite) in a transaction of its own, as a
// writer with no write phase runs it. QueueReached and QueueSessionRecorded take their cause in
// hand, as the settle hands them the receipt it appended before them (drivenReceipt); the write
// QueueNodes held for its cause is caused at the sentinel (graphstore.Caused), as a write no event
// recorded is.
const (
	authoredDrive        = "graphstore/people.go#QueueAuthored"
	reachedDrive         = "graphstore/people.go#QueueReached"
	sessionRecordedDrive = "graphstore/people.go#QueueSessionRecorded"
	heldNodeDrive        = "graphstore/write.go#Caused, over a node QueueNodes held for its cause"
)

// drivenReceipt is the event the reached and the recorded drives state their session under, as
// the receipt a settle appends before the session it records. No row reads it back: a drive is
// read for the kinds of tuple it appends.
const drivenReceipt = int64(9700001)

// graphstoreDrives are the drives of graphstore's own writers run on their own, over a database
// of their own: who wrote a comment a build before the store wrote, as "Dana", whose canonical
// login is dana, so the write states the recorded_as alias beside the authored_by; a sent
// attempt's session; a session a write records; and a person's node held for its cause.
func graphstoreDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	inTransaction := func(t *testing.T, what string, write func(tx pgx.Tx) error) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", what, err)
		}
		defer tx.Rollback(ctx)
		if err := write(tx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %s: %v", what, err)
		}
	}
	dana := model.Actor{Kind: "user", ID: "Dana"}
	var comment string
	var commented time.Time
	return []StoreDrive{{
		Name: authoredDrive, Sites: []string{"graphstore/people.go#QueueAuthored"},
		Database: database,
		Ready: func(t *testing.T) {
			t.Helper()
			if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'dana')`); err != nil {
				t.Fatalf("seed project CORE: %v", err)
			}
			facts.LetRowsDiffer(t, database.Pool)
			if err := database.Pool.QueryRow(ctx, `
				with issue as (
					insert into issues (key, project_key, number, title, created_by, rank)
					values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"Dana"}', 'U')
					returning key
				)
				insert into comments (issue_key, author, body) select key, '{"kind":"user","id":"Dana"}', 'A remark.' from issue
				returning id::text, created_at
			`).Scan(&comment, &commented); err != nil {
				t.Fatalf("write the comment Dana's write is recorded for: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			inTransaction(t, "record who wrote the comment", func(tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return graphstore.QueueAuthored(b, graphstore.KindComment, comment, dana, commented, graphstore.NoEvent)
				})
			})
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindComment, graphstore.TupleAuthoredBy}:    {graphstore.TupleAuthoredBy},
			{graphstore.KindPerson, graphstore.AttributeVisibility}: {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:      {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.TupleRecordedAs}:     {"author_alias"},
		},
	}, {
		Name: reachedDrive, Database: database,
		Sites: []string{"graphstore/people.go#QueueReached", "graphstore/people.go#QueueSessionRecorded"},
		Drive: func(t *testing.T) {
			inTransaction(t, "record the session a sent attempt reached", func(tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return graphstore.QueueReached(b, model.DeliveryStateSent, "ses_reached", dana, time.Now(), drivenReceipt)
				})
			})
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
			{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
		},
	}, {
		Name: sessionRecordedDrive, Database: database,
		Sites: []string{"graphstore/people.go#QueueSessionRecorded"},
		Drive: func(t *testing.T) {
			inTransaction(t, "record a session a write names", func(tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return graphstore.QueueSessionRecorded(b, "ses_recorded", dana, time.Now(), drivenReceipt)
				})
			})
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
			{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
		},
	}, {
		Name: heldNodeDrive, Database: database,
		Sites: []string{"graphstore/write.go#Caused"},
		Drive: func(t *testing.T) {
			inTransaction(t, "write a person's node held for its cause", func(tx pgx.Tx) error {
				write := graphstore.PlanUncaused(
					[]graphstore.Node{graphstore.PersonNode("erin", dana, time.Now(), graphstore.NoEvent)}, nil)
				if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					graphstore.QueueNodes(b, write)
					return nil
				}); err != nil {
					return err
				}
				return graphstore.Caused(ctx, tx, write, graphstore.NoEvent)
			})
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindPerson, graphstore.AttributeVisibility}: {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:      {graphstore.KindPerson},
		},
	}}
}

// The drives of the lens catalogue's writer, of the backfill's passes over what a process of the
// release before leaves of a run and of a prevented_by, and of the block-index tick's sweep of the
// lenses such a process leaves stale when it removes a document, each a site no drive over the
// seeded history or the API runs.
const (
	addLensKindDrive      = "graphstore/lens_catalogue.go#AddLensKind"
	owedRunDrive          = "graphcensus/backfill.go#writeOwedRun"
	runFramesDrive        = "graphcensus/backfill.go#writeRunFrames"
	goneRunDrive          = "graphcensus/backfill.go#writeGoneRun"
	endedPreventionsDrive = "graphcensus/backfill.go#writeEndedPreventions"
	staleLensSweepDrive   = "graphcensus/orphans.go#StateStaleLensesGone"
)

// runAndCatalogueDrives are those drives, over a database of their own, one after another: a kind
// added to the lens catalogue as `envoy-dispatch lens-kind-add` adds one, its lens_kind node and
// the constraint node of its source, which the term lens_kind counts; then the backfill's passes
// over the rows a process of the release before writes of a run during a roll (olderPodRun): the
// node of a run it recorded with no node, written through graphstore.WriteRun with a frame value of
// its one frame, which the terms interaction and frame count, and the node of its asker, the first
// write of alice in this database, which the term person counts; the value of a frame it appended
// to a run this build gave its node, which the term frame counts; and the gone state of a run whose
// row it deleted, which the term interaction counts. Then the backfill's retraction of the
// prevented_by at a check of a document that process retired and at a check its version dropped
// (seedEndedPreventions), which the term risk counts. Last, the block-index tick's sweep of the
// stale lenses (StateStaleLensesGone) over one lens on a document that process removed, stating
// nothing (seedOrphan): the lens's gone state, which the term lens counts.
func runAndCatalogueDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	pass := func(backfill func(context.Context, *store.Store) (KindBackfill, error)) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			if done, err := backfill(ctx, database); err != nil {
				t.Fatalf("backfill the %s kind: %v", done.Kind, err)
			} else if done.Rows == 0 {
				t.Fatalf("the backfill of the %s kind wrote nothing, where the drive readied a row it owes", done.Kind)
			}
		}
	}
	return []StoreDrive{{
		Name: addLensKindDrive, Sites: []string{"graphstore/lens_catalogue.go#AddLensKind"},
		Database: database,
		Drive: func(t *testing.T) {
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := graphstore.AddLensKind(ctx, tx, graphstore.LensKind{
					ID: "sizing-kind", Words: "Weigh what the store holds against what it costs.",
					Source: "The sizing of the store", Reference: "its tuples a day",
				}, time.Now().UTC())
				return err
			}); err != nil {
				t.Fatalf("add a kind to the lens catalogue: %v", err)
			}
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindLensKind, graphstore.AttributeVisibility}:   {graphstore.KindLensKind},
			{graphstore.KindLensKind, graphstore.AttributeState}:        {graphstore.KindLensKind},
			{graphstore.KindLensKind, graphstore.AttributeWords}:        {graphstore.KindLensKind},
			{graphstore.KindLensKind, graphstore.TupleConstrainedBy}:    {graphstore.KindLensKind},
			{graphstore.KindConstraint, graphstore.AttributeVisibility}: {graphstore.KindLensKind},
			{graphstore.KindConstraint, graphstore.AttributeState}:      {graphstore.KindLensKind},
			{graphstore.KindConstraint, graphstore.AttributeStandard}:   {graphstore.KindLensKind},
			{graphstore.KindConstraint, graphstore.AttributeReference}:  {graphstore.KindLensKind},
		},
	}, {
		Name: owedRunDrive, Sites: []string{"graphcensus/backfill.go#writeOwedRun", "graphstore/interaction.go#WriteRun"},
		Database: database,
		Ready:    func(t *testing.T) { olderPodRun(t, database, alice, "CORE", "who answers this?", "Half an answer.") },
		Drive:    pass(backfillRuns),
		Counts: map[StoredKind][]string{
			{graphstore.KindInteraction, graphstore.AttributeVisibility}: {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeState}:      {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeProject}:    {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeWords}:      {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeEndsAt}:     {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeSource}:     {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.TupleAuthoredBy}:     {graphstore.KindInteraction},
			{graphstore.KindInteraction, graphstore.AttributeFrame}:      {graphstore.AttributeFrame},
			{graphstore.KindPerson, graphstore.AttributeVisibility}:      {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:           {graphstore.KindPerson},
		},
	}, {
		Name: runFramesDrive, Sites: []string{"graphcensus/backfill.go#writeRunFrames"},
		Database: database,
		Ready: func(t *testing.T) {
			framed := olderPodRun(t, database, alice, "", "and this one?", "One ")
			giveRunItsNode(t, database, framed)
			appendOlderPodFrame(t, database, framed, 2, "two.")
		},
		Drive:  pass(backfillRunFrames),
		Counts: map[StoredKind][]string{{graphstore.KindInteraction, graphstore.AttributeFrame}: {graphstore.AttributeFrame}},
	}, {
		Name: goneRunDrive, Sites: []string{"graphcensus/backfill.go#writeGoneRun"},
		Database: database,
		Ready: func(t *testing.T) {
			deleted := olderPodRun(t, database, alice, "", "asked and deleted an hour on", "Gone ")
			giveRunItsNode(t, database, deleted)
			if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1::uuid`, deleted); err != nil {
				t.Fatalf("delete run %s as an older pod's sweep does: %v", deleted, err)
			}
		},
		Drive:  pass(backfillGoneRuns),
		Counts: map[StoredKind][]string{{graphstore.KindInteraction, graphstore.AttributeState}: {graphstore.KindInteraction}},
	}, {
		Name: endedPreventionsDrive, Sites: []string{"graphcensus/backfill.go#writeEndedPreventions"},
		Database: database,
		Ready:    func(t *testing.T) { seedEndedPreventions(t, database) },
		Drive:    pass(backfillEndedPreventions),
		Counts:   map[StoredKind][]string{{graphstore.KindRisk, graphstore.TuplePreventedBy}: {graphstore.KindRisk}},
	}, {
		Name: staleLensSweepDrive, Sites: []string{"graphcensus/orphans.go#StateStaleLensesGone", "graphstore/write.go#WriteState"},
		Database: database,
		Ready: func(t *testing.T) {
			seedOrphan(t, database, "lensed-md", "00000000-0000-4000-8000-0000000005a1")
		},
		Drive: func(t *testing.T) {
			if stated, err := StateStaleLensesGone(ctx, database); err != nil || stated != 1 {
				t.Fatalf("the sweep of the stale lenses stated %d nodes gone (%v), want the one stale lens", stated, err)
			}
		},
		Counts: map[StoredKind][]string{{graphstore.KindLens, graphstore.AttributeState}: {graphstore.KindLens}},
	}}
}

// commandBarRunDrives count creation and expiration separately. The sweep starts
// with an existing node, so a missed expiration cannot look like a new write.
func commandBarRunDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	const (
		id     = "00000000-0000-4000-8000-000000000188"
		login  = "run-sizer"
		create = "goingrun/interaction.go#writeGoingRunInteraction"
		sweep  = "goingrun/interaction.go#sweepGoingConversation"
	)
	return []StoreDrive{{
		Name: create, Sites: []string{create}, Database: database,
		Ready: func(t *testing.T) {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into projects (key, name, default_assignee) values ('RUNS', 'Run sizing', $1)
			`, login); err != nil {
				t.Fatalf("create the command-bar run's project: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			ctx := t.Context()
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := goingrun.Create(ctx, tx, goingrun.NewRun{
					ID: id, Asker: model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}}, Words: "What changed?", Level: "standard", Mode: "ask",
					Context: &goingrun.Context{Project: "RUNS"},
				}, goingrun.Grant{Kind: "header", Login: login})
				return err
			}); err != nil {
				t.Fatalf("create command-bar run: %v", err)
			}
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindInteraction, graphstore.AttributeVisibility}:   {"command_bar_run"},
			{graphstore.KindInteraction, graphstore.AttributeState}:        {"command_bar_run"},
			{graphstore.KindInteraction, graphstore.AttributeProject}:      {"command_bar_run"},
			{graphstore.KindInteraction, graphstore.AttributeSource}:       {"command_bar_run"},
			{graphstore.KindInteraction, graphstore.AttributeConversation}: {"command_bar_run"},
			{graphstore.KindInteraction, graphstore.TupleAuthoredBy}:       {"command_bar_run"},
			{graphstore.KindPerson, graphstore.AttributeVisibility}:        {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:             {graphstore.KindPerson},
		},
	}, {
		Name: sweep, Sites: []string{sweep}, Database: database,
		Ready: func(t *testing.T) {
			aged, err := database.Pool.Exec(t.Context(), `
				update going_runs set created_at = now() - interval '8 days' where id = $1
			`, id)
			if err != nil || aged.RowsAffected() != 1 {
				t.Fatalf("age the command-bar run: %v, %v; want one row", aged, err)
			}
		},
		Drive: func(t *testing.T) {
			if err := goingrun.Sweep(t.Context(), database.Pool); err != nil {
				t.Fatalf("sweep the expired command-bar run: %v", err)
			}
		},
		Counts: map[StoredKind][]string{{graphstore.KindInteraction, graphstore.AttributeState}: {"command_bar_run"}},
	}}
}

func lateCopyDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	const site = "outbox/late_copies.go#nameSessions"
	return []StoreDrive{{
		Name: site, Sites: []string{site, "graphstore/write.go#Write"}, Database: database,
		Ready: func(t *testing.T) {
			if _, err := database.Pool.Exec(t.Context(), `
				insert into projects (key, name, default_assignee) values ('LATE', 'Late copies', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank, route) values
					('LATE-1', 'LATE', 1, 'One', '{"kind":"user","id":"alice"}', 'U', 'session:ses_late');
				create sequence failed_records;
				create function fail_the_record_while_routed() returns trigger language plpgsql as $$
				begin
					if new.published_at is not null and exists (select from issues where key = new.issue_key and route is not null) then
						perform nextval('failed_records');
						raise exception 'the record fails';
					end if;
					return new;
				end $$;
				create trigger fail_the_record_while_routed before update on events
					for each row execute function fail_the_record_while_routed();
			`); err != nil {
				t.Fatalf("route an issue to a session and make its record fail: %v", err)
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				_, err := events.NewBroker().Append(t.Context(), tx, model.Event{
					IssueKey: new("LATE-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-4000-8000-000000000195", Body: "A late copy."}},
				})
				return err
			}); err != nil {
				t.Fatalf("append the comment's event: %v", err)
			}
		},
		Drive: func(t *testing.T) {
			defer startOutbox(t, database)()
			await := func(what, holds string) {
				t.Helper()
				testwait.Until(t, what, func() (bool, bool) {
					var held bool
					if err := database.Pool.QueryRow(t.Context(), holds).Scan(&held); err != nil {
						t.Fatalf("read %s: %v", what, err)
					}
					return held, held
				})
			}
			await("the record of the session's copy to fail", `select is_called from failed_records`)
			if _, err := database.Pool.Exec(t.Context(), `update issues set route = null where key = 'LATE-1'`); err != nil {
				t.Fatalf("take the issue's route away: %v", err)
			}
			await("the event to name the session", `select 'notifications.agent.ses_late' = any(published_destinations) from events`)
		},
		Counts: map[StoredKind][]string{{graphstore.KindComment, graphstore.TupleDeliveredTo}: {"bus_delivery"}},
	}}
}

// The seed's three sites, each a drive of its own over one run of the seed.
const (
	seedDocumentsDrive   = "cmd/dispatch-seed/write_docs.go#writeDocument"
	seedFollowersDrive   = "cmd/dispatch-seed/write_items.go#writeFollowerNodes"
	seedCommentsDrive    = "cmd/dispatch-seed/write_items.go#writeComments"
	seedInboxReaderDrive = "cmd/dispatch-seed/inbox_reader.go#writeReaderConversations"
)

// seedScale is the scale the seed runs at, the one these drives were measured on: it writes four
// issues, eight documents, sixteen asks with their followers and seventy-four comments, the asks
// and the comments each in one batch (cmd/dispatch-seed's batchItems). At this scale every count
// of its data set, the Legion history's among them, is at least one, and the command refuses a
// scale below its minScale, 0.0001.
const seedScale = "0.0002"

// seedStatementSpace is a run of whitespace in a statement, which the seed's waits fold.
var seedStatementSpace = regexp.MustCompile(`\s+`)

const seedApplication = "graphcensus-seed-run"

func TestSeedChildSelectsApplicationNameAfterConnectionExpansion(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../../../cmd/dispatch-seed"})
	for _, row := range []struct {
		name        string
		query       string
		application string
	}{
		{"mixed-case timeout key", "Statement_Timeout=7&application_name=dsn-name", "seed-child-identity"},
		{"explicit empty identity", "application_name=dsn-name", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			dsn := database.Pool.Config().ConnString()
			separator := "?"
			if strings.Contains(dsn, "?") {
				separator = "&"
			}
			dsn += separator + row.query
			timeouts := storetest.RecordStatementTimeouts(t, database, "projects", "insert")
			writes, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer writes.Rollback(context.Background())
			if _, err := writes.Exec(t.Context(), `lock table issues in share mode`); err != nil {
				t.Fatal(err)
			}
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(t.Context(), `lock table projects in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			process := cmdtest.Start(t, "dispatch-seed", exec.Command(binary,
				"--database-url", dsn, "--scale", seedScale, "--no-migrate", "--application-name", row.application))
			testwait.Until(t, "the named seed child to queue behind the held projects table", func() (int, bool) {
				select {
				case <-process.Exited:
					t.Fatalf("the seed exited before reaching the projects read:\n%s", process.Output)
				default:
				}
				count, err := storetest.LockWaitersFrom(t.Context(), holder, row.application)
				if err != nil {
					t.Fatal(err)
				}
				return count, count > 0
			})
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			seen := testwait.Until(t, "the seed's project write to record its statement_timeout", func() ([]time.Duration, bool) {
				select {
				case <-process.Exited:
					t.Fatalf("the seed exited before its project write committed:\n%s", process.Output)
				default:
				}
				seen := timeouts(database.Pool)
				return seen, len(seen) > 0
			})
			for _, timeout := range seen {
				if timeout != 0 {
					t.Errorf("the seed's project write ran with statement_timeout %s, want 0", timeout)
				}
			}
			if err := process.Cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			process.WaitExit(t, "the identity and timeout proof killed its held seed")
		})
	}
}

// seedRunDrives are the seed's sites, each a drive of its own: three over one run of the seed on
// an empty database of its own, and the inbox reader's over a run of its own (inboxReaderDrive).
// The seed is package main, which no package can import, so the test builds its binary
// (cmdtest.BuildCommand) and runs it as `go run ./cmd/dispatch-seed` would, at seedScale with
// --no-migrate, storetest's database being migrated already.
//
// One run writes all three, in this order and each in transactions of its own: its documents
// (writeDocument), then its asks, with what each states and the session nodes of their followers
// (writeAsks, writeFollowerNodes), then its comments (writeComments). Before the run starts the
// test holds the asks and the comments tables in share mode (holdSeedTable), which no read and no
// row lock conflicts with and every insert does, so the seed writes its documents and queues at
// its first insert into asks: what it appended by then is writeDocument's. Let go, it writes its
// asks and their followers' nodes and queues at its first insert into comments, whose batch's
// store write comes before that insert and has not committed: what it appended by then is
// writeAsks' and writeFollowerNodes'. Let go of that hold, it writes its comments, its messages
// and the rest of its data set, whose deliveries answer and decline asks through asks.Settle, and
// exits: what it appended since is writeComments', writeMessages' and Settle's. A scale too small
// to reach one of the three would leave that drive appending none of what its Counts say it does,
// and the test fails on it.
func seedRunDrives(t *testing.T) []StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	var process *cmdtest.Process
	var binary string
	var asks, comments pgx.Tx
	return []StoreDrive{{
		Name: seedDocumentsDrive, Database: database,
		Sites: []string{"cmd/dispatch-seed/write_docs.go#writeDocument", "cmd/dispatch-seed/write_core.go#writeIssues",
			"refs/blocks.go#Queue", "graphstore/write.go#Caused"},
		Ready: func(t *testing.T) {
			t.Helper()
			binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../../../cmd/dispatch-seed"})
			asks, comments = holdSeedTable(t, database, "asks"), holdSeedTable(t, database, "comments")
		},
		Drive: func(t *testing.T) {
			t.Helper()
			process = startSeed(t, binary, database, "--scale", seedScale)
			seedQueuedAt(t, database, process, asks, "asks", "insert into asks")
		},
		// The issues' nodes, which the seed writes before their documents, each document's node,
		// and each document's latest version, indexed as its first: the blocks it states afresh and
		// the references they hold. Every node of the seed is in its project.
		Counts: map[StoredKind][]string{
			{graphstore.KindIssue, graphstore.AttributeVisibility}:    {graphstore.KindIssue},
			{graphstore.KindIssue, graphstore.AttributeState}:         {graphstore.KindIssue},
			{graphstore.KindIssue, graphstore.AttributeProject}:       {graphstore.KindIssue},
			{graphstore.KindArtifact, graphstore.AttributeVisibility}: {graphstore.KindArtifact},
			{graphstore.KindArtifact, graphstore.AttributeState}:      {graphstore.KindArtifact},
			{graphstore.KindArtifact, graphstore.AttributeProject}:    {graphstore.KindArtifact},
			{refs.BlockNodeKind, graphstore.AttributeState}:           {"block"},
			{refs.BlockNodeKind, refs.TupleInDocument}:                {"block"},
			{refs.BlockNodeKind, graphstore.TuplePartOf}:              {"block"},
			{refs.BlockNodeKind, "mentions"}:                          {"block_ref"},
		},
	}, {
		Name: seedFollowersDrive, Database: database,
		Sites: []string{"cmd/dispatch-seed/write_items.go#writeFollowerNodes", "cmd/dispatch-seed/write_items.go#writeAsks",
			"graphstore/write.go#Write"},
		Drive: func(t *testing.T) {
			t.Helper()
			if err := asks.Rollback(ctx); err != nil {
				t.Fatalf("let go of the hold on asks: %v", err)
			}
			seedQueuedAt(t, database, process, comments, "comments", "insert into comments")
		},
		// The asks' nodes, which their batch writes before its rows, with what the server's create
		// states of each - the documents it is anchored to, owned by and part of, and who asked it -
		// and, for an ask the seed writes answered or resolved, its answer state, the answer or the
		// resolution and the answerer, as asks.Settle states them; the node of the seed's one
		// person, who asks and answers every seeded ask; and the session nodes of their followers,
		// with each ask's followed_by to its follower.
		Counts: map[StoredKind][]string{
			{graphstore.KindAsk, graphstore.AttributeVisibility}:     {graphstore.KindAsk},
			{graphstore.KindAsk, graphstore.AttributeState}:          {graphstore.KindAsk},
			{graphstore.KindAsk, graphstore.AttributeProject}:        {graphstore.KindAsk},
			{graphstore.KindAsk, graphstore.TupleAuthoredBy}:         {"ask_opened"},
			{graphstore.KindAsk, graphstore.TupleAnchoredTo}:         {"ask_opened"},
			{graphstore.KindAsk, graphstore.TupleOwnedBy}:            {"ask_opened"},
			{graphstore.KindAsk, graphstore.TuplePartOf}:             {"ask_opened"},
			{graphstore.KindAsk, graphstore.TupleAnswerState}:        {"answer", "ask_resolved"},
			{graphstore.KindAsk, graphstore.TupleAnswer}:             {"answer"},
			{graphstore.KindAsk, graphstore.TupleSelected}:           {"answer"},
			{graphstore.KindAsk, graphstore.TupleAnsweredAt}:         {"answer"},
			{graphstore.KindAsk, graphstore.TupleAnsweredBy}:         {"answer"},
			{graphstore.KindAsk, graphstore.TupleDecidedBy}:          {"answer"},
			{graphstore.KindAsk, graphstore.TupleResolution}:         {"ask_resolved"},
			{graphstore.KindAsk, graphstore.TupleFollowedBy}:         {"ask_follower"},
			{graphstore.KindPerson, graphstore.AttributeVisibility}:  {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:       {graphstore.KindPerson},
			{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
			{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
		},
	}, {
		Name: seedCommentsDrive, Database: database,
		Sites: []string{"cmd/dispatch-seed/write_items.go#writeComments", "cmd/dispatch-seed/write_items.go#writeMessages",
			"asks/settle.go#Queue", "graphstore/write.go#Write"},
		Drive: func(t *testing.T) {
			t.Helper()
			if err := comments.Rollback(ctx); err != nil {
				t.Fatalf("let go of the hold on comments: %v", err)
			}
			process.WaitExit(t, "the hold on comments was let go")
			if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
				t.Fatalf("the seed exited %d; it wrote:\n%s", code, process.Output.String())
			}
		},
		// The comments, as the comment path states one, in their project, and the posts of the
		// issue threads, which the seed writes after its comments as issue comments too, so each
		// states what a comment on an issue states; the person who wrote them is the seed's one
		// person, whose node the asks already made. Then the deliveries' answers and declines of
		// asks, which the one writer of an answer state states on each ask's node (asks.Settle).
		Counts: map[StoredKind][]string{
			{graphstore.KindComment, graphstore.AttributeVisibility}: {"comment"},
			{graphstore.KindComment, graphstore.AttributeState}:      {"comment"},
			{graphstore.KindComment, graphstore.AttributeProject}:    {"comment"},
			{graphstore.KindComment, graphstore.TupleAuthoredBy}:     {graphstore.TupleAuthoredBy},
			{graphstore.KindComment, graphstore.TupleAnchoredTo}:     {graphstore.TupleAnchoredTo},
			{graphstore.KindComment, graphstore.TupleOwnedBy}:        {graphstore.TupleOwnedBy},
			{graphstore.KindAsk, graphstore.TupleAnswerState}:        {"answer", "ask_resolved"},
			{graphstore.KindAsk, graphstore.TupleAnswer}:             {"answer"},
			{graphstore.KindAsk, graphstore.TupleSelected}:           {"answer"},
			{graphstore.KindAsk, graphstore.TupleAnsweredAt}:         {"answer"},
			{graphstore.KindAsk, graphstore.TupleAnsweredBy}:         {"answer"},
			{graphstore.KindAsk, graphstore.TupleDecidedBy}:          {"answer"},
			{graphstore.KindAsk, graphstore.TupleResolution}:         {"ask_resolved"},
		},
	}, inboxReaderDrive(t)}
}

func startSeed(t *testing.T, binary string, database *store.Store, arguments ...string) *cmdtest.Process {
	t.Helper()
	bare, password, given, err := pgdsn.WithoutPassword(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	if _, selected := os.LookupEnv("PGSERVICE"); given && selected {
		t.Fatal("a URL password and PGSERVICE cannot be used together")
	}
	seed := exec.Command(binary, append([]string{"--database-url", bare, "--application-name", seedApplication, "--no-migrate"}, arguments...)...)
	if given {
		seed.Env = append(os.Environ(), "PGPASSWORD="+password)
	}
	return cmdtest.Start(t, "dispatch-seed", seed)
}

const inboxReaderLogin = "inbox-reader@example.com"

func inboxReaderDrive(t *testing.T) StoreDrive {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	var process *cmdtest.Process
	var comments pgx.Tx
	return StoreDrive{
		Name: seedInboxReaderDrive, Database: database,
		Sites: []string{seedInboxReaderDrive, "cmd/dispatch-seed/write_items.go#writeComments",
			"cmd/dispatch-seed/write_items.go#writeMessages", "asks/settle.go#Queue", "graphstore/write.go#Write"},
		Ready: func(t *testing.T) {
			t.Helper()
			binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../../../cmd/dispatch-seed"})
			comments = holdSeedTable(t, database, "comments")
			process = startSeed(t, binary, database, "--profile", "expert-press", "--scale", seedScale, "--inbox-reader", inboxReaderLogin)
			seedQueuedAt(t, database, process, comments, "comments", "insert into comments")
		},
		Drive: func(t *testing.T) {
			t.Helper()
			if err := comments.Rollback(ctx); err != nil {
				t.Fatalf("let go of the hold on comments: %v", err)
			}
			process.WaitExit(t, "the hold on comments was let go")
			if code := process.Cmd.ProcessState.ExitCode(); code != 0 {
				t.Fatalf("the seed exited %d; it wrote:\n%s", code, process.Output.String())
			}
		},
		Counts: map[StoredKind][]string{
			{graphstore.KindComment, graphstore.AttributeVisibility}: {"comment"},
			{graphstore.KindComment, graphstore.AttributeState}:      {"comment"},
			{graphstore.KindComment, graphstore.AttributeProject}:    {"comment"},
			{graphstore.KindComment, graphstore.AttributeParties}:    {"comment"},
			{graphstore.KindComment, graphstore.TupleAuthoredBy}:     {graphstore.TupleAuthoredBy},
			{graphstore.KindComment, graphstore.TupleAnchoredTo}:     {graphstore.TupleAnchoredTo},
			{graphstore.KindComment, graphstore.TupleOwnedBy}:        {graphstore.TupleOwnedBy},
			{graphstore.KindAsk, graphstore.TupleAnswerState}:        {"answer"},
			{graphstore.KindAsk, graphstore.TupleAnswer}:             {"answer"},
			{graphstore.KindAsk, graphstore.TupleSelected}:           {"answer"},
			{graphstore.KindAsk, graphstore.TupleAnsweredAt}:         {"answer"},
			{graphstore.KindAsk, graphstore.TupleAnsweredBy}:         {"answer"},
			{graphstore.KindAsk, graphstore.TupleDecidedBy}:          {"answer"},
			{graphstore.KindPerson, graphstore.AttributeVisibility}:  {graphstore.KindPerson},
			{graphstore.KindPerson, graphstore.AttributeState}:       {graphstore.KindPerson},
			{graphstore.KindSession, graphstore.AttributeVisibility}: {graphstore.KindSession},
			{graphstore.KindSession, graphstore.AttributeState}:      {graphstore.KindSession},
		},
	}
}

func holdSeedTable(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold on %s: %v", table, err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `lock table `+pgx.Identifier{table}.Sanitize()+` in share mode`); err != nil {
		t.Fatalf("hold %s in share mode: %v", table, err)
	}
	return tx
}

func seedQueuedAt(t *testing.T, database *store.Store, process *cmdtest.Process, holder pgx.Tx, table, statement string) {
	t.Helper()
	ctx := context.Background()
	queue := testwait.Until(t, "the seed to queue behind the hold on "+table, func() (seedQueue, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the seed exited before it queued behind the hold on %s; it wrote:\n%s", table, process.Output.String())
		default:
		}
		rows, err := database.Pool.Query(ctx, `
			select pid from pg_stat_activity where datname = current_database() and application_name = $1
		`, seedApplication)
		if err != nil {
			t.Fatalf("read the seed's backends: %v", err)
		}
		backends, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the seed's backends: %v", err)
		}
		queue := seedQueue{backends: backends, output: process.Output}
		for _, pid := range backends {
			queued, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatalf("read whether the seed's backend %d queued behind the hold on %s: %v", pid, table, err)
			}
			if queued {
				queue.queued = pid
				return queue, true
			}
		}
		return queue, false
	})
	var waited string
	if err := database.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, queue.queued).Scan(&waited); err != nil {
		t.Fatalf("read the statement the seed's backend %d waits at behind the hold on %s: %v", queue.queued, table, err)
	}
	if folded := strings.TrimSpace(seedStatementSpace.ReplaceAllString(strings.ToLower(waited), " ")); !strings.HasPrefix(folded, statement) {
		t.Fatalf("the seed waits behind the hold on %s at %q, not at its first %s: what it appended so far is not the sites before it alone",
			table, folded, statement)
	}
}

type seedQueue struct {
	backends []uint32
	queued   uint32
	output   *cmdtest.LockedBuffer
}

func (q seedQueue) String() string {
	return fmt.Sprintf("the seed's backends %v, none queued behind the hold; the seed wrote:\n%s", q.backends, q.output)
}
