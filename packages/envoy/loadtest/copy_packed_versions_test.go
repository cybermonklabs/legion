package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// packVersions runs the server's version pass on every document of the database.
func packVersions(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	everyProcessReads := func(context.Context, versions.Querier) ([]string, error) { return nil, nil }
	for range 1000 {
		report, err := versions.Pass(ctx, pool, everyProcessReads, store.ExecLockWait, versions.DefaultPassLimits, slog.New(slog.DiscardHandler))
		if err != nil || report.Failed > 0 {
			t.Fatalf("the version pass failed the documents %v: %v", report.FailedArtifacts, err)
		}
		swept, err := versions.SweepFinished(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		if swept && report.OwedLeft == 0 {
			return
		}
	}
	t.Fatal("the version pass still owes documents after 1000 calls")
}

// addVersions gives the spec of an issue one version for each text, after those it has.
func addVersions(t *testing.T, ctx context.Context, pool *store.Pool, issue string, texts []string) {
	t.Helper()
	if len(texts) == 0 {
		return
	}
	tag, err := pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, summary, authors)
		select l.artifact_id, l.number + x.n, x.text, 'after OLD-2', l.authors
		from artifacts a cross join lateral (select * from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) l
		cross join unnest($2::text[]) with ordinality x (text, n) where a.issue_key = $1 and a.is_primary`, issue, texts)
	if err != nil || tag.RowsAffected() != int64(len(texts)) {
		t.Fatalf("write %d versions of %s's spec: %v (%d rows)", len(texts), issue, err, tag.RowsAffected())
	}
}

func recordResult(t *testing.T, ctx context.Context, pool *store.Pool, issue string, version int) {
	t.Helper()
	tag, err := pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		select $1, $1, id, 'c-one', $2, repeat('a', 64), 'tester', repeat('b', 40), 'pass', '{"kind":"user","id":"alice"}' from artifacts where issue_key = $1 and is_primary`, issue, version)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write a result at version %d of %s's spec: %v (%d rows)", version, issue, err, tag.RowsAffected())
	}
}

type replicaVersion struct {
	Text, Summary, Search string
}

func specOf(t *testing.T, ctx context.Context, pool *store.Pool, issue string) string {
	t.Helper()
	var spec string
	if err := pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&spec); err != nil {
		t.Fatalf("read the spec of %s: %v", issue, err)
	}
	return spec
}

// readReplicaVersions reads each version of a document and its replicas through the server's
// reader, by replica and number, and lists those stored as a delta.
func readReplicaVersions(t *testing.T, ctx context.Context, pool *store.Pool, document string, multiple int) (map[string]replicaVersion, []string) {
	t.Helper()
	rows, err := pool.Query(ctx, `select r || '/' || v.number, `+versions.TextOf("v")+`, coalesce(v.summary, ''), `+versions.SearchOf("v")+`::text, not `+versions.IsWhole("v")+`
		from artifact_versions s cross join generate_series(0, $2::integer - 1) r
		join artifact_versions v on v.id = case when r = 0 then s.id else md5(s.id::text || ':' || r)::uuid end
		where s.artifact_id = $1::uuid order by r, v.number`, document, multiple)
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]replicaVersion{}
	var packed []string
	var name string
	var version replicaVersion
	var delta bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &version.Text, &version.Summary, &version.Search, &delta}, func() error {
		read[name] = version
		if delta {
			packed = append(packed, name)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the versions of %s and its replicas: %v", document, err)
	}
	return read, packed
}

const oldReference = "# Spec\n\nThis one waits for OLD-2.\n\nThe %s line.\n"

// TestAReplicaOfPackedVersionsReadsAsOneOfWholeVersions writes the same specs into two databases,
// packs them in one with the server's version pass, and copies both at multiple 3, the packed one with
// a stop after its first table. Each version of each replica has one text, summary and search vector
// in the two copies, whichever of its chain names the issue: the newest version, which every replica
// names its own issue in; an older one; a check result's; one that equals the newest; or only a
// summary. Each replica stores a version as its source does, but for one that would take a 16th step
// to read, which it holds whole.
func TestAReplicaOfPackedVersionsReadsAsOneOfWholeVersions(t *testing.T) {
	t.Parallel()
	line := func(word string) string { return fmt.Sprintf(oldReference, word) }
	plain := func(word string) string { return "# Spec\n\nThis one waits for nothing.\n\nThe " + word + " line.\n" }
	var deep []string
	for n := range 13 {
		deep = append(deep, line(fmt.Sprint("number ", n)))
	}
	cases := []struct {
		name, issue   string
		packed, added []string
		result        int
		whole         []int
	}{
		{name: "the newest names it", issue: "OLD-1", packed: []string{line("older"), line("newer")}},
		{name: "an older one names it", issue: "OLD-2", packed: []string{line("older"), plain("newer")}},
		{name: "a check result names a version on an older whole one", issue: "OLD-3", packed: []string{line("older"), line("newer")}, added: []string{line("newest")}, result: 2},
		{name: "older ones equal the newest", issue: "OLD-4", packed: []string{plain("first"), line("same"), line("same"), line("same")}},
		{name: "a chain one step longer than the reader takes", issue: "NEW-1", packed: append(deep, line("same"), line("same"), line("same")), whole: []int{1}},
		{name: "a summary names it", issue: "NEW-2", packed: []string{plain("older"), plain("newer")}},
	}
	const multiple = 3
	databases := []*store.Store{storetest.Open(t), storetest.Open(t)}
	t.Run("copy", func(t *testing.T) {
		for i, name := range []string{"whole", "packed"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				database := databases[i]
				writeSmallCopySource(t, database, "OLD", 4)
				writeSmallCopySource(t, database, "NEW", 2)
				for _, tc := range cases {
					addVersions(t, ctx, database.Pool, tc.issue, tc.packed)
				}
				opts := copyOptions{
					CopyID: name, Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), RowShardBlocks: 1,
					StoredKeys: copyStoredKeysCarry,
				}
				if name == "packed" {
					packVersions(t, ctx, database.Pool)
					opts.StopAfterSteps = 1
				}
				for _, tc := range cases {
					addVersions(t, ctx, database.Pool, tc.issue, tc.added)
					if tc.result > 0 {
						recordResult(t, ctx, database.Pool, tc.issue, tc.result)
					}
				}
				_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
				if opts.StopAfterSteps > 0 {
					if !errors.Is(err, errCopyStopped) {
						t.Fatalf("the copy ended with %v, want errCopyStopped after its first table", err)
					}
					opts.StopAfterSteps = 0
					_, err = copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
				}
				if err != nil {
					t.Fatalf("copyDatabase: %v", err)
				}
				var unkeyed int
				if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions v left join artifact_version_forms f on f.version_id = v.id
					where v.project_key is null or f.version_id is not null and f.project_key is distinct from v.project_key`).Scan(&unkeyed); err != nil || unkeyed > 0 {
					t.Errorf("%d versions hold no key, or another than their form row (%v)", unkeyed, err)
				}
			})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			whole, deltas := readReplicaVersions(t, ctx, databases[0].Pool, specOf(t, ctx, databases[0].Pool, tc.issue), multiple)
			if len(whole) != multiple*(1+len(tc.packed)+len(tc.added)) || len(deltas) > 0 {
				t.Fatalf("the whole copy holds %d versions of %s's spec, and the deltas %v", len(whole), tc.issue, deltas)
			}
			packed, deltas := readReplicaVersions(t, ctx, databases[1].Pool, specOf(t, ctx, databases[1].Pool, tc.issue), multiple)
			var want []string
			for r := range multiple {
				for number := 1; number <= len(tc.packed); number++ {
					if r == 0 || !slices.Contains(tc.whole, number) {
						want = append(want, fmt.Sprintf("%d/%d", r, number))
					}
				}
			}
			if !slices.Equal(deltas, want) {
				t.Errorf("the packed copy stores the versions %v as deltas, want %v", deltas, want)
			}
			for _, name := range slices.Sorted(maps.Keys(whole)) {
				if packed[name] != whole[name] {
					t.Errorf("replica/version %s is %+v where the dump is packed, want %+v as where it is whole", name, packed[name], whole[name])
				}
			}
		})
	}
}

// TestAPackedVersionACheckNamesNamesItsReplicasIssue packs a spec's second version on its third,
// writes a fourth, and records a check's result at the second. No replica changes the third, so the
// second still reads where it keeps its source's delta, but as its source's text: the copy ends well,
// and the replica's version names an issue of another replica.
func TestAPackedVersionACheckNamesNamesItsReplicasIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "OLD", 2)
	addVersions(t, ctx, database.Pool, "OLD-1", []string{fmt.Sprintf(oldReference, "older"), fmt.Sprintf(oldReference, "newer")})
	packVersions(t, ctx, database.Pool)
	addVersions(t, ctx, database.Pool, "OLD-1", []string{fmt.Sprintf(oldReference, "newest")})
	recordResult(t, ctx, database.Pool, "OLD-1", 2)
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	read, deltas := readReplicaVersions(t, ctx, database.Pool, specOf(t, ctx, database.Pool, "OLD-1"), 2)
	if !slices.Contains(deltas, "1/2") {
		t.Fatalf("the copy stores the versions %v as deltas, want the replica's second among them", deltas)
	}
	older := fmt.Sprintf(oldReference, "older")
	for name, want := range map[string]string{"0/2": older, "1/2": strings.Replace(older, "OLD-2", replicaKey(t, "OLD-2", 2, 1), 1)} {
		if got := read[name].Text; got != want {
			t.Errorf("replica/version %s reads %q, want %q", name, got, want)
		}
	}
}

// TestTheCopyRefusesAReplicaDeltaItMadeWrong stops a copy of a packed spec table by table until a
// replica's packed version is written, makes its delta build other words, and goes on. The copy
// refuses, naming the replica's document and the source's version.
func TestTheCopyRefusesAReplicaDeltaItMadeWrong(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "OLD", 2)
	addVersions(t, ctx, database.Pool, "OLD-1", []string{fmt.Sprintf(oldReference, "older"), fmt.Sprintf(oldReference, "newer")})
	packVersions(t, ctx, database.Pool)
	var source, replica string
	if err := database.Pool.QueryRow(ctx, `select id::text, md5(artifact_id::text || ':1')::uuid::text from artifact_versions where artifact_id = $1::uuid and number = 2`,
		specOf(t, ctx, database.Pool, "OLD-1")).Scan(&source, &replica); err != nil {
		t.Fatal(err)
	}
	opts := copyOptions{CopyID: "damage", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC()}
	for damaged := false; !damaged; {
		if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
			t.Fatalf("the copy ended with %v before it wrote the replica's packed version, want errCopyStopped", err)
		}
		tag, err := database.Pool.Exec(ctx, `update artifact_version_forms set delta = '["other words"]' where version_id = md5($1 || ':1')::uuid and text_form = 2`, source)
		if err != nil {
			t.Fatal(err)
		}
		damaged = tag.RowsAffected() == 1
	}
	opts.StopAfterSteps = 0
	_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
	if err == nil {
		t.Fatal("the copy went on over a delta that builds other words")
	}
	for _, named := range []string{replica, source} {
		if !strings.Contains(err.Error(), named) {
			t.Errorf("the refusal names no %s: %v", named, err)
		}
	}
}

// TestFullChainsOfPackedVersionsGoThroughTheCopy gives a spec of a private and one of a public
// project 17 versions each, with a private word in one middle version of the private one alone, and
// packs them. After the copy at multiple 2 the word is in no column of any table, and each version
// of both specs and of their replicas reads: the public ones as before, the private ones as other
// words of the same length.
func TestFullChainsOfPackedVersionsGoThroughTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "NumbatLedgerSentinel"
	specs, originals := map[string]string{}, map[string]map[string]replicaVersion{}
	for _, project := range []string{"CHPRIV", "CHPUB"} {
		writeSmallCopySource(t, database, project, 1)
		var texts []string
		for number := 2; number <= 17; number++ {
			word := fmt.Sprint("edit ", number)
			if number == 9 && project == "CHPRIV" {
				word = marker
			}
			texts = append(texts, "# Spec\n\nShared opening line.\n\nThis line holds "+word+".\n")
		}
		addVersions(t, ctx, database.Pool, project+"-1", texts)
		specs[project] = specOf(t, ctx, database.Pool, project+"-1")
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'CHPRIV'`); err != nil {
		t.Fatal(err)
	}
	packVersions(t, ctx, database.Pool)
	for project, spec := range specs {
		read, deltas := readReplicaVersions(t, ctx, database.Pool, spec, 1)
		if len(read) != 17 || len(deltas) < 15 {
			t.Fatalf("%s's spec holds %d versions and the deltas %v, want 17 and at least 15", project, len(read), deltas)
		}
		originals[project] = read
	}

	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `select quote_ident(relname) from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'm')`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var held int
		if err := database.Pool.QueryRow(ctx, `select count(*) from public.`+table+` t where strpos(lower(to_jsonb(t)::text), $1) > 0`, strings.ToLower(marker)).Scan(&held); err != nil {
			t.Fatalf("read %s after the copy: %v", table, err)
		}
		if held > 0 {
			t.Errorf("%s: %d rows still hold the private word after the copy", table, held)
		}
	}
	for project, read := range originals {
		copied, _ := readReplicaVersions(t, ctx, database.Pool, specs[project], 2)
		for number := 1; number <= 17; number++ {
			original, source, replica := read[fmt.Sprint("0/", number)].Text, copied[fmt.Sprint("0/", number)].Text, copied[fmt.Sprint("1/", number)].Text
			if private := project == "CHPRIV"; private == (source == original) || len(source) != len(original) {
				t.Errorf("version %d of %s's spec reads %q after the copy, was %q", number, project, source, original)
			}
			if replica != source {
				t.Errorf("version %d of %s's replica reads %q, want its source's %q", number, project, replica, source)
			}
		}
	}
}
