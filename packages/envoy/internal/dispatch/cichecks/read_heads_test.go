package cichecks

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.Main.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

var (
	_ Querier = (*store.Pool)(nil)
	_ Querier = pgx.Tx(nil)
)

func seedVersions(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows, status_creator_login, status_creator_id) values
			('acme/widgets', '1111111111111111111111111111111111111111', 'blob-widgets-one', 15368, '{}', '{"test / test":["go / unit"]}', '{}', 'widgets-old', 6000),
			('acme/widgets', '2222222222222222222222222222222222222222', 'blob-widgets-two', 4242, '{"CodeQL":57789}',
				'{"test / test":["go / unit","go / race"]}', '{"go / race":".github/workflows/run-required-jobs.yaml"}', 'Widgets-CI', 7001),
			('acme/gadgets', '3333333333333333333333333333333333333333', '', null, '{}', '{}', '{}', null, null),
			('acme/sprockets', '4444444444444444444444444444444444444444', 'blob-sprockets', 99, '{}', '{}', '{}', null, null),
			('acme/window-app', '5555555555555555555555555555555555555555', 'blob-self', 15368, '{"merge-window":15368}', '{}', '{}', null, null),
			('acme/bot-rename', '6666666666666666666666666666666666666666', 'blob-self', 15368, '{}', '{"test / test":["merge-bot"]}', '{}', null, null),
			('acme/bot-workflow', '7777777777777777777777777777777777777777', 'blob-self', 15368, '{}', '{}', '{"merge-bot":".github/workflows/merge.yaml"}', null, null),
			('acme/verification-rename', '8888888888888888888888888888888888888888', 'blob-self', 15368, '{}', '{"test / test":["Dispatch verification"]}', '{}', null, null),
			('acme/verification-app', '9999999999999999999999999999999999999999', 'blob-self', 15368, '{"Legion verification":5341240}', '{}', '{}', null, null),
			('acme/verdict-workflow', 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', 'blob-self', 15368, '{}', '{}', '{"legion-verdict":".github/workflows/verdict.yaml"}', null, null);
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
			select repo, id, commit_sha, nextval('ci_check_map_read_seq') from ci_check_maps where blob_sha in ('blob-widgets-two', '', 'blob-self');
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
			values ('acme/sprockets-retired', null, null, nextval('ci_check_map_read_seq'));
	`); err != nil {
		t.Fatalf("seed the CI checks maps: %v", err)
	}
}

// Each repository asked for that has a head row reads the version its head row names, keyed by its
// lower-cased owner/name whatever case the caller wrote, with the Apps, the rename entries in the
// file's order, the workflows and the status creator the row holds; a repository with versions and
// no head row, one whose head row names no version, and one with neither, are absent. A
// transaction reads the same.
func TestReadHeadsReadsTheVersionEachHeadRowNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedVersions(t, database)

	app4242 := int64(4242)
	want := map[string]Map{
		"acme/widgets": {
			AppID:         &app4242,
			Apps:          map[string]int64{"CodeQL": 57789},
			Checks:        map[string][]string{"test / test": {"go / unit", "go / race"}},
			Workflows:     map[string]string{"go / race": ".github/workflows/run-required-jobs.yaml"},
			StatusCreator: &StatusCreator{Login: "Widgets-CI", ID: 7001},
		},
		"acme/gadgets": {Apps: map[string]int64{}, Checks: map[string][]string{}, Workflows: map[string]string{}},
	}
	repos := []string{"Acme/Widgets", "acme/gadgets", "acme/sprockets", "acme/sprockets-retired", "acme/absent"}

	got, err := ReadHeads(ctx, database.Pool, repos)
	if err != nil {
		t.Fatalf("ReadHeads on the pool: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadHeads on the pool = %#v, want %#v", got, want)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	inTx, err := ReadHeads(ctx, tx, repos)
	if err != nil {
		t.Fatalf("ReadHeads in a transaction: %v", err)
	}
	if !reflect.DeepEqual(inTx, want) {
		t.Fatalf("ReadHeads in a transaction = %#v, want %#v", inTx, want)
	}
}

// A stored version that names a check that Dispatch's or Legion's own processes post, in apps, in a
// rename or in workflows, which Parse refuses and an importer that did not refuse it stored, fails
// that repository's map alone, naming the repository and the check, and the read answers every
// other repository's map: ErrorOf answers the failure for that repository and nil for the other,
// and WholeError answers nil. The same read without that repository answers no error (the control).
// Mutants: the whole read failed, as before (no map of acme/widgets; fails); the version dropped
// and the read answered with no error (fails).
func TestReadHeadsFailsOnlyTheRepositoryWhoseStoredVersionNamesASelfPostedCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedVersions(t, database)
	for _, row := range []struct{ repo, name string }{
		{"acme/window-app", "merge-window"},
		{"acme/bot-rename", "merge-bot"},
		{"acme/bot-workflow", "merge-bot"},
		{"acme/verification-rename", "Dispatch verification"},
		{"acme/verification-app", "Legion verification"},
		{"acme/verdict-workflow", "legion-verdict"},
	} {
		got, err := ReadHeads(ctx, database.Pool, []string{"acme/widgets", row.repo})
		own := ErrorOf(err, row.repo)
		if _, kept := got["acme/widgets"]; !kept || len(got) != 1 || own == nil || !strings.Contains(own.Error(), row.repo) || !strings.Contains(own.Error(), strconv.Quote(row.name)) {
			t.Errorf("%s: ReadHeads = %#v, %v; want the map of acme/widgets alone and a failure naming %s and %q", row.repo, got, err, row.repo, row.name)
		}
		if other := ErrorOf(err, "Acme/Widgets"); other != nil || WholeError(err) != nil {
			t.Errorf("%s: ErrorOf(acme/widgets) = %v and WholeError = %v, want nil and nil", row.repo, other, WholeError(err))
		}
	}
	if got, err := ReadHeads(ctx, database.Pool, []string{"acme/widgets"}); err != nil || len(got) != 1 {
		t.Fatalf("the read without those repositories = %#v, %v; want the map of acme/widgets alone", got, err)
	}
}

type scriptedRows struct {
	pgx.Rows
	rows    [][]any
	next    int
	scanErr error
	err     error
}

func (r *scriptedRows) Next() bool { r.next++; return r.next <= len(r.rows) }
func (r *scriptedRows) Close()     {}
func (r *scriptedRows) Err() error { return r.err }

func (r *scriptedRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	for index, value := range r.rows[r.next-1] {
		reflect.ValueOf(dest[index]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

type scriptedQuerier struct {
	rows *scriptedRows
	err  error
}

func (q scriptedQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	if q.err != nil {
		return nil, q.err
	}
	return q.rows, nil
}

// A read whose statement, scan, decode of a stored map or rows fail answers that failure and no
// map, and a row that holds only one of a status creator's login and id names no status creator.
func TestReadHeadsAnswersEachFailureOfItsRead(t *testing.T) {
	t.Parallel()
	failed := errors.New("the database failed")
	login, id := "ci-bot", int64(4242)
	row := func(apps string, login *string, id *int64) []any {
		return []any{"acme/widgets", (*int64)(nil), []byte(apps), []byte("{}"), []byte("{}"), login, id}
	}
	for _, read := range []struct {
		name string
		q    scriptedQuerier
		is   error
	}{
		{name: "the statement fails", q: scriptedQuerier{err: failed}, is: failed},
		{name: "a scan fails", q: scriptedQuerier{rows: &scriptedRows{rows: [][]any{row("{}", nil, nil)}, scanErr: failed}}, is: failed},
		{name: "a stored map does not decode", q: scriptedQuerier{rows: &scriptedRows{rows: [][]any{row("1", nil, nil)}}}},
		{name: "the rows fail once read", q: scriptedQuerier{rows: &scriptedRows{rows: [][]any{row("{}", nil, nil)}, err: failed}}, is: failed},
	} {
		got, err := ReadHeads(context.Background(), read.q, []string{"acme/widgets"})
		if err == nil || got != nil || (read.is != nil && !errors.Is(err, read.is)) {
			t.Errorf("%s: ReadHeads = %#v, %v; want no map and the failure", read.name, got, err)
		}
	}
	for _, half := range [][]any{row("{}", &login, nil), row("{}", nil, &id)} {
		got, err := ReadHeads(context.Background(), scriptedQuerier{rows: &scriptedRows{rows: [][]any{half}}}, []string{"acme/widgets"})
		if err != nil || got["acme/widgets"].StatusCreator != nil {
			t.Errorf("a row with login %v and id %v reads %#v, %v; want a map with no status creator", half[5], half[6], got, err)
		}
	}
}

// Stored columns that are empty decode as the empty map, and a column whose JSON is no object of
// its kind is an error naming the column.
func TestDecodeReadsEmptyColumnsAsEmptyAndRefusesOnesThatDoNotDecode(t *testing.T) {
	t.Parallel()
	got, err := Decode(nil, nil, nil, nil)
	if err != nil || !reflect.DeepEqual(got, emptyMap()) {
		t.Fatalf("Decode of empty columns = %#v, %v; want the empty map", got, err)
	}
	for _, column := range []struct {
		name                     string
		apps, entries, workflows []byte
	}{
		{name: "apps", apps: []byte("1")},
		{name: "entries", entries: []byte("1")},
		{name: "workflows", workflows: []byte("1")},
	} {
		if _, err := Decode(nil, column.apps, column.entries, column.workflows); err == nil || !strings.Contains(err.Error(), column.name) {
			t.Errorf("Decode of %s that is a number answers %v, want an error naming %s", column.name, err, column.name)
		}
	}
}

type refusingQuerier struct{ t *testing.T }

func (q refusingQuerier) Query(context.Context, string, ...any) (pgx.Rows, error) {
	q.t.Error("ReadHeads sent a statement for no repository")
	return nil, errors.New("refused")
}

// A read of no repository answers an empty map and sends the database no statement.
func TestReadHeadsOfNoRepositorySendsNoStatement(t *testing.T) {
	t.Parallel()
	got, err := ReadHeads(context.Background(), refusingQuerier{t: t}, nil)
	if err != nil {
		t.Fatalf("ReadHeads(nil): %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("ReadHeads(nil) = %#v, want an empty map", got)
	}
}
