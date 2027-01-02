package conflicts_test

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const (
	numbersDir     = "db/migrations"
	numbersPattern = `^\d{14}_`
)

var migrationNumbers = &conflicts.StageNumbers{Dir: numbersDir, Pattern: numbersPattern}

func numbersWorker(t *testing.T) (*mergewindowtest.Origin, string, *conflicts.Client) {
	t.Helper()
	o := mergewindowtest.NewOrigin(t)
	server := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(server.Close)
	return o, o.Clone(t), conflicts.NewClient(server.URL, server.Client())
}

func stageNumbers(t *testing.T, client *conflicts.Client, base string, numbers *conflicts.StageNumbers, heads ...string) conflicts.StageAnswer {
	t.Helper()
	req := conflicts.StageRequest{Repo: "o/r", Base: base, Numbers: numbers}
	for i, head := range heads {
		req.Members = append(req.Members, conflicts.StageMember{Number: i + 1, Head: head})
	}
	answer, err := client.Stage(t.Context(), req)
	if err != nil {
		t.Fatalf("stage %v on %s: %v", heads, base, err)
	}
	return answer
}

// TestStageNumbersRefusesANumberTheTrunkGainedAfterTheTest is the landing's case: a member was
// tested on a trunk without the number, the trunk then gained a migration of that number under
// another name, and git still merges the member cleanly, since the two files have different paths.
func TestStageNumbersRefusesANumberTheTrunkGainedAfterTheTest(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	head := o.Commit(t, work, main, "the member adds a migration", map[string]string{
		numbersDir + "/20270102020000_member.up.sql":   "create table member();\n",
		numbersDir + "/20270102020000_member.down.sql": "drop table member;\n",
	})
	tested := stageNumbers(t, client, main, migrationNumbers, head)
	if tested.Conflict != nil || tested.SHA == "" || tested.Numbers == nil || tested.Numbers.Compared != 1 || tested.Numbers.Clash != nil {
		t.Fatalf("on the trunk it was tested on, the member = %+v (numbers %+v); want a commit, one member compared and no clash", tested, tested.Numbers)
	}
	trunk := o.Commit(t, work, main, "the trunk gains the same number under another name", map[string]string{
		numbersDir + "/20270102020000_trunk.up.sql": "create table trunk();\n",
	})
	unchecked := stageNumbers(t, client, trunk, nil, head)
	if unchecked.Conflict != nil || unchecked.SHA == "" || unchecked.Numbers != nil {
		t.Fatalf("without numbers, git's merge of the member onto the new trunk = %+v; want the clean merge and no comparison", unchecked)
	}
	got := stageNumbers(t, client, trunk, migrationNumbers, head)
	want := conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102020000_member.down.sql", Held: numbersDir + "/20270102020000_trunk.up.sql", Value: "20270102020000_"}
	if got.Conflict != nil || got.SHA != "" || len(got.Commits) != 0 || got.Numbers == nil || got.Numbers.Clash == nil ||
		*got.Numbers.Clash != want || got.Numbers.Compared != 0 {
		t.Fatalf("on the new trunk, the member = %+v (numbers %+v); want no commit and the clash %+v", got, got.Numbers, want)
	}
}

// TestStageNumbersComparesEachMemberWithTheMembersBeforeIt: the second member of one request is
// compared with the trunk and the first member, as a landing's later member is compared with the
// members that merged before it.
func TestStageNumbersComparesEachMemberWithTheMembersBeforeIt(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	first := o.Commit(t, work, main, "the first member", map[string]string{numbersDir + "/20270102020000_first.up.sql": "first\n"})
	second := o.Commit(t, work, main, "the second member", map[string]string{numbersDir + "/20270102020000_second.up.sql": "second\n"})
	got := stageNumbers(t, client, main, migrationNumbers, first, second)
	want := conflicts.NumberClash{Number: 2, Added: numbersDir + "/20270102020000_second.up.sql", Held: numbersDir + "/20270102020000_first.up.sql", HeldBy: 1, Value: "20270102020000_"}
	if got.Numbers == nil || got.Numbers.Clash == nil || *got.Numbers.Clash != want || got.Numbers.Compared != 1 || got.SHA != "" {
		t.Fatalf("two members of one number = %+v (numbers %+v); want the first compared and the clash %+v", got, got.Numbers, want)
	}
	alone := stageNumbers(t, client, main, migrationNumbers, second)
	if alone.Numbers == nil || alone.Numbers.Clash != nil || alone.Numbers.Compared != 1 || alone.SHA == "" {
		t.Fatalf("the second member alone = %+v (numbers %+v); want it compared, with no clash", alone, alone.Numbers)
	}
}

// TestStageNumbersTakesOnlyANumberedFileOfTheDirectoryUnderAnotherName holds the comparison to
// files directly under the directory that the pattern numbers. A trunk file of the number counts
// also where the member deletes it: a database that applied that number skips the new file.
func TestStageNumbersTakesOnlyANumberedFileOfTheDirectoryUnderAnotherName(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	trunk := o.Commit(t, work, main, "the trunk's migration", map[string]string{
		numbersDir + "/20270102020000_trunk.up.sql": "create table trunk();\n",
		"db/other/20270102030000_other.sql":         "other\n",
	})
	for _, row := range []struct {
		name  string
		files map[string]string
	}{
		{"the down file of the trunk's own migration", map[string]string{numbersDir + "/20270102020000_trunk.down.sql": "drop table trunk;\n"}},
		{"another number", map[string]string{numbersDir + "/20270102020001_member.up.sql": "member\n"}},
		{"the same number outside the directory", map[string]string{"db/other/20270102020000_member.sql": "member\n"}},
		{"the same number in a directory below it", map[string]string{numbersDir + "/archive/20270102020000_member.sql": "member\n"}},
		{"the same number in a directory whose name starts with its name", map[string]string{numbersDir + "2/20270102020000_member.sql": "member\n"}},
		{"a name the pattern does not number", map[string]string{numbersDir + "/README_20270102020000_member.md": "member\n"}},
		{"a number another directory holds", map[string]string{numbersDir + "/20270102030000_member.up.sql": "member\n"}},
		{"no file in the directory", map[string]string{"src/member.go": "package member\n"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			head := o.Commit(t, work, main, row.name, row.files)
			got := stageNumbers(t, client, trunk, migrationNumbers, head)
			if got.Conflict != nil || got.SHA == "" || got.Numbers == nil || got.Numbers.Clash != nil || got.Numbers.Compared != 1 {
				t.Fatalf("%s = %+v (numbers %+v); want a commit, one member compared and no clash", row.name, got, got.Numbers)
			}
		})
	}
	t.Run("a new name for the trunk's number, in place of the trunk's file", func(t *testing.T) {
		head := renamedOnTrunk(t, o, work, trunk, numbersDir+"/20270102020000_trunk.up.sql", numbersDir+"/20270102020000_renamed.up.sql")
		got := stageNumbers(t, client, trunk, migrationNumbers, head)
		want := conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102020000_renamed.up.sql", Held: numbersDir + "/20270102020000_trunk.up.sql", Value: "20270102020000_"}
		if got.Conflict != nil || got.SHA != "" || got.Numbers == nil || got.Numbers.Clash == nil || *got.Numbers.Clash != want {
			t.Fatalf("a rename of the trunk's migration = %+v (numbers %+v); want the clash %+v, since a database that applied the number skips the new name", got, got.Numbers, want)
		}
	})
}

func renamedOnTrunk(t *testing.T, o *mergewindowtest.Origin, work, trunk, from, to string) string {
	t.Helper()
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}
	o.GitWithEnv(t, work, index, "read-tree", trunk)
	blob := o.GitWithEnv(t, work, index, "rev-parse", trunk+":"+from)
	o.GitWithEnv(t, work, index, "update-index", "--force-remove", "--", from)
	o.GitWithEnv(t, work, index, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+to)
	tree := o.GitWithEnv(t, work, index, "write-tree")
	commit := o.Git(t, work, "commit-tree", "-p", trunk, "-m", "rename the trunk's migration", tree)
	o.Push(t, work, commit)
	return commit
}

func TestStageNumbersRefusesADirectoryOrPatternItCannotRead(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	head := o.Commit(t, work, main, "a member", map[string]string{numbersDir + "/20270102020000_member.up.sql": "member\n"})
	if valid := stageNumbers(t, client, main, migrationNumbers, head); valid.Numbers == nil || valid.Numbers.Compared != 1 {
		t.Fatalf("with a valid rule the member = %+v (numbers %+v); want it compared", valid, valid.Numbers)
	}
	for _, numbers := range []conflicts.StageNumbers{
		{Dir: "", Pattern: numbersPattern},
		{Dir: ".", Pattern: numbersPattern},
		{Dir: "/" + numbersDir, Pattern: numbersPattern},
		{Dir: numbersDir + "/", Pattern: numbersPattern},
		{Dir: "db//migrations", Pattern: numbersPattern},
		{Dir: "db/../migrations", Pattern: numbersPattern},
		{Dir: "../migrations", Pattern: numbersPattern},
		{Dir: numbersDir, Pattern: ""},
		{Dir: numbersDir, Pattern: `(\d{14}`},
		{Dir: numbersDir, Pattern: `\d*`},
	} {
		req := conflicts.StageRequest{Repo: "o/r", Base: main, Members: []conflicts.StageMember{{Number: 1, Head: head}}, Numbers: &numbers}
		got, err := client.Stage(t.Context(), req)
		if err == nil || !strings.Contains(err.Error(), "400") || !strings.Contains(err.Error(), "the directory") && !strings.Contains(err.Error(), "the number pattern") {
			t.Errorf("numbers %+v answered %+v, %v; want a 400 refusal that names the directory or the pattern", numbers, got, err)
		}
	}
}

// TestStageNumbersGivesAFileWhoseFirstMatchIsEmptyNoNumber: a pattern that matches no empty name
// can still match an empty text inside a name, as `\b\d*` does at the start of readme.md. Such a
// file has no number, so it clashes with no other file that has none.
func TestStageNumbersGivesAFileWhoseFirstMatchIsEmptyNoNumber(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	trunk := o.Commit(t, work, main, "the trunk's notes", map[string]string{numbersDir + "/notes.md": "notes\n"})
	head := o.Commit(t, work, main, "the member's readme", map[string]string{numbersDir + "/readme.md": "readme\n"})
	got := stageNumbers(t, client, trunk, &conflicts.StageNumbers{Dir: numbersDir, Pattern: `\b\d*`}, head)
	if got.Conflict != nil || got.SHA == "" || got.Numbers == nil || got.Numbers.Clash != nil || got.Numbers.Compared != 1 {
		t.Fatalf("two unnumbered files = %+v (numbers %+v); want a commit, one member compared and no clash", got, got.Numbers)
	}
}

// TestStageNumbersChecksAMigrationThatReplacesASubmodule: a member puts a migration file where the
// trunk has a submodule of that path. Git lists the file as a change of type, not an addition, and
// the comparison still takes it as a file the member adds.
func TestStageNumbersChecksAMigrationThatReplacesASubmodule(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	const held = numbersDir + "/20270102020000_held.sql"
	const added = numbersDir + "/20270102020000_added.sql"
	trunk := o.Commit(t, work, main, "add the held migration", map[string]string{held: "held\n"})
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}
	o.GitWithEnv(t, work, index, "read-tree", trunk)
	o.GitWithEnv(t, work, index, "update-index", "--add", "--cacheinfo", "160000,"+main+","+added)
	tree := o.GitWithEnv(t, work, index, "write-tree")
	tip := o.Git(t, work, "commit-tree", "-p", trunk, "-m", "add the submodule", tree)
	o.Push(t, work, tip)
	head := o.Commit(t, work, tip, "replace the submodule with a migration", map[string]string{added: "new\n"})

	got := stageNumbers(t, client, tip, migrationNumbers, head)
	want := conflicts.NumberClash{Number: 1, Added: added, Held: held, Value: "20270102020000_"}
	if got.Conflict != nil || got.Numbers == nil || got.Numbers.Clash == nil || *got.Numbers.Clash != want || got.SHA != "" {
		t.Fatalf("replacing the submodule gave %+v (numbers %+v); want the clash %+v", got, got.Numbers, want)
	}
}

// TestStageNumbersTellsOneMigrationFromAnother: two files of one number are one migration only
// where they are the ".up" and ".down" files of one name and extension, or of one name with no
// other extension. Two dotted names that differ before those parts, a second forward file and an
// up file of another extension are other migrations, and one member that adds two migrations of
// one number clashes with itself.
func TestStageNumbersTellsOneMigrationFromAnother(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	trunk := o.Commit(t, work, main, "the trunk's dotted migration", map[string]string{
		numbersDir + "/20270102020000_task.v1.up.sql":   "v1\n",
		numbersDir + "/20270102020000_task.v1.down.sql": "v1\n",
	})
	for _, row := range []struct {
		name  string
		files map[string]string
		want  *conflicts.NumberClash
	}{
		{"a second forward file of the trunk's dotted migration", map[string]string{numbersDir + "/20270102020000_task.v1.sql": "v1\n"},
			&conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102020000_task.v1.sql", Held: numbersDir + "/20270102020000_task.v1.down.sql", Value: "20270102020000_"}},
		{"an up file of another extension", map[string]string{numbersDir + "/20270102020000_task.v1.up.go": "package v1\n"},
			&conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102020000_task.v1.up.go", Held: numbersDir + "/20270102020000_task.v1.down.sql", Value: "20270102020000_"}},
		{"a second dotted name of the trunk's number", map[string]string{numbersDir + "/20270102020000_task.v2.up.sql": "v2\n"},
			&conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102020000_task.v2.up.sql", Held: numbersDir + "/20270102020000_task.v1.down.sql", Value: "20270102020000_"}},
		{"two migrations of one new number", map[string]string{
			numbersDir + "/20270102030000_a.up.sql": "a\n",
			numbersDir + "/20270102030000_b.up.sql": "b\n",
		}, &conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102030000_b.up.sql", Held: numbersDir + "/20270102030000_a.up.sql", HeldBy: 1, Value: "20270102030000_"}},
		{"the up and down files of a new migration with no other extension", map[string]string{
			numbersDir + "/20270102040000_plain.up":   "up\n",
			numbersDir + "/20270102040000_plain.down": "down\n",
		}, nil},
		{"an up file with no other extension and a down file with one", map[string]string{
			numbersDir + "/20270102040000_plain.up":       "up\n",
			numbersDir + "/20270102040000_plain.down.sql": "down\n",
		}, &conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102040000_plain.up", Held: numbersDir + "/20270102040000_plain.down.sql", HeldBy: 1, Value: "20270102040000_"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			head := o.Commit(t, work, main, row.name, row.files)
			got := stageNumbers(t, client, trunk, migrationNumbers, head)
			if got.Conflict != nil || got.Numbers == nil {
				t.Fatalf("%s = %+v; want a comparison", row.name, got)
			}
			if row.want == nil {
				if got.Numbers.Clash != nil || got.Numbers.Compared != 1 || got.SHA == "" {
					t.Fatalf("%s = %+v (numbers %+v); want a commit, one member compared and no clash", row.name, got, got.Numbers)
				}
				return
			}
			if got.Numbers.Clash == nil || *got.Numbers.Clash != *row.want || got.Numbers.Compared != 0 || got.SHA != "" {
				t.Fatalf("%s = %+v (numbers %+v); want no commit and the clash %+v", row.name, got, got.Numbers, *row.want)
			}
		})
	}
}

// TestStageNumbersTakesTheCallersDirectoryAndPattern: the worker names no directory or pattern of
// its own. With another repository's values, a Flyway-style V7__ under schema/changes, it compares
// those files and leaves the files under db/migrations alone, a V8__ clash there included.
func TestStageNumbersTakesTheCallersDirectoryAndPattern(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	trunk := o.Commit(t, work, main, "the trunk's schema change", map[string]string{
		"schema/changes/V7__users.sql":         "users\n",
		numbersDir + "/20270102020000_one.sql": "one\n",
		numbersDir + "/V8__users.sql":          "users\n",
	})
	head := o.Commit(t, work, main, "the member's schema change", map[string]string{
		"schema/changes/V7__orders.sql":        "orders\n",
		numbersDir + "/20270102020000_two.sql": "two\n",
		numbersDir + "/V8__orders.sql":         "orders\n",
	})
	flyway := &conflicts.StageNumbers{Dir: "schema/changes", Pattern: `^V\d+__`}
	got := stageNumbers(t, client, trunk, flyway, head)
	want := conflicts.NumberClash{Number: 1, Added: "schema/changes/V7__orders.sql", Held: "schema/changes/V7__users.sql", Value: "V7__"}
	if got.Numbers == nil || got.Numbers.Clash == nil || *got.Numbers.Clash != want || got.SHA != "" {
		t.Fatalf("with schema/changes and ^V\\d+__, the member = %+v (numbers %+v); want the clash %+v", got, got.Numbers, want)
	}
	other := stageNumbers(t, client, trunk, &conflicts.StageNumbers{Dir: "schema/changes", Pattern: `^V\d+__users`}, head)
	if other.Numbers == nil || other.Numbers.Clash != nil || other.Numbers.Compared != 1 || other.SHA == "" {
		t.Fatalf("with a pattern that numbers no file the member adds, the member = %+v (numbers %+v); want it compared, with no clash", other, other.Numbers)
	}
}

// TestStageNumbersRefusesARenameOntoANumberTheTrunkHolds: a member that renames a migration to a
// number another file of the trunk still holds adds that name, and it clashes.
func TestStageNumbersRefusesARenameOntoANumberTheTrunkHolds(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	main := o.SHA("main")
	trunk := o.Commit(t, work, main, "two migrations", map[string]string{
		numbersDir + "/20270102020000_one.up.sql": "one\n",
		numbersDir + "/20270102030000_two.up.sql": "two\n",
	})
	head := renamedOnTrunk(t, o, work, trunk, numbersDir+"/20270102030000_two.up.sql", numbersDir+"/20270102020000_two.up.sql")
	got := stageNumbers(t, client, trunk, migrationNumbers, head)
	want := conflicts.NumberClash{Number: 1, Added: numbersDir + "/20270102020000_two.up.sql", Held: numbersDir + "/20270102020000_one.up.sql", Value: "20270102020000_"}
	if got.Numbers == nil || got.Numbers.Clash == nil || *got.Numbers.Clash != want || got.SHA != "" {
		t.Fatalf("a rename onto the trunk's number = %+v (numbers %+v); want the clash %+v", got, got.Numbers, want)
	}
}

// TestStageNumbersComparesAStackLayerOnTheLayerBelowIt: the upper layer of a stack is built on the
// lower one, and both change one line. Git merges the upper layer onto the trunk and the lower
// layer's squash only from the lower layer's head (Below); from the trunk it conflicts. So the
// comparison takes Below, and finds the upper layer's number in the file the lower layer added.
func TestStageNumbersComparesAStackLayerOnTheLayerBelowIt(t *testing.T) {
	t.Parallel()
	o, work, client := numbersWorker(t)
	trunk := o.Commit(t, work, o.SHA("main"), "the shared line", map[string]string{"shared.txt": "A\n"})
	lower := o.Commit(t, work, trunk, "the lower layer", map[string]string{"shared.txt": "B\n", numbersDir + "/20270102020000_one.up.sql": "one\n"})
	upper := o.Commit(t, work, lower, "the upper layer", map[string]string{"shared.txt": "C\n", numbersDir + "/20270102020000_two.up.sql": "two\n"})
	stage := func(below string) conflicts.StageAnswer {
		t.Helper()
		answer, err := client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Base: trunk, Numbers: migrationNumbers,
			Members: []conflicts.StageMember{{Number: 1, Head: lower}, {Number: 2, Head: upper, Below: below}}})
		if err != nil {
			t.Fatalf("stage the stack with below %q: %v", below, err)
		}
		return answer
	}
	if got := stage(""); got.Conflict == nil || got.Conflict.Number != 2 {
		t.Fatalf("the stack without Below = %+v; want git's conflict on #2, which the comparison must not hide", got)
	}
	got := stage(lower)
	want := conflicts.NumberClash{Number: 2, Added: numbersDir + "/20270102020000_two.up.sql", Held: numbersDir + "/20270102020000_one.up.sql", HeldBy: 1, Value: "20270102020000_"}
	if got.Conflict != nil || got.Numbers == nil || got.Numbers.Clash == nil || *got.Numbers.Clash != want || got.Numbers.Compared != 1 || got.SHA != "" {
		t.Fatalf("the stack on its layer below = %+v (numbers %+v); want #1 compared and the clash %+v", got, got.Numbers, want)
	}
}
