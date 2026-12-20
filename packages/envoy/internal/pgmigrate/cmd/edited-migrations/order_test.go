package main

import (
	"bytes"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
)

// newestLanded is the newest Dispatch migration of the order tests' base, the newest of
// legion-envoy-v40.30.0.
const newestLanded = "20261219115016_merge_window_code_owners.up.sql"

// dispatchDir is the directory of Dispatch's store in stores.
func dispatchDir(t *testing.T) string {
	t.Helper()
	for _, store := range stores {
		if store.name == "dispatch" {
			return store.dir
		}
	}
	t.Fatal("stores holds no dispatch store")
	return ""
}

// orderRepository makes a repository whose base commit holds one migration of each store and
// Dispatch's newestLanded, with no REGISTRY_MODE and no CI_COMPARISON_KIND in the environment, and
// answers its root and the base's commit.
func orderRepository(t *testing.T) (string, string) {
	t.Helper()
	fact(t, "", false)
	fixtureenv.Unset(t, "REGISTRY_MODE")
	files := storeFiles()
	files[path.Join(dispatchDir(t), newestLanded)] = "create table code_owners (id int);\n"
	root := repository(t, files)
	return root, gitIn(t, root, "rev-parse", "HEAD")
}

// gitIn runs git in root, as the fixture's author, and answers its trimmed output.
func gitIn(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=edited-migrations", "-c", "user.email=edited-migrations@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commitMigrations writes each of names into Dispatch's directory of root, each a migration of
// its own table, and commits them with subject, as one pull request's squash commit lands. It
// answers the commit.
func commitMigrations(t *testing.T, root, subject string, names ...string) string {
	t.Helper()
	for _, name := range names {
		file := filepath.Join(root, filepath.FromSlash(dispatchDir(t)), name)
		if err := os.WriteFile(file, []byte("-- "+name+"\nselect 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-q", "-m", subject)
	return gitIn(t, root, "rev-parse", "HEAD")
}

// runOrder runs the command with --base base and answers its exit status and output.
func runOrder(t *testing.T, base string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status := run([]string{"--base", base}, &stdout, &stderr)
	t.Logf("exit %d\nstdout:\n%s\nstderr:\n%s", status, stdout.String(), stderr.String())
	return status, stdout.String() + stderr.String()
}

// requireLines fails t unless output holds each of want.
func requireLines(t *testing.T, output string, want ...string) {
	t.Helper()
	for _, line := range want {
		if !strings.Contains(output, line) {
			t.Errorf("output lacks %q", line)
		}
	}
}

// renamedVersion reads the version the order refusal's rename gives name, a file of Dispatch's
// directory, and fails t unless the rename is there and the version is a timestamp above above.
func renamedVersion(t *testing.T, output, name string, above int) int {
	t.Helper()
	dir := dispatchDir(t)
	_, rest, _ := strings.Cut(name, "_")
	pattern := regexp.MustCompile(regexp.QuoteMeta("git mv "+path.Join(dir, name)+" "+dir+"/") + `(\d{14})` + regexp.QuoteMeta("_"+rest))
	match := pattern.FindStringSubmatch(output)
	if match == nil {
		t.Fatalf("output names no rename of %s to a fresh timestamp", name)
	}
	version, _ := strconv.Atoi(match[1])
	if version <= above {
		t.Errorf("the rename gives %s version %d, which does not sort above %d", name, version, above)
	}
	return version
}

// A pull request's change, the tree against its base, that adds a migration below the newest one
// the base holds is refused: the refusal names the added file and its version, the newest landed
// file and its version, and a git mv of the file and of its rollback script to a fresh
// timestamp. Running that git mv, as printed, from the repository's root makes the same change
// pass. The control adds a migration above the newest one, which passes.
func TestAMigrationAddedBelowTheNewestLandedOneIsRefusedWithItsRename(t *testing.T) {
	root, base := orderRepository(t)
	const late = "20261217175329_check_states_sha256_heads.up.sql"
	const lateDown = "20261217175329_check_states_sha256_heads.down.sql"
	commitMigrations(t, root, "feat: check states sha256 heads", late, lateDown)

	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a migration below %s: exit %d, want 1", newestLanded, status)
	}
	requireLines(t, output,
		"edited-migrations: dispatch: order: this change adds 1 migration; the newest migration landed before it is "+newestLanded+": 1 refused",
		"edited-migrations: dispatch: order: REFUSED "+late+": its version 20261217175329 does not sort above 20261219115016, the version of "+newestLanded+", the newest migration landed before this change",
		"edited-migrations: dispatch: order: to fix this change, give each migration it adds a fresh timestamp, keeping their order: ",
		"edited-migrations: NOT OK")
	version := renamedVersion(t, output, late, 20261219115016)
	if down := renamedVersion(t, output, lateDown, 20261219115016); down != version {
		t.Errorf("the rename gives the rollback script version %d and its migration %d", down, version)
	}

	rename := regexp.MustCompile(`to fix this change, give each migration it adds a fresh timestamp, keeping their order: (.*)\n`).FindStringSubmatch(output)
	if rename == nil {
		t.Fatal("output holds no rename to run")
	}
	cmd := exec.Command("sh", "-c", rename[1])
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the printed rename %q: %v: %s", rename[1], err, out)
	}
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("after the printed rename: exit %d, want 0", status)
	}

	root, base = orderRepository(t)
	const next = "20261220000000_next.up.sql"
	commitMigrations(t, root, "feat: next", next)
	status, output = runOrder(t, base)
	if status != 0 {
		t.Errorf("a migration above %s: exit %d, want 0", newestLanded, status)
	}
	requireLines(t, output,
		"edited-migrations: dispatch: order: this change adds 1 migration; the newest migration landed before it is "+newestLanded+": 0 refused",
		"edited-migrations: ok")
}

// In a merged range (REGISTRY_MODE=merged-range: a merge group, a dispatch of main, the merge
// bot's staging push), each first-parent entry is a pull request landing in that order, and each
// is held to the newest migration of the base and of the entries below it. Two entries that each
// add a migration above the base's newest, the second's below the first's, land out of order: the
// second entry is refused, naming the first entry's migration as the newest landed before it. The
// controls: the same two entries judged as one change (REGISTRY_MODE=head, a pull request's run)
// pass, since both sort above the base's newest, which is why the order is judged where the
// landing order is known; and the entries landing in the other order pass as a merged range.
func TestAMergedRangeRefusesAnEntryThatLandsBelowAnEarlierEntrysMigration(t *testing.T) {
	const first, second = "20261220000002_first.up.sql", "20261220000001_second.up.sql"
	root, base := orderRepository(t)
	commitMigrations(t, root, "feat: first", first)
	entry := commitMigrations(t, root, "feat: second", second)

	t.Setenv("REGISTRY_MODE", "merged-range")
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a merged range whose second entry lands below its first: exit %d, want 1", status)
	}
	change := "entry " + entry + " (feat: second)"
	requireLines(t, output,
		"edited-migrations: dispatch: order: "+change+" adds 1 migration; the newest migration landed before it is "+first+": 1 refused",
		"edited-migrations: dispatch: order: REFUSED "+second+": its version 20261220000001 does not sort above 20261220000002, the version of "+first+", the newest migration landed before "+change,
		"edited-migrations: NOT OK")
	if strings.Contains(output, "REFUSED "+first) {
		t.Errorf("the first entry, above the base's newest, is refused")
	}
	renamedVersion(t, output, second, 20261220000002)

	t.Setenv("REGISTRY_MODE", "head")
	if status, output := runOrder(t, base); status != 0 || !strings.Contains(output, "edited-migrations: dispatch: order: this change adds 2 migrations; the newest migration landed before it is "+newestLanded+": 0 refused") {
		t.Errorf("the same range as one change: exit %d; want 0, both migrations above %s", status, newestLanded)
	}

	root, base = orderRepository(t)
	commitMigrations(t, root, "feat: second", second)
	commitMigrations(t, root, "feat: first", first)
	t.Setenv("REGISTRY_MODE", "merged-range")
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("a merged range whose entries land in version order: exit %d, want 0", status)
	}
}

// A merged range with no entry, where HEAD is the base, is the one change: the working tree's
// edits against the base, as on any other run.
func TestAMergedRangeWithNoEntryJudgesTheWorkingTree(t *testing.T) {
	root, base := orderRepository(t)
	t.Setenv("REGISTRY_MODE", "merged-range")
	const late = "20261218000000_late.up.sql"
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(dispatchDir(t)), late), []byte("select 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a working tree that adds a migration below %s: exit %d, want 1", newestLanded, status)
	}
	requireLines(t, output, "edited-migrations: dispatch: order: REFUSED "+late+": its version 20261218000000 does not sort above 20261219115016")
}
