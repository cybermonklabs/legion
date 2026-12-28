package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	searchingSession  = "searching-session"
	searchBeforePlace = "96000000-0000-4000-8000-000000000001"
	searchAfterPlace  = "96000000-0000-4000-8000-000000000002"

	insertSessionSearch = `insert into search_records
		(id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit,
		page_offset, total, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values ($1, '2026-01-02', '/api/v2/search-results', 'session', '` + searchingSession + `', 'client', 'needle', false,
		'{"projects":["ALPHA"],"project_count":1}', true, 10, 0, 1, false, 'shape', '{issue}', '{ALPHA-1}', '[]', 12, 'ok', 'pipeline')`
	insertOpenedHit = `insert into search_opened_hits (search_id, rank, kind, item_id) values ($1, 1, 'issue', 'ALPHA-1')`
)

func openSearchingSessionStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{Session: searchingSession, Person: "carol"}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from agent_sessions t`), `{"project_key":null}`)
	return database
}

func placeSearchingSession(t *testing.T, database *Store) {
	t.Helper()
	if _, err := RecordSessionUse(t.Context(), database.Pool, SessionUse{
		Session: searchingSession, Person: "carol", Project: "BETA", Projects: []string{"BETA"}, Broker: true,
	}); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from agent_sessions t`), `{"project_key":"BETA"}`)
}

func requireSearchKeys(t *testing.T, database *Store, search, want string) {
	t.Helper()
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_records t where id = $1`, search), want)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_opened_hits t where search_id = $1`, search), want)
}

func TestASearchRecordKeepsTheProjectItsSessionHadWhenItWasWritten(t *testing.T) {
	t.Parallel()
	database := openSearchingSessionStore(t)
	changeRow(t, database, insertSessionSearch, searchBeforePlace)
	placeSearchingSession(t, database)
	changeRow(t, database, insertSessionSearch, searchAfterPlace)
	changeRow(t, database, insertOpenedHit, searchBeforePlace)
	changeRow(t, database, insertOpenedHit, searchAfterPlace)

	requireSearchKeys(t, database, searchBeforePlace, `{"maker_key":"session:`+searchingSession+`", "maker_project_key":null}`)
	requireSearchKeys(t, database, searchAfterPlace, `{"maker_key":"session:`+searchingSession+`", "maker_project_key":"BETA"}`)
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})

	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update search_records set maker_key = 'session:another' where id = $1`, searchBeforePlace)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rows := countRowSecurityRows(t, database, "search_records", rowSecurityExpectedKeyDifferenceSQL(rowSecurityMetadataOf(t, "search_records"))); rows != 1 {
		t.Errorf("%d search records hold other keys than expected after one took another maker, want 1", rows)
	}
}

func TestAnUnfilledSearchRecordTakesItsSessionsProjectOfNow(t *testing.T) {
	t.Parallel()
	database := openSearchingSessionStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	changeRow(t, database, insertSessionSearch, searchBeforePlace)
	changeRow(t, database, insertOpenedHit, searchBeforePlace)
	stripRowSecurityProtection(t, database, []string{"search_records", "search_opened_hits"})
	placeSearchingSession(t, database)

	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(k) from search_records t
		cross join lateral (`+rowSecurityMetadataOf(t, "search_records").ExpectedKeys+`) k`), `{"key_maker_project_key":"BETA"}`)
	fillRowSecurityKeys(t, database)
	requireSearchKeys(t, database, searchBeforePlace, `{"maker_key":"session:`+searchingSession+`", "maker_project_key":"BETA"}`)
	requireRowSecurityExpectedKeys(t, database, []string{"search_records", "search_opened_hits"})
}

func writeWhileItsSourceMoves(t *testing.T, database *Store, move func(context.Context, pgx.Tx) error, statement string) {
	t.Helper()
	ctx := testwait.Context(t)
	mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if err := move(ctx, mover); err != nil {
		t.Fatal(err)
	}
	writer, writerPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	written := startRowSecurityStatement(t, ctx, writer, statement, searchBeforePlace)
	if err, early := awaitBlockedBy(t, database, moverPID, writerPID, written); early {
		t.Fatalf("the write did not wait for its source: %v", err)
	}
	if err := mover.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the write after its source commits", written); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// readSearchSourcesAsTheyLock gives both search stamps one statement that locks their source row and reads it.
func readSearchSourcesAsTheyLock(t *testing.T, database *Store) {
	t.Helper()
	for name, source := range map[string]string{
		"dispatch_stamp_search_record":     "from public.agent_sessions s where s.id = new.caller_id",
		"dispatch_stamp_search_opened_hit": "from public.search_records r where r.id = new.search_id",
	} {
		var definition string
		if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(('public.' || $1 || '()')::regprocedure)`, name).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		lock := "perform 1 " + source + " for key share;"
		if strings.Count(definition, lock) != 1 || strings.Count(definition, source+";") != 1 {
			t.Fatalf("%s does not lock its source in one statement and read it in the next:\n%s", name, definition)
		}
		definition = strings.Replace(definition, lock, "perform 1;", 1)
		changeRow(t, database, strings.Replace(definition, source+";", source+" for key share;", 1))
	}
}

// TestASearchStampReadsWhatCommittedWhileItWaited also locks the updated row: the update changes no unique key, so
// without that lock no stamp would wait for it.
func TestASearchStampReadsWhatCommittedWhileItWaited(t *testing.T) {
	t.Parallel()
	for _, stamp := range []struct {
		name          string
		earlier       bool
		maker, filter string
	}{
		{"as installed", false, `{"maker_project_key":"BETA"}`, `{"filter_project_keys":["BETA"]}`},
		{"with the lock and the read in one statement", true, `{"maker_project_key":null}`, `{"filter_project_keys":["ALPHA"]}`},
	} {
		open := func(t *testing.T) *Store {
			t.Helper()
			database := openSearchingSessionStore(t)
			if stamp.earlier {
				readSearchSourcesAsTheyLock(t, database)
			}
			return database
		}
		t.Run("a record, "+stamp.name, func(t *testing.T) {
			database := open(t)
			writeWhileItsSourceMoves(t, database, func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, recordSessionUse, searchingSession, "carol", "BETA", []string{"BETA"}, true)
				return err
			}, insertSessionSearch)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_records t`), stamp.maker)
		})
		t.Run("an opened hit, "+stamp.name, func(t *testing.T) {
			database := open(t)
			changeRow(t, database, insertSessionSearch, searchBeforePlace)
			writeWhileItsSourceMoves(t, database, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `update search_records set filters = '{"projects":["BETA"],"project_count":1}' where id = $1`, searchBeforePlace); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `select 1 from search_records where id = $1 for update`, searchBeforePlace)
				return err
			}, insertOpenedHit)
			requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from search_opened_hits t`), stamp.filter)
		})
	}
}

func TestTheSearchStampsRunAsTheOwnerAndStayPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, name := range []string{"dispatch_stamp_search_record", "dispatch_stamp_search_opened_hit"} {
		var definer, volatile, pinned, public, reader, request bool
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 'v',
			coalesce(p.proconfig = array['search_path=pg_catalog, public, pg_temp'], false),
			has_function_privilege('public'::name, p.oid, 'EXECUTE'),
			has_function_privilege($2::name, p.oid, 'EXECUTE'),
			has_function_privilege($3::name, p.oid, 'EXECUTE')
			from pg_catalog.pg_proc p where p.oid = ('public.' || $1 || '()')::regprocedure`,
			name, LimitedReaderRole, RequestRole).Scan(&definer, &volatile, &pinned, &public, &reader, &request); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !definer || !volatile || !pinned || public || reader || request {
			t.Errorf("%s definer=%t volatile=%t pinned=%t EXECUTE PUBLIC=%t read login=%t request=%t, want true/true/true/false/false/false",
				name, definer, volatile, pinned, public, reader, request)
		}
	}
}
