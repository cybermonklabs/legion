package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/testwait"
)

const oldSources = `
	insert into artifacts (id, issue_key, project_key, session_id, slug, name, kind, created_by, ref_key) values
		('9d000000-0000-4000-8000-000000000001', 'KEYCASE-1', 'SEEDA', null, 'old', 'old.md', 'doc', '{"kind":"user","id":"carol"}', 'KEYCASE-1/old'),
		('9d000000-0000-4000-8000-000000000002', null, 'SEEDB', null, 'guide', 'guide.md', 'doc', '{"kind":"user","id":"carol"}', 'SEEDB/guide'),
		('9d000000-0000-4000-8000-000000000003', null, null, 's-old', 'notes', 'notes.txt', 'file', '{"kind":"session","id":"s-old","project":"SEEDB"}', 's-old/notes');
	insert into artifact_versions (id, artifact_id, number, authors) values
		('9d000000-0000-4000-8000-000000000011', '9d000000-0000-4000-8000-000000000001', 1, '[{"kind":"user","id":"carol"}]'),
		('9d000000-0000-4000-8000-000000000012', '9d000000-0000-4000-8000-000000000002', 1, '[{"kind":"user","id":"carol"}]'),
		('9d000000-0000-4000-8000-000000000013', '9d000000-0000-4000-8000-000000000003', 1, '[{"kind":"session","id":"s-old","project":"SEEDB"}]');
	insert into asks (id, issue_key, artifact_id, author, question) values
		('9d000000-0000-4000-8000-000000000021', 'KEYCASE-1', null, '{"kind":"user","id":"carol"}', 'on an issue'),
		('9d000000-0000-4000-8000-000000000022', null, '9d000000-0000-4000-8000-000000000002', '{"kind":"user","id":"carol"}', 'on a document');
	insert into comments (id, issue_key, artifact_id, author, body) values
		('9d000000-0000-4000-8000-000000000031', 'KEYCASE-2', null, '{"kind":"user","id":"carol"}', 'on an issue'),
		('9d000000-0000-4000-8000-000000000032', null, '9d000000-0000-4000-8000-000000000002', '{"kind":"user","id":"carol"}', 'on a document');
	insert into messages (id, issue_key, target, author, body) values
		('9d000000-0000-4000-8000-000000000041', 'KEYCASE-1', null, '{"kind":"user","id":"carol"}', 'on an issue'),
		('9d000000-0000-4000-8000-000000000042', null, 'session:s-reader', '{"kind":"session","id":"s-old","project":"SEEDB"}', 'a direct message');
	insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor) values
		('9d000000-0000-4000-8000-000000000051', 'KEYCASE-1', 'KEYCASE-1', '9d000000-0000-4000-8000-000000000001', 'c-one', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"carol"}');
	insert into events (seq, type, actor, payload, notify, created_at) values
		(1, 'session.updated', '{"kind":"session","id":"s-old","project":"SEEDB","origin":{"session_title":"An old title"}}', '{}', false, '2026-01-01');
	insert into session_titles (session_id, title, titled_at) values ('s-old', 'An old title', '2026-01-01');`

func openOldSources(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	seedContentProjects(t, database)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `set local session_replication_role = replica;`+oldSources, pgx.QueryExecModeSimpleProtocol)
		return err
	}); err != nil {
		t.Fatalf("store the old sources: %v", err)
	}
	return database
}

func oldSource(table, id string) displaymodel.SearchProtection {
	return SourceOf(table, id, displaymodel.SearchProtection{})
}

func sourceRowIs(table, id string) string {
	column, kind := sourceID(table)
	return fmt.Sprintf("%s = '%s'::%s", column, id, kind)
}

// TestASourceGetsTheKeysThatTheKeyFillGivesIt: the control fills the named row alone, which leaves each row whose keys
// come from another old row without them.
func TestASourceGetsTheKeysThatTheKeyFillGivesIt(t *testing.T) {
	t.Parallel()
	filled := openOldSources(t)
	fillClock(t, filled)
	if err := filled.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatalf("fill the reference store: %v", err)
	}
	for _, source := range []struct {
		name, table, id string
		projects        []string
		fromAnotherRow  bool
	}{
		{"a question on an issue", "asks", "9d000000-0000-4000-8000-000000000021", []string{"SEEDA"}, false},
		{"a question on a document", "asks", "9d000000-0000-4000-8000-000000000022", []string{"SEEDB"}, true},
		{"a comment on an issue", "comments", "9d000000-0000-4000-8000-000000000031", []string{"SEEDB"}, false},
		{"a comment on a document", "comments", "9d000000-0000-4000-8000-000000000032", []string{"SEEDB"}, true},
		{"a message on an issue", "messages", "9d000000-0000-4000-8000-000000000041", []string{"SEEDA"}, false},
		{"a direct message", "messages", "9d000000-0000-4000-8000-000000000042", []string{"SEEDB"}, false},
		{"a document", "artifacts", "9d000000-0000-4000-8000-000000000001", []string{"SEEDA"}, false},
		{"a version of a document", "artifact_versions", "9d000000-0000-4000-8000-000000000012", []string{"SEEDB"}, true},
		{"a file of a conversation", "artifacts", "9d000000-0000-4000-8000-000000000003", []string{"SEEDB"}, true},
		{"the title of a session", "session_titles", "s-old", []string{"SEEDB"}, false},
		{"a check result", "check_results", "9d000000-0000-4000-8000-000000000051", []string{"SEEDA", "SEEDA"}, true},
		{"a session without a row", "agent_sessions", "s-old", []string{"SEEDB", "SEEDB"}, false},
	} {
		t.Run(source.name, func(t *testing.T) {
			t.Parallel()
			database := openOldSources(t)
			where := sourceRowIs(source.table, source.id)
			if source.table != "agent_sessions" {
				alone := openOldSources(t)
				if err := alone.fillSource(t.Context(), sourceRow{table: source.table, id: source.id}); err != nil {
					t.Fatalf("control: fill the row alone: %v", err)
				}
				var unfilled bool
				if err := alone.Pool.QueryRow(t.Context(), `select `+RowSecurityClasses.unfilledRow(source.table, "t")+` from `+source.table+` t where `+where).Scan(&unfilled); err != nil {
					t.Fatal(err)
				}
				if unfilled != source.fromAnotherRow {
					t.Errorf("control: the row filled alone lacks keys=%t, want %t", unfilled, source.fromAnotherRow)
				}
			}

			named := []displaymodel.SearchProtection{oldSource(source.table, source.id)}
			if !named[0].Unfilled {
				t.Fatal("a source without keys does not say so")
			}
			got, err := database.FillSources(t.Context(), named)
			if err != nil || len(got) != 1 || got[0].Unfilled {
				t.Fatalf("fill the source = %+v, %v; want its protection", got, err)
			}
			var projects []string
			if got[0].Project != nil {
				projects = append(projects, *got[0].Project)
			}
			if projects = append(projects, got[0].TargetProjectKeys...); !slices.Equal(projects, source.projects) {
				t.Errorf("the source answers the projects %v, want %v", projects, source.projects)
			}
			if held, want := belongings(t, database, RowSecurityClasses, source.table, where), belongings(t, filled, RowSecurityClasses, source.table, where); held != want {
				t.Errorf("the source stores %q, and the key fill gives %q", held, want)
			}

			version := func() (held string) {
				if err := database.Pool.QueryRow(t.Context(), `select xmin::text || ctid::text from `+source.table+` where `+where).Scan(&held); err != nil {
					t.Fatal(err)
				}
				return held
			}
			before := version()
			if again, err := database.FillSources(t.Context(), named); err != nil || again[0].Unfilled {
				t.Fatalf("name the filled source again = %+v, %v", again, err)
			}
			if after := version(); after != before {
				t.Errorf("a source with keys was written again: %s, then %s", before, after)
			}
		})
	}
}

var sourceLink = regexp.MustCompile(`'(\w+)', [pt]\.(\w+)::text from`)

// linksOfSources follows each table that a caller of SourceOf names to the tables that its rows take their keys from. A
// link to a table without the column that names its rows is a fault.
func linksOfSources(classes RowSecurityList, catalog map[string]catalogRelation) (tables, faults []string) {
	tables = []string{"agent_sessions", "artifact_versions", "artifacts", "asks", "check_results", "comments", "messages", "session_titles"}
	for at := 0; at < len(tables); at++ {
		for _, link := range sourceLink.FindAllStringSubmatch(classes.sourcesOwedStatement(tables[at]), -1) {
			above, column := link[1], link[2]
			if !slices.Contains(catalog[above].Columns, column) {
				if fault := fmt.Sprintf("%s takes keys from %s, which has no column %s", tables[at], above, column); !slices.Contains(faults, fault) {
					faults = append(faults, fault)
				}
			} else if !slices.Contains(tables, above) {
				tables = append(tables, above)
			}
		}
	}
	return tables, faults
}

// TestEveryLinkOfASourceNamesARow: one statement reads every link of a table, so one row without keys tries them all.
func TestEveryLinkOfASourceNamesARow(t *testing.T) {
	t.Parallel()
	catalog := readCatalogRelations(t, openTestStore(t))
	tables, faults := linksOfSources(RowSecurityClasses, catalog)
	for _, fault := range faults {
		t.Error(fault)
	}
	for _, table := range tables {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			database := openOldSources(t)
			id := "s-old"
			if table != "agent_sessions" {
				column, _ := sourceID(table)
				if err := database.Pool.QueryRow(t.Context(), `select t.`+column+`::text from `+table+` t where `+
					RowSecurityClasses.unfilledRow(table, "t")+` limit 1`).Scan(&id); err != nil {
					t.Fatalf("find a row of %s without keys in oldSources: %v", table, err)
				}
			}
			if _, err := database.FillSources(t.Context(), []displaymodel.SearchProtection{oldSource(table, id)}); err != nil {
				t.Error(err)
			}
		})
	}

	classes := maps.Clone(RowSecurityClasses)
	messages := classes["messages"]
	messages.Targets = append(slices.Clone(messages.Targets), rowOf("message_deliveries", "p.message_id = t.id"))
	classes["messages"] = messages
	if _, faults := linksOfSources(classes, catalog); !slices.Equal(faults, []string{"messages takes keys from message_deliveries, which has no column id"}) {
		t.Errorf("control: a link to a table without an id gives the faults %q", faults)
	}
}

// TestASourceAtTheEndOfAChainIsFilledFromTheFirstOn: a row that another transaction holds ends the first try. What it
// filled stays, and the second try writes none of it again.
func TestASourceAtTheEndOfAChainIsFilledFromTheFirstOn(t *testing.T) {
	t.Parallel()
	const length, held = 100, 50
	for _, table := range []string{"messages", "check_results"} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			storeOldChain(t, database, table, length, true)
			var last string
			if err := database.Pool.QueryRow(t.Context(), `select `+chainRow(length)+`::text`).Scan(&last); err != nil {
				t.Fatal(err)
			}
			named := []displaymodel.SearchProtection{oldSource(table, last)}
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(t.Context(), `select from `+table+` where id = `+chainRow(held)+` for update`); err != nil {
				t.Fatal(err)
			}
			if _, err := database.FillSources(t.Context(), named); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("fill past a held row = %v, want the end of its wait", err)
			}
			if filled, _ := chainKeys(t, database, table); filled != held-1 {
				t.Fatalf("the first try filled %d rows, want the %d before the held one", filled, held-1)
			}
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			versions := func() (rows string) {
				if err := database.Pool.QueryRow(t.Context(), `select string_agg(xmin::text || ctid::text, ' ' order by created_at)
					from (select xmin, ctid, created_at from `+table+` order by created_at limit $1) first`, held-1).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			before := versions()
			got, err := database.FillSources(t.Context(), named)
			if err != nil || got[0].Unfilled || !slices.Contains(got[0].TargetProjectKeys, "SEEDB") {
				t.Fatalf("the second try = %+v, %v; want the project of the first row among its targets", got, err)
			}
			if after := versions(); after != before {
				t.Error("the second try wrote rows that the first had filled")
			}
			if filled, copying := chainKeys(t, database, table); filled != length || copying != length-1 {
				t.Errorf("%d rows have keys and %d hold the project of the first, want %d and %d", filled, copying, length, length-1)
			}
		})
	}
}

func TestASourceIsFilledWhereOnlyTheFirstRunOfAConnectionOutlastsItsLimit(t *testing.T) {
	t.Parallel()
	for _, source := range []struct{ name, table, id string }{
		{"a stored row", "asks", "9d000000-0000-4000-8000-000000000021"},
		{"a session that wrote before its row", "agent_sessions", "s-old"},
	} {
		t.Run(source.name, func(t *testing.T) {
			t.Parallel()
			database := openOldSources(t)
			fillClock(t, database)
			slowFirstRun(t, database, source.table, "true")
			got, err := database.FillSources(testwait.Context(t), []displaymodel.SearchProtection{oldSource(source.table, source.id)})
			if err != nil || got[0].Unfilled {
				t.Fatalf("the source is %+v, %v; want its keys from a later try on the same connection", got, err)
			}
			requireSlowFirstRun(t, database)
		})
	}
}

// TestASourceWithoutARowStaysUnfilled: nothing says who may read it, so its reader decides what to leave out.
func TestASourceWithoutARowStaysUnfilled(t *testing.T) {
	t.Parallel()
	database := openOldSources(t)
	got, err := database.FillSources(t.Context(), []displaymodel.SearchProtection{
		oldSource("agent_sessions", "s-none"), oldSource("asks", "9d000000-0000-4000-8000-0000000000ff"), oldSource("agent_sessions", "s-old"), {Unfilled: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	var unfilled []bool
	for _, source := range got {
		unfilled = append(unfilled, source.Unfilled)
	}
	if want := []bool{true, true, false, true}; !slices.Equal(unfilled, want) {
		t.Errorf("the sources stay unfilled as %v, want %v", unfilled, want)
	}
	contentWant(t, database, `select coalesce(string_agg(id, ' '), '') from agent_sessions where id in ('s-none', 's-old')`, "s-old")
}

// TestAMessageStaysUnfilledUntilItsUndeliveredNoteHasKeys: a note takes its keys from an event, which a run cannot name.
func TestAMessageStaysUnfilledUntilItsUndeliveredNoteHasKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	event := seedLiveNote(t, database)
	const summary = "9d000000-0000-4000-8000-000000000061"
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `update outbox_role_undelivered_notes set project_key = null, target_project_keys = null,
			copied_project_keys = null where event_id = $1`, event); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
			values ($1, 'HOME-1', '{"kind":"system","id":"dispatch"}', 'one undelivered', 'reviewer', array[$2::bigint])`, summary, event)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fill := func() displaymodel.SearchProtection {
		t.Helper()
		got, err := database.FillSources(t.Context(), []displaymodel.SearchProtection{oldSource("messages", summary)})
		if err != nil {
			t.Fatal(err)
		}
		return got[0]
	}

	if got := fill(); !got.Unfilled {
		t.Errorf("beside a note without keys the message answers %+v, want it unfilled", got)
	}
	changeRow(t, database, `update outbox_role_undelivered_notes set reason = reason where event_id = $1`, event)
	if got := fill(); got.Unfilled || !slices.Contains(got.TargetProjectKeys, "SOURCE") {
		t.Errorf("beside a note with keys the message answers %+v, want the note's project SOURCE among its targets", got)
	}
}

// TestFillingNoSourceSendsNoStatement: a run names its sources without keys alone, so where every row has its keys it
// names none. The store has no pool, so a statement would end the test.
func TestFillingNoSourceSendsNoStatement(t *testing.T) {
	t.Parallel()
	database := &Store{}
	if got, err := database.FillSources(t.Context(), nil); err != nil || got != nil {
		t.Errorf("fill no source = %v, %v", got, err)
	}
	ruled := WithOwnerRules(t.Context(), "a route without the rule", nil)
	if _, err := database.FillSources(ruled, []displaymodel.SearchProtection{oldSource("asks", "9d000000-0000-4000-8000-0000000000ff")}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Errorf("fill from a route without the rule = %v, want its refusal", err)
	}
}
