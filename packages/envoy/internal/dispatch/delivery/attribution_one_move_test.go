package delivery

import (
	"fmt"
	"net/http"
	"testing"
)

func TestAPullRequestMergedBeforeItsRepositoryWasRenamedKeepsItsIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		number   int
		headRepo string
		credits  bool
	}{
		{"the repository renamed between the merge and the read", 2351, "acme-corp/gadgets", true},
		{"control: a fork's head under the new name", 2352, "someone/gadgets", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := newEveryMove(t)
			pull := &firstSourcePull{
				title: m.issues.own + ": the work", body: "Works on it.", branch: "topic", commits: []string{"Do the work"},
				headRepo: tc.headRepo, baseRepo: "acme-corp/gadgets",
			}
			m.merge(tc.number, pull)
			want := ""
			if tc.credits {
				want = m.issues.own
			}
			m.credited(tc.number, "a read after the rename", want)
			before := m.moves()
			m.refresh(tc.number)
			m.credited(tc.number, "a second read after it", want)
			if got := m.moves(); !sameCounts(got, before) {
				t.Fatalf("a second read after the rename appended moves: the issues carry %v, carried %v", got, before)
			}
		})
	}
}

func TestAProjectsDefaultRepositoryMovesAMergedPullRequestWithItsEvents(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2331
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-48", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", m.issues.own)
	seedProjectRepositoryID(t, m.ctx, m.pool, "GDGT", "acme/elsewhere", testRepositoryID("acme/elsewhere"))
	gadgets, elsewhere := "acme/gadgets", "acme/elsewhere"
	m.defaultRepository(&elsewhere)
	m.refresh(number)
	m.credited(number, "the default repository moved", "")
	m.moved("the default repository moved", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})
	m.refresh(number)
	m.moved("a read that changes nothing", number, m.issues.own, "", sourceNone, map[string]int{m.issues.own: 2})
	m.defaultRepository(&gadgets)
	m.refresh(number)
	m.credited(number, "the default repository back", m.issues.own)
	m.moved("the default repository back", number, "", m.issues.own, sourceBranch, map[string]int{m.issues.own: 3})
}

func TestAnIssueCreatedLaterCreditsAMergedPullRequestWithOneEvent(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2341
	m.merge(number, &firstSourcePull{
		title: "feat: the work", body: "Works on it.", branch: "legion/gdgt-99", commits: []string{"Do the work"},
	})
	m.credited(number, "the merge", "")
	created := seedGadgetsIssue(t, m.ctx, m.pool, 99)
	m.refresh(number)
	m.credited(number, "the issue created", created)
	if got := len(attributionEvents(t, m.ctx, m.pool, created)); got != 1 {
		t.Fatalf("after the issue was created %s carries %d attribution events, want 1", created, got)
	}
	m.refresh(number)
	if got := len(attributionEvents(t, m.ctx, m.pool, created)); got != 1 {
		t.Fatalf("after a read that changes nothing %s carries %d attribution events, want 1", created, got)
	}
}

func TestAGoneReadAfterAnEditKeepsTheEditsIssue(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2381
	pull := &firstSourcePull{
		title: "feat: the work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Do the work"},
	}
	m.merge(number, pull)
	m.credited(number, "the merge", m.issues.bystander)

	pull.body, pull.updated = "Dispatch: "+m.issues.own, "2026-11-28T13:30:00Z"
	m.refresh(number)
	m.credited(number, "the edit", m.issues.own)
	want := map[string]int{m.issues.bystander: 2, m.issues.own: 1}
	if got := m.moves(); !sameCounts(got, want) {
		t.Fatalf("after the edit the issues carry %v attribution events, want %v", got, want)
	}

	pass := func(step, issue string) {
		t.Helper()
		// A pass reads a merged row again only while an older rule judged it.
		stampLegacyAttributionRule(t, m.ctx, m.pool, "acme/gadgets", number)
		before := readHead(t, m.ctx, m.pool, "acme/gadgets", number).CheckedAt
		m.heads()
		m.credited(number, step, issue)
		if after := readHead(t, m.ctx, m.pool, "acme/gadgets", number).CheckedAt; before == nil || after == nil || !after.After(*before) {
			t.Fatalf("%s left #%d read at %v, read at %v before it: the pass did not read the row", step, number, after, before)
		}
	}
	m.fake.answerInstallation("acme/gadgets", http.StatusNotFound)
	for n := 1; n <= 2; n++ {
		step := fmt.Sprintf("pass %d after a gone answer", n)
		pass(step, m.issues.own)
		if got := m.moves(); !sameCounts(got, want) {
			t.Fatalf("after %s the issues carry %v attribution events, want %v", step, got, want)
		}
	}

	elsewhere := "GDGT-649"
	m.reparentOwn(&elsewhere)
	pass("a reparent while GitHub is gone", m.issues.own)

	m.fake.answerInstallation("acme/gadgets", 0)
	pass("a pass after the App was installed again", "")
	m.moved("a pass after the App was installed again", number, m.issues.own, "", sourceNone,
		map[string]int{m.issues.bystander: 2, m.issues.own: 2})
}
