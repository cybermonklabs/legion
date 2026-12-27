package delivery

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

type readThroughCut struct {
	name          string
	kind          CallKind
	pull          string
	tokenLifetime time.Duration
	waits         bool
	scenario      func(t *testing.T, r *cutRig)
	cut           func(t *testing.T, r *cutRig) <-chan struct{}
}

func readThroughOpenPull(t *testing.T, r *cutRig) {
	t.Helper()
	r.fake.handle("GET /repos/acme/widgets/commits/"+cutRigCommit+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{cutRigPull(62, cutRigCommit, "Tidy the build", "open")})
	})
	r.fake.handle("GET /repos/acme/widgets/pulls/62/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, cutRigCommits([2]string{cutRigCommit, r.issue + ": the work"}))
	})
}

func readThroughComparedPull(t *testing.T, r *cutRig) {
	t.Helper()
	r.fake.handle("GET /repos/acme/widgets/commits/"+cutRigCommit+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{cutRigPull(62, cutRigCommit, "Tidy the build", "open")})
	})
	r.fake.handle("GET /repos/acme/widgets/pulls/62/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, cutRigCommits([2]string{cutRigPastCommit, r.issue + ": the work"}))
	})
	r.fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"total_commits": 1, "commits": cutRigCommits([2]string{cutRigCommit, r.issue + ": the work"})})
	})
}

func readThroughParentPulls(t *testing.T, r *cutRig, numbers ...int) {
	t.Helper()
	pulls := []any{cutRigPull(61, cutRigCommit, r.issue+" the work", "open")}
	r.fake.handle("GET /repos/acme/widgets/pulls/61/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	for _, number := range numbers {
		pulls = append(pulls, parentPullJSON(number, "Fix the popup", "legion/"+r.issue, fmt.Sprintf("%040d", number), "open"))
		r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", parentRepo, number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{})
		})
		r.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d/commits", forkRepo, number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, []any{})
		})
	}
	r.fake.handle("GET /repos/acme/widgets/commits/"+cutRigCommit+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, pulls)
	})
	serveForkOf(t, r.fake, forkRepo, parentRepo)
}

func readThroughClosedOnly(t *testing.T, r *cutRig) {
	t.Helper()
	r.fake.handle("GET /repos/acme/widgets/commits/"+cutRigCommit+"/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{cutRigPull(61, cutRigCommit, r.issue+" the work", "open"), cutRigPull(63, cutRigCommit, "Tidy the build", "closed")})
	})
	r.fake.handle("GET /repos/acme/widgets/pulls/61/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	r.fake.handle("GET /repos/acme/widgets/pulls/63/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, cutRigCommits([2]string{cutRigCommit, "Tidy the build"}))
	})
}

func heldFirst(asked string) func(t *testing.T, r *cutRig) <-chan struct{} {
	return func(t *testing.T, r *cutRig) <-chan struct{} {
		r.holds(holdFirst(asked))
		return r.arrived
	}
}

// TestARecordedResultsReadThroughTheDeadlineCutWritesNoRowAndEndsTheHold is the recorded
// read-through's column of the cut matrix: a cut of each call it makes writes no head row, ends
// the answered hold of its commit so the next read asks GitHub, answers the call it cut, and the
// next healthy read-through writes what a read of the same GitHub that nothing cut writes.
func TestARecordedResultsReadThroughTheDeadlineCutWritesNoRowAndEndsTheHold(t *testing.T) {
	t.Parallel()
	pulls := "GET /repos/acme/widgets/commits/" + cutRigCommit + "/pulls"
	for _, row := range []readThroughCut{
		{
			name: "C2 the token mint for the asked repository", kind: CallMint, tokenLifetime: time.Minute,
			scenario: readThroughOpenPull, cut: heldFirst("POST /app/installations/1/access_tokens"),
		},
		{
			name: "C3 the pulls list page", kind: CallPullsList, tokenLifetime: time.Hour,
			scenario: readThroughOpenPull, cut: heldFirst(pulls),
		},
		{
			name: "C4 the fork's parent repository read", kind: CallForkParent, pull: "acme/widgets#63", tokenLifetime: time.Hour,
			scenario: func(t *testing.T, r *cutRig) { readThroughParentPulls(t, r, 63) },
			cut:      heldFirst("GET /repos/acme/widgets"),
		},
		{
			name: "C6 the parent's token mint", kind: CallParentMint, pull: "acme/widgets#63", tokenLifetime: time.Minute,
			scenario: func(t *testing.T, r *cutRig) { readThroughParentPulls(t, r, 63) },
			cut: func(t *testing.T, r *cutRig) <-chan struct{} {
				r.holds(holdFirstAfter("GET /repos/"+parentRepo+"/installation", "POST /app/installations/1/access_tokens"))
				return r.arrived
			},
		},
		{
			name: "C7 a pull request's commit pages", kind: CallCommitPages, pull: "acme/widgets#62", tokenLifetime: time.Hour,
			scenario: readThroughOpenPull, cut: heldFirst("GET /repos/acme/widgets/pulls/62/commits"),
		},
		{
			name: "C8 a pull request's compare pages", kind: CallComparePages, pull: "acme/widgets#62", tokenLifetime: time.Hour,
			scenario: readThroughComparedPull, cut: heldFirst("GET /repos/acme/widgets/compare/main..." + cutRigCommit),
		},
		{
			name: "C9 the wait to try the pulls list again after a 502", kind: CallPullsList, tokenLifetime: time.Hour, waits: true,
			scenario: func(t *testing.T, r *cutRig) {
				readThroughOpenPull(t, r)
				r.answerStatusOnce(pulls, http.StatusBadGateway)
			},
		},
		{
			name: "C10 a 504 of the commit pages the deadline keeps from being tried again", kind: CallCommitPages, pull: "acme/widgets#62",
			tokenLifetime: time.Hour, waits: true,
			scenario: func(t *testing.T, r *cutRig) {
				readThroughOpenPull(t, r)
				r.answerStatusOnce("GET /repos/acme/widgets/pulls/62/commits", http.StatusGatewayTimeout)
			},
		},
		{
			name: "C16 the installation lookup inside the mint", kind: CallInstallationLookup, tokenLifetime: time.Minute,
			scenario: readThroughOpenPull, cut: heldFirst("GET /repos/acme/widgets/installation"),
		},
		{
			name: "C17 the installation grant read inside the mint", kind: CallGrantRead, tokenLifetime: time.Minute,
			scenario: func(t *testing.T, r *cutRig) {
				readThroughOpenPull(t, r)
				r.primeGrantRead(t)
			},
			cut: heldFirst("GET /app/installations/1"),
		},
		{
			name: "N1 a parent lookup that answers 500 and then one the deadline cuts", kind: CallForkParent, pull: "acme/widgets#64", tokenLifetime: time.Hour,
			scenario: func(t *testing.T, r *cutRig) {
				readThroughParentPulls(t, r, 63, 64)
				r.answerStatusOnce("GET /repos/acme/widgets", http.StatusInternalServerError)
			},
			cut: func(t *testing.T, r *cutRig) <-chan struct{} {
				r.holds(holdNth("GET /repos/acme/widgets", 2))
				return r.arrived
			},
		},
		{
			name: "X1 a parent mint the deadline cuts and then a parent installation lookup that answers 500", kind: CallParentMint,
			pull: "acme/widgets#63", tokenLifetime: time.Minute,
			scenario: func(t *testing.T, r *cutRig) {
				readThroughParentPulls(t, r, 63, 64)
				lookups := 0
				r.answers(func(w http.ResponseWriter, req *http.Request) bool {
					if askedFor(req) != "GET /repos/"+parentRepo+"/installation" {
						return false
					}
					lookups++
					if lookups < 3 {
						return false
					}
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"message":"Internal Server Error"}`)
					return true
				})
			},
			cut: func(t *testing.T, r *cutRig) <-chan struct{} {
				r.holds(holdFirstAfter("GET /repos/"+parentRepo+"/installation", "POST /app/installations/1/access_tokens"))
				return r.arrived
			},
		},
		{
			name: "N6 a cut of only a closed, unmerged pull request's history", kind: CallCommitPages, pull: "acme/widgets#63", tokenLifetime: time.Hour,
			scenario: readThroughClosedOnly, cut: heldFirst("GET /repos/acme/widgets/pulls/63/commits"),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCutRig(t, row.tokenLifetime)
			waits := newStoppedWaits()
			attributor := NewAttributor()
			if row.waits {
				attributor = attributor.WithPageWaits(waits)
			}
			row.scenario(t, r)
			oracle, oracleCtx := deliveryTestPool(t)
			seedHeadIssue(t, oracleCtx, oracle, 1)
			seedHeadIssue(t, oracleCtx, oracle, 2)
			r.holdAnswered(t, forkRepo, cutRigCommit)
			var arrived <-chan struct{} = waits.waiting
			if row.cut != nil {
				arrived = row.cut(t, r)
			}
			type answer struct {
				written int
				err     error
			}
			cut := cutWhenHeld(t, r, arrived, func(ctx context.Context) answer {
				written, _, err := attributor.ReadThroughCommitPulls(ctx, r.pool, r.client, nil, forkRepo, cutRigCommit, time.Now())
				return answer{written: written, err: err}
			})
			if cut.written != 0 {
				t.Errorf("the read-through the deadline cut wrote %d rows, want none", cut.written)
			}
			if rows := storedHeadRows(t, r.ctx, r.pool); rows != "" {
				t.Errorf("the read-through the deadline cut left the rows\n%s\nwant none", rows)
			}
			wantCutNamed(t, cut.err, row.kind, row.pull)
			if heldAnswered(t, r.ctx, r.pool, forkRepo, cutRigCommit) {
				t.Error("the read-through the deadline cut left the commit's answered hold, so the next results read asks GitHub nothing")
			}
			r.holds(nil)
			r.answers(nil)
			healthy := NewAttributor()
			if _, _, err := healthy.ReadThroughCommitPulls(r.ctx, r.pool, r.client, nil, forkRepo, cutRigCommit, time.Now()); err != nil {
				t.Fatalf("the healthy read-through after the cut: %v", err)
			}
			if _, _, err := healthy.ReadThroughCommitPulls(oracleCtx, oracle, r.client, nil, forkRepo, cutRigCommit, time.Now()); err != nil {
				t.Fatalf("the read-through of the same GitHub that nothing cut: %v", err)
			}
			if got, want := storedHeadRows(t, r.ctx, r.pool), storedHeadRows(t, oracleCtx, oracle); got != want || want == "" {
				t.Errorf("the healthy read-through after the cut left\n%s\nwant what a read nothing cut leaves:\n%s", got, want)
			}
		})
	}
}

func TestARecordedResultsReadThroughThatNoCallOfWasCutStoresItsRows(t *testing.T) {
	t.Parallel()
	r := newCutRig(t, time.Hour)
	readThroughOpenPull(t, r)
	r.holdAnswered(t, forkRepo, cutRigCommit)
	written, _, err := NewAttributor().ReadThroughCommitPulls(r.deadline(), r.pool, r.client, nil, forkRepo, cutRigCommit, time.Now())
	if err != nil || written != 1 {
		t.Fatalf("the whole read-through wrote %d rows, %v; want pull request 62's one", written, err)
	}
	if rows := storedHeadRows(t, r.ctx, r.pool); !strings.Contains(rows, "acme/widgets#62 at "+cutRigCommit+" open issue "+r.issue+" complete true") {
		t.Errorf("the whole read-through left the rows\n%s\nwant pull request 62 at the commit, credited to %s", rows, r.issue)
	}
}
