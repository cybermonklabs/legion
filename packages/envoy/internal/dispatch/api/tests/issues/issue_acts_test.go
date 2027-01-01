//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnIssueActAnswersWhatItWrote(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "ACTS")
	created := apitest.CreateIssue(t, handler, map[string]string{"project": "ACTS", "title": "An issue to act on"}, "alice")
	if created.Key != "ACTS-1" || created.CreatedBy.ID != "alice" || created.PrimaryArtifactID == "" {
		t.Fatalf("created %+v, want ACTS-1 by alice with a primary document", created)
	}
	changed := apitest.ChangeIssue(t, handler, created.Key, map[string]any{"title": "A renamed issue"}, "bob")
	if changed.Key != created.Key || changed.Title != "A renamed issue" {
		t.Fatalf("changed %+v, want %s under its new title", changed, created.Key)
	}
	if read := apitest.ReadIssue(t, handler, created.Key, "alice"); read.Title != changed.Title || read.LastSeq != changed.LastSeq {
		t.Fatalf("read %+v, want the issue the change answered: %+v", read, changed)
	}

	claimed := apitest.ClaimIssue(t, handler, created.Key, nil, "alice")
	if claimed.Claim == nil || claimed.Claim.Actor.ID != "alice" {
		t.Fatalf("the claim is %+v, want alice's", claimed.Claim)
	}
	if released := apitest.ReleaseIssueClaim(t, handler, created.Key, nil, "alice"); released.Key != created.Key || released.Claim != nil {
		t.Fatalf("the release answered %+v, want %s with no claim", released, created.Key)
	}

	child := apitest.CreateIssue(t, handler, map[string]any{"project": "ACTS", "title": "A child", "parent": created.Key}, "alice")
	closed := apitest.ChangeIssueStatus(t, handler, created.Key, map[string]any{"status": "done", "include_children": true}, "alice")
	var moved []string
	for _, entry := range closed.Changed {
		moved = append(moved, entry.Key+" "+entry.Status)
	}
	slices.Sort(moved)
	if want := []string{created.Key + " done", child.Key + " done"}; closed.Issue.Status != "done" || !slices.Equal(moved, want) {
		t.Fatalf("the close answered %s with %v, want done with %v", closed.Issue.Status, moved, want)
	}
}

func TestASessionReleasesTheClaimItMade(t *testing.T) {
	t.Parallel()
	live := &apitest.LiveRegistry{}
	live.Set("session-one")
	handler, _, _ := testserver.ClaimHandler(t, live)
	key := testserver.ClaimIssueKey(t, handler, "todo")
	bearer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer agent-token")
		handler.ServeHTTP(w, r)
	})
	session := map[string]any{"actor": apitest.ClaimActorBody("session-one", "Implementer")}
	if claimed := apitest.ClaimIssue(t, bearer, key, session, ""); claimed.Claim == nil || claimed.Claim.Actor.ID != "session-one" {
		t.Fatalf("the claim is %+v, want session-one's", claimed.Claim)
	}
	if released := apitest.ReleaseIssueClaim(t, bearer, key, session, ""); released.Key != key || released.Claim != nil {
		t.Fatalf("the release answered %+v, want %s with no claim", released, key)
	}
}

func TestAListOfIssuesHoldsEveryPage(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const count = contracts.MaxIssuePageLimit + 1
	want := apitest.CreateListedIssues(t, handler, "PAGES", 1)
	apitest.CreateListedIssues(t, handler, "OTHER", 1)
	apitest.SeedExec(t, database, "the rest of the issues on both pages", `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'PAGES-' || n, seed.project_key, n, 'PAGES listed issue ' || (n - 1),
		       seed.status, seed.created_by, seed.rank || lpad(n::text, 6, '0')
		from issues seed cross join generate_series(2, $2::int) n where seed.key = $1
	`, want[0], count)
	for number := 2; number <= count; number++ {
		want = append(want, fmt.Sprintf("PAGES-%d", number))
	}
	var got []string
	for _, listed := range apitest.ListIssues(t, handler, "project=PAGES", "alice") {
		got = append(got, listed.Key)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the project lists %d issues %v, want the %d created, in their order", len(got), got, len(want))
	}
}

type stoppedTest struct {
	testing.TB
	failure string
}

func (s *stoppedTest) Helper() {}

func (s *stoppedTest) Fatalf(format string, args ...any) {
	s.failure = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestAnIssueActRefusesAnAnswerItCannotRead(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "SHAPES", 1)
	const anotherAnswer = "answers something other than what was asked for"
	for _, row := range []struct {
		what string
		want []string
		act  func(testing.TB)
	}{
		{"a list without a count", []string{"total is null", `"key":"` + keys[0] + `"`}, func(t testing.TB) {
			apitest.ListIssues(t, handler, "project=SHAPES&changed_after=0", "alice")
		}},
		{"a list that is no page", []string{"GET /api/v2/issues?project=SHAPES&", "decode no page"}, func(t testing.TB) {
			apitest.ListIssues(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte("no page"))
			}), "project=SHAPES", "alice")
		}},
		{"a status change with a field that only a preview takes", []string{"status=400", "require dry_run"}, func(t testing.TB) {
			apitest.ChangeIssueStatus(t, handler, keys[0], map[string]any{"status": "done", "repo": "acme/gadgets"}, "alice")
		}},
		{"a change that answers for several issues", []string{anotherAnswer}, func(t testing.TB) {
			apitest.ChangeIssue(t, handler, keys[0], map[string]any{"status": "done", "include_children": true}, "alice")
		}},
		{"a document at no slug", []string{anotherAnswer}, func(t testing.TB) {
			apitest.IssueDocumentID(t, handler, keys[0], "")
		}},
	} {
		stopped := &stoppedTest{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			row.act(stopped)
		}()
		<-done
		for _, want := range row.want {
			if !strings.Contains(stopped.failure, want) {
				t.Errorf("%s: the helper failed the test with %q, want %q", row.what, stopped.failure, want)
			}
		}
	}
}
