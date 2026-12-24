package githubapp

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

const jobLogPath = "/repos/acme/web/actions/jobs/9/logs"

func jobLogRedirect(t *testing.T, location string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != jobLogPath || r.Header.Get("Authorization") != "Bearer ghs_installation" {
			t.Errorf("GitHub was asked %s %s with Authorization %q, want GET %s with the installation token", r.Method, r.URL.Path, r.Header.Get("Authorization"), jobLogPath)
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}
}

// JobLog asks GitHub with the token and storage with none, and hands visit the log storage answered.
// Mutant: the storage asked with GitHub's request (the token carried; fails).
func TestJobLogCarriesTheTokenToGitHubAndNoneToStorage(t *testing.T) {
	text := "2026-12-20T21:49:45.1507657Z gh: API rate limit exceeded for installation. (HTTP 403)\n"
	location, carried := tokenlessStorage(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, text) })
	_, client := artifactAPI(t, jobLogRedirect(t, location))
	var read string
	_, status, _, err := client.JobLog(t.Context(), "ghs_installation", "acme", "web", 9, 1<<20, func(log io.Reader) error {
		got, err := io.ReadAll(log)
		read = string(got)
		return err
	})
	if err != nil || status != http.StatusOK || read != text {
		t.Fatalf("JobLog = %d, %v, read %q; want 200 and the log storage answered", status, err, read)
	}
	if carried() != 0 {
		t.Fatalf("storage was sent %d requests carrying an Authorization header, want none", carried())
	}
}

// An answer of GitHub's other than the redirect comes back as GitHub gave it, with no visit.
func TestJobLogAnswersGitHubsOwnAnswerWithNoVisit(t *testing.T) {
	_, client := artifactAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusGone)
		io.WriteString(w, `{"message":"Gone"}`)
	})
	visited := false
	body, status, _, err := client.JobLog(t.Context(), "ghs_installation", "acme", "web", 9, 1<<20, func(io.Reader) error {
		visited = true
		return nil
	})
	if err != nil || status != http.StatusGone || !strings.Contains(string(body), "Gone") || visited {
		t.Fatalf("JobLog = %q, %d, %v, visited %v; want GitHub's 410 and no visit", body, status, err, visited)
	}
}

// A log past the limit is a ResponseTooLargeError after visit read the limit and one byte more.
// Mutant: no count of what visit read (the cut read answers 200; fails).
func TestJobLogPastTheLimitIsTooLarge(t *testing.T) {
	location, _ := tokenlessStorage(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Transfer-Encoding", "chunked")
		io.WriteString(w, strings.Repeat("x", 100))
	})
	_, client := artifactAPI(t, jobLogRedirect(t, location))
	var read int
	_, _, _, err := client.JobLog(t.Context(), "ghs_installation", "acme", "web", 9, 10, func(log io.Reader) error {
		got, err := io.ReadAll(log)
		read = len(got)
		return err
	})
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != 10 || read != 11 {
		t.Fatalf("JobLog = %v after a read of %d bytes; want a ResponseTooLargeError at 10 after 11", err, read)
	}
}
