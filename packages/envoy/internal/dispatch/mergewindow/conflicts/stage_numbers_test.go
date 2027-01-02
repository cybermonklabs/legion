package conflicts_test

import (
	"net/http/httptest"
	"path/filepath"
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
// files directly under the directory that the pattern numbers, and to a trunk file of another name
// that the merge keeps.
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
		if got.Conflict != nil || got.SHA == "" || got.Numbers == nil || got.Numbers.Clash != nil || got.Numbers.Compared != 1 {
			t.Fatalf("a rename of the trunk's migration = %+v (numbers %+v); want no clash, since the merge keeps no file of the old name", got, got.Numbers)
		}
	})
}

// renamedOnTrunk commits, on trunk, trunk's tree with the file from moved to to, and pushes it.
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
		if got, err := client.Stage(t.Context(), req); err == nil {
			t.Errorf("numbers %+v answered %+v; want a refusal", numbers, got)
		}
	}
}
