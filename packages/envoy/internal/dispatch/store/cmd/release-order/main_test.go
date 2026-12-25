package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const listed, headOnly = "public.ib_listed", "public.ib_head_only"

const listingFirst = "the listing ships in a release of its own first"

func fixtureSet(t *testing.T, later ...string) []pgmigrate.Migration {
	t.Helper()
	fsys := fstest.MapFS{}
	for i, sql := range slices.Concat([]string{
		"create table ib_l (a int);\ncreate table ib_h (a int)",
		"-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_listed on ib_l (a)",
		"-- pgmigrate:non-transactional\ncreate index concurrently if not exists ib_head_only on ib_h (a)",
	}, later) {
		fsys[fmt.Sprintf("%04d_m.up.sql", i+1)] = &fstest.MapFile{Data: []byte(sql)}
	}
	set, err := pgmigrate.Load(fsys, ".")
	if err != nil {
		t.Fatalf("load the fixture set: %v", err)
	}
	return set
}

func releaseState(t *testing.T, state string, list *string) string {
	t.Helper()
	dir := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		file := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("state", state+"\n")
	write("paths", store.NoLongerOwedIndexesFile+"\n")
	if list != nil {
		write("files/"+store.NoLongerOwedIndexesFile, *list)
	}
	return filepath.Join(dir, "state")
}

var listing = "# indexes this release no longer reads\n" + listed + "\n"

type outcome struct {
	code           int
	stdout, stderr string
}

func runCommand(t *testing.T, args []string, set []pgmigrate.Migration, retired []string) outcome {
	t.Helper()
	var stdout, stderr strings.Builder
	code := run(args, set, retired, &stdout, &stderr)
	t.Logf("release-order %q exited %d:\n%s%s", args, code, stdout.String(), stderr.String())
	return outcome{code, stdout.String(), stderr.String()}
}

func wantRefused(t *testing.T, o outcome, want ...string) {
	t.Helper()
	if o.code != 1 {
		t.Errorf("run exited %d; want 1", o.code)
	}
	var refusals []string
	for line := range strings.Lines(o.stdout) {
		if refusal, ok := strings.CutPrefix(line, "release-order: REFUSED "); ok {
			refusals = append(refusals, refusal)
		}
	}
	if count := fmt.Sprintf("release-order: against the previous release: %d refused\n", len(refusals)); !strings.HasPrefix(o.stdout, count) {
		t.Errorf("stdout = %q; want it to open with %q", o.stdout, count)
	}
	for _, refusal := range refusals {
		if !strings.Contains(refusal, listingFirst) {
			t.Errorf("a refusal does not say %q: %s", listingFirst, refusal)
		}
	}
	for _, index := range []string{listed, headOnly} {
		named := slices.ContainsFunc(refusals, func(refusal string) bool { return strings.Contains(refusal, "index "+index+" (") })
		if named != slices.Contains(want, index) {
			t.Errorf("a refusal names %s: %t; want %t", index, named, !named)
		}
	}
}

func wantNotChecked(t *testing.T, o outcome, words ...string) {
	t.Helper()
	if o.code != 2 {
		t.Errorf("run exited %d; want 2", o.code)
	}
	if o.stdout != "" {
		t.Errorf("stdout = %q; want no verdict", o.stdout)
	}
	for _, w := range words {
		if !strings.Contains(o.stderr, w) {
			t.Errorf("stderr = %q; want it to name %q", o.stderr, w)
		}
	}
}

// The release before the head may still serve, and its job builds and its check reports each index
// its set owes, so the head takes a marked build's index out of the owed set only where that release
// lists the index as no longer owed: the command reads the list from the previous release's
// change-base repository and refuses each change the list leaves out.
func TestTheReleaseOrderReadsThePreviousReleasesList(t *testing.T) {
	t.Parallel()
	release, unlisted := releaseState(t, "base", &listing), releaseState(t, "base", nil)
	for _, form := range []struct {
		name    string
		later   []string
		retired []string
	}{
		{name: "a retirement", retired: []string{listed, headOnly}},
		{name: "a table rename", later: []string{"alter table ib_l rename to ib_l_old;\nalter table ib_h rename to ib_h_old"}},
		{name: "a table rename spelled alter index", later: []string{"alter index ib_l rename to ib_l_old;\nalter index ib_h rename to ib_h_old"}},
		{name: "a set schema", later: []string{"create schema ib_archive;\nalter table ib_l set schema ib_archive;\nalter table ib_h set schema ib_archive"}},
		{name: "a column rename", later: []string{"alter table ib_l rename column a to a2;\nalter table ib_h rename column a to a2"}},
		{name: "a column rename spelled alter view", later: []string{"alter view ib_l rename column a to a2;\nalter view ib_h rename column a to a2"}},
		{name: "a column drop", later: []string{"alter table ib_l drop column a;\nalter table ib_h drop column a"}},
		{name: "a re-created table", later: []string{"drop table ib_l;\ncreate table ib_l (a int);\ndrop table ib_h;\ncreate table ib_h (a int)"}},
		{name: "a drop of the index", later: []string{"drop index if exists ib_listed;\ndrop index if exists ib_head_only"}},
		{name: "a rename of the index", later: []string{"alter index if exists ib_listed rename to ib_listed_old;\nalter index if exists ib_head_only rename to ib_head_only_old"}},
		{name: "a cluster on the index", later: []string{"cluster ib_l using ib_listed;\ncluster ib_head_only on ib_h"}},
		{name: "a replica identity using the index", later: []string{"alter table ib_l replica identity using index ib_listed;\nalter table ib_h replica identity using index ib_head_only"}},
	} {
		t.Run(form.name, func(t *testing.T) {
			set := fixtureSet(t, form.later...)
			t.Run("refuses the index the release does not list and passes the one it lists", func(t *testing.T) {
				wantRefused(t, runCommand(t, []string{"--previous-release-state", release}, set, form.retired), headOnly)
			})
			t.Run("refuses both against a release with no list", func(t *testing.T) {
				wantRefused(t, runCommand(t, []string{"--previous-release-state", unlisted}, set, form.retired), listed, headOnly)
			})
		})
	}
	t.Run("passes a set that changes no marked build's index", func(t *testing.T) {
		o := runCommand(t, []string{"--previous-release-state", unlisted}, fixtureSet(t), nil)
		if want := "release-order: against the previous release: 0 refused\n"; o.code != 0 || o.stdout != want || o.stderr != "" {
			t.Errorf("run exited %d with stdout %q and stderr %q; want 0 with stdout %q alone", o.code, o.stdout, o.stderr, want)
		}
	})
	t.Run("the state none judges nothing and passes", func(t *testing.T) {
		o := runCommand(t, []string{"--previous-release-state", releaseState(t, "none", nil)}, fixtureSet(t, "drop index if exists ib_head_only"), nil)
		if o.code != 0 || !strings.Contains(o.stdout, "nothing judged") || strings.Contains(o.stdout, "REFUSED") {
			t.Errorf("run exited %d with stdout %q; want 0, nothing judged and no refusal", o.code, o.stdout)
		}
	})
	t.Run("the state unset names LEGION_PREVIOUS_RELEASE_SHA", func(t *testing.T) {
		wantNotChecked(t, runCommand(t, []string{"--previous-release-state", releaseState(t, "unset", nil)}, fixtureSet(t), nil), "LEGION_PREVIOUS_RELEASE_SHA")
	})
	t.Run("an empty or missing --previous-release-state is a usage error", func(t *testing.T) {
		for _, args := range [][]string{{"--previous-release-state", ""}, {"--previous-release-state", " \n"}, {}} {
			wantNotChecked(t, runCommand(t, args, fixtureSet(t), nil), usage)
		}
	})
	t.Run("a stray argument is a usage error", func(t *testing.T) {
		wantNotChecked(t, runCommand(t, []string{"--previous-release-state", release, "extra"}, fixtureSet(t), nil), usage)
	})
	t.Run("a repository whose paths do not name the list names the file", func(t *testing.T) {
		state := releaseState(t, "base", &listing)
		if err := os.WriteFile(filepath.Join(filepath.Dir(state), "paths"), []byte("packages/envoy/internal/dispatch/store/migrations/\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantNotChecked(t, runCommand(t, []string{"--previous-release-state", state}, fixtureSet(t), nil), store.NoLongerOwedIndexesFile, "previous_release_lists")
	})
	t.Run("a list the command cannot read names the file", func(t *testing.T) {
		state := releaseState(t, "base", nil)
		if err := os.MkdirAll(filepath.Join(filepath.Dir(state), "files", filepath.FromSlash(store.NoLongerOwedIndexesFile)), 0o755); err != nil {
			t.Fatal(err)
		}
		wantNotChecked(t, runCommand(t, []string{"--previous-release-state", state}, fixtureSet(t), nil), store.NoLongerOwedIndexesFile)
	})
}

func TestReleaseOrderPreservesQuotedSnapshotIdentities(t *testing.T) {
	t.Parallel()
	set := []pgmigrate.Migration{
		{Version: 1, Name: "0001_tables.up.sql", SQL: `create schema "a.b"; create schema a; create table "a.b".t (n int); create table a.t (n int); create table public.t (n int)`},
		{Version: 2, Name: "0002_first.up.sql", NonTransactional: true, SQL: `create index concurrently if not exists c on "a.b".t (n)`},
		{Version: 3, Name: "0003_collision.up.sql", NonTransactional: true, SQL: `create index concurrently if not exists "b.c" on a.t (n)`},
		{Version: 4, Name: "0004_spaces.up.sql", NonTransactional: true, SQL: `create index concurrently if not exists "with ""quotes " on public.t (n)`},
	}
	retired := []string{`["a.b","c"]`, `["public","with \"quotes "]`}
	for _, row := range []struct {
		name, list string
		want       int
	}{
		{"exact quoted names", "[\"a.b\",\"c\"]\n[\"public\",\"with \\\"quotes \"]\n", 0},
		{"colliding display and trimmed name", "[\"a\",\"b.c\"]\n[\"public\",\"with \\\"quotes\"]\n", 1},
		{"ordinary list does not name quoted indexes", "public.unrelated\n", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			state := releaseState(t, "base", &row.list)
			got := runCommand(t, []string{"--previous-release-state", state}, set, retired)
			if got.code != row.want || got.stderr != "" {
				t.Errorf("release-order exited %d with stderr %q, want %d and no stderr", got.code, got.stderr, row.want)
			}
			if row.want == 0 && got.stdout != "release-order: against the previous release: 0 refused\n" {
				t.Errorf("the exact snapshot list gave %q", got.stdout)
			}
			if row.want != 0 && !strings.Contains(got.stdout, "release-order: against the previous release: 2 refused\n") {
				t.Errorf("the unrelated identities gave %q, want both retirements refused", got.stdout)
			}
		})
	}
}
