package delivery

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const claimsWithoutTheRecord = 20270102112900

// Each row is stored as a server of the release before stored it, beside the functions of that release. The migration keeps what
// the row claims for its own pull request. It may hide one that nobody read whole from more readers. Afterwards no decision
// about that pull request needs the row.
func TestTheClaimsOfTheOldDeliveryRecordStayWithTheItem(t *testing.T) {
	t.Parallel()
	const repo, number = "Acme/Carried", 71
	const cited = "https://github.com/acme/gadgets/issues/71"
	const row = `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
			attribution_title_only_keys, attribution_head_repo)
		values ('Acme/Carried', 71, 'Work', 'https://github.com/acme/carried/pull/71', 'octocat', now(), ISSUE, '{}', CITED, BRANCH, COMMITS, '{}', '{}', '{}', 'acme/carried')`
	const title = `insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
		values ('Acme/Carried', 71, 'HIDE-1: work', 'https://github.com/acme/carried/pull/71', 'octocat', now())`
	const stale = `update delivery_pull_requests set attribution_inputs_stale = true where number = 71`
	const head = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source)
		values ('acme/carried', 71, 'first', 'legion/OWN', 'main', 'merged', 'Work', 'OWN', 'branch')`
	const read = `update pull_request_items i set own_inputs = jsonb_build_object('version', $1::integer, 'head_sha', h.head_sha, 'base_ref', h.base_ref,
			'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'url', 'x', 'inputs',
			'{"TitleKeys":[],"CitedIssues":[],"BranchKeys":["OWN"],"CommitKeys":[],"CommitTrailerKeys":[],"TitleOnlyKeys":[],"HeadRepo":"acme/carried","BodyTrailerKeys":[]}'::jsonb)
		from pull_request_heads h where h.repo = i.repo and h.number = i.number`
	stored := func(issue, cites, branch, commits string) string {
		return strings.NewReplacer("ISSUE", issue, "CITED", cites, "BRANCH", branch, "COMMITS", commits).Replace(row)
	}
	type admitted struct{ outsider, member bool }
	both, memberOnly, nobody := admitted{true, true}, admitted{false, true}, admitted{}
	for _, tc := range []struct {
		name          string
		writes        []string
		wholeRead     bool
		linked        bool
		unheld        bool
		before, after admitted
	}{
		{name: "its own branch chose its issue", writes: []string{stored(`'OWN'`, `'{}'`, `array['OWN']`, `'{}'`)}, before: both, after: both},
		{name: "its own branch chose its issue, and the row is stale", writes: []string{stored(`'OWN'`, `'{}'`, `array['OWN']`, `'{}'`), stale}, before: nobody, after: nobody},
		{name: "a commit names a hidden issue", writes: []string{stored(`'OWN'`, `'{}'`, `array['OWN']`, `array['HIDE-1']`)}, before: memberOnly, after: memberOnly},
		{name: "a commit names a hidden issue, and neither an item nor a mark holds the row", writes: []string{stored(`'OWN'`, `'{}'`, `array['OWN']`, `array['HIDE-1']`)}, unheld: true, before: memberOnly, after: memberOnly},
		{name: "a hidden issue links what it cites", writes: []string{stored(`null`, `array['`+cited+`']`, `'{}'`, `'{}'`)}, linked: true, before: nobody, after: nobody},
		{name: "none of its words name its issue", writes: []string{stored(`'OWN'`, `'{}'`, `'{}'`, `'{}'`)}, before: nobody, after: nobody},
		{name: "none of its words name its hidden issue", writes: []string{stored(`'HIDE-1'`, `'{}'`, `'{}'`, `'{}'`)}, before: nobody, after: nobody},
		{name: "only its title was stored", writes: []string{title}, before: memberOnly, after: nobody},
		{name: "only its title was stored, and neither an item nor a mark holds the row", writes: []string{title}, unheld: true, before: memberOnly, after: nobody},
		{name: "its title beside a head that nobody read whole", writes: []string{head, title}, before: memberOnly, after: memberOnly},
		{name: "a commit beside a head that nobody read whole", writes: []string{head, stored(`'OWN'`, `'{}'`, `array['OWN']`, `array['HIDE-1']`)}, before: memberOnly, after: memberOnly},
		{name: "its title beside a head that was read whole", writes: []string{head, title}, wholeRead: true, before: both, after: both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.OpenWithout(t, claimsWithoutTheRecord)
			rig := itemProtectionRigOn(t, database)
			claimMarkExec(t, rig.pool, `update issues set repo = 'acme/carried' where key = $1`, rig.own)
			for _, write := range tc.writes {
				claimMarkExec(t, rig.pool, strings.ReplaceAll(write, "OWN", rig.own))
			}
			rig.settle(t)
			if tc.wholeRead {
				claimMarkExec(t, rig.pool, strings.ReplaceAll(read, "OWN", rig.own), attributiontext.Version)
				claimMarkExec(t, rig.pool, `select refresh_pull_request_item_claims('acme/carried', 71)`)
			}
			if tc.linked {
				rig.link(t, hiddenIssue, cited)
				rig.settle(t)
			}
			claims := func() []string {
				t.Helper()
				var keys []string
				if err := rig.pool.QueryRow(rig.ctx, `select issue_keys from public.pull_request_item_current_claims('acme/carried', $1)`, number).Scan(&keys); err != nil {
					t.Fatal(err)
				}
				return keys
			}
			if tc.unheld {
				claimMarkExec(t, rig.pool, `delete from pull_request_items`)
				claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks`)
			}
			held := claims()
			rig.requireSpelledAdmission(t, "before the migration", repo, number, tc.before.outsider, tc.before.member)

			if err := database.Migrate(rig.ctx); err != nil {
				t.Fatal(err)
			}
			if marks := claimMarkCount(t, rig.pool); marks != 1 {
				t.Errorf("the migration left %d marks of one row, want 1", marks)
			}
			rig.requireSpelledAdmission(t, "before the mark is settled", repo, number, tc.after.outsider, tc.after.member)
			rig.settle(t)
			rig.requireSpelledAdmission(t, "once the mark is settled", repo, number, tc.after.outsider, tc.after.member)
			for _, key := range held {
				if left := claims(); !slices.Contains(left, key) {
					t.Errorf("the item is claimed by %q, want %s among them as before the migration", left, key)
				}
			}

			claimMarkExec(t, rig.pool, `alter table delivery_pull_requests disable trigger user; delete from delivery_pull_requests`)
			claimMarkExec(t, rig.pool, `select refresh_pull_request_item_claims('acme/carried', 71)`)
			rig.requireSpelledAdmission(t, "without the row", repo, number, tc.after.outsider, tc.after.member)
		})
	}
}

// A server of the release before writes the table beside this release, and after a roll back. No function reads the row again, so
// each of its writes has to reach the item at once.
func TestAWriteOfTheOldDeliveryRecordReachesTheItemAtOnce(t *testing.T) {
	t.Parallel()
	const repo, number = "Acme/Carried", 72
	const row = `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key, attribution_title_keys, attribution_cited_issues,
			attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
			attribution_title_only_keys, attribution_head_repo)
		values ('Acme/Carried', 72, 'Work', 'https://github.com/acme/carried/pull/72', 'octocat', now(), $1::text, '{}', '{}', array[$1::text], '{}', '{}', '{}', '{}', 'acme/carried')`
	for _, tc := range []struct {
		name, update string
		member       bool
	}{
		{"a commit", `update delivery_pull_requests set attribution_commit_keys = array['HIDE-1'] where number = 72`, true},
		{"a title", `update delivery_pull_requests set title = 'HIDE-1: work' where number = 72`, false},
		{"an issue that its words do not name", `update delivery_pull_requests set issue_key = 'HIDE-1' where number = 72`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			claimMarkExec(t, rig.pool, `update issues set repo = 'acme/carried' where key = $1`, rig.own)
			claimMarkExec(t, rig.pool, row, rig.own)
			rig.requireSpelledAdmission(t, "with the row stored", repo, number, true, true)
			claimMarkExec(t, rig.pool, tc.update)
			rig.requireSpelledAdmission(t, "with a hidden issue named", repo, number, false, tc.member)
			claimMarkExec(t, rig.pool, `delete from delivery_pull_requests`)
			rig.requireSpelledAdmission(t, "with the row deleted", repo, number, false, tc.member)
			rig.settle(t)
			rig.requireSpelledAdmission(t, "once settled", repo, number, false, tc.member)
		})
	}
}
