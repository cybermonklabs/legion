package delivery

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// TestAChainMadeByHandIsReadUnderItsTrunksRules reads the readiness of a pull request based on the
// head branch of another open pull request, a layer of a chain made by hand that the merge bot
// makes a GitHub stack before it merges it, under the trunk's rules, as a layer of a GitHub stack
// is; a pull request based on any other branch is read under that branch's rules.
func TestAChainMadeByHandIsReadUnderItsTrunksRules(t *testing.T) {
	ctx := t.Context()
	r, _ := newReadinessTestReconcile(t)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	for _, head := range []PullRequestHead{
		{Repo: "acme/widgets", Number: 1, HeadRef: "lower", HeadSHA: strings.Repeat("a", 40), BaseRef: "main", State: "open"},
		{Repo: "acme/widgets", Number: 2, HeadRef: "upper", HeadSHA: strings.Repeat("b", 40), BaseRef: "lower", State: "open"},
		{Repo: "acme/widgets", Number: 3, HeadRef: "gone", HeadSHA: strings.Repeat("c", 40), BaseRef: "main", State: "closed"},
	} {
		if err := UpsertPullRequestHead(ctx, r.pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	scope, err := r.readinessRepo(ctx, repo, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	approved := json.RawMessage(`"APPROVED"`)
	for _, row := range []struct {
		name      string
		pull      windowGitHubPull
		ref       string
		candidate bool
	}{
		{"on the trunk", windowGitHubPull{Number: 1, State: "OPEN", BaseRef: "main"}, "main", true},
		{"on another open pull request's head branch", windowGitHubPull{Number: 2, State: "OPEN", BaseRef: "lower"}, "main", true},
		{"on a closed pull request's head branch", windowGitHubPull{Number: 4, State: "OPEN", BaseRef: "gone"}, "gone", false},
		{"on a branch no pull request heads", windowGitHubPull{Number: 5, State: "OPEN", BaseRef: "release"}, "release", false},
		{"in a GitHub stack", windowGitHubPull{Number: 6, State: "OPEN", BaseRef: "upper", Stack: &windowStack{Number: 9, BaseRef: "main"}}, "main", true},
		{"whose stack is not read", windowGitHubPull{Number: 7, State: "OPEN", BaseRef: "lower", StackUnread: true}, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.pull.ReviewDecision = approved
			if ref := scope.rulesRef(row.pull); ref != row.ref {
				t.Fatalf("#%d is read under the rules of %q, want %q", row.pull.Number, ref, row.ref)
			}
			if candidate := scope.candidate(row.pull); candidate != row.candidate {
				t.Fatalf("#%d is a candidate for a full read: %t, want %t", row.pull.Number, candidate, row.candidate)
			}
		})
	}
}

// TestDeliveryReadsTheRulesOfTheTrunkTheWindowGivesAChainMadeByHand puts delivery's readiness read
// and the window on the same stored facts of a repository's open pull requests. For each pull
// request, delivery reads the rules (rulesRef) of the trunk the window judges it on
// (mergewindow.Trunks of the snapshot delivery gives the window): a chain made by hand to the
// default branch, one above a GitHub stack on another trunk, one that a sibling forks, one above a
// branch a fork or a pull request from a repository not read heads too, one above a layer whose
// stack is not read, and one above a closed pull request.
func TestDeliveryReadsTheRulesOfTheTrunkTheWindowGivesAChainMadeByHand(t *testing.T) {
	t.Parallel()
	type open struct {
		n          int
		head, base string
		stack      string // the trunk of its GitHub stack, "?" where its stack is not read
		from       string // the repository of its head branch, where it was read
		closed     bool
	}
	for _, row := range []struct {
		name string
		prs  []open
		want map[int]string
	}{
		{"a chain to the default branch",
			[]open{{n: 1, head: "l1", base: "main"}, {n: 2, head: "l2", base: "l1"}, {n: 3, head: "l3", base: "l2"}},
			map[int]string{1: "main", 2: "main", 3: "main"}},
		{"above a GitHub stack whose trunk is release",
			[]open{{n: 1, head: "r1", base: "release", stack: "release"}, {n: 2, head: "r2", base: "r1"}},
			map[int]string{1: "release", 2: "release"}},
		{"beside a sibling on the same branch",
			[]open{{n: 1, head: "l1", base: "main"}, {n: 2, head: "l2", base: "l1"}, {n: 3, head: "l3", base: "l1"}},
			map[int]string{1: "main", 2: "l1", 3: "l1"}},
		{"above a branch a fork heads too",
			[]open{{n: 1, head: "l1", base: "main", from: "acme/widgets"}, {n: 2, head: "l1", base: "release", from: "stranger/widgets"}, {n: 3, head: "l2", base: "l1"}},
			map[int]string{1: "main", 2: "release", 3: "main"}},
		{"above a branch a pull request from a repository not read heads too",
			[]open{{n: 1, head: "l1", base: "release"}, {n: 2, head: "l1", base: "main"}, {n: 3, head: "l2", base: "l1"}},
			map[int]string{1: "release", 2: "main", 3: "l1"}},
		{"above a layer whose stack is not read",
			[]open{{n: 1, head: "l1", base: "main"}, {n: 2, head: "l2", base: "l1", stack: "?"}, {n: 3, head: "l3", base: "l2"}},
			map[int]string{1: "main", 2: "", 3: "l2"}},
		{"above a closed pull request",
			[]open{{n: 1, head: "l1", base: "main", closed: true}, {n: 2, head: "l2", base: "l1"}},
			map[int]string{2: "l1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, _ := newReadinessTestReconcile(t)
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ('acme/widgets', 'main', 'base', '{}', now())
				on conflict (repo) do update set default_branch = excluded.default_branch`); err != nil {
				t.Fatal(err)
			}
			pulls := map[int]windowGitHubPull{}
			for _, p := range row.prs {
				sha, state := fmt.Sprintf("head-%d", p.n), "open"
				if p.closed {
					state = "closed"
				}
				if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{Repo: "acme/widgets", Number: p.n, HeadSHA: sha, HeadRef: p.head, BaseRef: p.base, State: state}); err != nil {
					t.Fatalf("seed #%d: %v", p.n, err)
				}
				if p.closed {
					continue
				}
				payload := map[string]any{"kind": "pr", "action": "opened", "number": fmt.Sprint(p.n),
					"head_sha": sha, "head_ref": p.head, "base_ref": p.base, "draft": "false", "stack_read": "true"}
				if p.from != "" {
					payload["head_repo"] = p.from
				}
				pull := windowGitHubPull{Number: p.n, State: "OPEN", BaseRef: p.base}
				switch p.stack {
				case "":
				case "?":
					pull.StackUnread = true
				default:
					payload["stack_number"], payload["stack_base_ref"] = "9", p.stack
					pull.Stack = &windowStack{Number: 9, BaseRef: p.stack}
				}
				recordWindowPayload(t, ctx, r.pool, payload)
				if pull.StackUnread {
					if _, err := r.pool.Exec(ctx, `
						update pull_request_window_facts set unread = array_append(unread, $1) where repo = 'acme/widgets' and number = $2`,
						mergewindow.UnreadStack, p.n); err != nil {
						t.Fatal(err)
					}
				}
				pulls[p.n] = pull
			}
			s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
			if err != nil {
				t.Fatal(err)
			}
			trunks := mergewindow.Trunks(s)
			scope, err := r.readinessRepo(ctx, repo, "main", nil)
			if err != nil {
				t.Fatal(err)
			}
			for n, want := range row.want {
				got := scope.rulesRef(pulls[n])
				if got != want {
					t.Errorf("delivery reads #%d under the rules of %q, want %q", n, got, want)
				}
				window := ""
				if trunk, ok := trunks[n]; ok && trunk.Known && !pulls[n].StackUnread {
					window = trunk.Branch
				} else if !ok {
					t.Errorf("UNKNOWN: the window's snapshot holds no #%d", n)
				}
				if got != window {
					t.Errorf("delivery reads #%d under the rules of %q, but the window judges it on the trunk %q", n, got, window)
				}
			}
		})
	}
}
