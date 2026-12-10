package githubapp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

// actionsJobAnswer is GitHub's answer for the job of check run 97 of acme/web, run 501 attempt 2,
// with its check_run_url replaced by url.
func actionsJobAnswer(url string) string {
	return fmt.Sprintf(`{"id":97,"run_id":501,"run_attempt":2,"name":"approval / changes","head_sha":%q,"check_run_url":%q,"status":"completed"}`, checkRunCommit, url)
}

// ActionsJobOfCheckRun reads the job whose id is the check run's and answers its run, attempt,
// name and commit, the four facts a selection snapshot's producer is held to.
func TestActionsJobOfCheckRunReadsTheRunAttemptAndNameOfTheJob(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, actionsJobAnswer("https://api.github.com/repos/acme/web/check-runs/97"))
	})

	job, err := client.ActionsJobOfCheckRun(context.Background(), "installation-token", "acme", "web", 97)
	if err != nil {
		t.Fatalf("ActionsJobOfCheckRun: %v", err)
	}
	if sent := fake.last(t); sent.method != http.MethodGet || sent.path != "/repos/acme/web/actions/jobs/97" || sent.query != "" {
		t.Fatalf("ActionsJobOfCheckRun asked for %s %s?%s, want GET /repos/acme/web/actions/jobs/97", sent.method, sent.path, sent.query)
	}
	if want := (ActionsJob{RunID: 501, RunAttempt: 2, Name: "approval / changes", HeadSHA: checkRunCommit}); job != want {
		t.Fatalf("ActionsJobOfCheckRun = %+v, want %+v", job, want)
	}
}

// A job whose check_run_url names another check run, or none, is no job of that check run: the
// read addressed the job by the check run's id, which GitHub does not promise is the job's, so
// the answer's own check_run_url decides and a break of that equality refuses.
func TestActionsJobOfCheckRunRefusesAJobOfAnotherCheckRun(t *testing.T) {
	for name, url := range map[string]string{
		"another check run":               "https://api.github.com/repos/acme/web/check-runs/98",
		"a check run whose id ends in 97": "https://api.github.com/repos/acme/web/check-runs/197",
		"no check run":                    "",
		"a bare id":                       "/check-runs/97",
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, actionsJobAnswer(url)) })
			job, err := client.ActionsJobOfCheckRun(context.Background(), "installation-token", "acme", "web", 97)
			var other *CheckRunNotTheJobsError
			if !errors.As(err, &other) || other.CheckRun != 97 || other.URL != url {
				t.Fatalf("ActionsJobOfCheckRun with check_run_url %q = %+v, %v; want a *CheckRunNotTheJobsError naming it", url, job, err)
			}
		})
	}
}

// GitHub's 404 for a job is ErrRepositoryUnreadable, as every repository read's is.
func TestActionsJobOfCheckRunGitHubCannotShowIsUnreadable(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})

	if _, err := client.ActionsJobOfCheckRun(context.Background(), "installation-token", "acme", "web", 97); !errors.Is(err, ErrRepositoryUnreadable) {
		t.Fatalf("ActionsJobOfCheckRun of a job GitHub answers 404 for: %v, want ErrRepositoryUnreadable", err)
	}
}

// An answer that is not the job asked for, or that names no run, attempt, name or whole commit,
// is an error and never a job.
func TestActionsJobOfCheckRunRefusesAnAnswerThatIsNotTheJob(t *testing.T) {
	const url = "https://api.github.com/repos/acme/web/check-runs/97"
	for name, body := range map[string]string{
		"another id":     fmt.Sprintf(`{"id":98,"run_id":501,"run_attempt":2,"name":"changes","head_sha":%q,"check_run_url":%q}`, checkRunCommit, url),
		"no run":         fmt.Sprintf(`{"id":97,"run_attempt":2,"name":"changes","head_sha":%q,"check_run_url":%q}`, checkRunCommit, url),
		"no attempt":     fmt.Sprintf(`{"id":97,"run_id":501,"name":"changes","head_sha":%q,"check_run_url":%q}`, checkRunCommit, url),
		"no name":        fmt.Sprintf(`{"id":97,"run_id":501,"run_attempt":2,"name":"","head_sha":%q,"check_run_url":%q}`, checkRunCommit, url),
		"a short commit": fmt.Sprintf(`{"id":97,"run_id":501,"run_attempt":2,"name":"changes","head_sha":"0123456","check_run_url":%q}`, url),
		"not JSON":       `<html>`,
	} {
		t.Run(name, func(t *testing.T) {
			client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) })
			if job, err := client.ActionsJobOfCheckRun(context.Background(), "installation-token", "acme", "web", 97); err == nil {
				t.Fatalf("ActionsJobOfCheckRun of %s = %+v, want an error", body, job)
			}
		})
	}
}

// A client with no App key answers ErrNoAppKey, as every read of this package does.
func TestActionsJobOfCheckRunWithNoAppKey(t *testing.T) {
	var client *Client
	if _, err := client.ActionsJobOfCheckRun(context.Background(), "installation-token", "acme", "web", 97); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("ActionsJobOfCheckRun on a nil client: %v, want ErrNoAppKey", err)
	}
}
