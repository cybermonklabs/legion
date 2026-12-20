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
// Dispatch's newestLanded, with no MIGRATIONS_LAND and no CI_COMPARISON_KIND in the environment, and
// answers its root and the base's commit.
func orderRepository(t *testing.T) (string, string) {
	t.Helper()
	fact(t, "", false)
	fixtureenv.Unset(t, "MIGRATIONS_LAND")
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

// In a merged range (MIGRATIONS_LAND=entries), each first-parent entry is a pull request landing
// in that order, and each is held to the newest migration of the base and of the entries below
// it. Two entries that each add a migration above the base's newest, the second's below the
// first's, land out of order: the second entry is refused, naming the first entry's migration as
// the newest landed before it. The controls: the same two entries judged as one change
// (MIGRATIONS_LAND=whole, a pull request's run) pass, since both sort above the base's newest,
// which is why the order is judged where the landing order is known; and the entries landing in
// the other order pass as a merged range.
func TestAMergedRangeRefusesAnEntryThatLandsBelowAnEarlierEntrysMigration(t *testing.T) {
	const first, second = "20261220000002_first.up.sql", "20261220000001_second.up.sql"
	root, base := orderRepository(t)
	commitMigrations(t, root, "feat: first", first)
	entry := commitMigrations(t, root, "feat: second", second)

	t.Setenv("MIGRATIONS_LAND", "entries")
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

	t.Setenv("MIGRATIONS_LAND", "whole")
	if status, output := runOrder(t, base); status != 0 || !strings.Contains(output, "edited-migrations: dispatch: order: this change adds 2 migrations; the newest migration landed before it is "+newestLanded+": 0 refused") {
		t.Errorf("the same range as one change: exit %d; want 0, both migrations above %s", status, newestLanded)
	}

	root, base = orderRepository(t)
	commitMigrations(t, root, "feat: second", second)
	commitMigrations(t, root, "feat: first", first)
	t.Setenv("MIGRATIONS_LAND", "entries")
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("a merged range whose entries land in version order: exit %d, want 0", status)
	}
}

// A migration an entry of a merged range deletes stays landed for the entries above it, since a
// database that ran it before that entry has still run it. Here the first entry reverts the base's
// newest migration, the second adds one below it, and the third lands the reverted one again: the
// range's tree holds the base's set and a migration below its newest, which a database at the base
// applies after that newest and a fresh one before it. The second entry is refused, naming the
// reverted migration, and the third adds none. The controls: the same range judged as one change
// is refused too; the second entry's migration above the reverted one passes; and a range that
// reverts and relands a migration below the newest passes, as no migration was added.
func TestAMergedRangeHoldsAnEntryToAMigrationAnEarlierEntryDeleted(t *testing.T) {
	revert := func(root, subject, name string) {
		t.Helper()
		gitIn(t, root, "rm", "-q", path.Join(dispatchDir(t), name))
		gitIn(t, root, "commit", "-q", "-m", subject)
	}
	reland := func(root, base, subject, name string) string {
		t.Helper()
		gitIn(t, root, "checkout", base, "--", path.Join(dispatchDir(t), name))
		gitIn(t, root, "commit", "-q", "-m", subject)
		return gitIn(t, root, "rev-parse", "HEAD")
	}
	const late = "20261218000000_late.up.sql"
	root, base := orderRepository(t)
	revert(root, "revert: merge window code owners", newestLanded)
	entry := commitMigrations(t, root, "feat: late", late)
	relanded := reland(root, base, "feat: merge window code owners again", newestLanded)

	t.Setenv("MIGRATIONS_LAND", "entries")
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a merged range whose second entry lands below the migration its first entry reverts: exit %d, want 1", status)
	}
	change := "entry " + entry + " (feat: late)"
	requireLines(t, output,
		"edited-migrations: dispatch: order: "+change+" adds 1 migration; the newest migration landed before it is "+newestLanded+": 1 refused",
		"edited-migrations: dispatch: order: REFUSED "+late+": its version 20261218000000 does not sort above 20261219115016, the version of "+newestLanded+", the newest migration landed before "+change,
		"edited-migrations: dispatch: order: entry "+relanded+" (feat: merge window code owners again) adds no migration",
		"edited-migrations: NOT OK")

	t.Setenv("MIGRATIONS_LAND", "whole")
	if status, output := runOrder(t, base); status != 1 || !strings.Contains(output, "edited-migrations: dispatch: order: REFUSED "+late) {
		t.Errorf("the same range as one change: exit %d; want 1, %s refused", status, late)
	}

	root, base = orderRepository(t)
	revert(root, "revert: merge window code owners", newestLanded)
	commitMigrations(t, root, "feat: next", "20261220000000_next.up.sql")
	reland(root, base, "feat: merge window code owners again", newestLanded)
	t.Setenv("MIGRATIONS_LAND", "entries")
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("a merged range whose second entry lands above the migration its first entry reverts: exit %d, want 0", status)
	}

	root, base = orderRepository(t)
	t.Setenv("MIGRATIONS_LAND", "entries")
	revert(root, "revert: init", "0001_init.up.sql")
	relanded = reland(root, base, "feat: init again", "0001_init.up.sql")
	status, output = runOrder(t, base)
	if status != 0 {
		t.Errorf("a merged range that reverts and relands 0001_init.up.sql: exit %d, want 0", status)
	}
	requireLines(t, output, "edited-migrations: dispatch: order: entry "+relanded+" (feat: init again) adds no migration")
}

// A merged range with no entry, where HEAD is the base, is the one change: the working tree's
// edits against the base, as on any other run.
func TestAMergedRangeWithNoEntryJudgesTheWorkingTree(t *testing.T) {
	root, base := orderRepository(t)
	t.Setenv("MIGRATIONS_LAND", "entries")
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

// The last entry of a merged range is judged with the working tree's edits, here in a range of one
// entry: a migration the tree adds below the newest landed one, beside the entry's own above it, is
// refused as the entry's. The control: the entry alone, with a clean tree, passes.
func TestAMergedRangeJudgesItsLastEntryWithTheWorkingTree(t *testing.T) {
	root, base := orderRepository(t)
	t.Setenv("MIGRATIONS_LAND", "entries")
	const next, late = "20261220000000_next.up.sql", "20261218000000_late.up.sql"
	entry := commitMigrations(t, root, "feat: next", next)
	if status, output := runOrder(t, base); status != 0 || !strings.Contains(output, "edited-migrations: dispatch: order: entry "+entry+" (feat: next) adds 1 migration") {
		t.Errorf("a merged range of one entry above %s: exit %d; want 0, the entry adding 1 migration", newestLanded, status)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(dispatchDir(t)), late), []byte("select 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a working tree that adds a migration below %s to the range's one entry: exit %d, want 1", newestLanded, status)
	}
	change := "entry " + entry + " (feat: next)"
	requireLines(t, output,
		"edited-migrations: dispatch: order: "+change+" adds 2 migrations; the newest migration landed before it is "+newestLanded+": 1 refused",
		"edited-migrations: dispatch: order: REFUSED "+late+": its version 20261218000000 does not sort above 20261219115016, the version of "+newestLanded+", the newest migration landed before "+change)
}

// A train lands its members one by one in the order its force-march/ branch merges them, and its
// run passes MIGRATIONS_LAND=entries with main's tip as the base. The batch here forks from an
// older main, merges pr-a, merges main's tip (which landed a migration of its own meanwhile), then
// merges pr-b; pr-a and pr-b each add a migration above main's newest, pr-b's below pr-a's. pr-b's
// entry is refused, naming pr-a's migration; main's own migration, landed at the base, is no
// entry's, so the merge of main adds none. The controls: the same batch judged as one change
// (MIGRATIONS_LAND=whole) passes, since both sort above main's newest, and a batch that merges the
// two in version order passes as entries.
func TestATrainRefusesAMemberThatLandsBelowAnEarlierMembersMigration(t *testing.T) {
	const first, second, mainNewer = "20261220000002_first.up.sql", "20261220000001_second.up.sql", "20261219120000_main_newer.up.sql"
	batch := func(order ...string) (string, string, string) {
		root, fork := orderRepository(t)
		for _, member := range []struct{ branch, name string }{{"pr-a", first}, {"pr-b", second}} {
			gitIn(t, root, "checkout", "-q", "-b", member.branch, fork)
			commitMigrations(t, root, "feat: "+member.branch, member.name)
		}
		gitIn(t, root, "checkout", "-q", "main")
		tip := commitMigrations(t, root, "feat: main newer", mainNewer)
		gitIn(t, root, "checkout", "-q", "-b", "force-march/train-1", fork)
		gitIn(t, root, "merge", "-q", "--no-ff", "-m", "Merge "+order[0], order[0])
		gitIn(t, root, "merge", "-q", "--no-ff", "-m", "Merge main into the batch", "main")
		gitIn(t, root, "merge", "-q", "--no-ff", "-m", "Merge "+order[1], order[1])
		return root, tip, gitIn(t, root, "rev-parse", "HEAD")
	}

	_, tip, last := batch("pr-a", "pr-b")
	t.Setenv("MIGRATIONS_LAND", "entries")
	status, output := runOrder(t, tip)
	if status != 1 {
		t.Errorf("a train whose second member lands below its first: exit %d, want 1", status)
	}
	change := "entry " + last + " (Merge pr-b)"
	requireLines(t, output,
		"edited-migrations: dispatch: order: REFUSED "+second+": its version 20261220000001 does not sort above 20261220000002, the version of "+first+", the newest migration landed before "+change,
		" (Merge main into the batch) adds no migration",
		"edited-migrations: NOT OK")
	for _, landed := range []string{first, mainNewer} {
		if strings.Contains(output, "REFUSED "+landed) {
			t.Errorf("%s is refused, though it lands above everything before it", landed)
		}
	}
	t.Setenv("MIGRATIONS_LAND", "whole")
	if status, _ := runOrder(t, tip); status != 0 {
		t.Errorf("the same train as one change: exit %d; want 0, both migrations above %s", status, mainNewer)
	}

	_, tip, _ = batch("pr-b", "pr-a")
	t.Setenv("MIGRATIONS_LAND", "entries")
	if status, _ := runOrder(t, tip); status != 0 {
		t.Errorf("a train whose members land in version order: exit %d, want 0", status)
	}
}

// A train can merge its members in one octopus merge, whose parents do not record the order the
// train lands them in, so two members that add migrations can land out of order with no entry
// between them to judge. Such an entry is refused, naming each member that adds migrations, even
// when every migration sorts above main's newest. The control: an octopus whose second member adds
// no migration passes, since one member's migrations land in their own order.
func TestATrainOctopusRefusesSeveralMembersThatAddMigrations(t *testing.T) {
	const first, second = "20261220000002_first.up.sql", "20261220000001_second.up.sql"
	octopus := func(secondAddsAMigration bool) (string, string) {
		root, base := orderRepository(t)
		gitIn(t, root, "checkout", "-q", "-b", "pr-a", base)
		commitMigrations(t, root, "feat: pr-a", first)
		gitIn(t, root, "checkout", "-q", "-b", "pr-b", base)
		if secondAddsAMigration {
			commitMigrations(t, root, "feat: pr-b", second)
		} else {
			if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("pr-b\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, root, "add", "-A")
			gitIn(t, root, "commit", "-q", "-m", "docs: pr-b")
		}
		gitIn(t, root, "checkout", "-q", "-b", "force-march/b1", base)
		gitIn(t, root, "merge", "-q", "--no-ff", "-m", "Train batch", "pr-a", "pr-b")
		return base, gitIn(t, root, "rev-parse", "HEAD")
	}

	base, batch := octopus(true)
	t.Setenv("MIGRATIONS_LAND", "entries")
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("an octopus whose two members add migrations: exit %d, want 1", status)
	}
	requireLines(t, output,
		"edited-migrations: dispatch: order: REFUSED entry "+batch+" (Train batch) merges several members in one commit, and 2 of them add migrations: ",
		"("+first+")", "("+second+")",
		"merge one member per merge, in the order they land",
		"edited-migrations: NOT OK")
	if strings.Contains(output, "REFUSED "+first) || strings.Contains(output, "REFUSED "+second) {
		t.Errorf("a migration above main's newest is refused as below it")
	}

	base, _ = octopus(false)
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("an octopus whose one member adds migrations: exit %d, want 0", status)
	}
}

// A train can build its members on an older main and merge live main once on top, then land each
// member on live main. Its run names live main, the main it merged, as the migration-base, so a
// member is judged against live main's newest migration, which the chain merges only after the
// member: a member whose migration sorts above the older main's newest but below live main's is
// refused, naming live main's migration, and the merge of main adds none. The control: a member
// above live main's newest passes.
func TestATrainOnAnOlderMainIsJudgedAgainstTheMainItMerges(t *testing.T) {
	const live = "20261219115016_merge_window_code_owners.up.sql"
	batch := func(member string) (string, string) {
		fact(t, "", false)
		fixtureenv.Unset(t, "MIGRATIONS_LAND")
		files := storeFiles()
		files[path.Join(dispatchDir(t), "20261218000000_older_newest.up.sql")] = "select 1;\n"
		root := repository(t, files)
		older := gitIn(t, root, "rev-parse", "HEAD")
		liveMain := commitMigrations(t, root, "feat: merge window code owners", live)
		gitIn(t, root, "checkout", "-q", "-b", "pr-a", older)
		commitMigrations(t, root, "feat: pr-a", member)
		gitIn(t, root, "checkout", "-q", "-b", "force-march/train4", older)
		gitIn(t, root, "merge", "-q", "--no-ff", "-m", "Merge pr-a", "pr-a")
		entry := gitIn(t, root, "rev-parse", "HEAD")
		gitIn(t, root, "merge", "-q", "--no-ff", "-m", "Merge live main", liveMain)
		return liveMain, entry
	}

	const below = "20261219100000_member.up.sql"
	base, entry := batch(below)
	t.Setenv("MIGRATIONS_LAND", "entries")
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a member below the merged main's newest: exit %d, want 1", status)
	}
	requireLines(t, output,
		"edited-migrations: dispatch: order: REFUSED "+below+": its version 20261219100000 does not sort above 20261219115016, the version of "+live+", the newest migration landed before entry "+entry+" (Merge pr-a)",
		" (Merge live main) adds no migration",
		"edited-migrations: NOT OK")

	base, _ = batch("20261220000000_member.up.sql")
	t.Setenv("MIGRATIONS_LAND", "entries")
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("a member above the merged main's newest: exit %d, want 0", status)
	}
}

// A MIGRATIONS_LAND the command does not know stops it before it judges anything, so a misspelt
// mode cannot pass a train as one change.
func TestAnUnknownLandingModeStopsTheCheck(t *testing.T) {
	_, base := orderRepository(t)
	t.Setenv("MIGRATIONS_LAND", "merged-range")
	status, output := runOrder(t, base)
	if status != 2 || !strings.Contains(output, `edited-migrations: MIGRATIONS_LAND is "merged-range"`) {
		t.Errorf("MIGRATIONS_LAND=merged-range: exit %d; want 2, naming the value", status)
	}
}

// Two entries of one merged range that each add a migration below main's newest are both refused,
// and the second refusal offers a version above the first's, so the authors who each run their
// printed rename land a range that passes: the same two entries, each with its renamed migration,
// exit 0. Offering both one version would make that range stop on two files of one version.
func TestTwoRefusalsOfOneRangeOfferVersionsThatPassOnceBothRename(t *testing.T) {
	const a, b = "20261218000001_a.up.sql", "20261218000002_b.up.sql"
	root, base := orderRepository(t)
	commitMigrations(t, root, "feat: a", a)
	commitMigrations(t, root, "feat: b", b)
	t.Setenv("MIGRATIONS_LAND", "entries")
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("two entries below %s: exit %d, want 1", newestLanded, status)
	}
	va := renamedVersion(t, output, a, 20261219115016)
	vb := renamedVersion(t, output, b, va)

	_, restA, _ := strings.Cut(a, "_")
	_, restB, _ := strings.Cut(b, "_")
	root, base = orderRepository(t)
	commitMigrations(t, root, "feat: a", strconv.Itoa(va)+"_"+restA)
	commitMigrations(t, root, "feat: b", strconv.Itoa(vb)+"_"+restB)
	t.Setenv("MIGRATIONS_LAND", "entries")
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("the range after both printed renames: exit %d, want 0", status)
	}
}

// brokerDir is the directory of the broker's store in stores.
func brokerDir(t *testing.T) string {
	t.Helper()
	for _, store := range stores {
		if store.name == "broker" {
			return store.dir
		}
	}
	t.Fatal("stores holds no broker store")
	return ""
}

// commitBroker writes name into the broker's directory of root and commits it with subject.
func commitBroker(t *testing.T, root, subject, name string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(brokerDir(t)), name)
	if err := os.WriteFile(file, []byte("-- "+name+"\nselect 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", "-A")
	gitIn(t, root, "commit", "-q", "-m", subject)
}

// brokerRepository is orderRepository whose base's broker set holds 0001 and 0003, a numbered set
// with a gap, so a change can add a number below its newest.
func brokerRepository(t *testing.T) (string, string) {
	t.Helper()
	root, _ := orderRepository(t)
	commitBroker(t, root, "feat: broker 0003", "0003_third.up.sql")
	return root, gitIn(t, root, "rev-parse", "HEAD")
}

// A refused entry lands again only after the rest of its range, so its rename offers versions
// above every version a later entry of the range adds. In the broker's numbered set, whose base
// holds 0001 and 0003, entry x adds 0002, below 0003, and entry y then adds 0004: x's rename gives
// 0005, not 0004, which y takes. Once y lands and then the renamed x, the range passes, where 0004
// would leave two files of one version.
func TestARefusalOffersVersionsAboveALaterEntryOfItsRange(t *testing.T) {
	dir := brokerDir(t)
	const x, y = "0002_x.up.sql", "0004_y.up.sql"

	root, base := brokerRepository(t)
	commitBroker(t, root, "feat: x", x)
	commitBroker(t, root, "feat: y", y)
	t.Setenv("MIGRATIONS_LAND", "entries")
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a range whose first entry adds 0002 below 0003: exit %d, want 1", status)
	}
	if strings.Contains(output, "REFUSED "+y) {
		t.Errorf("%s, above every version landed before it, is refused", y)
	}
	rename := regexp.MustCompile(regexp.QuoteMeta("git mv "+path.Join(dir, x)+" "+dir+"/") + `(\d{4})_x\.up\.sql`).FindStringSubmatch(output)
	if rename == nil {
		t.Fatalf("output names no rename of %s", x)
	}
	if rename[1] != "0005" {
		t.Errorf("the rename gives %s number %s, want 0005, above 0004, which a later entry of its range adds", x, rename[1])
	}

	root, base = brokerRepository(t)
	commitBroker(t, root, "feat: y", y)
	commitBroker(t, root, "feat: x", rename[1]+"_x.up.sql")
	t.Setenv("MIGRATIONS_LAND", "entries")
	if status, _ := runOrder(t, base); status != 0 {
		t.Errorf("y, then x under its printed number: exit %d, want 0", status)
	}
}

// The printed rename runs as printed even where one added file's new name is another added file's
// present name: a change adds broker 0002_fix, below 0003, and 0004_fix, and the rename gives them
// 0004 and 0005, so 0004_fix must move first. Running the printed command from the repository's
// root succeeds, and the same change then passes.
func TestTheRenameMovesAFileOutOfTheWayFirst(t *testing.T) {
	dir := brokerDir(t)
	root, base := brokerRepository(t)
	commitBroker(t, root, "feat: two fixes", "0002_fix.up.sql")
	commitBroker(t, root, "feat: two fixes, second", "0004_fix.up.sql")
	status, output := runOrder(t, base)
	if status != 1 {
		t.Errorf("a change that adds 0002 below 0003: exit %d, want 1", status)
	}
	want := "git mv " + path.Join(dir, "0004_fix.up.sql") + " " + path.Join(dir, "0005_fix.up.sql") +
		" && git mv " + path.Join(dir, "0002_fix.up.sql") + " " + path.Join(dir, "0004_fix.up.sql")
	if !strings.Contains(output, want) {
		t.Errorf("output lacks the rename %q", want)
	}
	rename := regexp.MustCompile(`keeping their order: (.*)\n`).FindStringSubmatch(output)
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
}
