package mergebotgithub_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

// ActionsRun reads a run at its plain URL, which GitHub answers at the run's newest attempt: an
// attempt still running is not completed and has no conclusion or end, and a completed attempt
// carries its conclusion and GitHub's last change of the run, the end stagingRunOf reads too.
func TestActionsRunReadsTheRunAtItsNewestAttempt(t *testing.T) {
	answers := map[string]string{
		"/repos/acme/widgets/actions/runs/701": fmt.Sprintf(`{"id":701,"run_attempt":2,"head_sha":%q,"event":"push","status":"in_progress","conclusion":null,`+
			`"created_at":"2026-12-31T10:00:00Z","updated_at":"2026-12-31T10:05:00Z"}`, head),
		"/repos/acme/widgets/actions/runs/702": fmt.Sprintf(`{"id":702,"run_attempt":3,"head_sha":%q,"event":"push","status":"completed","conclusion":"failure",`+
			`"created_at":"2026-12-31T10:00:00Z","updated_at":"2026-12-31T10:20:00Z"}`, other),
	}
	reads, client := stagingAPI(t, func(w http.ResponseWriter, r *http.Request) {
		answer, ok := answers[r.URL.Path]
		if r.Method != http.MethodGet || !ok {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, answer)
	})
	reruns := mergebotgithub.NewReruns(reads, mergebotgithub.NewLandWrites(client, nil, &brokerGrants{}), nil)
	for _, row := range []struct {
		run  int64
		want mergebot.GroupRun
	}{
		{701, mergebot.GroupRun{ID: 701, Attempt: 2, HeadSHA: head}},
		{702, mergebot.GroupRun{ID: 702, Attempt: 3, HeadSHA: other, Completed: true, Conclusion: "failure", CompletedAt: time.Date(2026, 12, 31, 10, 20, 0, 0, time.UTC)}},
	} {
		got, err := reruns.ActionsRun(t.Context(), repo, row.run)
		if err != nil || !got.CompletedAt.Equal(row.want.CompletedAt) {
			t.Fatalf("run %d = %+v, %v; want %+v", row.run, got, err, row.want)
		}
		got.CompletedAt, row.want.CompletedAt = time.Time{}, time.Time{}
		if got != row.want {
			t.Fatalf("run %d = %+v; want %+v", row.run, got, row.want)
		}
	}
}

// RerunFailedJobs posts GitHub's rerun of a run's failed jobs with the grant of the write profile
// that the repository's mode names, under the repository's own profile names, and takes GitHub's
// 201 alone as done: any other status is an error that names it. A mode with no write profile asks
// the broker for no grant and sends nothing.
func TestRerunFailedJobsPostsWithTheGrantOfTheModesProfile(t *testing.T) {
	const rerun = "POST /repos/acme/widgets/actions/runs/701/rerun-failed-jobs"
	var mu sync.Mutex
	var sent []string
	status := http.StatusCreated
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.Path+" "+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		answer := status
		mu.Unlock()
		w.WriteHeader(answer)
		if answer == http.StatusForbidden {
			_, _ = fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
			return
		}
		if answer != http.StatusNoContent {
			_, _ = fmt.Fprint(w, `{}`)
		}
	})
	const prefix = "GITHUB_MERGE_BOT_WIDGETS"
	for _, row := range []struct {
		name, chosen, profile string
		profiles              brokertokens.MergeBotProfiles
		status                int
		refusal               string
	}{
		{name: "stage mode takes the stage profile", chosen: brokertokens.GITHUB_MERGE_BOT_STAGE, profile: brokertokens.GITHUB_MERGE_BOT_STAGE, status: http.StatusCreated},
		{name: "land mode takes the land profile", chosen: brokertokens.GITHUB_MERGE_BOT_LAND, profile: brokertokens.GITHUB_MERGE_BOT_LAND, status: http.StatusCreated},
		{name: "the repository's own land profile", chosen: brokertokens.GITHUB_MERGE_BOT_LAND, profile: prefix + "_LAND",
			profiles: brokertokens.MergeBotProfiles{repo: prefix}, status: http.StatusCreated},
		{name: "a 403 is an error", chosen: brokertokens.GITHUB_MERGE_BOT_STAGE, profile: brokertokens.GITHUB_MERGE_BOT_STAGE, status: http.StatusForbidden, refusal: "status 403"},
		{name: "a 204 is an error", chosen: brokertokens.GITHUB_MERGE_BOT_LAND, profile: brokertokens.GITHUB_MERGE_BOT_LAND, status: http.StatusNoContent, refusal: "status 204"},
		{name: "a mode with no write profile sends nothing", refusal: repo},
	} {
		t.Run(row.name, func(t *testing.T) {
			mu.Lock()
			sent, status = nil, row.status
			mu.Unlock()
			grants := &brokerGrants{}
			var asked []string
			writes := mergebotgithub.NewLandWrites(client, nil, grants).WithProfiles(row.profiles)
			reruns := mergebotgithub.NewReruns(mergebotgithub.New(client), writes, func(named string) string {
				asked = append(asked, named)
				return row.chosen
			})
			err := reruns.RerunFailedJobs(t.Context(), repo, 701)
			if row.refusal == "" && err != nil || row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)) {
				t.Fatalf("rerun = %v; want an error naming %q (none where empty)", err, row.refusal)
			}
			if !slices.Equal(asked, []string{repo}) {
				t.Fatalf("asked the profile of %v; want %s's", asked, repo)
			}
			var wantGrants, wantSent []string
			if row.profile != "" {
				wantGrants, wantSent = []string{row.profile}, []string{rerun + " " + placeholder(row.profile)}
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(grants.asked, wantGrants) || !slices.Equal(sent, wantSent) {
				t.Fatalf("asked the broker for %v and sent %v; want %v and %v", grants.asked, sent, wantGrants, wantSent)
			}
		})
	}
}
