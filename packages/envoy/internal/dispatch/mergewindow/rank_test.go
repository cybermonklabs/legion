package mergewindow_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func issueAt(project string, place int) mergewindow.DeliveryRank {
	own := deliveryrank.Base{Issue: fmt.Sprintf("%s-%d", project, place), Project: project, Board: fmt.Sprintf("%04d", place)}
	return rankOf(own, own)
}

func rankOf(own, effective deliveryrank.Base) mergewindow.DeliveryRank {
	return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: own.Issue, Project: own.Project,
		Ranked: deliveryrank.Ranked{Own: own, Effective: effective}}
}

func inherits(r, from mergewindow.DeliveryRank) mergewindow.DeliveryRank {
	r.Ranked.Effective = from.Ranked.Effective
	return r
}

var noIssue = mergewindow.DeliveryRank{Known: true}

func TestDeliveryRank(t *testing.T) {
	t.Parallel()
	first, later := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)
	base := func(key, board string, made time.Time) deliveryrank.Base {
		project, _, _ := strings.Cut(key, "-")
		return deliveryrank.Base{Issue: key, Project: project, Board: board, CreatedAt: made}
	}
	own := func(key, board string, made time.Time) mergewindow.DeliveryRank {
		return rankOf(base(key, board, made), base(key, board, made))
	}
	p0, p3 := 0, 3
	at := func(r mergewindow.DeliveryRank, priority *int) mergewindow.DeliveryRank {
		r.Priority = priority
		return r
	}
	for _, row := range []struct {
		name string
		a, b mergewindow.DeliveryRank
		want mergewindow.Order
	}{
		{"a board place above, across projects", own("OTHER-9", "B", later), own("ACME-1", "C", first), mergewindow.Above},
		{"board rank compares bytes", own("ACME-2", "B", first), own("ACME-3", "a", first), mergewindow.Above},
		{"at one board rank string, the one made first, across projects", own("OTHER-9", "M", first), own("ACME-1", "M", later), mergewindow.Above},
		{"at one board rank and time, the key", own("ACME-9", "M", first), own("OTHER-1", "M", first), mergewindow.Above},
		{"a P3 board place above a P0, across projects", at(own("ACME-1", "B", first), &p3), at(own("OTHER-1", "C", first), &p0), mergewindow.Above},
		{"a P3 board place above a P0 of one project", at(own("ACME-4", "D", first), &p3), at(own("ACME-5", "E", first), &p0), mergewindow.Above},
		{"an inherited rank above another's own", rankOf(base("ACME-9", "Z", first), base("ACME-1", "A", first)), own("OTHER-2", "M", first), mergewindow.Above},
		{"at one effective rank, the own rank", rankOf(base("ACME-9", "Z", first), base("ACME-1", "A", first)), rankOf(base("OTHER-2", "Y", first), base("ACME-1", "A", first)), mergewindow.Below},
		{"an issue above no issue", own("ACME-1", "Z", later), noIssue, mergewindow.Above},
		{"two with no issue are equal", noIssue, noIssue, mergewindow.Equal},
		{"one issue's two pull requests are equal", own("ACME-1", "M", first), own("ACME-1", "M", first), mergewindow.Equal},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := mergewindow.CompareRank(row.a, row.b); got != row.want {
				t.Fatalf("CompareRank(a, b) = %v, want %v", got, row.want)
			}
			reverse := map[mergewindow.Order]mergewindow.Order{mergewindow.Above: mergewindow.Below, mergewindow.Below: mergewindow.Above, mergewindow.Equal: mergewindow.Equal}[row.want]
			if got := mergewindow.CompareRank(row.b, row.a); got != reverse {
				t.Fatalf("CompareRank(b, a) = %v, want %v", got, reverse)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFingerprintHashesTheRankButNotThePriority(t *testing.T) {
	t.Parallel()
	p0, p3 := 0, 3
	snapshot := func(r mergewindow.DeliveryRank, priority *int) mergewindow.Snapshot {
		r.Priority = priority
		return window(pull(1, r), pull(2, issueAt("ACME", 50)))
	}
	own := issueAt("ACME", 20)
	high := snapshot(own, &p0)
	fingerprint := mergewindow.FingerprintOf("build", high)
	for _, other := range []struct {
		name     string
		priority *int
	}{{"P3", &p3}, {"no priority", nil}} {
		if mergewindow.FingerprintOf("build", snapshot(own, other.priority)) != fingerprint {
			t.Fatalf("#1's priority moved from P0 to %s alone, and the fingerprint moved", other.name)
		}
	}
	if high.PullRequests[0].Rank.Priority != &p0 {
		t.Fatal("after its fingerprint the snapshot no longer carries #1's priority, P0, for its readers")
	}
	if mergewindow.FingerprintOf("build", snapshot(inherits(own, issueAt("OTHER", 10)), &p0)) == fingerprint {
		t.Fatal("#1 took OTHER-10's rank, and the fingerprint stayed")
	}
}

func TestTheEvaluatorRanksByTheLoadersEffectiveRank(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	w := &writes{h: h}
	h.Issue("OTHER-10", "OTHER", -1, "0010")
	h.Issue("ACME-90", "ACME", -1, "0090")
	h.Issue("ACME-50", "ACME", -1, "0050")
	h.BlockedBy("OTHER-10", "ACME-90")
	base := h.Origin.SHA("main")
	l := h.Commit(base, "l edits s", map[string]string{"s.txt": "l\n"})
	k := h.Commit(base, "k edits s", map[string]string{"s.txt": "k\n"})
	for n, head := range map[int]string{1: l, 2: k} {
		h.Open(n, map[int]string{1: "ACME-90", 2: "ACME-50"}[n], head, fmt.Sprintf("b%d", n), "main")
		h.Approve(n, head)
		h.Settle(n, head)
	}
	h.Pass()
	posted := w.require(t, "L at the rank of OTHER-10, which waits on it", create(l, "success", freeTitle(1)), create(k, "failure", "Held by #1"))
	for _, p := range posted {
		if p.Head == k && !strings.Contains(p.Summary, "#1 (ACME-90 at board rank 0090, inheriting the rank of OTHER-10 at board rank 0010, which waits on it through blocked_by;") {
			t.Fatalf("K's summary %q does not name the rank L inherits", p.Summary)
		}
	}
	h.Done("OTHER-10")
	h.Pass()
	w.require(t, "OTHER-10 done", create(l, "failure", "Held by #2"), create(k, "success", freeTitle(2)))
	h.Dependents("ACME-50", "FAN", deliveryrank.MaxClosure+1)
	h.Pass()
	unread := "Not judged: the delivery rank of the Dispatch issue of #2 (the dependency closure exceeds the delivery rank issue limit)"
	w.require(t, "K's rank past the loader's bound", retitle(l, unread), create(k, "failure", unread))
}

func TestTheCheckRunNamesNothingOfAPrivateProjectsPlace(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	type issue struct{ key, project, board string }
	for _, row := range []struct {
		name                     string
		own, waiter              issue
		forbidden                []string
		whilePrivate, oncePublic string
	}{
		{
			name:         "a rank inherited from an issue of a private project",
			own:          issue{"ACME-90", "ACME", "R0090"},
			waiter:       issue{"PRIV-10", "PRIV", "R0010"},
			forbidden:    []string{"PRIV", "R0010"},
			whilePrivate: "#1 (ACME-90 at board rank R0090, inheriting a higher rank from an unfinished issue that waits on it through blocked_by;",
			oncePublic:   "#1 (ACME-90 at board rank R0090, inheriting the rank of PRIV-10 at board rank R0010, which waits on it through blocked_by;",
		},
		{
			name:         "an own issue of a private project",
			own:          issue{"PRIV-20", "PRIV", "R0020"},
			waiter:       issue{"ACME-10", "ACME", "R0010"},
			forbidden:    []string{"PRIV", "R0020"},
			whilePrivate: "#1 (an issue of a private project, inheriting the rank of ACME-10 at board rank R0010, which waits on it through blocked_by;",
			oncePublic:   "#1 (PRIV-20 at board rank R0020, inheriting the rank of ACME-10 at board rank R0010, which waits on it through blocked_by;",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := mergewindowtest.NewHarness(t, storetest.Open(t))
			h.SetPrivate(true)
			w := &writes{h: h}
			h.Exec(`insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'PRIV', 'alice', 'private')`)
			for _, i := range []issue{row.waiter, row.own, {"ACME-50", "ACME", "R0050"}} {
				h.Issue(i.key, i.project, -1, i.board)
			}
			h.BlockedBy(row.waiter.key, row.own.key)
			base := h.Origin.SHA("main")
			p := h.Commit(base, "p edits s", map[string]string{"s.txt": "p\n"})
			k := h.Commit(base, "k edits s", map[string]string{"s.txt": "k\n"})
			for n, head := range map[int]string{1: p, 2: k} {
				h.Open(n, map[int]string{1: row.own.key, 2: "ACME-50"}[n], head, fmt.Sprintf("b%d", n), "main")
				h.Approve(n, head)
				h.Settle(n, head)
			}
			h.Pass()
			for _, run := range w.require(t, "PRIV private", create(p, "success", freeTitle(1)), create(k, "failure", "Held by #1")) {
				for _, private := range row.forbidden {
					if strings.Contains(run.Title, private) || strings.Contains(run.Summary, private) {
						t.Fatalf("the run at %s, %q, reads %q: it names %s, of the private project PRIV", run.Head, run.Title, run.Summary, private)
					}
				}
				if !strings.Contains(run.Summary, row.whilePrivate) {
					t.Fatalf("the run at %s reads %q; while PRIV is private, want #1's line %q", run.Head, run.Summary, row.whilePrivate)
				}
			}
			h.Exec(`update projects set visibility = 'public' where key = 'PRIV'`)
			h.Pass()
			for _, run := range w.require(t, "PRIV public", patch(p), patch(k)) {
				if !strings.Contains(run.Summary, row.oncePublic) {
					t.Fatalf("the run at %s reads %q; once PRIV is public, want #1's line %q", run.Head, run.Summary, row.oncePublic)
				}
			}
		})
	}
}
