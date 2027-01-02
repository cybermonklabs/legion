package main

import (
	"context"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func checkpointCLIOptions(t *testing.T, selector string) (copyOptions, error) {
	t.Helper()
	dir := t.TempDir()
	dsn := filepath.Join(dir, "dsn")
	if err := os.WriteFile(dsn, []byte("postgres://user@127.0.0.1:5432/dispatch?sslmode=disable\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, opts, err := parseCopyCLI([]string{
		"--dsn-file", dsn, "--target", "cloudsql", "--instance", "loadtest-clone-1",
		"--prod-address", "192.0.2.10", "--instance-prefix", "loadtest-clone-",
		"--multiple", "1", "--out", dir, "--private-projects", selector,
	})
	return opts, err
}

func TestCopyCLIPrivateProjectsDistinguishesNONEFromNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		selector string
		want     []string
		bad      bool
	}{
		{selector: "NONE", want: []string{"NONE"}},
		{selector: "none", want: []string{}},
		{selector: "NONE,ACME", want: []string{"NONE", "ACME"}},
		{selector: "none,ACME", bad: true},
	} {
		t.Run(tc.selector, func(t *testing.T) {
			opts, err := checkpointCLIOptions(t, tc.selector)
			if tc.bad {
				if err == nil {
					t.Fatal("the CLI accepted literal none mixed with a project key")
				}
				return
			}
			if err != nil || !slices.Equal(opts.PrivateProjects, tc.want) {
				t.Fatalf("CLI private projects = %v, %v; want %v", opts.PrivateProjects, err, tc.want)
			}
		})
	}
}

func TestCopyCLIFlagOnlyNONEProjectIsScrubbed(t *testing.T) {
	t.Parallel()
	for _, selector := range []string{"NONE", "none"} {
		t.Run(selector, func(t *testing.T) {
			database := storetest.Open(t)
			writeSmallCopySource(t, database, "NONE", 1)
			opts, err := checkpointCLIOptions(t, selector)
			if err != nil {
				t.Fatal(err)
			}
			opts.SkipMigrate, opts.RecoveryPoint = true, time.Now().UTC()
			rec, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, database), opts)
			if err != nil {
				t.Fatal(err)
			}
			key := "NONE"
			if selector == "NONE" {
				if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == "NONE" {
					t.Fatalf("flag-private NONE kept its source key: %v", rec.PrivateProjects)
				}
				key = rec.PrivateProjects[0]
			} else if len(rec.PrivateProjects) != 0 {
				t.Fatalf("literal none selected private projects %v", rec.PrivateProjects)
			}
			var title string
			if err := database.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, key+"-1").Scan(&title); err != nil {
				t.Fatal(err)
			}
			if (title == "Harbour crane calibration") != (selector == "none") {
				t.Fatalf("--private-projects %s left title %q", selector, title)
			}
		})
	}
}

func TestPrivateProjectKeysUseASufficientLegalNamespace(t *testing.T) {
	t.Parallel()
	x := &copyPrivateIDs{seed: 7, taken: map[string]bool{}}
	sources := []string{"A0", "A1", "A2", "A3", "A4", "A5"}
	for _, key := range sources {
		x.taken[strings.ToLower(key)] = true
	}
	legal := regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)
	images := map[string]bool{}
	for _, key := range sources {
		image, err := x.projectKeyImage(key)
		if err != nil {
			t.Fatal(err)
		}
		if !legal.MatchString(image) || slices.Contains(sources, image) || images[image] {
			t.Fatalf("project %s mapped to illegal, source or duplicate key %q", key, image)
		}
		images[image] = true
	}
	for first := 'A'; first <= 'Z'; first++ {
		for _, second := range "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789" {
			x.taken[strings.ToLower(string([]rune{first, second}))] = true
		}
	}
	image, err := x.projectKeyImage("A0")
	if err != nil || len(image) < 3 || !legal.MatchString(image) {
		t.Fatalf("occupied two-character namespace produced %q, %v; want a longer legal key", image, err)
	}
}

func TestCopyResumesTheCommittedPrivateRename(t *testing.T) {
	t.Parallel()
	for _, dbPrivate := range []bool{false, true} {
		name, says := "flag-only", "no meaning vector partition was made"
		if dbPrivate {
			name, says = "database-private", "a name or a bound of a meaning vector partition holds the renamed keys"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			writeSmallCopySource(t, database, "A0", 1)
			if dbPrivate {
				// The rename leaves a hidden project no partition, so without this one the server has nothing to do
				// after the commit and the lock stops nothing.
				if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'A0';
					create function keep_a_partition() returns trigger language plpgsql as $$ begin
						execute format('create table public.%I (like public.meaning_vectors including all)', public.meaning_vectors_partition_name(new.key));
						return null;
					end $$;
					create trigger keep_a_partition after update of key on projects for each row when (old.key <> new.key) execute function keep_a_partition()`,
					pgx.QueryExecModeSimpleProtocol); err != nil {
					t.Fatal(err)
				}
			}
			out := t.TempDir()
			if err := writeCopyRecordFile(out, &copyRecord{Schema: copySchema, Largest: copyLargest{Clone: []copyLargeIssue{{Key: "A0-1", AnswerBytes: 900}}}}); err != nil {
				t.Fatal(err)
			}
			lock, err := database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Release()
			const partitionLock int64 = 0x4d56454350415254
			if _, err := lock.Exec(ctx, `select pg_advisory_lock($1)`, partitionLock); err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = lock.Exec(ctx, `select pg_advisory_unlock($1)`, partitionLock) }()
			opts := copyOptions{CopyID: "private-rename-resume", Multiple: 2, OutDir: out, SkipMigrate: true,
				RecoveryPoint: time.Now().UTC(), WriteTargetsFrom: time.Unix(0, 0).UTC(), WriteTargetsTo: time.Now().UTC().Add(time.Second)}
			if !dbPrivate {
				opts.PrivateProjects = []string{"A0"}
			}
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), says) {
				t.Fatalf("copy with the partitions' lock held = %v; want a failure after the commit that says %q", err, says)
			}
			var sourceKeys int
			if err := database.Pool.QueryRow(ctx, `select count(*) from projects where key = 'A0'`).Scan(&sourceKeys); err != nil || sourceKeys != 0 {
				t.Fatalf("the source key survived the post-commit failure: count=%d, %v", sourceKeys, err)
			}
			progress := copyProgress{pool: database.Pool, copyID: opts.CopyID}
			saved, err := progress.savedRecord(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if saved == nil || len(saved.PrivateProjects) != 1 || saved.PrivateProjects[0] == "A0" {
				t.Fatalf("committed rename saved no renamed private project: %+v", saved)
			}
			renamed := saved.PrivateProjects[0]
			var held bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from projects where key = $1)`, renamed).Scan(&held); err != nil || !held {
				t.Fatalf("the saved private key %s has no committed project: %v", renamed, err)
			}
			if saved.projectSpans()[renamed] != 1 || len(saved.Largest.Clone) != 1 || saved.Largest.Clone[0].Key != renamed+"-1" {
				t.Fatalf("committed rename saved stale census/ranking: spans=%v largest=%v", saved.ProjectSpans, saved.Largest.Clone)
			}
			if _, err := lock.Exec(ctx, `select pg_advisory_unlock($1)`, partitionLock); err != nil {
				t.Fatal(err)
			}
			rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
			if err != nil {
				t.Fatalf("same-ID resume: %v", err)
			}
			if !reflect.DeepEqual(rec.ProjectSpans, saved.ProjectSpans) || !reflect.DeepEqual(rec.Largest.Clone, saved.Largest.Clone) || !reflect.DeepEqual(rec.WriteTargets, saved.WriteTargets) {
				t.Fatalf("resume changed committed addresses: spans=%v largest=%v targets=%v", rec.ProjectSpans, rec.Largest.Clone, rec.WriteTargets.Targets)
			}
			if !slices.Equal(rec.PrivateProjects, []string{renamed}) {
				t.Fatalf("resume renamed the private project again: %v, want %s", rec.PrivateProjects, renamed)
			}
			read, _, err := readCopyRecordPath(filepath.Join(out, copyRecordFile))
			if err != nil {
				t.Fatal(err)
			}
			setup, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay}, mixDocument{Schema: mixSchema}, "", read, "", mixPools{dry: true})
			if err != nil {
				t.Fatal(err)
			}
			if setup.spans[renamed] != 1 || setup.spans["A0"] != 0 {
				t.Fatalf("replay spans = %v, want only the renamed source span", setup.spans)
			}
			if len(setup.createTargets[evIssueCreated]) != 1 || setup.createTargets[evIssueCreated][0].Count != 1 {
				t.Fatalf("replay issue-create targets = %v, want the original one event", setup.createTargets[evIssueCreated])
			}
			body, target := genIssueCreate(setup, &mixEntry{Method: http.MethodPost, Route: "/api/v1/issues"}, rand.New(rand.NewPCG(3, 7)), mixBodyIn{marker: "resume", session: "session-1"})
			if target != renamed || body.(map[string]any)["project"] != renamed {
				t.Fatalf("replay creates on %q with body %v, want project %s", target, body, renamed)
			}
			if err := rankCopyLargest(ctx, database.Pool, rec, 20, func(ctx context.Context, key string) (int64, error) {
				var size int64
				err := database.Pool.QueryRow(ctx, `select octet_length(title)::bigint from issues where key = $1`, key).Scan(&size)
				return size, err
			}); err != nil {
				t.Fatalf("ranking resumed replica addresses: %v", err)
			}
			if len(rec.Largest.Clone[0].Replicas) != 1 || rec.Largest.Clone[0].Replicas[0].Key != renamed+"-2" {
				t.Fatalf("ranking replicas = %v, want %s-2", rec.Largest.Clone[0].Replicas, renamed)
			}
			var pending bool
			if err := database.Pool.QueryRow(ctx, `select exists (select from loadtest_copy_progress where copy_id = $1 and step = 'scrub-ids')`, opts.CopyID).Scan(&pending); err != nil || pending {
				t.Fatalf("completed copy retains pending rename state: %v, %v", pending, err)
			}
		})
	}
}

func TestPrivateIDClaimKeepsTheMappedIssueAndRole(t *testing.T) {
	t.Parallel()
	ids := &copyPrivateIDs{
		keys:  map[string]string{"A0": "BC"},
		words: map[string]string{"a0": "wrong", "checker": "other"},
	}
	value, changed, err := ids.value(copyRepoColumn{table: "issue_role_session_holders", name: "claim", typ: "text"}, "legion-a0-a0-1-checker")
	if err != nil || !changed {
		t.Fatalf("rename holder claim = %v, %v, %v", value, changed, err)
	}
	project, issue, role, ok := legionclaim.CutClaimToken(value.(string))
	if !ok || project != "bc" || issue != "BC-1" || role != "checker" {
		t.Fatalf("renamed holder claim = %q, parsed as %s/%s/%s (%v)", value, project, issue, role, ok)
	}
}

func TestPrivateProjectKeyAllocationStopsWhenCandidatesAreTaken(t *testing.T) {
	t.Parallel()
	ids := &copyPrivateIDs{seed: 7, taken: map[string]bool{}}
	for range 1280 {
		if _, err := ids.projectKeyImage("A0"); err != nil {
			return
		}
	}
	t.Fatal("the bounded project-key allocator did not report exhaustion")
}

func TestCopyResumesEveryCommittedRoleRewrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var uninterrupted []string
	for _, interrupted := range []bool{false, true} {
		database := storetest.Open(t)
		writeSmallCopySource(t, database, "ROLE", 1)
		for _, statement := range []string{
			`update projects set visibility = 'private' where key = 'ROLE'`,
			`insert into issue_role_holders (issue_key, role, session) values ('ROLE-1', 'release', 'ses-role')`,
			`insert into legion_observations (project, issue_key, field, value, observed_at) values
				('ROLE', 'ROLE-1', 'phase', '"step"', now()),
				('ROLE', 'ROLE-1', 'claim.release', '"running"', now()),
				('ROLE', 'ROLE-1', 'in_turn.release', 'true', now())`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		if interrupted {
			if _, err := database.Pool.Exec(ctx, `create function loadtest_stop_role_scrub() returns trigger language plpgsql as $$
				begin raise exception 'stop before linked role rewrite'; end $$;
				create trigger loadtest_stop_role_scrub before update of field on legion_observations
				for each row execute function loadtest_stop_role_scrub()`); err != nil {
				t.Fatal(err)
			}
		}
		opts := copyOptions{CopyID: "role-rewrite-resume", Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
		if interrupted {
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "stop before linked role rewrite") {
				t.Fatalf("copy interrupted between role stages = %v", err)
			}
			var role string
			if err := database.Pool.QueryRow(ctx, `select role from issue_role_holders where issue_key = 'ROLE-1'`).Scan(&role); err != nil || role == "release" {
				t.Fatalf("the first role rewrite was not committed: role=%q, %v", role, err)
			}
			if _, err := database.Pool.Exec(ctx, `drop trigger loadtest_stop_role_scrub on legion_observations; drop function loadtest_stop_role_scrub()`); err != nil {
				t.Fatal(err)
			}
		}
		record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := database.Pool.Query(ctx, `select h.role || ':' || o.field || ':' || o.value::text
			from issue_role_holders h join legion_observations o on o.issue_key = h.issue_key
			where h.issue_key like $1 || '-%' and o.field <> 'phase' order by h.issue_key, o.field`, record.PrivateProjects[0])
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if !interrupted {
			uninterrupted = held
		} else if !slices.Equal(held, uninterrupted) {
			t.Fatalf("resumed role identities = %v, uninterrupted = %v", held, uninterrupted)
		}
		if len(held) != 4 {
			t.Fatalf("role/observation joins = %v, want claim and in_turn on each copy", held)
		}
	}
}

func TestPrivateIdentifierAllocationReportsExhaustion(t *testing.T) {
	t.Parallel()
	ids := &copyPrivateIDs{seed: 7, taken: map[string]bool{}}
	for extra := range 9 {
		for attempt := uint64(0); attempt < 128; attempt++ {
			candidate := ids.imageCandidate("Q"+strings.Repeat("0", extra+1), attempt)
			ids.taken[strings.ToLower(candidate)] = true
		}
	}
	if image, err := ids.image("Q0", 0); err == nil {
		t.Fatalf("exhausted private identifier allocation returned %q without an error", image)
	}
}

func TestAMadeUpWordIsLongEnoughAndIsACommitIDOnlyForACommitID(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"be", "Be", "a1", "x1", "R7", "Xy12345", "abcdefa"} {
		for draw := range uint64(128) {
			seed, letters := draw/2, int(draw%2)*(copyRedrawnLetters+1)
			ids := &copyPrivateIDs{seed: seed, taken: map[string]bool{strings.ToLower(word): true}}
			image, err := ids.image(word, letters)
			if err != nil {
				t.Errorf("%s of %d letters, seed %d: %v", word, letters, seed, err)
				continue
			}
			if len(image) != max(letters, len(word)) {
				t.Errorf("%s of %d letters, seed %d, is drawn as %s", word, letters, seed, image)
			}
			if copyIDHex.MatchString(strings.ToLower(image)) != copyIDHex.MatchString(word) {
				t.Errorf("%s of %d letters, seed %d, is drawn as %s, want a commit id for a commit id alone", word, letters, seed, image)
			}
		}
	}
}

func TestTheSpellingsOfAWordShareOneMadeUpWord(t *testing.T) {
	t.Parallel()
	for _, spellings := range [][]string{{"VEXLEY", "Vexley", "vexley"}, {"R7", "r7"}, {"Abcdefa", "abcdefa"}, {"Be", "be"}, {"A1", "a1"}, {"be"}, {"a1"}} {
		lower := spellings[len(spellings)-1]
		for draw := range uint64(128) {
			seed, letters := draw/2, int(draw%2)*(copyRedrawnLetters+1)
			ids := &copyPrivateIDs{seed: seed, taken: map[string]bool{lower: true}, words: map[string]string{}}
			if err := ids.draw(spellings, letters); err != nil {
				t.Fatal(err)
			}
			if drawn := ids.words[lower]; len(drawn) < letters {
				t.Errorf("seed %d draws %v, want at least %d letters", seed, ids.words, letters)
			}
			images := map[string]bool{}
			for _, spelling := range spellings {
				images[ids.words[spelling]] = true
				if strings.ToLower(ids.words[spelling]) != ids.words[lower] {
					t.Errorf("seed %d draws %v, want one word in each case", seed, ids.words)
				}
			}
			if len(images) != len(spellings) || ids.words[lower] == lower {
				t.Errorf("seed %d draws %v, want a different word for each", seed, ids.words)
			}
			if copyIDHex.MatchString(lower) != copyIDHex.MatchString(ids.words[lower]) {
				t.Errorf("seed %d draws %v, want a commit id for a commit id alone", seed, ids.words)
			}
		}
	}
}

func TestAMadeUpWordARowHoldsIsDrawnAgainInEachCase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	ids := &copyPrivateIDs{seed: 7, taken: map[string]bool{"vexley": true}, words: map[string]string{}, keys: map[string]string{}}
	if err := ids.draw([]string{"Vexley", "vexley"}, 0); err != nil {
		t.Fatal(err)
	}
	held := ids.words["vexley"]
	if _, err := database.Pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at) values ($1, 'Held session', now())`, held); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := ids.avoidHeld(ctx, tx, []copyIDTable{{name: "session_titles", columns: []copyRepoColumn{{table: "session_titles", name: "session_id", typ: "text"}}}}); err != nil {
		t.Fatal(err)
	}
	if ids.words["vexley"] == held || strings.ToLower(ids.words["Vexley"]) != ids.words["vexley"] {
		t.Errorf("a row holds %s, and the words are %v, want another word in each case", held, ids.words)
	}
}

func TestPrivateIdentifierHeldRetriesReportExhaustion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into session_titles (session_id, title, titled_at) values ('Q7', 'Held session', now())`); err != nil {
		t.Fatal(err)
	}
	ids := &copyPrivateIDs{seed: 7, taken: map[string]bool{}, words: map[string]string{"Q0": "Q7"}, keys: map[string]string{}}
	for extra := range 9 {
		for attempt := uint64(0); attempt < 128; attempt++ {
			ids.taken[strings.ToLower(ids.imageCandidate("Q"+strings.Repeat("0", extra+1), attempt))] = true
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = ids.avoidHeld(ctx, tx, []copyIDTable{{name: "session_titles", columns: []copyRepoColumn{{table: "session_titles", name: "session_id", typ: "text"}}}})
	if err == nil || !strings.Contains(err.Error(), "allocation limit") {
		t.Fatalf("a held identifier whose replacements are exhausted = %v, want the allocation-limit refusal", err)
	}
}

func TestCopyAllocatesAllShortPrivateHolderSessions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeSmallCopySource(t, database, "SHORT", 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'SHORT';
		insert into issue_role_session_holders (issue_key, role, session)
		select 'SHORT-1', 'tester', 'Q' || n from generate_series(0, 5) n`); err != nil {
		t.Fatal(err)
	}
	record, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{Multiple: 2, SkipMigrate: true, RecoveryPoint: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	var count, distinct, leaked int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(distinct session),
		count(*) filter (where session ~ '^Q[0-5](-r1)?$') from issue_role_session_holders
		where issue_key like $1 || '-%'`, record.PrivateProjects[0]).Scan(&count, &distinct, &leaked); err != nil {
		t.Fatal(err)
	}
	if count != 12 || distinct != 12 || leaked != 0 {
		t.Fatalf("short private holder sessions: rows=%d distinct=%d source=%d; want 12,12,0", count, distinct, leaked)
	}
}
