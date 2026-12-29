package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// ciRelationsOf reads which relations of ciRows show reader a row of commit.
func ciRelationsOf(t *testing.T, database *Store, reader repositoryReader, before, commit string) []string {
	t.Helper()
	reads := make([]string, len(ciRows))
	for index, name := range ciRows {
		reads[index] = "select '" + name + "' from public." + name + " where head_sha = '" + commit + "'"
	}
	return readRepositoryRows(t, database, reader, before, "select * from ("+strings.Join(reads, " union all ")+") read(relation) order by relation")
}

// requireCIRowsOf requires that a member of HIDE reads the rows of commit in every relation, and that an outsider reads
// them in those of want.
func requireCIRowsOf(t *testing.T, database *Store, when string, commit int, want []string) {
	t.Helper()
	if read := ciRelationsOf(t, database, openOutsider, "", commitNumber(commit)); !slices.Equal(read, want) {
		t.Errorf("%s: %s reads rows of the commit in %q, want %q", when, openOutsider.name, read, want)
	}
	if read := ciRelationsOf(t, database, openMember, "", commitNumber(commit)); !slices.Equal(read, ciRows) {
		t.Errorf("%s: %s reads rows of the commit in %q, want each of %q", when, openMember.name, read, ciRows)
	}
}

// writeCIRowsAgain is the next message about each row, which sets the commit that the row has.
func writeCIRowsAgain(t *testing.T, database *Store, commit int) {
	t.Helper()
	for _, name := range ciRows {
		changeRow(t, database, "update public."+name+" set head_sha = head_sha where head_sha = $1", commitNumber(commit))
	}
}

const wordsTakenAsRead = "set local session_replication_role = replica; %s set local session_replication_role = origin"

func TestACIRowIsClosedUntilAHeadNamesItsCommit(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	for number, issue := range map[int]string{20: "HIDE-1", 21: "", 22: "VISA-1"} {
		ciRowsOf(t, database, "acme/default", commitNumber(number), "push", false)
		requireCIRowsOf(t, database, "before the head", number, nil)
		var asRead strings.Builder
		for _, name := range ciRows {
			fmt.Fprintf(&asRead, "update public.%s set words_unread = false; ", name)
		}
		if read := ciRelationsOf(t, database, openOutsider, fmt.Sprintf(wordsTakenAsRead, asRead.String()), commitNumber(number)); !slices.Equal(read, ciRows) {
			t.Errorf("control: with the commit taken for one of no pull request %s reads %q, want each relation", openOutsider.name, read)
		}
		if read := ciRelationsOf(t, database, openOutsider, `update projects set visibility = 'public'`, commitNumber(number)); !slices.Equal(read, ciRows) {
			t.Errorf("while every project is public %s reads %q, want each relation", openOutsider.name, read)
		}
		storePullRequest(t, database, "acme/default", number, issue, false)
		want := ciRows
		if issue == "HIDE-1" {
			want = nil
		}
		requireCIRowsOf(t, database, fmt.Sprintf("once the head of a pull request that names %q is stored", issue), number, want)
	}
	requireRowSecurityExpectedKeys(t, database, ciRows)
}

func TestACIRowOfABranchWithoutAPullRequestTakesTheSourceRule(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	for _, branch := range []struct {
		repo   string
		commit int
		want   []string
	}{{"acme/default", 30, nil}, {"acme/free", 31, ciRows}} {
		ciRowsOf(t, database, branch.repo, commitNumber(branch.commit), "push", false)
		requireCIRowsOf(t, database, "a branch of "+branch.repo, branch.commit, branch.want)
	}
	var waiting int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_items`).Scan(&waiting); err != nil || waiting != 0 {
		t.Errorf("%d pull requests wait for their words (%v), want none for a branch", waiting, err)
	}
}

func TestACIRowOfTheDefaultBranchTakesTheSourceRule(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	ciRowsOf(t, database, "acme/default", commitNumber(1), "push", false)
	requireCIRowsOf(t, database, "the tip of the default branch", 1, ciRows)

	ciRowsOf(t, database, "acme/default", commitNumber(40), "pull_request", true)
	writeCIRowsAgain(t, database, 40)
	requireCIRowsOf(t, database, "a pull request from the main of a fork", 40, nil)

	// The run of a push names its branch, and leaves a mark for the rows beside it. A commit status finds the branch by its
	// commit, and the others by their run too.
	ciRowsOf(t, database, "acme/default", commitNumber(41), "push", true)
	requireCIRowsOf(t, database, "a push to main beside the rows of its checks", 41, []string{"ci_workflow_runs"})
	settleLandedCommits(t, database)
	requireCIRowsOf(t, database, "a push to main once its landing is settled", 41, ciRows)

	ciRowsOf(t, database, "acme/default", commitNumber(42), "push", false)
	for _, merged := range []struct {
		branch string
		want   []string
	}{{"work", nil}, {"main", ciRows}} {
		changeRow(t, database, `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', $1, $2, true)`, merged.branch, commitNumber(42))
		settleLandedCommits(t, database)
		requireCIRowsOf(t, database, "a commit that is recorded on "+merged.branch, 42, merged.want)
	}
}

// mergeGroupOn stores the merge group of a pull request whose commit is head, on the group or the branch whose commit is base.
func mergeGroupOn(t *testing.T, database *Store, head, base, number int) {
	t.Helper()
	changeRow(t, database, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/default', $1, $2, $3)`,
		commitNumber(head), fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", number, commitNumber(base)), commitNumber(base))
}

func requireTargetsOfCommit(t *testing.T, database *Store, when string, commit int, want string) {
	t.Helper()
	for _, name := range append(slices.Clone(ciRows), "merge_window_merge_groups") {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), "select to_jsonb(t) from public."+name+" t where head_sha = $1", commitNumber(commit)), want)
		if t.Failed() {
			t.Fatalf("%s: the row of %s", when, name)
		}
	}
}

func TestACIRowOfAMergeGroupIsARowOfEachPullRequestInIt(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	for number, issue := range map[int]string{50: "", 51: "HIDE-1", 52: ""} {
		storePullRequest(t, database, "acme/default", number, issue, false)
	}
	for _, group := range []struct{ head, number int }{{60, 50}, {61, 51}} {
		ciRowsOf(t, database, "acme/default", commitNumber(group.head), "merge_group", false)
		requireCIRowsOf(t, database, "before the merge group", group.head, nil)
		mergeGroupOn(t, database, group.head, 1, group.number)
	}
	requireCIRowsOf(t, database, "a group with a visible pull request", 60, ciRows)
	requireCIRowsOf(t, database, "a group with a hidden pull request", 61, nil)
	requireTargetsOfCommit(t, database, "a group with a hidden pull request", 61, `{"target_project_keys":["HIDE"],"words_unread":false}`)

	// Three groups stand on each other, stored from the last to the first. The first holds pull request front.
	for _, train := range []struct {
		last, front int
		targets     string
		want        []string
	}{
		{72, 51, `{"target_project_keys":["HIDE"],"words_unread":false}`, nil},
		{82, 50, `{"target_project_keys":[],"words_unread":false}`, ciRows},
	} {
		ciRowsOf(t, database, "acme/default", commitNumber(train.last), "merge_group", false)
		mergeGroupOn(t, database, train.last, train.last-1, 52)
		mergeGroupOn(t, database, train.last-1, train.last-2, 50)
		requireTargetsOfCommit(t, database, "before the first of three groups", train.last, `{"target_project_keys":[],"words_unread":true}`)
		requireCIRowsOf(t, database, "before the first of three groups", train.last, nil)
		mergeGroupOn(t, database, train.last-2, 1, train.front)
		requireTargetsOfCommit(t, database, "with the first of three groups", train.last, train.targets)
		requireCIRowsOf(t, database, "with the first of three groups", train.last, train.want)
	}

	changeRow(t, database, `update merge_window_repositories set base_sha = $1`, commitNumber(70))
	ciRowsOf(t, database, "acme/default", commitNumber(90), "merge_group", false)
	mergeGroupOn(t, database, 90, 70, 50)
	requireCIRowsOf(t, database, "a group on a hidden one that has reached main", 90, ciRows)

	ciRowsOf(t, database, "acme/default", commitNumber(91), "merge_group", false)
	changeRow(t, database, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/default', $1, '', $2)`, commitNumber(91), commitNumber(70))
	requireCIRowsOf(t, database, "a group whose branch is not known", 91, nil)
	changeRow(t, database, `update merge_window_merge_groups set head_ref = 'refs/heads/gh-readonly-queue/main/pr-50-' || $2 where head_sha = $1`, commitNumber(91), commitNumber(70))
	requireCIRowsOf(t, database, "a group whose branch became known", 91, ciRows)
}

// TestACIRowBehindAHiddenMergeGroupOpensWhenThatLands: three groups stand on each other, the first with a hidden pull request.
// Its commit lands by a push to the default branch or by its merged pull request, and nobody writes the groups behind it or
// their CI rows again. A group that leaves the queue without that has not landed.
func TestACIRowBehindAHiddenMergeGroupOpensWhenThatLands(t *testing.T) {
	t.Parallel()
	const recorded = `insert into branch_commits (repo, branch, sha, on_branch) values ('acme/default', $2, $1, $3)`
	for _, end := range []struct {
		name   string
		of     func(t *testing.T, database *Store, commit string)
		behind []string
	}{
		{"a push to the default branch, and the next one", func(t *testing.T, database *Store, commit string) {
			for _, tip := range []string{commit, commitNumber(90)} {
				changeRow(t, database, `update merge_window_repositories set base_sha = $1`, tip)
				changeRow(t, database, recorded, tip, "main", true)
			}
		}, ciRows},
		{"its merged pull request", func(t *testing.T, database *Store, commit string) {
			changeRow(t, database, recorded, commit, "main", true)
		}, ciRows},
		{"control: a merge into another branch", func(t *testing.T, database *Store, commit string) {
			changeRow(t, database, recorded, commit, "work", true)
		}, nil},
		{"control: a pull request merged as another commit", func(t *testing.T, database *Store, _ string) {
			changeRow(t, database, recorded, commitNumber(91), "main", true)
		}, nil},
		{"a failure that takes it out of the queue", func(t *testing.T, database *Store, commit string) {
			changeRow(t, database, `update merge_window_merge_groups set destroyed_at = now() where head_sha = $1`, commit)
			changeRow(t, database, recorded, commit, "main", false)
		}, nil},
	} {
		t.Run(end.name, func(t *testing.T) {
			t.Parallel()
			database := openUnknownCommits(t)
			storePullRequest(t, database, "acme/default", 50, "", false)
			storePullRequest(t, database, "acme/default", 51, "HIDE-1", false)
			storePullRequest(t, database, "acme/default", 52, "", false)
			for head, number := range map[int]int{60: 51, 61: 50, 62: 52} {
				ciRowsOf(t, database, "acme/default", commitNumber(head), "merge_group", false)
				base := head - 1
				if head == 60 {
					base = 1
				}
				mergeGroupOn(t, database, head, base, number)
			}
			for head := 60; head <= 62; head++ {
				requireCIRowsOf(t, database, "in the queue", head, nil)
			}
			end.of(t, database, commitNumber(60))
			requireCIRowsOf(t, database, "the group's own rows after "+end.name, 60, nil)
			requireCIRowsOf(t, database, "the next group after "+end.name, 61, end.behind)
			requireCIRowsOf(t, database, "the group behind that after "+end.name, 62, end.behind)
			if end.behind == nil {
				changeRow(t, database, `delete from merge_window_merge_groups where head_sha = $1`, commitNumber(60))
				changeRow(t, database, `update merge_window_merge_groups set head_ref = head_ref`)
				writeCIRowsAgain(t, database, 61)
				requireCIRowsOf(t, database, "the next group once the first is deleted and it is written again", 61, nil)
				return
			}
			requireRowSecurityExpectedKeys(t, database, append(slices.Clone(ciRows), "merge_window_merge_groups"))

			// A run of the default branch at the commit of the hidden group is a row of that branch, with its job, and so are the
			// check runs and the suite that name it.
			changeRow(t, database, `insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch, on_default_branch, status, updated_at,
					first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (900, 1, 901, 'acme/default', $1, 'ci.yml', 'push', 'main', true, 'queued', now(), now(), now(), 1, 1, 'later')`, commitNumber(60))
			changeRow(t, database, `insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (902, 'acme/default', $1, 900, 1, 'queued', now(), now(), 1, 1, 'later')`, commitNumber(60))
			changeRow(t, database, `insert into ci_check_suites (stub, check_suite_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (true, 901, 'acme/default', $1, now(), now(), 1, 1, 'later')`, commitNumber(60))
			changeRow(t, database, `insert into ci_check_runs (stub, check_run_id, check_suite_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				values (true, 903, 901, 'acme/default', $1, now(), now(), 1, 1, 'later')`, commitNumber(60))
			requireRepositoryRows(t, database, openOutsider, "a later run of the default branch at the group's commit", "",
				`select id::text from (select run_id from ci_workflow_runs union all select job_id from ci_workflow_jobs union all select check_suite_id from ci_check_suites
					union all select check_run_id from ci_check_runs) read(id) where id >= 900 order by id`, "900", "901", "902", "903")
		})
	}
}

func TestACIRowOfAStagingIsARowOfEachMember(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	storePullRequest(t, database, "acme/default", 50, "", false)
	storePullRequest(t, database, "acme/default", 51, "HIDE-1", false)
	for _, staging := range []struct {
		commit  int
		members string
		want    []string
	}{{100, `[{"number":50}]`, ciRows}, {101, `[{"number":50},{"number":51}]`, nil}} {
		ciRowsOf(t, database, "acme/default", commitNumber(staging.commit), "push", false)
		changeRow(t, database, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits) values ('acme/default', gen_random_uuid(), gen_random_uuid(), 'b', $1, '[]')`, staging.members)
		requireCIRowsOf(t, database, "before the staging has its commit", staging.commit, nil)
		changeRow(t, database, `update merge_bot_stagings set sha = $1, ended_at = now() where sha is null`, commitNumber(staging.commit))
		requireCIRowsOf(t, database, "a staging of "+staging.members, staging.commit, staging.want)
	}
}

func TestARowOfAnUnknownCommitOpensOnceTheCommitIsKnown(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	requireRowsOpenOnceTheirCommitIsKnown(t, database, func(commit string) []string {
		return readRepositoryRows(t, database, openOutsider, "", rowsOfCommitSQL(commit, "true"))
	})
}

// TestOnlyACommitThatHasLandedKeepsTheKeyFillsOpen: a commit that nobody ever knows holds up nothing.
func TestOnlyACommitThatHasLandedKeepsTheKeyFillsOpen(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	const owed = "landed_commits holds a row whose keys are still to be repaired"
	require := func(when string, want bool) {
		t.Helper()
		left, err := keyFillsLeft(t.Context(), database.Pool)
		if err != nil || slices.Contains(left, owed) != want {
			t.Errorf("%s the fills lack %q (%v), want the landed commit among it: %t", when, left, err, want)
		}
	}
	commitRowsOf(t, database, commitNumber(400))
	settleLandedCommits(t, database)
	require("while nobody knows the commit", false)
	storeKnownCommit(t, database, commitNumber(400))
	require("once it has landed", true)
	settleLandedCommits(t, database)
	require("once its rows are stamped again", false)
}

func TestARunOfTheMergeQueueIsARowOfEachPullRequestInItsGroup(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	for number, issue := range map[int]string{50: "VISA-1", 51: "HIDE-1", 52: ""} {
		storePullRequest(t, database, "acme/default", number, issue, false)
	}
	run := func(commit int) {
		changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url, head_branch, event)
			values ('Acme/Default', $1::int, 'pr_checks', $2, now(), now(), 'https://github.com/acme/default/actions/runs/' || $1::int, 'gh-readonly-queue/main/pr-51-base', 'merge_group')`, commit, commitNumber(commit))
	}
	require := func(when string, commit int, want ...string) {
		t.Helper()
		requireRepositoryRows(t, database, openOutsider, when, "", fmt.Sprintf(`select run_id::text from delivery_runs where run_id = %d`, commit), want...)
	}
	for _, train := range []struct {
		first, front int
		want         []string
	}{{60, 51, nil}, {70, 50, []string{"71"}}} {
		run(train.first + 1)
		require("before its group is stored", train.first+1)
		mergeGroupOn(t, database, train.first, 1, train.front)
		mergeGroupOn(t, database, train.first+1, train.first, 52)
		require(fmt.Sprintf("behind the group of pull request %d", train.front), train.first+1, train.want...)
	}
	changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url, head_branch, event)
		values ('acme/default', 80, 'deploy', $1, now(), now(), 'https://github.com/acme/default/actions/runs/80', 'main', 'push')`, commitNumber(60))
	require("a run of the default branch at the commit of the hidden group", 80, "80")
}

func TestADeployOfARunIsKnownAsItsRunIs(t *testing.T) {
	t.Parallel()
	database := openUnknownCommits(t)
	storePullRequest(t, database, "acme/default", 11, "VISA-1", false)
	changeRow(t, database, `insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, url)
		values ('acme/default', 90, 'deploy', $1, now(), now(), 'https://github.com/acme/default/actions/runs/90')`, commitNumber(90))
	changeRow(t, database, `insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, url, recorded_by)
		select repo, 'delivery', head_sha, now(), 'delivery_run', run_id, url, '{}' from delivery_runs where run_id = 90`)
	const deploy = `select 'deploy' from deploys where run_id = 90`
	requireRepositoryRows(t, database, openOutsider, "of a run that knows a commit alone", "", deploy)
	changeRow(t, database, `update delivery_runs set pr_number = 11 where run_id = 90`)
	requireRepositoryRows(t, database, openOutsider, "of a run that names a visible pull request", "", deploy, "deploy")
}
