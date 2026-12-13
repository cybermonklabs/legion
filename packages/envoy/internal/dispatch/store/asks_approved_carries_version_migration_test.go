package store

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const asksApprovedCarriesVersionVersion = 20261210180602

// asksBackfillLimit is the carries_version migration's bound on pg_total_relation_size of asks,
// 1 GiB, which the migration writes once, as the value of limit_bytes.
const asksBackfillLimit int64 = 1 << 30

// carriesVersionSizeURLEnv names a Postgres server that
// TestCarriesVersionMigrationRefusesARealAsksTableAboveOneGiB may create a database of more than
// a gigabyte on, checkpoint and drop: a server of its own, which holds nothing else of value and
// serves no other test's databases. CI never sets it, so that test skips there. Its database path
// is ignored, as DISPATCH_TEST_DATABASE_URL's is.
const carriesVersionSizeURLEnv = "DISPATCH_CARRIES_VERSION_SIZE_URL"

// The times of alice's approvals of the fixture spec's versions 1, 2 and 3
// (seedCarriesVersionReviews).
const (
	carriesVersionAt1 = "2026-12-01T00:00:00.123456Z"
	carriesVersionAt2 = "2026-12-01T00:00:01.123456Z"
	carriesVersionAt3 = "2026-12-01T00:00:03.123456Z"
)

// unreadableApprovalIdentities are the ten ways a stored approval's review identity can be
// unreadable: each sets one member of the identity to a value no fill can read.
var unreadableApprovalIdentities = []struct {
	name  string
	path  []string
	value string
}{
	{"invalid document", []string{"artifact_id"}, `"not-a-uuid"`},
	{"invalid version", []string{"approved", "version"}, `"one"`},
	{"overflowing version", []string{"approved", "version"}, `2147483648`},
	{"fractional version", []string{"approved", "version"}, `1.5`},
	{"invalid date", []string{"approved", "at"}, `"2026-02-30T00:00:00Z"`},
	{"invalid hour", []string{"approved", "at"}, `"2026-12-01T24:00:00Z"`},
	{"non RFC3339 timestamp", []string{"approved", "at"}, `"2026-12-01 00:00:01.123456+00"`},
	{"empty actor", []string{"approved", "by", "id"}, `""`},
	{"null actor", []string{"approved", "by", "id"}, `null`},
	{"nonstring actor", []string{"approved", "by", "id"}, `1`},
}

// Three requests predate the fill: one names a carried review, one a person's own approval, and
// one no review. The outcome query counts a version, null, no match and multiple matches
// separately. After the migration, the trigger leaves a later write with no key where its
// identity names two reviews or cannot be read. The migration's refusal of a stored request whose
// identity cannot be read is TestCarriesVersionMigrationRefusesUnreadableStoredApprovals's.
func TestTheCarriesVersionMigrationFillsEveryApprovalRequestItMatches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, asksApprovedCarriesVersionVersion-1)
	artifactID := seedCarriesVersionReviews(t, database)
	ids := make(map[string]string)
	for _, row := range []struct {
		name    string
		version int
		at      string
	}{
		{"carried", 2, carriesVersionAt2},
		{"uncarried", 1, carriesVersionAt1},
		{"unmatched", 2, "2026-12-01T00:00:02.123456Z"},
	} {
		ids[row.name] = insertCarriesVersionRequest(t, database, artifactID, row.name, row.version, row.at)
	}
	outcomes := func() [4]int {
		t.Helper()
		var counts [4]int
		if err := database.Pool.QueryRow(ctx, `
			with candidates as (
			    select approval from asks
			    where kind = 'approval' and jsonb_typeof(approval -> 'approved') = 'object'
			      and not (approval -> 'approved' ? 'carries_version')
			), matches as (
			    select matched.* from candidates a
			    cross join lateral (
			        select count(*) as n, min(r.carries_version) as carries_version
			        from artifact_reviews r
			        where r.artifact_id = (a.approval ->> 'artifact_id')::uuid
			          and r.version = (a.approval -> 'approved' ->> 'version')::integer
			          and r.state = 'approved'
			          and r.created_at = (a.approval -> 'approved' ->> 'at')::timestamptz
			          and r.actor ->> 'id' = a.approval -> 'approved' -> 'by' ->> 'id'
			    ) matched
			)
			select count(*) filter (where n = 1 and carries_version is not null),
			       count(*) filter (where n = 1 and carries_version is null),
			       count(*) filter (where n = 0), count(*) filter (where n > 1)
			from matches
		`).Scan(&counts[0], &counts[1], &counts[2], &counts[3]); err != nil {
			t.Fatalf("count the four fill outcomes: %v", err)
		}
		return counts
	}
	if got, want := outcomes(), [4]int{1, 1, 1, 0}; got != want {
		t.Fatalf("before migration: version, null, no match, multiple matches = %v, want %v", got, want)
	}
	if err := database.MigrateSet(ctx, migrationsThrough(t, asksApprovedCarriesVersionVersion)); err != nil {
		t.Fatalf("apply the carries_version migration: %v", err)
	}
	for name, want := range map[string]string{"carried": "1", "uncarried": "null", "unmatched": "absent"} {
		if got := carriesVersionStored(t, database, ids[name]); got != want {
			t.Errorf("the %s request stores carries_version %s, want %s", name, got, want)
		}
	}
	if got, want := outcomes(), [4]int{0, 0, 1, 0}; got != want {
		t.Errorf("after migration: version, null, no match, multiple matches = %v, want %v: no fillable request remains", got, want)
	}

	t.Run("multiple matches stay absent", func(t *testing.T) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `
			insert into artifact_reviews (artifact_id, version, state, kind, actor, created_at, carries_version)
			select artifact_id, version, state, kind, actor, created_at, carries_version
			from artifact_reviews where artifact_id = $1 and version = 2
		`, artifactID); err != nil {
			t.Fatalf("seed another matching review: %v", err)
		}
		var present bool
		if err := tx.QueryRow(ctx, `
			update asks set approval = approval #- '{approved,carries_version}' where id = $1
			returning approval -> 'approved' ? 'carries_version'
		`, ids["carried"]).Scan(&present); err != nil {
			t.Fatalf("rewrite the ambiguous approval: %v", err)
		}
		if present {
			t.Error("the trigger filled an approval that names more than one review")
		}
	})
	for _, tc := range unreadableApprovalIdentities {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			// Some identities are already excluded by the request's check. Remove
			// it only inside this rolled-back fixture to exercise every cast guard.
			if _, err := tx.Exec(ctx, `alter table asks drop constraint asks_approval_kind_check`); err != nil {
				t.Fatal(err)
			}
			var present bool
			if err := tx.QueryRow(ctx, `
				update asks set approval = jsonb_set(approval #- '{approved,carries_version}', $2::text[], $3::jsonb)
				where id = $1 returning approval -> 'approved' ? 'carries_version'
			`, ids["carried"], tc.path, tc.value).Scan(&present); err != nil {
				t.Fatalf("the malformed identity raised instead of being left alone: %v", err)
			}
			if present {
				t.Error("the trigger filled an unreadable approval")
			}
		})
	}
}

// The migration refuses, through the runner the server boots with and before its backfill writes
// anything, every stored approval request that lacks carries_version and names a review identity
// no fill can read, one of each of the ten kinds (unreadableApprovalIdentities): the refusal
// counts the ten and names each by its id, and names no other request. The refused transaction
// leaves no trigger, no function, no recorded version, and every approval as it was. A request
// whose identity is unreadable but whose carries_version is explicit, null included, is no
// refusal, and neither is a well-formed identity that names no review or two. Once each of the
// ten names its carries_version explicitly, the migration applies: it fills the requests that
// name one review, leaves those that name none or two with no key, and leaves every explicit key
// as it stood.
func TestCarriesVersionMigrationRefusesUnreadableStoredApprovals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, asksApprovedCarriesVersionVersion-1)
	artifactID := seedCarriesVersionReviews(t, database)
	// Some unreadable identities are excluded by the request's check. This database is the test's
	// own, so the check goes for good here, and the migration reads every shape stored.
	if _, err := database.Pool.Exec(ctx, `alter table asks drop constraint asks_approval_kind_check`); err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string)
	for _, row := range []struct {
		name    string
		version int
		at      string
	}{
		{"carried", 2, carriesVersionAt2},
		{"uncarried", 1, carriesVersionAt1},
		{"unmatched", 2, "2026-12-01T00:00:02.123456Z"},
		{"ambiguous", 3, carriesVersionAt3},
	} {
		ids[row.name] = insertCarriesVersionRequest(t, database, artifactID, row.name, row.version, row.at)
	}
	for _, row := range []struct{ name, edit string }{
		{"explicit integer", `jsonb_set(approval, '{approved,carries_version}', '42')`},
		{"explicit null", `jsonb_set(approval, '{approved,carries_version}', 'null')`},
		{"explicit null over an unreadable identity", `jsonb_set(jsonb_set(approval, '{artifact_id}', '"not-a-uuid"'), '{approved,carries_version}', 'null')`},
	} {
		ids[row.name] = insertCarriesVersionRequest(t, database, artifactID, row.name, 2, carriesVersionAt2)
		if _, err := database.Pool.Exec(ctx, `update asks set approval = `+row.edit+` where id = $1`, ids[row.name]); err != nil {
			t.Fatalf("give the %s request its key: %v", row.name, err)
		}
	}
	var unreadable []string
	for _, tc := range unreadableApprovalIdentities {
		id := insertCarriesVersionRequest(t, database, artifactID, tc.name, 2, carriesVersionAt2)
		if _, err := database.Pool.Exec(ctx, `
			update asks set approval = jsonb_set(approval, $2::text[], $3::jsonb) where id = $1
		`, id, tc.path, tc.value); err != nil {
			t.Fatalf("store the %s request: %v", tc.name, err)
		}
		ids[tc.name] = id
		unreadable = append(unreadable, id)
	}

	before := storedApprovals(t, database)
	err := database.MigrateSet(ctx, migrationsThrough(t, asksApprovedCarriesVersionVersion))
	if !sqlstate.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Fatalf("the migration over ten unreadable requests answered %v, want its refusal (SQLSTATE %s)", err, pgerrcode.CheckViolation)
	}
	refusal := err.Error()
	if want := "20261210180602 refuses: 10 approval request(s) lack approval.approved.carries_version"; !strings.Contains(refusal, want) {
		t.Errorf("the refusal reads %q, want it to say %q", refusal, want)
	}
	for name, id := range ids {
		if named := strings.Contains(refusal, id); named != slices.Contains(unreadable, id) {
			t.Errorf("the refusal names the %s request %s: %t, want %t: %s", name, id, named, !named, refusal)
		}
	}
	requireCarriesVersionMigrationLeftNothing(t, database, before)

	if _, err := database.Pool.Exec(ctx, `
		update asks set approval = jsonb_set(approval, '{approved,carries_version}', 'null') where id = any($1::uuid[])
	`, unreadable); err != nil {
		t.Fatalf("give each unreadable request an explicit null: %v", err)
	}
	if err := database.MigrateSet(ctx, migrationsThrough(t, asksApprovedCarriesVersionVersion)); err != nil {
		t.Fatalf("apply the migration once every unreadable request names its carries_version: %v", err)
	}
	want := map[string]string{"carried": "1", "uncarried": "null", "unmatched": "absent", "ambiguous": "absent"}
	want["explicit integer"], want["explicit null"] = "42", "null"
	want["explicit null over an unreadable identity"] = "null"
	for _, tc := range unreadableApprovalIdentities {
		want[tc.name] = "null"
	}
	for name, stored := range want {
		if got := carriesVersionStored(t, database, ids[name]); got != stored {
			t.Errorf("after the migration the %s request stores carries_version %s, want %s", name, got, stored)
		}
	}
	after := storedApprovals(t, database)
	for _, name := range []string{"unmatched", "ambiguous", "explicit integer", "explicit null", "explicit null over an unreadable identity"} {
		if after[ids[name]] != before[ids[name]] {
			t.Errorf("the migration rewrote the %s request's approval from %s to %s", name, before[ids[name]], after[ids[name]])
		}
	}
}

// The migration measures asks as pg_total_relation_size measures it, heap, indexes and TOAST
// together, and refuses above its bound alone, before its backfill writes anything. The bound is
// one literal, asksBackfillLimit, which this test moves to the size it measures of the fixture
// (carriesVersionMigrationsWithLimit): one byte below that size the migration refuses and leaves
// nothing, and at that size it applies. The fixture's indexes and its TOAST relation each hold at
// least one page, so a reading that left out either of them, or read the heap alone, would fall
// within the lower bound and apply. TestCarriesVersionMigrationRefusesARealAsksTableAboveOneGiB
// holds the bound as it ships against a table above it.
func TestCarriesVersionMigrationMeasuresTheWholeAsksRelationAgainstItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMigratedTestStore(t, asksApprovedCarriesVersionVersion-1)
	// No autovacuum adds a page to a fork of asks between this test's reading and the migration's.
	if _, err := database.Pool.Exec(ctx, `alter table asks set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	artifactID := seedCarriesVersionReviews(t, database)
	carried := insertCarriesVersionRequest(t, database, artifactID, "carried", 2, carriesVersionAt2)
	// A question too wide for its row, so the TOAST relation holds data pages.
	if _, err := database.Pool.Exec(ctx, `
		insert into asks (issue_key, author, question)
		select 'CVR-1', '{"kind":"session","id":"session-cvr"}', string_agg(md5(g::text), '')
		from generate_series(1, 4096) g
	`); err != nil {
		t.Fatalf("store the wide question: %v", err)
	}

	before := storedApprovals(t, database)
	sizes := readAsksSizes(t, database)
	if sizes.heap == 0 || sizes.indexes == 0 || sizes.toastData == 0 {
		t.Fatalf("asks reads %+v: want its heap, its indexes and its TOAST data each to hold a page, so the bound one byte below the whole tells each part apart", sizes)
	}
	err := database.MigrateSet(ctx, carriesVersionMigrationsWithLimit(t, sizes.total-1))
	wantBytes := fmt.Sprintf("asks is %d bytes by pg_total_relation_size", sizes.total)
	wantLimit := fmt.Sprintf("above the %d bytes", sizes.total-1)
	if !sqlstate.ReadSQLState(err).Is(pgerrcode.ProgramLimitExceeded) || !strings.Contains(err.Error(), wantBytes) || !strings.Contains(err.Error(), wantLimit) {
		t.Fatalf("the migration over asks of %+v under a bound one byte below its whole answered %v, want its refusal (SQLSTATE %s) saying %q and %q", sizes, err, pgerrcode.ProgramLimitExceeded, wantBytes, wantLimit)
	}
	requireCarriesVersionMigrationLeftNothing(t, database, before)

	again := readAsksSizes(t, database)
	if again.total != sizes.total {
		t.Fatalf("asks reads %d bytes after the refusal, %d before it: the bound at its size would not be the size the migration reads", again.total, sizes.total)
	}
	if err := database.MigrateSet(ctx, carriesVersionMigrationsWithLimit(t, again.total)); err != nil {
		t.Fatalf("the migration under a bound of exactly the %d bytes asks reads: %v, want it applied", again.total, err)
	}
	if got := carriesVersionStored(t, database, carried); got != "1" {
		t.Errorf("after the migration at the bound the carried request stores carries_version %s, want 1", got)
	}
}

// TestCarriesVersionMigrationRefusesARealAsksTableAboveOneGiB applies the migration as it ships,
// its bound unmoved, to one real asks at two sizes: one 8,192-byte page above 1 GiB, then exactly
// 1 GiB. It fills asks with questions to below 1 GiB, then adds empty partial indexes of one page
// each until asks is one page above the bound. There the migration refuses before the backfill
// writes anything and leaves nothing, and its refusal names the size the test reads and the bound.
// With one of those indexes dropped, asks is exactly 1 GiB, which the bound admits: the migration
// applies and fills the carried request. The test reads each size just before the migration reads
// it, and fails, naming the sizes it read, where asks is not exactly that size. It writes more
// than a gigabyte of rows and checkpoints after each batch, so it runs only on the server
// carriesVersionSizeURLEnv names.
func TestCarriesVersionMigrationRefusesARealAsksTableAboveOneGiB(t *testing.T) {
	// Not parallel: it fills asks past 1 GiB and checkpoints after each batch, which the package's tests beside it would contend with.
	server := os.Getenv(carriesVersionSizeURLEnv)
	if server == "" {
		t.Skip(carriesVersionSizeURLEnv + " is unset: it must name a Postgres server of this test's own, which it may fill past " +
			"a gigabyte, checkpoint and drop a database on; CI never sets it")
	}
	admin, err := url.Parse(server)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatalf("%s does not parse", carriesVersionSizeURLEnv)
	}
	admin.Path = "/postgres"
	ctx := context.Background()
	database, err := Open(ctx, testdb.DatabaseOn(t, admin.String(), "", "dispatch_carries_version_size"))
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	name := database.Pool.Config().ConnConfig.Database
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of "+name+"'s pool to come back, so the pool closes", database.Pool.Close)
	})
	if err := database.MigrateSet(ctx, migrationsThrough(t, asksApprovedCarriesVersionVersion-1)); err != nil {
		t.Fatalf("migrate %s to just below the carries_version migration: %v", name, err)
	}
	// No autovacuum adds a page to a fork of asks between this test's last reading and the migration's.
	if _, err := database.Pool.Exec(ctx, `alter table asks set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
		t.Fatal(err)
	}
	artifactID := seedCarriesVersionReviews(t, database)
	carried := insertCarriesVersionRequest(t, database, artifactID, "carried", 2, carriesVersionAt2)

	// pg_total_relation_size sums whole pages: each fork of asks, of each of its indexes and of its
	// TOAST relation holds a whole number of 8,192-byte pages, and an empty btree index is its
	// metapage alone, one page. So the questions fill asks to padPages pages, or a few more, below
	// the size refused, one page above the bound, and as many empty indexes as there are pages left
	// bring it to that size exactly. The room for padPages indexes keeps asks below the bound where
	// a last batch grows it by more pages than the batches before it measured.
	const (
		page       = 8192
		padPages   = 16
		maxPads    = 64
		maxBatches = 48
	)
	refused := asksBackfillLimit + page

	// fill writes batches of questions, each of digests md5 digests of 32 hex digits, which pglz
	// cannot shrink by the quarter it needs to compress. It sizes each batch by the most one
	// question has grown asks so far, and by no less than a question's width: at most 64 questions,
	// and no more than would fill half the room left below goal. It answers asks's sizes once that
	// room is less than two questions' growth. Each batch commits and is checkpointed, so the server
	// keeps no more than a batch or two of write-ahead log.
	fill := func(digests int, goal int64) asksSizes {
		t.Helper()
		sizes := readAsksSizes(t, database)
		perQuestion := int64(32 * digests)
		for batch := 0; ; batch++ {
			questions := min(64, (goal-sizes.total)/(2*perQuestion))
			if questions <= 0 {
				return sizes
			}
			if batch == maxBatches {
				t.Fatalf("asks reads %+v after %d batches of %d-digest questions, still %d bytes below %d", sizes, batch, digests, goal-sizes.total, goal)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into asks (issue_key, author, question)
				select 'CVR-1', '{"kind":"session","id":"session-cvr"}', wide.question
				from generate_series(1, $2::integer),
				     (select string_agg(md5($1::text || ':' || g), '') as question from generate_series(1, $3::integer) g) wide
			`, fmt.Sprintf("%d-%d", digests, batch), questions, digests); err != nil {
				t.Fatalf("write batch %d of %d %d-digest questions: %v", batch, questions, digests, err)
			}
			if _, err := database.Pool.Exec(ctx, `checkpoint`); err != nil {
				t.Fatalf("checkpoint after batch %d of %d-digest questions: %v", batch, digests, err)
			}
			grown := readAsksSizes(t, database)
			perQuestion = max(perQuestion, (grown.total-sizes.total+questions-1)/questions)
			sizes = grown
		}
	}
	// Questions of 1 MiB (32,768 digests) bring asks near the goal. Questions of 7,936 bytes (248
	// digests), which TOAST stores in four chunks, one page of its relation, bring it within a few
	// pages of it.
	sizes := fill(32768, refused-padPages*page)
	sizes = fill(248, refused-padPages*page)
	pads := (refused - sizes.total) / page
	if sizes.total >= asksBackfillLimit || (refused-sizes.total)%page != 0 || pads > maxPads {
		t.Fatalf("the questions filled asks to %+v: want it below the %d-byte bound by a whole number of %d-byte pages, and no more than %d pages below %d bytes",
			sizes, asksBackfillLimit, page, maxPads, refused)
	}
	for pad := range pads {
		if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`create index asks_size_pad_%d on asks (id) where false`, pad)); err != nil {
			t.Fatalf("create empty index %d of %d on asks: %v", pad+1, pads, err)
		}
	}

	before := storedApprovals(t, database)
	sizes = readAsksSizes(t, database)
	if sizes.total != refused {
		t.Fatalf("asks reads %+v with %d empty indexes, want exactly %d bytes, one page above the %d-byte bound", sizes, pads, refused, asksBackfillLimit)
	}
	err = database.MigrateSet(ctx, migrationsThrough(t, asksApprovedCarriesVersionVersion))
	wantBytes := fmt.Sprintf("asks is %d bytes by pg_total_relation_size", sizes.total)
	wantLimit := fmt.Sprintf("above the %d bytes", asksBackfillLimit)
	if !sqlstate.ReadSQLState(err).Is(pgerrcode.ProgramLimitExceeded) || !strings.Contains(err.Error(), wantBytes) || !strings.Contains(err.Error(), wantLimit) {
		t.Fatalf("the migration over asks of %+v answered %v, want its refusal (SQLSTATE %s) saying %q and %q", sizes, err, pgerrcode.ProgramLimitExceeded, wantBytes, wantLimit)
	}
	requireCarriesVersionMigrationLeftNothing(t, database, before)
	if got := carriesVersionStored(t, database, carried); got != "absent" {
		t.Errorf("after the refusal the carried request stores carries_version %s, want it absent: the backfill ran", got)
	}
	t.Logf("carries-version-size: asks %d bytes (heap %d, indexes %d, toast %d), above the %d-byte bound; refused with SQLSTATE %s and left nothing",
		sizes.total, sizes.heap, sizes.indexes, sizes.toast, asksBackfillLimit, pgerrcode.ProgramLimitExceeded)

	// With one empty index fewer, asks is exactly at the bound, which the migration admits.
	if _, err := database.Pool.Exec(ctx, `drop index asks_size_pad_0`); err != nil {
		t.Fatalf("drop an empty index of asks: %v", err)
	}
	sizes = readAsksSizes(t, database)
	if sizes.total != asksBackfillLimit {
		t.Fatalf("asks reads %+v with %d empty indexes, want exactly the %d-byte bound", sizes, pads-1, asksBackfillLimit)
	}
	if err := database.MigrateSet(ctx, migrationsThrough(t, asksApprovedCarriesVersionVersion)); err != nil {
		t.Fatalf("the migration over asks of exactly its %d-byte bound answered %v, want it applied", asksBackfillLimit, err)
	}
	if got := carriesVersionStored(t, database, carried); got != "1" {
		t.Errorf("after the migration at the bound the carried request stores carries_version %s, want 1", got)
	}
	t.Logf("carries-version-size: asks %d bytes (heap %d, indexes %d, toast %d), exactly the %d-byte bound; applied and filled the carried request",
		sizes.total, sizes.heap, sizes.indexes, sizes.toast, asksBackfillLimit)
}

// seedCarriesVersionReviews seeds, below the carries_version migration, the issue CVR-1, its spec
// with versions 1 to 3, and alice's approvals of them: version 1 is no carry, version 2 carries
// version 1, and version 3 is approved twice at one time, so a request naming it matches two
// reviews. It answers the spec's id.
func seedCarriesVersionReviews(t *testing.T, database *Store) string {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CVR', 'Approval copies', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('CVR-1', 'CVR', 1, 'Approval copies', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the issue before the migration: %v", err)
		}
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CVR-1', 'CVR', 'spec-md', 'spec.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("seed the document before the migration: %v", err)
	}
	for version := 1; version <= 3; version++ {
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, 'The approved text.')
		`, artifactID, version); err != nil {
			t.Fatalf("seed version %d: %v", version, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_reviews (artifact_id, version, state, kind, actor, created_at, carries_version)
		values ($1, 1, 'approved', 'person', '{"kind":"user","id":"alice"}', $2::timestamptz, null),
		       ($1, 2, 'approved', 'person', '{"kind":"user","id":"alice"}', $3::timestamptz, 1),
		       ($1, 3, 'approved', 'person', '{"kind":"user","id":"alice"}', $4::timestamptz, null),
		       ($1, 3, 'approved', 'person', '{"kind":"user","id":"alice"}', $4::timestamptz, null)
	`, artifactID, carriesVersionAt1, carriesVersionAt2, carriesVersionAt3); err != nil {
		t.Fatalf("seed the carried, uncarried and twice-given reviews: %v", err)
	}
	return artifactID
}

// insertCarriesVersionRequest stores, as an older build writes one, an approval request on the
// spec artifactID asking question, whose approval names alice's review of version at at and holds
// no carries_version, and answers its id.
func insertCarriesVersionRequest(t *testing.T, database *Store, artifactID, question string, version int, at string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into asks (issue_key, author, question, kind, approval)
		values ('CVR-1', '{"kind":"session","id":"session-cvr"}', $2, 'approval',
		    jsonb_build_object('artifact_id', $1::text, 'name', 'spec.md', 'version', 2, 'requested_version', 2,
		        'approved', jsonb_build_object('version', $3::integer, 'at', $4::text,
		            'by', jsonb_build_object('kind', 'user', 'id', 'alice'))))
		returning id::text
	`, artifactID, question, version, at).Scan(&id); err != nil {
		t.Fatalf("seed the %s approval request before the migration: %v", question, err)
	}
	return id
}

// carriesVersionStored is the carries_version the request id stores, as JSON text, or "absent"
// where its approval holds no such key.
func carriesVersionStored(t *testing.T, database *Store, id string) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((approval -> 'approved' -> 'carries_version')::text, 'absent')
		from asks where id = $1
	`, id).Scan(&stored); err != nil {
		t.Fatalf("read the carries_version of request %s: %v", id, err)
	}
	return stored
}

// storedApprovals is every approval request's approval as the database holds it, by the ask's id.
func storedApprovals(t *testing.T, database *Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select id::text, approval::text from asks where kind = 'approval'`)
	if err != nil {
		t.Fatalf("read the stored approvals: %v", err)
	}
	defer rows.Close()
	approvals := make(map[string]string)
	for rows.Next() {
		var id, approval string
		if err := rows.Scan(&id, &approval); err != nil {
			t.Fatalf("read a stored approval: %v", err)
		}
		approvals[id] = approval
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored approvals: %v", err)
	}
	return approvals
}

// requireCarriesVersionMigrationLeftNothing fails t unless a refused carries_version migration
// left the database as before found it: no trigger or function of the migration, no recorded
// version, and every approval request's approval as before holds it.
func requireCarriesVersionMigrationLeftNothing(t *testing.T, database *Store, before map[string]string) {
	t.Helper()
	var triggers, functions, versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from pg_trigger where tgname = 'asks_normalize_approved_carries_version'),
		       (select count(*) from pg_proc
		        where proname in ('asks_normalize_approved_carries_version', 'asks_approved_review_identity_readable')),
		       (select count(*) from schema_migrations where version = $1)
	`, asksApprovedCarriesVersionVersion).Scan(&triggers, &functions, &versions); err != nil {
		t.Fatalf("read what the refused migration left: %v", err)
	}
	if triggers != 0 || functions != 0 || versions != 0 {
		t.Errorf("the refused migration left %d triggers, %d functions and %d recorded versions of its own, want none", triggers, functions, versions)
	}
	after := storedApprovals(t, database)
	if !maps.Equal(after, before) {
		for id, approval := range before {
			if after[id] != approval {
				t.Errorf("the refused migration rewrote request %s's approval from %s to %s", id, approval, after[id])
			}
		}
		if len(after) != len(before) {
			t.Errorf("the refused migration left %d approval requests, want the %d it found", len(after), len(before))
		}
	}
}

// asksSizes is what pg_total_relation_size sums for asks (total) and parts of it: the heap's
// main fork, its indexes, its TOAST relation with that relation's index, and that relation's data
// alone.
type asksSizes struct {
	total, heap, indexes, toast, toastData int64
}

// readAsksSizes reads asks's asksSizes.
func readAsksSizes(t *testing.T, database *Store) asksSizes {
	t.Helper()
	var sizes asksSizes
	if err := database.Pool.QueryRow(context.Background(), `
		select pg_total_relation_size(c.oid), pg_relation_size(c.oid), pg_indexes_size(c.oid),
		       pg_total_relation_size(c.reltoastrelid), pg_relation_size(c.reltoastrelid)
		from pg_class c where c.oid = 'asks'::regclass
	`).Scan(&sizes.total, &sizes.heap, &sizes.indexes, &sizes.toast, &sizes.toastData); err != nil {
		t.Fatalf("read the size of asks: %v", err)
	}
	return sizes
}

// carriesVersionMigrationsWithLimit is migrationsThrough the carries_version migration, with that
// migration's one size bound, asksBackfillLimit, replaced by limit and nothing else changed.
func carriesVersionMigrationsWithLimit(t *testing.T, limit int64) fstest.MapFS {
	t.Helper()
	set := migrationsThrough(t, asksApprovedCarriesVersionVersion)
	const name = "migrations/20261210180602_asks_fill_approved_carries_version.up.sql"
	file, ok := set[name]
	if !ok {
		t.Fatalf("the migration set holds no %s", name)
	}
	bound := strconv.FormatInt(asksBackfillLimit, 10)
	if copies := strings.Count(string(file.Data), bound); copies != 1 {
		t.Fatalf("%s holds %d copies of its bound %s, want one: the bound would not be the one this test moves", name, copies, bound)
	}
	set[name] = &fstest.MapFile{Data: []byte(strings.Replace(string(file.Data), bound, strconv.FormatInt(limit, 10), 1))}
	return set
}
