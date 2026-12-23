package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The indexes of fixtureSet's two marked builds, as the lists name them: releaseRepository's
// release lists the first as no longer owed, and no commit lists the second.
const listed, headOnly = "public.ib_listed", "public.ib_head_only"

// listingFirst is what each refusal says.
const listingFirst = "the listing ships in a release of its own first"

// fixtureSet is two tables, ib_l and ib_h, a marked build of ib_listed on ib_l and one of
// ib_head_only on ib_h, and after them each of later as a migration of its own.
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

// releaseRepository is a git repository of a test's own, made as edited-migrations' storeRepository
// is, with two commits: unlisted, which holds no store.NoLongerOwedIndexesFile, and then release,
// whose file lists listed. Its git takes no GIT_ variable of the process and names no configuration
// file, so neither the repository nor the settings of the machine the test runs on reach it.
type releaseRepository struct {
	root              string
	env               []string
	unlisted, release string
}

func newReleaseRepository(t *testing.T) *releaseRepository {
	t.Helper()
	r := &releaseRepository{root: t.TempDir(), env: []string{"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}}
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "GIT_") {
			r.env = append(r.env, variable)
		}
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := r.gitIn(r.root, append([]string{"-c", "user.name=ACME", "-c", "user.email=ci@example.com",
			"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, text string) {
		t.Helper()
		file := filepath.Join(r.root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("packages/envoy/README.md", "envoy\n")
	git("add", "-A")
	git("commit", "-q", "-m", "a release with no list")
	r.unlisted = git("rev-parse", "HEAD")
	write(store.NoLongerOwedIndexesFile, "# indexes this release no longer reads\n"+listed+"\n")
	git("add", "-A")
	git("commit", "-q", "-m", "a release that lists "+listed)
	r.release = git("rev-parse", "HEAD")
	return r
}

// git is the git run calls: it runs from packages/envoy, as go run of the command does, so a read
// that did not first find the repository's top level would find no list.
func (r *releaseRepository) git(args ...string) ([]byte, error) {
	return r.gitIn(filepath.Join(r.root, "packages", "envoy"), args...)
}

func (r *releaseRepository) gitIn(dir string, args ...string) ([]byte, error) {
	var stderr strings.Builder
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = r.env
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// outcome is what one run of the command gave.
type outcome struct {
	code           int
	stdout, stderr string
}

func runCommand(t *testing.T, args []string, set []pgmigrate.Migration, retired []string, git func(args ...string) ([]byte, error)) outcome {
	t.Helper()
	var stdout, stderr strings.Builder
	code := run(args, set, retired, git, &stdout, &stderr)
	t.Logf("release-order %q exited %d:\n%s%s", args, code, stdout.String(), stderr.String())
	return outcome{code, stdout.String(), stderr.String()}
}

// wantRefused fails t unless o exits 1, its count line against commit counts its REFUSED lines,
// each says that the listing ships first, and the indexes they name are exactly want.
func wantRefused(t *testing.T, o outcome, commit string, want ...string) {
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
	if count := fmt.Sprintf("release-order: against %s: %d refused\n", commit, len(refusals)); !strings.HasPrefix(o.stdout, count) {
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

// wantNotChecked fails t unless o exits 2 with each of words on stderr and no verdict on stdout:
// a list the command could not read is never judged as an empty one.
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
// lists the index as no longer owed: the command reads the list at the previous release's commit
// and refuses each change the list leaves out.
func TestTheReleaseOrderReadsThePreviousReleasesList(t *testing.T) {
	t.Parallel()
	r := newReleaseRepository(t)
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
			t.Parallel()
			set := fixtureSet(t, form.later...)
			t.Run("refuses the index the release does not list and passes the one it lists", func(t *testing.T) {
				t.Parallel()
				wantRefused(t, runCommand(t, []string{"--previous-release", r.release}, set, form.retired, r.git), r.release, headOnly)
			})
			t.Run("refuses both against a release with no list", func(t *testing.T) {
				t.Parallel()
				wantRefused(t, runCommand(t, []string{"--previous-release", r.unlisted}, set, form.retired, r.git), r.unlisted, listed, headOnly)
			})
		})
	}
	t.Run("passes a set that changes no marked build's index", func(t *testing.T) {
		t.Parallel()
		o := runCommand(t, []string{"--previous-release", r.unlisted}, fixtureSet(t), nil, r.git)
		if want := "release-order: against " + r.unlisted + ": 0 refused\n"; o.code != 0 || o.stdout != want || o.stderr != "" {
			t.Errorf("run exited %d with stdout %q and stderr %q; want 0 with stdout %q alone", o.code, o.stdout, o.stderr, want)
		}
	})
	t.Run("an empty or missing --previous-release names LEGION_PREVIOUS_RELEASE_SHA and reads nothing", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{{"--previous-release", ""}, {"--previous-release", " \n"}, {}} {
			var calls [][]string
			git := func(args ...string) ([]byte, error) {
				calls = append(calls, args)
				return r.git(args...)
			}
			wantNotChecked(t, runCommand(t, args, fixtureSet(t), nil, git), "LEGION_PREVIOUS_RELEASE_SHA")
			if len(calls) > 0 {
				t.Errorf("run %q called git %q; want no call", args, calls)
			}
		}
	})
	t.Run("a stray argument is a usage error", func(t *testing.T) {
		t.Parallel()
		wantNotChecked(t, runCommand(t, []string{"--previous-release", r.release, "extra"}, fixtureSet(t), nil, r.git), "usage: release-order --previous-release <commit>")
	})
	t.Run("a commit the repository lacks names it", func(t *testing.T) {
		t.Parallel()
		missing := strings.Repeat("ab", 20)
		wantNotChecked(t, runCommand(t, []string{"--previous-release", missing}, fixtureSet(t), nil, r.git), missing, "LEGION_PREVIOUS_RELEASE_SHA")
	})
	t.Run("a list git show cannot read names the commit and the file", func(t *testing.T) {
		t.Parallel()
		showFails := func(args ...string) ([]byte, error) {
			if slices.Contains(args, "show") {
				return nil, errors.New("git show: fatal: could not fetch the blob from the promisor remote")
			}
			return r.git(args...)
		}
		wantNotChecked(t, runCommand(t, []string{"--previous-release", r.release}, fixtureSet(t), nil, showFails), r.release, store.NoLongerOwedIndexesFile)
	})
}
