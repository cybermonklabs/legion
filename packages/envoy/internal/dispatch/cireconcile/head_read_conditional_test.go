package cireconcile

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func headReadAnswers(github *fakeGitHub, from int, sha string) (ok, notModified, stale int) {
	for _, request := range github.received()[from:] {
		if !strings.Contains(request.url, "/commits/"+sha+"/") {
			continue
		}
		switch {
		case request.ifNoneMatch == "":
			ok++
		case request.ifNoneMatch == github.etagOf(request.url):
			notModified++
		default:
			stale++
		}
	}
	return ok, notModified, stale
}

func TestTheVerifyLoopsHeadReadIsConditional(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	pull := fakePull{number: 7, sha: headSHA}
	h.github.setCheckRuns(gitHubRepository, headSHA, runAt(pull, 1, "ci-ok", "completed", "success", "2026-12-01T00:05:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, checkSuite(900, "completed", "success", otherApp, "2026-12-01T00:05:00Z"))
	kv := h.ciBucket()
	asked := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA}

	var ok, notModified, stale [2]int
	for i := range 2 {
		revision := h.mustPutVerifyRequest(kv, asked, 1)
		h.waitListed(asked, revision)
		from := h.github.count()

		h.verifyPass()

		ok[i], notModified[i], stale[i] = headReadAnswers(h.github, from, headSHA)
		if state, _, _ := h.record(); state.VerifiedRev != revision {
			t.Fatalf("after verify pass %d the record's VerifiedRev is %d, want its request's revision %d\n%s", i+1, state.VerifiedRev, revision, h.logs.String())
		}
	}
	t.Logf("GitHub's answers to the head reads of two verify passes over an unchanged head: first pass %d 200, %d 304; second pass %d 200, %d 304",
		ok[0]+stale[0], notModified[0], ok[1]+stale[1], notModified[1])
	if ok[0] < 2 || notModified[0] != 0 || stale[0] != 0 {
		t.Fatalf("the first verify pass's head reads were answered %d times 200 and %d times 304 (%d with an old ETag), want its check runs and check suites 200", ok[0], notModified[0], stale[0])
	}
	if ok[1] != 0 || stale[1] != 0 || notModified[1] != ok[0] {
		t.Fatalf("the second verify pass's head reads were answered %d times 200 and %d times 304 (%d with an old ETag), want each of the first pass's %d reads 304", ok[1], notModified[1], stale[1], ok[0])
	}
}

func TestTheReconcilePassHeadReadIsConditional(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.besideAListenerThatMarksRecords()
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-12-01T00:05:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, checkSuite(900, "completed", "success", otherApp, "2026-12-01T00:05:00Z"))

	var ok, notModified, stale [2]int
	for i := range 2 {
		from := h.github.count()

		h.pass()

		ok[i], notModified[i], stale[i] = headReadAnswers(h.github, from, headSHA)
		if read := h.ciReadSHA(gitHubRepository, 7); read != "" {
			t.Fatalf("after pass %d the head no webhook marked is stamped read at %s, want it left to read again", i+1, read)
		}
		advance(UnrecordedRetry)
	}
	t.Logf("GitHub's answers to the head reads of two reconcile passes over an unchanged head: first pass %d 200, %d 304; second pass %d 200, %d 304",
		ok[0]+stale[0], notModified[0], ok[1]+stale[1], notModified[1])
	if ok[0] < 2 || notModified[0] != 0 || stale[0] != 0 {
		t.Fatalf("the first pass's head reads were answered %d times 200 and %d times 304 (%d with an old ETag), want its check runs and check suites 200", ok[0], notModified[0], stale[0])
	}
	if ok[1] != 0 || stale[1] != 0 || notModified[1] != ok[0] {
		t.Fatalf("the second pass's head reads were answered %d times 200 and %d times 304 (%d with an old ETag), want each of the first pass's %d reads 304", ok[1], notModified[1], stale[1], ok[0])
	}
}
