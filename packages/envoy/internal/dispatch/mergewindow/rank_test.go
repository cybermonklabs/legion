package mergewindow_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// issueAt is the known rank of the issue of project at place on the board, which inherits no
// rank: its key names the place (ACME-20), its board rank is the place zero-padded, so the byte
// order of board ranks is the order of places, and it was made at the zero time. Two pull requests
// at one place of one project are of one issue.
func issueAt(project string, place int) mergewindow.DeliveryRank {
	own := deliveryrank.Base{Issue: fmt.Sprintf("%s-%d", project, place), Project: project, Board: fmt.Sprintf("%04d", place)}
	return rankOf(own, own)
}

// rankOf is the known rank of own's issue at the effective rank effective.
func rankOf(own, effective deliveryrank.Base) mergewindow.DeliveryRank {
	return mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: own.Issue, Project: own.Project,
		Ranked: deliveryrank.Ranked{Own: own, Effective: effective}}
}

// inherits is r, the rank of an unfinished start prerequisite, at the effective rank of from, an
// issue that waits on it.
func inherits(r, from mergewindow.DeliveryRank) mergewindow.DeliveryRank {
	r.Ranked.Effective = from.Ranked.Effective
	return r
}

// noIssue is the known rank of a pull request with no Dispatch issue.
var noIssue = mergewindow.DeliveryRank{Known: true}

// Each row compares a pair both ways, so a rule that answered the first order right and the
// second wrong fails: one board order across projects, board rank as bytes, then creation time,
// then key; the effective rank before the own rank; an issue above a pull request with no issue;
// and no priority, so two issues whose priorities stand opposite to their board places compare by
// their places.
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

// A pass judges a snapshot again only when what its verdicts read changed: a change of #1's
// priority alone, which no rule reads, leaves the fingerprint as it was, and the snapshot still
// carries that priority for its readers; #1 inheriting another issue's rank moves it.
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

// Through the evaluator, each pull request's rank is its issue's rank as deliveryrank's loader
// reads it. L (ACME-90, #1) is an unfinished start prerequisite of OTHER-10, at place 10, and the
// unrelated K (ACME-50, #2) conflicts with it: L takes OTHER-10's place, so it holds K, and K's
// line names whose rank L takes. Once OTHER-10 is done, its link lends nothing, and K holds L. Then
// K's issue and ACME-51 block each other, a cycle the loader refuses: K's rank is not read, so
// neither gets a new success, and each run names that rank and why. Negative controls: a window
// that reads each issue's own row leaves K free and L held at the first pass; one that reads an
// unread rank as the lowest frees L at the last.
func TestTheEvaluatorRanksByTheLoadersEffectiveRank(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Evaluator.FactWait = -1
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
	h.Issue("ACME-51", "ACME", -1, "0051")
	h.BlockedBy("ACME-50", "ACME-51")
	h.BlockedBy("ACME-51", "ACME-50")
	h.Pass()
	const cycle = "the delivery rank of the Dispatch issue of #2 (the delivery rank dependency closure contains a cycle)"
	w.require(t, "K's rank in a cycle", create(l, "action_required", "Not judged: #1 waits for whether #2 holds it; "+cycle),
		create(k, "action_required", "Not judged: #2 waits for the delivery rank of its Dispatch issue (the delivery rank dependency closure contains a cycle)"))
}

func TestTheEvaluatorRanksAChildByItsOwnPlace(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	h := mergewindowtest.NewHarness(t, storetest.Open(t))
	h.Issue("ACME-10", "ACME", 2, "0010")
	h.Issue("ACME-50", "ACME", 2, "0050")
	h.Issue("ACME-90", "ACME", 2, "0090")
	h.Exec(`update issues set parent_key = 'ACME-10' where key = 'ACME-90'`)

	base := h.Origin.SHA("main")
	child := h.Commit(base, "child edits s", map[string]string{"s.txt": "child\n"})
	other := h.Commit(base, "other edits s", map[string]string{"s.txt": "other\n"})
	h.Open(1, "ACME-90", child, "child", "main")
	h.Open(2, "ACME-50", other, "other", "main")
	h.Approve(1, child)
	h.Approve(2, other)
	h.Settle(1, child)
	h.Settle(2, other)
	h.Pass()
	w := &writes{h: h}
	w.require(t, "the child keeps its own place", create(child, "failure", "Held by #2"), create(other, "success", freeTitle(2)))
}

// On a private repository the check run GitHub shows every reader of the repository names nothing
// of an issue of a private project: neither the key nor the board rank of a pull request's own
// issue of a private project, nor an issue of a private project whose rank it inherits, nor that
// issue's board rank. In each row, own, the issue of #1, is an unfinished start prerequisite of
// waiter, one of the two is of the private project PRIV, and the unrelated K (ACME-50, #2)
// conflicts with #1: #1 takes waiter's rank, so it holds K. While PRIV is private, no title or
// summary holds any of forbidden, and each summary holds whilePrivate; once PRIV is public, each
// run's summary is patched to hold oncePublic.
func TestTheCheckRunNamesNothingOfAPrivateProjectsPlace(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	type issue struct{ key, project, board string }
	for _, row := range []struct {
		name string
		// own is the issue of #1, an unfinished start prerequisite of waiter.
		own, waiter issue
		// forbidden is what no title or summary holds while PRIV is private.
		forbidden []string
		// whilePrivate and oncePublic are #1's line in each run's summary while PRIV is private
		// and once it is public.
		whilePrivate, oncePublic string
	}{
		{
			// L (ACME-90, #1) is an unfinished start prerequisite of PRIV-10, of the private project
			// PRIV, at board rank R0010, and the unrelated K (ACME-50, #2) conflicts with it: L takes
			// PRIV-10's rank, so it holds K, and each run says that L inherits a higher rank, while
			// no title or summary names PRIV-10, its project or its board rank. Once PRIV is public,
			// each run's summary is patched to name PRIV-10 at its board rank. Board ranks start with
			// R, which no commit's hexadecimal name holds, so a summary holds R0010 only where it
			// names that rank.
			name:         "a rank inherited from an issue of a private project",
			own:          issue{"ACME-90", "ACME", "R0090"},
			waiter:       issue{"PRIV-10", "PRIV", "R0010"},
			forbidden:    []string{"PRIV", "R0010"},
			whilePrivate: "#1 (ACME-90 at board rank R0090, inheriting a higher rank from an unfinished issue that waits on it through blocked_by;",
			oncePublic:   "#1 (ACME-90 at board rank R0090, inheriting the rank of PRIV-10 at board rank R0010, which waits on it through blocked_by;",
		},
		{
			// The check run writes a pull request's own issue of a private project as an issue of a
			// private project, with neither its key nor its board rank. P (#1) is of PRIV-20, of the
			// private project PRIV, at board rank R0020, an unfinished start prerequisite of ACME-10,
			// at R0010, and the unrelated K (ACME-50, #2) conflicts with it: P takes ACME-10's rank,
			// so it holds K, and each run names the rank P inherits, while no title or summary holds
			// PRIV or R0020. Once PRIV is public, each run's summary is patched to name PRIV-20 at its
			// board rank. Board ranks start with R, which no commit's hexadecimal name holds.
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
