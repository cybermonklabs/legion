//go:build testhooks

package checks_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestColdResultsUseStoredEvidenceWithoutGitHub: every fact both results routes need is stored
// before the read, by writes Dispatch already takes. Issue A holds #41 open at H, credited to A,
// with a passing run of c1's CI at H, and k1's passes at H and at O, a commit no pull request heads.
// Issue B's only merge is #51 at M1; #52, credited to issue C, merged after it at M2. k5 (after_merge)
// holds passes at M2 and at C2, a commit main does not carry, and k6 (default_branch) a pass at M2.
// Each result is written on a server with the App key, against the stand-in GitHub. Each read runs
// on a fresh server with the App key: v1, v2 and v1 at H, each with a writer token and with a
// read-only token. Each answers k1 yes with O at other_commit, k5 yes with M2 at_basis and C2 at
// other_commit, and k6 yes, and sends GitHub no request.
func TestColdResultsUseStoredEvidenceWithoutGitHub(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true, afterMerge: true})
	atH := rig.recordKeyed(t, c.a, "k1", c.h)
	beforeWrite := rig.github.mark()
	atO := rig.recordKeyed(t, c.a, "k1", c.o)
	wantPulls := "/repos/" + coldRepo + "/commits/" + c.o + "/pulls"
	if len(coldRequestsOf(rig.github.since(beforeWrite), wantPulls)) == 0 {
		t.Fatalf("the result write did not send the control request %s", wantPulls)
	}
	atM2 := rig.recordKeyed(t, c.b, "k5", c.m2)
	atC2 := rig.recordKeyed(t, c.b, "k5", c.c2)
	rig.recordKeyed(t, c.b, "k6", c.m2)
	for _, token := range coldTokens {
		for _, route := range coldRoutes {
			server := rig.server(t, nil)
			for _, phase := range []string{"first", "repeated"} {
				a := rig.read(t, server, route.path(c.a), token.token,
					fmt.Sprintf("the %s %s read of %s with %s", phase, route.name, c.a, token.name))
				coldNoSends(t, a)
				coldCIState(t, a, "c1", "pass")
				coldPassStands(t, a, "k1", "yes", "")
				coldStands(t, a, "k1", atH, c.h, "at_basis", "")
				coldStands(t, a, "k1", atO, c.o, "other_commit", "")

				b := rig.read(t, server, route.path(c.b), token.token,
					fmt.Sprintf("the %s %s read of %s with %s", phase, route.name, c.b, token.name))
				coldNoSends(t, b)
				coldPassStands(t, b, "k5", "yes", "")
				coldStands(t, b, "k5", atM2, c.m2, "at_basis", "")
				coldStands(t, b, "k5", atC2, c.c2, "other_commit", "")
				coldPassStands(t, b, "k6", "yes", "")
			}
		}
		at := rig.read(t, rig.server(t, nil), coldRoutes[0].path(c.a)+"?at="+c.h, token.token,
			fmt.Sprintf("the v1 results read of %s at H with %s", c.a, token.name))
		coldNoSends(t, at)
		coldCIState(t, at, "c1", "pass")
		coldPassStands(t, at, "k1", "yes", "")
		coldStands(t, at, "k1", atH, c.h, "at_basis", "")
		coldStands(t, at, "k1", atO, c.o, "other_commit", "")
	}
}

// TestColdResultsUnrecordedPullRequestIsNotKnown: GitHub holds #404 open at U for issue A, and no
// write stored it. A's #41 is open at H, where k1 holds a pass written with the App key; k1's pass
// at U is written on a server with no App key, which reads nothing. Each read, on a fresh server with
// the App key, answers U not known for not_recorded, so k1's pass does not stand (reason
// not_recorded), names the missing fact on the request's cause line (a commit's pull requests, the
// repository and U) and asks GitHub for no commit's pull requests, nor anything else.
func TestColdResultsUnrecordedPullRequestIsNotKnown(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true})
	rig.recordKeyed(t, c.a, "k1", c.h)
	unrecorded := rig.github.opened(coldRepo, c.a, 404)
	atU := rig.recordKeyless(t, c.a, "k1", unrecorded.head)
	for _, token := range coldTokens {
		for _, route := range coldRoutes {
			read := rig.read(t, rig.server(t, nil), route.path(c.a), token.token,
				fmt.Sprintf("the %s read of %s with %s", route.name, c.a, token.name))
			if k1, held := coldCheckOf(t, read, "k1"); held {
				if k1.PassStands.Answer == "yes" || k1.PassStands.Reason != "not_recorded" {
					t.Errorf("%s: k1's pass stands %s (reason %q), want it not yes for not_recorded",
						read.what, k1.PassStands.Answer, k1.PassStands.Reason)
				}
			}
			coldStands(t, read, "k1", atU, unrecorded.head, "unknown", "not_recorded")
			coldCause(t, read, causeWant{dependency: "a commit's pull requests",
				fields: map[string]any{"repo": coldRepo, "commit": unrecorded.head}})
			var pulls []githubtest.Request
			for _, request := range read.sent {
				if strings.Contains(request.Path, "/commits/") && strings.HasSuffix(request.Path, "/pulls") {
					pulls = append(pulls, request)
				}
			}
			if len(pulls) != 0 {
				t.Errorf("%s asked GitHub for %d commits' pull requests, want none: %s", read.what, len(pulls), coldRequestsText(pulls))
			}
			coldNoSends(t, read)
		}
	}
}
