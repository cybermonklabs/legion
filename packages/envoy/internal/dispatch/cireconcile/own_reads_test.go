package cireconcile

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Each whole read Dispatch makes of a head that owes a contract read, a verify read and the
// reconcile pass's alike, is the head's read answer at the evidence sequence read before GitHub.
// An ordinary read answers there and deletes the request, and no contract read of the head
// follows. Two completions that differ and commit after that sequence leave the run unresolved
// through the answer, and the head still asks. A read GitHub refused the statuses list or the workflow
// runs of gives a partial answer, not complete. A failed later page of the check-run listing gives
// no answer, and the request stays.
func TestDispatchsOwnWholeReadsAnswerTheAsk(t *testing.T) {
	t.Parallel()
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	queued := fullRun(gitHubRepository, headSHA, 2, "test", "queued", "", "2026-11-05T02:01:00Z")
	passed := fullRun(gitHubRepository, headSHA, 2, "test", "completed", "success", "2026-11-05T02:01:00Z")
	failed := fullRun(gitHubRepository, headSHA, 2, "test", "completed", "failure", "2026-11-05T02:01:00Z")
	callers := []struct {
		name string
		read func(h *harness)
	}{
		{"a verify read", func(h *harness) {
			pull := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: "7", SHA: headSHA}
			h.waitListed(pull, h.mustPutVerifyRequest(h.ciBucket(), pull, 1))
			h.verifyPass()
		}},
		{"the reconcile pass", func(h *harness) {
			h.seedHead(gitHubRepository, 7, headSHA, "open", longAgo)
			h.pass()
		}},
	}
	rows := []struct {
		name  string
		serve func(h *harness)
		check func(t *testing.T, h *harness, boundary uint64)
	}{
		{"an ordinary read", nil, func(t *testing.T, h *harness, boundary uint64) {
			source := h.mustEvidenceOf(head)
			if !source.AnswersRead || source.Read == nil || source.Read.Boundary != boundary || !source.Complete {
				t.Fatalf("the read left the evidence %+v, want a complete answer at the sequence %d read before GitHub", source, boundary)
			}
			if h.asked(head) {
				t.Fatal("the read left the request the head's webhook put")
			}
		}},
		{"a differing completion after the sequence", func(h *harness) {
			h.afterBoundary(func() {
				h.post("check_run", webhookBody("check_run", passed), "d2")
				h.post("check_run", webhookBody("check_run", failed), "d3")
			})
		}, func(t *testing.T, h *harness, _ uint64) {
			source := h.mustEvidenceOf(head)
			if !source.AnswersRead || len(source.Record.CheckRuns) != 1 || !source.Record.CheckRuns[0].Unresolved || !h.asked(head) {
				t.Fatalf("the read left the evidence %+v (a request: %t), want the run unresolved and a read asked", source, h.asked(head))
			}
		}},
		{"refused statuses", func(h *harness) {
			h.github.refuseStatuses(gitHubRepository, headSHA)
		}, partialAnswer(head, "the head's statuses list was not read")},
		{"refused workflow runs", func(h *harness) {
			h.github.answerStatus("/repos/"+gitHubRepository+"/actions/runs", http.StatusBadGateway)
		}, partialAnswer(head, "the head's workflow runs were not read")},
		{"a failed later page", func(h *harness) {
			runs := []object{passed}
			for id := int64(1000); id < 1100; id++ {
				runs = append(runs, fullRun(gitHubRepository, headSHA, id, fmt.Sprintf("job-%d", id), "completed", "success", "2026-11-05T02:00:00Z"))
			}
			h.github.setCheckRuns(gitHubRepository, headSHA, runs...)
			h.github.mu.Lock()
			h.github.beforeAnswer = func(r *http.Request) {
				if r.URL.Path == checkRunsPath && pageNumberOf(r.URL) == "1" {
					h.github.failNext(checkRunsPath)
				}
			}
			h.github.mu.Unlock()
		}, func(t *testing.T, h *harness, _ uint64) {
			if source := h.mustEvidenceOf(head); source.AnswersRead || source.Read != nil {
				t.Fatalf("a read whose check listing failed at its second page left the evidence %+v, want no answer", source)
			}
			if !h.asked(head) {
				t.Fatal("a read whose check listing failed deleted the request")
			}
		}},
	}
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			t.Parallel()
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					h := newEvidenceHarness(t, evidenceBucket())
					h.grant("statuses", "actions")
					h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
					h.post("check_run", webhookBody("check_run", queued), "d1")
					if !h.asked(head) {
						t.Fatal("the head's first webhook asked no read")
					}
					boundary := h.mustEvidenceOf(head).Seq
					h.github.setCheckRuns(gitHubRepository, headSHA, passed)
					if row.serve != nil {
						row.serve(h)
					}
					advance := h.clockAt(harnessStart)
					caller.read(h)
					row.check(t, h, boundary)
					if row.name != "an ordinary read" {
						return
					}
					before := len(h.answeredLines(head))
					advance(ReadRequestInterval)
					h.verifyPass()
					if lines := h.answeredLines(head); len(lines) != before {
						t.Fatalf("a contract read of the head followed its own read: %v", lines[before:])
					}
				})
			}
		})
	}
}

// partialAnswer checks that a read left a partial answer of head, not complete, naming cause.
func partialAnswer(head cievidence.Head, cause string) func(*testing.T, *harness, uint64) {
	return func(t *testing.T, h *harness, boundary uint64) {
		t.Helper()
		source := h.mustEvidenceOf(head)
		if !source.AnswersRead || source.Complete || source.Read == nil || source.Read.Boundary != boundary || !strings.Contains(source.Unreadable, cause) {
			t.Fatalf("the read left the evidence %+v, want a partial answer at %d, not complete, naming %q", source, boundary, cause)
		}
	}
}

// pageNumberOf is the page a listing request names, "1" where it names none.
func pageNumberOf(u *url.URL) string {
	if page := u.Query().Get("page"); page != "" {
		return page
	}
	return "1"
}

// The line of an answer to a contract read request names the request's reason.
func TestTheAnswerLineNamesTheRequestsReason(t *testing.T) {
	t.Parallel()
	head := cievidence.Head{Owner: gitHubOwner, Repo: gitHubName, SHA: headSHA}
	h := newEvidenceHarness(t, evidenceBucket())
	h.grant("statuses", "actions")
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.post("check_run", webhookBody("check_run", fullRun(gitHubRepository, headSHA, 2, "test", "queued", "", "2026-11-05T02:01:00Z")), "d1")
	h.clockAt(harnessStart)
	h.verifyPass()
	if line := h.answeredLine(head); line["reason"] != "a record made for an unknown head" {
		t.Fatalf("the answer's line is %v, want the request's reason", line)
	}
}
