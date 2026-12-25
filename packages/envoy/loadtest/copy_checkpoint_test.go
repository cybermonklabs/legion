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
		name := "flag-only"
		if dbPrivate {
			name = "database-private"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			writeSmallCopySource(t, database, "A0", 1)
			if dbPrivate {
				if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'A0'`); err != nil {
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
			if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err == nil || !strings.Contains(err.Error(), "no meaning vector partition was made") {
				t.Fatalf("copy with attachment held = %v; want a post-commit attachment failure", err)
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
