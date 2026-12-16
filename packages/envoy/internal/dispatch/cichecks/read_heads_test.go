package cichecks

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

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

// seedVersions stores two versions of acme/widgets' file, the newer naming a CI App, an App for
// CodeQL and a status creator, one version of acme/gadgets' that names nothing, and one of
// acme/sprockets'; the head rows name acme/widgets' newer version and acme/gadgets' one,
// acme/sprockets has no head row, and acme/sprockets-retired's head row names no version.
func seedVersions(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, status_creator_login, status_creator_id) values
			('acme/widgets', '1111111111111111111111111111111111111111', 'blob-widgets-one', 15368, '{}', 'widgets-old', 6000),
			('acme/widgets', '2222222222222222222222222222222222222222', 'blob-widgets-two', 4242, '{"CodeQL":57789}', 'Widgets-CI', 7001),
			('acme/gadgets', '3333333333333333333333333333333333333333', '', null, '{}', null, null),
			('acme/sprockets', '4444444444444444444444444444444444444444', 'blob-sprockets', 99, '{}', null, null);
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
			select repo, id, commit_sha, nextval('ci_check_map_read_seq') from ci_check_maps where blob_sha in ('blob-widgets-two', '');
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
			values ('acme/sprockets-retired', null, null, nextval('ci_check_map_read_seq'));
	`); err != nil {
		t.Fatalf("seed the CI checks maps: %v", err)
	}
}

// Each repository asked for that has a head row reads the version its head row names, keyed by its
// lower-cased owner/name whatever case the caller wrote, with the status creator and Apps the row
// holds; a repository with versions and no head row, one whose head row names no version, and one
// with neither, are absent. A transaction reads the same.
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
			StatusCreator: &StatusCreator{Login: "Widgets-CI", ID: 7001},
		},
		"acme/gadgets": {Apps: map[string]int64{}},
	}
	repos := []string{"Acme/Widgets", "acme/gadgets", "acme/sprockets", "acme/sprockets-retired", "acme/absent"}

	got, err := ReadHeads(ctx, database.Pool, repos)
	if err != nil {
		t.Fatalf("ReadHeads on the pool: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadHeads on the pool = %#v, want %#v", got, want)
	}
	if !got["acme/widgets"].TrustsStatusCreator("widgets-ci", 7001) || got["acme/widgets"].AppOf("CodeQL") != 57789 {
		t.Fatalf("the read map of acme/widgets = %#v; want it to trust widgets-ci 7001 and give CodeQL App 57789", got["acme/widgets"])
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

// refusingQuerier fails its test on any statement.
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

// ci_check_maps refuses a version that names a status creator's login without its id, or its id
// without its login.
func TestTheTableRefusesHalfAStatusCreator(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, row := range []struct {
		name  string
		login any
		id    any
	}{
		{name: "a login with no id", login: "Widgets-CI", id: nil},
		{name: "an id with no login", login: nil, id: int64(7001)},
	} {
		_, err := database.Pool.Exec(context.Background(), `
			insert into ci_check_maps (repo, commit_sha, blob_sha, apps, status_creator_login, status_creator_id)
			values ('acme/widgets', '1111111111111111111111111111111111111111', 'blob-half', '{}', $1, $2)
		`, row.login, row.id)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "ci_check_maps_status_creator_together" {
			t.Errorf("insert of %s = %v, want the check violation of ci_check_maps_status_creator_together", row.name, err)
		}
	}
}
