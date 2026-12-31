package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	tag, err := pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, summary, authors)
		select l.artifact_id, l.number + x.n, x.text, 'after OLD-2', l.authors
		from artifacts a cross join lateral (select * from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) l
		cross join unnest($2::text[]) with ordinality x (text, n) where a.issue_key = $1 and a.is_primary`, issue, texts)
	if err != nil || tag.RowsAffected() != int64(len(texts)) {
		t.Fatalf("write %d versions of %s's spec: %v (%d rows)", len(texts), issue, err, tag.RowsAffected())
	}
}

type replicaVersion struct {
	Text, Summary, Search string
}

// readReplicaVersions reads each version of the replicas of an issue's spec through the server's
// reader, by replica and number, and lists those stored as a delta.
func readReplicaVersions(t *testing.T, ctx context.Context, pool *store.Pool, issue string, multiple int) (map[string]replicaVersion, []string) {
	t.Helper()
	rows, err := pool.Query(ctx, `select r || '/' || v.number, `+versions.TextOf("v")+`, coalesce(v.summary, ''), `+versions.SearchOf("v")+`::text, not `+versions.IsWhole("v")+`
		from artifacts a join artifact_versions s on s.artifact_id = a.id cross join generate_series(0, $2::integer - 1) r
		join artifact_versions v on v.id = case when r = 0 then s.id else md5(s.id::text || ':' || r)::uuid end
		where a.issue_key = $1 and a.is_primary order by r, v.number`, issue, multiple)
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
		t.Fatalf("read the versions of %s's spec and its replicas: %v", issue, err)
	}
	return read, packed
}

const oldReference = "# Spec\n\nThis one waits for OLD-2.\n\nThe %s line.\n"

// TestAReplicaOfPackedVersionsReadsAsOneOfWholeVersions writes the same versions of one spec into
// two databases, packs them in one with the server's version pass, and copies both at multiple 3.
// Each version of each replica has one text, summary and search vector in the two copies, whichever
// of its chain names the issue: the newest version, which every replica names its own issue in; an
// older one; a check result's; one that equals the newest; or only a summary. Each replica stores a
// version as its source does, but for one that would take a 16th step to read, which it holds whole.
func TestAReplicaOfPackedVersionsReadsAsOneOfWholeVersions(t *testing.T) {
	t.Parallel()
	line := func(word string) string { return fmt.Sprintf(oldReference, word) }
	plain := func(word string) string { return "# Spec\n\nThis one waits for nothing.\n\nThe " + word + " line.\n" }
	var deep []string
	for n := range 13 {
		deep = append(deep, line(fmt.Sprint("number ", n)))
	}
	for _, tc := range []struct {
		name          string
		packed, added []string
		result        int
		whole         []int
	}{
		{name: "the newest names it", packed: []string{line("older"), line("newer")}},
		{name: "an older one names it", packed: []string{line("older"), plain("newer")}},
		{name: "a check result names a version on an older whole one", packed: []string{line("older"), line("newer")}, added: []string{line("newest")}, result: 2},
		{name: "older ones equal the newest", packed: []string{plain("first"), line("same"), line("same"), line("same")}},
		{name: "a chain one step longer than the reader takes", packed: append(deep, line("same"), line("same"), line("same")), whole: []int{1}},
		{name: "a summary names it", packed: []string{plain("older"), plain("newer")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			const multiple = 3
			var read [2]map[string]replicaVersion
			for i, packs := range []bool{false, true} {
				database := storetest.Open(t)
				writeSmallCopySource(t, database, "OLD", 2)
				addVersions(t, ctx, database.Pool, "OLD-1", tc.packed)
				if packs {
					packVersions(t, ctx, database.Pool)
				}
				addVersions(t, ctx, database.Pool, "OLD-1", tc.added)
				if tc.result > 0 {
					if _, err := database.Pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
						select 'OLD-1', 'OLD-1', id, 'c-one', $1, repeat('a', 64), 'tester', repeat('b', 40), 'pass', '{"kind":"user","id":"alice"}' from artifacts where issue_key = 'OLD-1' and is_primary`, tc.result); err != nil {
						t.Fatalf("write the check's result: %v", err)
					}
				}
				if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
					Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(), RowShardBlocks: 1,
				}); err != nil {
					t.Fatalf("copy database %d: %v", i, err)
				}
				var packed []string
				read[i], packed = readReplicaVersions(t, ctx, database.Pool, "OLD-1", multiple)
				var want []string
				for r := range multiple {
					for number := 1; packs && number <= len(tc.packed); number++ {
						if r == 0 || !slices.Contains(tc.whole, number) {
							want = append(want, fmt.Sprintf("%d/%d", r, number))
						}
					}
				}
				if !slices.Equal(packed, want) {
					t.Errorf("database %d stores the versions %v as deltas, want %v", i, packed, want)
				}
			}
			if len(read[0]) != multiple*(1+len(tc.packed)+len(tc.added)) {
				t.Fatalf("the whole copy holds %d versions of the spec", len(read[0]))
			}
			for _, name := range slices.Sorted(maps.Keys(read[0])) {
				if read[1][name] != read[0][name] {
					t.Errorf("replica/version %s is %+v where the dump is packed, want %+v as where it is whole", name, read[1][name], read[0][name])
				}
			}
		})
	}
}

// readCheckWords reads, by the version it was recorded at, whether each result of an issue's one
// check says that the check's words have moved since (check_words_moved).
func readCheckWords(t *testing.T, handler http.Handler, issue string) map[int]bool {
	t.Helper()
	var read struct {
		Checks []struct {
			Results []struct {
				CheckVersion    int   `json:"check_version"`
				CheckWordsMoved *bool `json:"check_words_moved"`
			} `json:"results"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(copyTestSend(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", ""), &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Checks) != 1 {
		t.Fatalf("%s's results read answers %d checks, want its one", issue, len(read.Checks))
	}
	moved := map[int]bool{}
	for _, result := range read.Checks[0].Results {
		if result.CheckWordsMoved == nil {
			t.Fatalf("%s's result at version %d answers no check_words_moved", issue, result.CheckVersion)
		}
		moved[result.CheckVersion] = *result.CheckWordsMoved
	}
	return moved
}

// TestAPackedCheckKeepsItsWordDecisions writes a public verification whose check names its issue,
// changes the branches of the check twice and its words never, and packs its first version on its
// second before the third is written, as a save leaves them until the version pass comes again. The
// result recorded at version 1 answers check_words_moved false for the issue, and after the copy
// at multiple 2 for its replica, whose newest check names the replica's issue.
func TestAPackedCheckKeepsItsWordDecisions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const checkID = "packed-words"
	var artifact string
	t.Run("write", func(t *testing.T) {
		writeSmallCopySource(t, database, "WORD", 1)
		handler := newCopyTestServer(t, database)
		artifact = postCopyTestDocument(t, handler, "WORD-1", "verification.md",
			":::check{#"+checkID+" surface=\"cli\" run=\"run it\" branches=\"legion/one\"}\nThe page of WORD-1 opens.\n:::\n")
		branches := func(from, to string) {
			replaceCopyTestDocument(t, handler, "WORD-1", artifact, "verification.md", func(markdown string) string { return strings.Replace(markdown, from, to, 1) })
		}
		branches("legion/one", "legion/two")
		packVersions(t, ctx, database.Pool)
		branches("legion/two", "legion/three")
	})
	if t.Failed() {
		t.FailNow()
	}
	recorded, err := refs.RecordedBlockTextAt(ctx, database.Pool, artifact, checkID, 1)
	if err != nil || !strings.Contains(recorded, "WORD-1") {
		t.Fatalf("version 1 records the check's text %q (%v), want one that names WORD-1", recorded, err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		values ('WORD-1', 'WORD-1', $1::uuid, $2, 1, $3, 'tester', repeat('b', 40), 'pass', '{"kind":"user","id":"alice"}', '', '')`,
		artifact, checkID, refs.BlockTextSum(recorded)); err != nil {
		t.Fatal(err)
	}
	want := map[int]bool{1: false}
	if got := readCheckWords(t, newCopyTestServer(t, database), "WORD-1"); !maps.Equal(got, want) {
		t.Fatalf("the source's results read answers check_words_moved %v, want %v", got, want)
	}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	handler := newCopyTestServer(t, database)
	for replica := range 2 {
		issue := replicaKey(t, "WORD-1", 1, replica)
		if got := readCheckWords(t, handler, issue); !maps.Equal(got, want) {
			t.Errorf("%s's results read answers check_words_moved %v after the copy, want the source's %v", issue, got, want)
		}
	}
}

// TestTheCopyRefusesAReplicaDeltaItMadeWrong stops a copy of a packed spec after its first table,
// by when each replica's deltas are worked out, damages one of them and goes on. The copy refuses,
// naming the replica's document and the source's version. A copy stopped there and left alone goes
// on to its end, and its replica reads.
func TestTheCopyRefusesAReplicaDeltaItMadeWrong(t *testing.T) {
	t.Parallel()
	for _, damaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("damaged %t", damaged), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			writeSmallCopySource(t, database, "OLD", 2)
			addVersions(t, ctx, database.Pool, "OLD-1", []string{fmt.Sprintf(oldReference, "older"), fmt.Sprintf(oldReference, "newer")})
			packVersions(t, ctx, database.Pool)
			opts := copyOptions{CopyID: "damage", Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, StopAfterSteps: 1, RecoveryPoint: time.Now().UTC()}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); !errors.Is(err, errCopyStopped) {
				t.Fatalf("the copy ended with %v, want errCopyStopped after its deltas", err)
			}
			var source, document string
			if err := database.Pool.QueryRow(ctx, `select v.id::text, v.artifact_id::text from loadtest_copy.version_deltas d join artifact_versions v on v.id = d.version_id where d.r = 1 and v.number = 2`).Scan(&source, &document); err != nil {
				t.Fatalf("find the delta worked out for version 2: %v", err)
			}
			if damaged {
				if _, err := database.Pool.Exec(ctx, `update loadtest_copy.version_deltas set delta = '["other words"]' where r = 1 and version_id = $1::uuid`, source); err != nil {
					t.Fatal(err)
				}
			}
			opts.StopAfterSteps = 0
			_, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			replica := replicaOf(t, ctx, database.Pool, document)
			if !damaged {
				if err != nil {
					t.Fatalf("the copy went on to %v, want its end", err)
				}
				if got, want := mustReadContextVersion(t, database, replica, 2).Text, fmt.Sprintf(oldReference, "older"); got != want {
					t.Errorf("version 2 of the replica reads %q, want its source's %q", got, want)
				}
				return
			}
			if err == nil {
				t.Fatal("the copy went on over a delta that builds other words")
			}
			for _, named := range []string{replica, source} {
				if !strings.Contains(err.Error(), named) {
					t.Errorf("the refusal names no %s: %v", named, err)
				}
			}
		})
	}
}

// TestFullChainsOfPackedVersionsGoThroughTheCopy writes a spec of a private and one of a public
// project, each edited 16 times through the server, with a private word in one middle version of the
// private spec alone, and packs them. After the copy at multiple 2 the word is in no column of any
// table, each version of both specs reads, and the replica of each reads as its source.
func TestFullChainsOfPackedVersionsGoThroughTheCopy(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const marker = "NumbatLedgerSentinel"
	const count = 17
	specs := map[string]string{}
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for project, middle := range map[string]string{"CHPRIV": marker, "CHPUB": "plain"} {
			spec := writeEditedSpec(t, ctx, handler, database.Pool, project, "Shared opening line.", "first")
			specs[project] = spec
			last := "The newer line holds plain words."
			for number := 3; number <= count; number++ {
				word := fmt.Sprint("edit ", number)
				if number == 9 {
					word = middle
				}
				next := "This line holds " + word + "."
				copyTestPost(t, handler, "/api/v1/artifacts/"+spec+"/edits", fmt.Sprintf(`{"ops":[{"op":"replace","find":%q,"with":%q}]}`, last, next))
				last = next
			}
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'CHPRIV'`); err != nil {
		t.Fatal(err)
	}
	packVersions(t, ctx, database.Pool)
	originals := map[string]map[int]string{}
	for project, spec := range specs {
		originals[project] = map[int]string{}
		var packed int
		if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions v where v.artifact_id = $1::uuid and not `+versions.IsWhole("v"), spec).Scan(&packed); err != nil || packed < 15 {
			t.Fatalf("%s's spec holds %d packed versions (%v), want at least 15 after a whole one", project, packed, err)
		}
		for number := 1; number <= count; number++ {
			originals[project][number] = mustReadContextVersion(t, database, spec, number).Text
		}
	}
	if !strings.Contains(originals["CHPRIV"][9], marker) {
		t.Fatalf("version 9 of the private spec reads %q, so no packed version holds the private word", originals["CHPRIV"][9])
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
	for project, spec := range specs {
		replica := replicaOf(t, ctx, database.Pool, spec)
		for number := 1; number <= count; number++ {
			copied, original := mustReadContextVersion(t, database, spec, number).Text, originals[project][number]
			if private := project == "CHPRIV"; private == (copied == original) || len(copied) != len(original) {
				t.Errorf("version %d of %s's spec reads %q after the copy, was %q", number, project, copied, original)
			}
			if got := mustReadContextVersion(t, database, replica, number).Text; got != copied {
				t.Errorf("version %d of %s's replica reads %q, want its source's %q", number, project, got, copied)
			}
		}
	}
}
