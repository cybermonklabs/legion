//go:build testhooks

package store

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

func plantEntries(t *testing.T, database *Store, session string, projects ...string) {
	t.Helper()
	for index, project := range slices.Backward(projects) {
		actor := map[string]any{"kind": "session", "id": session}
		if project != "" {
			actor["project"] = project
		}
		plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": actor, "created_at": fmt.Sprintf("2020-01-01T00:00:%02dZ", index)})
	}
}

func plantSilentEntries(t *testing.T, database *Store, session string, count int64) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at)
			select 0, 'issue.updated', jsonb_build_object('kind', 'session', 'id', $1::text), '{}', false, '2019-01-01'::timestamptz + n * interval '1 second'
			from generate_series(1, $2::bigint) n`, session, count)
		return err
	}); err != nil {
		t.Fatalf("store the entries of %s: %v", session, err)
	}
}

// TestTheKeyFillPlacesASessionByItsEarliestNotedEntry: entries are stored newest first, so the first one that a walk of
// the table meets is not the earliest. The control is the fill without the step.
func TestTheKeyFillPlacesASessionByItsEarliestNotedEntry(t *testing.T) {
	t.Parallel()
	for _, fill := range []struct {
		name  string
		steps func([]keyFill) []keyFill
		want  map[string]string
	}{
		{"every step", func(fills []keyFill) []keyFill { return fills }, map[string]string{
			"noted third":             "SEEDB broker - {SEEDB}",
			"noted two":               "SEEDB broker - {SEEDA,SEEDB}",
			"noted a gone one first":  "SEEDA broker - {GONE,SEEDA}",
			"noted a gone one alone":  "- - - {GONE}",
			"listed by other tokens":  "- - - {SEEDB}",
			"placed by a later use":   "SEEDA broker - {SEEDA,SEEDB}",
			"message of noted third":  "SEEDB",
			"message of other tokens": "-",
		}},
		{"control: without the step", func(fills []keyFill) []keyFill {
			return slices.DeleteFunc(fills, func(fill keyFill) bool { return fill.places != "" })
		}, map[string]string{
			"noted third":             "- - - {SEEDB}",
			"noted two":               "- - - {SEEDA,SEEDB}",
			"noted a gone one first":  "- - - {GONE,SEEDA}",
			"noted a gone one alone":  "- - - {GONE}",
			"listed by other tokens":  "- - - {SEEDB}",
			"placed by a later use":   "SEEDA broker - {SEEDA,SEEDB}",
			"message of noted third":  "-",
			"message of other tokens": "-",
		}},
	} {
		t.Run(fill.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			fillClock(t, database)
			plantEntries(t, database, "noted third", "", "", "SEEDB")
			plantEntries(t, database, "noted two", "", "SEEDB", "SEEDA")
			plantEntries(t, database, "noted a gone one first", "GONE", "SEEDA")
			plantEntries(t, database, "noted a gone one alone", "GONE")
			plantEntries(t, database, "listed by other tokens", "", "")
			plantEntries(t, database, "placed by a later use", "SEEDB")
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys) values
				('listed by other tokens', null, null, '{SEEDB}'), ('placed by a later use', 'SEEDA', true, '{SEEDA}')`)
			messages := map[string]string{
				"message of noted third":  "9f000000-0000-4000-8000-000000000001",
				"message of other tokens": "9f000000-0000-4000-8000-000000000002",
			}
			for name, session := range map[string]string{"message of noted third": "noted third", "message of other tokens": "listed by other tokens"} {
				plant(t, database, "messages", map[string]any{"id": messages[name], "target": "session:s-reader", "body": "a direct message",
					"author": map[string]any{"kind": "session", "id": session}})
			}

			if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fill.steps(rowSecurityKeyFills())); err != nil {
				t.Fatalf("fill the keys: %v", err)
			}
			for name, want := range fill.want {
				if id, message := messages[name]; message {
					contentWant(t, database, `select coalesce(project_key, '-') from messages where id = '`+id+`'`, want)
				} else if held := readSessionRow(t, database, name); held != want {
					t.Errorf("the session %q holds %q, want %q", name, held, want)
				}
			}
		})
	}
}

// TestTheKeyFillRecordsASessionThatWroteBeforeItsRowAndNoOther: the table is there before the server records uses, so a
// session can write after the migration and still have no row. Of a session whose use is recorded, a later entry says
// nothing new, and least of all that nobody knows its person.
func TestTheKeyFillRecordsASessionThatWroteBeforeItsRowAndNoOther(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	fillClock(t, database)
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: "recorded", Person: "carol", Project: "SEEDB", Projects: []string{"SEEDB"}, Broker: true}); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{"recorded", "without a row"} {
		plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "session", "id": session, "project": "SEEDB"}})
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()[:2]); err != nil {
		t.Fatalf("fill the sessions: %v", err)
	}
	for session, want := range map[string]string{"recorded": "SEEDB broker carol {SEEDB}", "without a row": "SEEDB broker - {SEEDB}"} {
		if held := readSessionRow(t, database, session); held != want {
			t.Errorf("the session %q holds %q, want %q", session, held, want)
		}
	}
}

// TestNoNumberOfSilentEntriesStopsTheStepThatPlacesSessions: the control reads one page, which ends before the entry
// that notes a project.
func TestNoNumberOfSilentEntriesStopsTheStepThatPlacesSessions(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	fillClock(t, database)
	const entries = 3*sessionPageEntries + 1
	for _, session := range []string{"late", "silent"} {
		plantSilentEntries(t, database, session, entries)
		changeRow(t, database, `insert into agent_sessions (id, target_project_keys) values ($1, '{SEEDB}')`, session)
	}
	plantEntries(t, database, "late", "SEEDB")

	var unfinished []sessionPlace
	if err := database.fillBriefly(t.Context(), nil, func(tx pgx.Tx) (err error) {
		unfinished, _, err = placeSessionsIn(t.Context(), tx, []sessionPlace{{Session: "late"}}, sessionPageEntries)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if held := readSessionRow(t, database, "late"); len(unfinished) != 1 || unfinished[0].At == nil || held != "- - - {SEEDB}" {
		t.Fatalf("control: one page leaves %+v and the row %q, want the session unfinished and without a project", unfinished, held)
	}

	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()[:2]); err != nil {
		t.Fatalf("fill the sessions: %v", err)
	}
	for session, want := range map[string]string{"late": "SEEDB broker - {SEEDB}", "silent": "- - - {SEEDB}"} {
		if held := readSessionRow(t, database, session); held != want {
			t.Errorf("the session %q holds %q, want %q", session, held, want)
		}
	}
	if record := readKeyFill(t, database, "agent_sessions_projects"); !record.done {
		t.Errorf("the step stands at %+v, want it done beside a session that it cannot place", record)
	}
}

func TestASessionIsPlacedWhereOnlyTheFirstRunOfAConnectionOutlastsItsLimit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	fillClock(t, database)
	changeRow(t, database, `insert into agent_sessions (id, target_project_keys) values ('cold', '{SEEDB}')`)
	plantEntries(t, database, "cold", "SEEDB")
	slowFirstRun(t, database, "agent_sessions", "true")
	if err := database.PlaceSessions(testwait.Context(t), []string{"cold"}, nil, nil); err != nil {
		t.Fatalf("the step gave up, want a later try on the same connection to finish: %v", err)
	}
	requireSlowFirstRun(t, database)
	if held, want := readSessionRow(t, database, "cold"), "SEEDB broker - {SEEDB}"; held != want {
		t.Errorf("the session holds %q, want %q", held, want)
	}
}

// TestAUseThatPlacesASessionWinsOverItsOldEntries: the use commits after the statement has read the session as unplaced.
func TestAUseThatPlacesASessionWinsOverItsOldEntries(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedContentProjects(t, database)
	plantEntries(t, database, "used", "SEEDB")
	changeRow(t, database, `insert into agent_sessions (id, target_project_keys) values ('used', '{SEEDB}')`)
	user, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer user.Rollback(context.Background())
	if _, err := user.Exec(ctx, `update agent_sessions set project_key = 'SEEDA', placed_by_broker = true, target_project_keys = '{SEEDA,SEEDB}' where id = 'used'`); err != nil {
		t.Fatal(err)
	}
	placed := make(chan error, 1)
	go func() {
		placed <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local transaction_timeout = '1min'`); err != nil {
				return err
			}
			_, _, err := placeSessionsIn(ctx, tx, []sessionPlace{{Session: "used"}}, sessionPageEntries)
			return err
		})
	}()
	testwait.UntilBeforeAnswer(t, "the statement to wait for the use", "the statement", placed, func() (bool, bool) {
		var waiting bool
		if err := user.QueryRow(ctx, waitingBehind("pg_backend_pid()")+`select exists (select from waiting)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := user.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the statement after the use", placed); err != nil {
		t.Fatal(err)
	}
	if held, want := readSessionRow(t, database, "used"), "SEEDA broker - {SEEDA,SEEDB}"; held != want {
		t.Errorf("the session holds %q, want the project of its use: %q", held, want)
	}
}

// TestTheKeyFillLogsHowManySessionsStayWithoutAProject reads the line that an operator reads.
func TestTheKeyFillLogsHowManySessionsStayWithoutAProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	fillClock(t, database)
	plantEntries(t, database, "placed", "SEEDB")
	plantEntries(t, database, "ended", "")
	plantEntries(t, database, "at work", "")
	plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "session", "id": "at work"}})
	var logged bytes.Buffer
	if err := database.fillKeys(t.Context(), slog.New(slog.NewTextHandler(&logged, nil)), RowSecurityClasses, rowSecurityKeyFills()[:2]); err != nil {
		t.Fatalf("fill the sessions: %v", err)
	}
	for _, want := range []string{
		`msg="dispatch: key fill" table=agent_sessions step=agent_sessions_projects rows=1 block=0 done=true`,
		`msg="dispatch: the key fill leaves sessions without a project" sessions=2 wrote_in_the_last_30_days=1`,
	} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the fill logs no line with %s:\n%s", want, logged.String())
		}
	}
}

// TestASourceIsFilledAfterTheOldSessionThatItsProjectComesFrom: the control fills the message alone. An address that no
// session wrote from gets no row, and a comment that its issue places looks for no session.
func TestASourceIsFilledAfterTheOldSessionThatItsProjectComesFrom(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const copied, alone, comment = "9f000000-0000-4000-8000-000000000011", "9f000000-0000-4000-8000-000000000012", "9f000000-0000-4000-8000-000000000013"
	for _, session := range []string{"old writer", "old commenter"} {
		plantEntries(t, database, session, "", "SEEDB")
	}
	for _, id := range []string{copied, alone} {
		plant(t, database, "messages", map[string]any{"id": id, "target": "session:s-none", "body": "a direct message",
			"author": map[string]any{"kind": "session", "id": "old writer"}})
	}
	plant(t, database, "comments", map[string]any{"id": comment, "issue_key": "KEYCASE-1", "body": "on an issue",
		"author": map[string]any{"kind": "session", "id": "old commenter"}})
	if err := database.fillSource(t.Context(), sourceRow{table: "messages", id: alone}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select coalesce(project_key, '-') || ' ' || owner from messages where id = '`+alone+`'`, "- session:old writer")

	got, err := database.FillSources(observeSourcePlacement(t, database), []displaymodel.SearchProtection{oldSource("messages", copied), oldSource("comments", comment)})
	if err != nil {
		t.Fatal(err)
	}
	for index, want := range []string{"SEEDB", "SEEDA"} {
		if got[index].Unfilled || got[index].Project == nil || *got[index].Project != want {
			t.Errorf("the source in %s = %+v, want the project %s", got[index].Table, got[index], want)
		}
	}
	contentWant(t, database, `select string_agg(id || ' ' || coalesce(project_key, '-'), ', ') from agent_sessions`, "old writer SEEDB")
}
