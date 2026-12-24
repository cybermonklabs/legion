package cievents

import (
	"strings"
	"testing"
)

// A parent's open pull request whose head is the fork's commit rules the fork's status record at
// that commit by the lane gap, as the fork's own open pull request would (INFRA-3663 PR B, the SQL
// readers' laneGapRule row): the parent's row names the fork by head_repo (this build) or by read_via
// (a row the release before wrote). Control: a parent's row whose head is a third repository's
// commit rules nothing of the fork's record. Mutant: laneGapRule by the row key alone (fails at the
// head_repo and read_via heads).
func TestALaneGapMarksAForkStatusAtAParentsHead(t *testing.T) {
	t.Parallel()
	pool, _ := testPool(t)
	var seq sequence
	const parent = "acme-upstream/octo-repo"
	heads := map[string]string{
		"head_repo": strings.Repeat("a", 40), "read_via": strings.Repeat("b", 40), "third": strings.Repeat("c", 40),
	}
	for number, row := range []struct {
		sha, headRepo, readVia string
	}{
		{heads["head_repo"], testRepo, ""},
		{heads["read_via"], "", testRepo},
		{heads["third"], "acme/third", ""},
	} {
		if _, err := pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state, head_repo, read_via)
			values ($1, $2, $3, 'open', nullif($4, ''), nullif($5, ''))`, parent, 70+number, row.sha, row.headRepo, row.readVia); err != nil {
			t.Fatal(err)
		}
	}
	for _, sha := range heads {
		applyEach(t, pool, testStatus{sha, "ci/x", "success", int64(seq.next) + 100, stamp(10), botA}.delivery(t, seq.take()))
	}
	insertLaneGap(t, pool, at(200))
	touched := map[string]bool{"head_repo": true, "read_via": true, "third": false}
	for name, sha := range heads {
		gap, ok := readHead(t, pool, testRepo, sha).Touched("ci/x")
		if ok != touched[name] || ok && gap.Reason != GapStatusBeforeLaneGap {
			t.Errorf("the fork's record at the parent's %s head: Touched(ci/x) = %+v, %t; want touched %t by %s",
				name, gap, ok, touched[name], GapStatusBeforeLaneGap)
		}
	}
}
