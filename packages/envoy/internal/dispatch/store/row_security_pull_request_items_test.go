package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestARowAboutAPullRequestTakesItsKeysFromTheItemAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	fromItems := 0
	for name, table := range RowSecurityClasses {
		for _, edge := range table.edges() {
			if slices.Contains(pullRequestClaimRoots, edge.Table) {
				t.Errorf("%s takes keys from %s, so a write of its pull request stamps it more than once: %s", name, edge.Table, edge.On)
			}
			if strings.HasPrefix(edge.Table, "pull_request_item") {
				fromItems++
			}
		}
	}
	if fromItems == 0 {
		t.Error("no table takes keys from the item of a pull request")
	}
	passing := func(tables ...string) (found []string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(tgrelid::regclass::text order by 1), '{}') from pg_trigger
			where tgname = 'zz_row_security_propagate' and tgrelid::regclass::text = any($1)`, tables).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if found := passing(pullRequestClaimRoots...); len(found) != 0 {
		t.Errorf("a write of %v still passes keys on", found)
	}
	if found := passing("pull_request_item_heads", "pull_request_items"); len(found) != 2 {
		t.Errorf("only %v pass keys on, want the items and their commits", found)
	}
}

// asWriter runs statements as a writer of this build, which holds the mark of its item and so settles it, or as one of an
// earlier build, whose mark another transaction settles.
func asWriter(t *testing.T, tx pgx.Tx, earlier bool, number int, statements ...string) {
	t.Helper()
	held := fmt.Sprintf(`["acme/widgets#%d"]`, number)
	if earlier {
		held = "[]"
	}
	ownerExec(t, tx, `select set_config('dispatch.pull_request_item_writers', $1, true)`, held)
	for _, statement := range statements {
		ownerExec(t, tx, statement)
	}
	if earlier {
		ownerExec(t, tx, `select public.settle_pull_request_item_claim_marks('acme/widgets', $1)`, number)
	}
}

func runTargets(t *testing.T, tx pgx.Tx, run int) []string {
	t.Helper()
	held := itemTargetsOf(t, tx, `select 'run' as place, to_jsonb(t) as held from ci_workflow_runs t where t.run_id = $1`, run)["run"]
	if len(held) != 1 || held[0] == nil {
		t.Fatalf("run %d targets %v, want one row with keys", run, held)
	}
	return held[0]
}

func TestEveryRowThatFindsAnItemByItsNumberTakesTheLockOnIt(t *testing.T) {
	finds := func(edge RowSecurityParent) bool { return edge.Table == "pull_request_items" && edge.Late }
	found := 0
	for name, table := range RowSecurityClasses {
		if !slices.ContainsFunc(table.edges(), finds) {
			continue
		}
		found++
		if !table.SourceRule {
			t.Errorf("%s finds an item by its number and takes no source rule, so its stamp takes no lock on the number", name)
			continue
		}
		steps, err := RowSecurityClasses.stampValueSteps(name)
		if err != nil || !strings.Contains(steps, "'pull_request_items '") {
			t.Errorf("the stamp of %s locks no number: %v\n%s", name, err, steps)
		}
		table.PullRequests = ""
		if _, err := (RowSecurityList{name: table}).stampValueSteps(name); err == nil {
			t.Errorf("%s is accepted without the numbers that it holds", name)
		}
	}
	if found == 0 {
		t.Fatal("no table finds an item by its number")
	}
}

// TestARowWithoutItsItemLocksTheNameOfThatItem holds the stamp of a review to the key that the insert of the item takes.
func TestARowWithoutItsItemLocksTheNameOfThatItem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const number = 71
	insertsItem := fmt.Sprintf("select pg_try_advisory_xact_lock(%d, %s)", ValueLockNamespace, ValueLockKey("pull_request_items", "$1::text || '#' || $2::int"))
	for _, spelled := range []struct{ repository, item, other string }{
		{"Acme/Widgets", "acme/widgets", "acme/widgets.git"},
		{"Acme/Widgets.git", "acme/widgets", "acme/widgets.git"},
		{"Acme/Widgets.git.git", "acme/widgets.git", "acme/widgets"},
	} {
		inRolledBack(t, database, func(tx pgx.Tx) {
			ownerExec(t, tx, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
				values ($1, $2, 'carol', 1, 'APPROVED', 'first', now())`, spelled.repository, number)
			for item, waits := range map[string]bool{spelled.item: true, spelled.other: false} {
				var free bool
				if err := database.Pool.QueryRow(t.Context(), insertsItem, item, number).Scan(&free); err != nil {
					t.Fatal(err)
				}
				if free == waits {
					t.Errorf("beside an open review in %s, the insert of the item %s#%d waits: %t, want %t", spelled.repository, item, number, !free, waits)
				}
			}
		})
	}
}

func TestARunStoredBeforeItsCommitTakesThePullRequestThatBringsIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const number = 1
	opened := func(commit string) string {
		return fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
			values ('acme/widgets', %d, '%s', 'work', 'open', 'KEYCASE-1', 'title_body')`, number, commit)
	}
	pushed := func(replaced, commit string) []string {
		return []string{
			fmt.Sprintf(`update pull_request_heads set head_sha = '%s', head_before_sha = '%s' where number = %d`, commit, replaced, number),
			fmt.Sprintf(`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', %d, '%s')`, number, replaced),
		}
	}
	const (
		early     = `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub) values (7, 1, 'acme/widgets', 'early', now(), now(), 1, 1, 'early', true)`
		delivered = `insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values ('acme/widgets', 1, 'Work', 'https://github.com/acme/widgets/pull/1', 'carol', 'KEYCASE-1')`
	)
	for _, order := range []struct {
		name          string
		before, after []string
	}{
		{"the first commit of a new pull request", nil, []string{opened("early")}},
		{"the first commit of a pull request known by its delivery row", []string{delivered}, []string{opened("early")}},
		{"a pushed commit", []string{opened("first")}, pushed("first", "early")},
		{"a commit that a push replaced before it was stored", []string{opened("first")}, pushed("early", "next")},
		{"a commit that only an older push names, which arrives after a newer one", append([]string{opened("first")}, pushed("first", "next")...), pushed("early", "next")[1:]},
	} {
		for _, earlier := range []bool{false, true} {
			for _, passes := range []bool{true, false} {
				inRolledBack(t, database, func(tx pgx.Tx) {
					asWriter(t, tx, earlier, number, order.before...)
					ownerExec(t, tx, early)
					if held := runTargets(t, tx, 7); len(held) != 0 {
						t.Fatalf("%s: the run targets %v before its commit is known", order.name, held)
					}
					if !passes {
						ownerExec(t, tx, `alter table pull_request_item_heads disable trigger zz_row_security_propagate`)
					}
					asWriter(t, tx, earlier, number, order.after...)
					held := runTargets(t, tx, 7)
					if takes := slices.Contains(held, "SEEDA"); takes != passes {
						t.Errorf("%s, by an earlier build %t, where commits pass keys on %t: the run targets %v", order.name, earlier, passes, held)
					}
				})
			}
		}
	}
}

func TestAPushThatMakesTheItemKeepsTheFormerCommits(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	seedItemHead(t, database, 1, "now", "KEYCASE-1", "title_body")
	changeRow(t, database, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 1, 'before')`)
	seedItemRun(t, database, "acme/widgets", 7, "before")
	settleItems(t, database)
	for _, keeps := range []bool{true, false} {
		inRolledBack(t, database, func(tx pgx.Tx) {
			if !keeps {
				ownerExec(t, tx, `drop trigger pull_request_items_item_heads on pull_request_items`)
			}
			// The rows as the fill leaves them where it reaches the run before the pull request.
			ownerExec(t, tx, `set local session_replication_role = replica`)
			ownerExec(t, tx, `delete from pull_request_item_heads`)
			ownerExec(t, tx, `delete from pull_request_items`)
			ownerExec(t, tx, `update pull_request_heads set item_claim_issue_keys = null, item_claims_unread = null, item_own_claimed = null, item_words_unread = null,
				target_project_keys = null, source_rule_required = null, words_unread = null`)
			ownerExec(t, tx, `update ci_workflow_runs set target_project_keys = '{}'`)
			ownerExec(t, tx, `set local session_replication_role = origin`)
			asWriter(t, tx, false, 1, `update pull_request_heads set head_sha = 'next', head_before_sha = 'now' where number = 1`,
				`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 1, 'now')`)
			ownerExec(t, tx, `select public.fill_pull_request_item_claims('acme/widgets', 1)`)
			if held := runTargets(t, tx, 7); slices.Contains(held, "SEEDA") != keeps {
				t.Errorf("where a new item records the stored commits %t: after the push and the fill, the run of a former commit targets %v", keeps, held)
			}
		})
	}
}

func TestANewItemLeavesRowsWithoutKeysToAFillToCome(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const unfill = `alter table ci_workflow_runs disable trigger user; update ci_workflow_runs set target_project_keys = null, source_rule_required = null, words_unread = null where run_id = 7; alter table ci_workflow_runs enable trigger user`
	for _, control := range []struct {
		name, before string
		stamped      bool
	}{
		{"a row without keys, before its table's fill", unfill + `; delete from key_fills where table_name = 'ci_workflow_runs'`, false},
		{"a row without keys, once its table's fill has started", unfill + `; insert into key_fills (table_name, started_at) values ('ci_workflow_runs', now()) on conflict (table_name) do update set started_at = now()`, false},
		{"a row without keys, once its table's fills have ended", unfill + `; insert into key_fills (table_name, started_at, done_at) values ('ci_workflow_runs', now(), now()), ('ci_workflow_runs_source_rule', now(), now()) on conflict (table_name) do update set started_at = now(), done_at = now()`, true},
		{"a row with keys, before its table's fill", `delete from key_fills where table_name = 'ci_workflow_runs'`, true},
	} {
		inRolledBack(t, database, func(tx pgx.Tx) {
			ownerExec(t, tx, `insert into ci_workflow_runs (run_id, run_attempt, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery, stub)
				values (7, 1, 'acme/widgets', 'early', now(), now(), 1, 1, 'early', true)`)
			for _, statement := range strings.Split(control.before, "; ") {
				ownerExec(t, tx, statement)
			}
			asWriter(t, tx, false, 1, `insert into pull_request_heads (repo, number, head_sha, head_ref, state, issue_key, attribution_source)
				values ('acme/widgets', 1, 'early', 'work', 'open', 'KEYCASE-1', 'title_body')`)
			held := itemTargetsOf(t, tx, `select 'run' as place, to_jsonb(t) as held from ci_workflow_runs t where t.run_id = 7`)["run"]
			if len(held) != 1 || slices.Contains(held[0], "SEEDA") != control.stamped || !control.stamped && held[0] != nil {
				t.Errorf("%s: the new item leaves the run with %v", control.name, held)
			}
		})
	}
}
