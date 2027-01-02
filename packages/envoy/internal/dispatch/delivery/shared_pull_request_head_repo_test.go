package delivery

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSharedPullRequestHeadRepoUsesStoredHistory(t *testing.T) {
	t.Parallel()
	closed := credited(head(5, sha("3")), foldIssue)
	closed.State = "closed"
	parent := credited(foldHead("Upstream/Widgets", 5, sha("3")), foldIssue)
	parent.ReadVia = "Acme/Widgets"
	linkedParent := credited(foldHead("Acme/Widgets", 5, sha("3")), foldIssue)
	linkedParent.ReadVia = "Fork/Widgets"
	type history struct {
		head   PullRequestHead
		former []string
	}
	for _, row := range []struct {
		name, issue string
		histories   []history
		want        string
	}{
		{
			name: "a current and former head keep their stored repository spelling", issue: foldIssue,
			histories: []history{{credited(foldHead("Acme/Widgets", 5, sha("2")), foldIssue), []string{sha("1")}}},
			want:      "Acme/Widgets",
		},
		{
			name: "former heads of one open pull request", issue: foldIssue,
			histories: []history{{credited(head(5, sha("3")), foldIssue), []string{sha("1"), sha("2")}}},
			want:      deliveryRepo,
		},
		{
			name: "former heads of one merged pull request", issue: foldIssue,
			histories: []history{{credited(merged(head(5, sha("3")), "main", sha("4")), foldIssue), []string{sha("1"), sha("2")}}},
			want:      deliveryRepo,
		},
		{
			name: "a closed pull request proves no membership even with stored history", issue: foldIssue,
			histories: []history{{closed, []string{sha("1"), sha("2")}}},
		},
		{
			name: "former heads split across pull request numbers", issue: foldIssue,
			histories: []history{
				{credited(head(5, sha("3")), foldIssue), []string{sha("1")}},
				{credited(head(6, sha("4")), foldIssue), []string{sha("2")}},
			},
		},
		{
			name: "former heads split across repositories with the same number", issue: foldIssue,
			histories: []history{
				{credited(head(5, sha("3")), foldIssue), []string{sha("1")}},
				{credited(foldHead(gadgetsRepo, 5, sha("4")), foldIssue), []string{sha("2")}},
			},
		},
		{
			name: "a pull request of another issue proves no membership", issue: foldIssue,
			histories: []history{{credited(head(6, sha("3")), foldLinkingIssue), []string{sha("1"), sha("2")}}},
		},
		{
			name: "linked pull request history keeps its stored spelling", issue: foldLinkingIssue,
			histories: []history{{credited(foldHead("Acme/Widgets", 5, sha("3")), foldIssue), []string{sha("1"), sha("2")}}},
			want:      "Acme/Widgets",
		},
		{
			name: "read via returns the attributed repository from actual pull request history", issue: foldIssue,
			histories: []history{{parent, []string{sha("1"), sha("2")}}},
			want:      "Acme/Widgets",
		},
		{
			name: "read via history cannot substitute for actual pull request history", issue: foldIssue,
			histories: []history{
				{parent, nil},
				{foldHead("Acme/Widgets", 5, sha("4")), []string{sha("1"), sha("2")}},
			},
		},
		{
			name: "a linked parent learned through another repository proves no membership", issue: foldLinkingIssue,
			histories: []history{{linkedParent, []string{sha("1"), sha("2")}}},
		},
		{
			name: "repository order wins over pull request number and recency", issue: foldIssue,
			histories: []history{
				{timed(credited(foldHead("Zeta/Widgets", 1, sha("3")), foldIssue), at(30), read(30)), []string{sha("1"), sha("2")}},
				{timed(credited(foldHead("Acme/Widgets", 90, sha("3")), foldIssue), at(20), read(20)), []string{sha("1"), sha("2")}},
				{timed(credited(foldHead("Acme/Widgets", 5, sha("3")), foldIssue), at(10), read(10)), []string{sha("1"), sha("2")}},
			},
			want: "Acme/Widgets",
		},
		{name: "no stored pull requests", issue: foldIssue},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx, _ := foldSetup(t, nil)
			for _, history := range row.histories {
				foldWrite(t, ctx, pool, delivered(history.head))
				for _, commit := range history.former {
					if _, err := pool.Exec(ctx, `
						insert into pull_request_former_heads (repo, number, head_sha, event_at)
						values ($1, $2, $3, $4)
					`, history.head.Repo, history.head.Number, commit, at(1)); err != nil {
						t.Fatalf("store former head %s of %s#%d: %v", commit, history.head.Repo, history.head.Number, err)
					}
				}
			}
			recorder := &storetest.StatementRecorder{}
			traced := storetest.Traced(t, pool, recorder, nil)
			attributor := NewAttributor()
			for _, commits := range [][2]string{{sha("1"), sha("2")}, {sha("2"), sha("1")}} {
				before := len(recorder.Statements())
				repo, err := sharedHeadRepo(ctx, attributor, traced, row.issue, commits[0], commits[1])
				if err != nil || repo != row.want {
					t.Errorf("shared head repository of %s at %s and %s = %q, %v; want %q, nil",
						row.issue, commits[0], commits[1], repo, err, row.want)
				}
				if sent := recorder.Statements()[before:]; len(sent) != 1 || !strings.HasSuffix(sent[0], sharedPullRequestHeadRepoQuery) {
					t.Errorf("shared head read sent %d statements: %q; want its one statement", len(sent), sent)
				}
			}
		})
	}
}

func TestSharedPullRequestHeadRepoReturnsQueryErrors(t *testing.T) {
	t.Parallel()
	pool, ctx, _ := foldSetup(t, nil)
	if _, err := pool.Exec(ctx, `alter table pull_request_former_heads rename to unavailable_former_heads`); err != nil {
		t.Fatalf("make former heads unavailable: %v", err)
	}
	recorder := &storetest.StatementRecorder{}
	traced := storetest.Traced(t, pool, recorder, nil)
	repo, err := sharedHeadRepo(ctx, NewAttributor(), traced, foldIssue, sha("1"), sha("2"))
	if repo != "" || !store.ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		t.Errorf("shared head repository with former heads unavailable = %q, %v; want empty repository and PostgreSQL undefined-table error", repo, err)
	}
	if sent := recorder.Statements(); len(sent) != 1 || !strings.HasSuffix(sent[0], sharedPullRequestHeadRepoQuery) {
		t.Errorf("failed shared head read sent %d statements: %q; want its one statement", len(sent), sent)
	}
}

func TestSharedPullRequestHeadRepoDoesNotJoinHeadsAcrossSnapshots(t *testing.T) {
	t.Parallel()
	const repo, number = "Acme/Widgets", 5
	a, b, c := sha("1"), sha("2"), sha("3")
	rig := newFormerHeadsRig(t, 701)
	rig.deliver(repo, number, opened(a, formerHeadsAt(0)))
	requireHeads := func(state, current string, former ...string) {
		t.Helper()
		var gotState, gotCurrent string
		var gotFormer []string
		err := rig.pool.QueryRow(rig.ctx, `
			select h.state, h.head_sha, array(
				select f.head_sha from pull_request_former_heads f
				where f.repo = h.repo and f.number = h.number order by f.head_sha
			)
			from pull_request_heads h where h.repo = $1 and h.number = $2
		`, repo, number).Scan(&gotState, &gotCurrent, &gotFormer)
		if err != nil || gotState != state || gotCurrent != current || !slices.Equal(gotFormer, former) {
			t.Fatalf("state, current and former heads = %q, %q, %v, %v; want %q, %q, %v, nil",
				gotState, gotCurrent, gotFormer, err, state, current, former)
		}
	}
	requireHeads("open", a)
	commits := storetest.NewCommitBetweenReads("from pull_request_heads h")
	traced := storetest.Traced(t, rig.pool, commits, nil)
	commits.Arm(func() {
		rig.deliver(repo, number, closedUnmerged(b, formerHeadsAt(5)))
		requireHeads("closed", b)
		rig.deliver(repo, number, reopened(b, formerHeadsAt(10)))
		requireHeads("open", b)
		rig.deliver(repo, number, pushed(b, c, formerHeadsAt(11)))
	})
	gotRepo, err := sharedHeadRepo(rig.ctx, NewAttributor(), traced, rig.issue, a, b)
	if !commits.Fired() {
		t.Fatal("the close, reopen and push did not commit after the first read")
	}
	requireHeads("open", c, b)
	if err != nil || gotRepo != "" {
		t.Fatalf("shared head repository for A and B = %q, %v; want empty, nil: A was current before B entered history", gotRepo, err)
	}
}

// sharedHeadRepo is the repository of the first stored open or merged pull request of issue that
// has held both commits as heads, as the carry reads it (HeadsAttributedTo with the pair), and
// empty where none is stored.
func sharedHeadRepo(ctx context.Context, a *Attributor, q store.Queryer, issue, from, to string) (string, error) {
	heads, err := a.HeadsAttributedTo(ctx, q, issue, HeadAnswers{}, nil, &[2]string{from, to})
	if err != nil || len(heads) == 0 {
		return "", err
	}
	return heads[0].Repo, nil
}
