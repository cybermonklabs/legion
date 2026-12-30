package githubapp

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const oneCommitStatus = `[{"id":52000000001,"context":"ci/build","state":"failure"}]`

func TestACommitStatusReadsTypedAndFailsItsDecodeWithoutAMember(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, body string) (int64, error) {
		t.Helper()
		client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) })
		statuses, _, err := client.CommitStatusList(t.Context(), "installation-token", "acme", "web", "c0ffee", nil, 10, nil)
		if err != nil || len(statuses) != 1 {
			return 0, err
		}
		return statuses[0].GetID(), nil
	}
	if id, err := read(t, oneCommitStatus); err != nil || id != 52000000001 {
		t.Fatalf("the recorded status reads as id %d, %v; want 52000000001", id, err)
	}
	for _, member := range []string{"id", "context", "state"} {
		t.Run(member, func(t *testing.T) {
			t.Parallel()
			_, err := read(t, strings.Replace(oneCommitStatus, `"`+member+`":`, `"renamed_`+member+`":`, 1))
			if err == nil || !strings.Contains(err.Error(), "missing "+member) {
				t.Fatalf("read with its %s renamed: %v; want an error naming the missing member", member, err)
			}
		})
	}
}

func TestACommitStatusListNamesAnUnreadableRepositoryAndAMissingAppKey(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		})
		if _, _, err := refusing.CommitStatusList(t.Context(), "installation-token", "acme", "web", "c0ffee", nil, 10, nil); !errors.Is(err, ErrRepositoryUnreadable) {
			t.Errorf("a listing GitHub answered %d: %v, want ErrRepositoryUnreadable", status, err)
		}
	}
	var none *Client
	if _, _, err := none.CommitStatusList(t.Context(), "installation-token", "acme", "web", "c0ffee", nil, 10, nil); !errors.Is(err, ErrNoAppKey) {
		t.Errorf("a listing without a client: %v, want ErrNoAppKey", err)
	}
}

func TestAFullCommitStatusPageWithoutALinkIsTheLast(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, commitStatusPage(objectsPerPage, 0))
	})
	statuses, end, err := client.CommitStatusList(t.Context(), "installation-token", "acme", "web", "c0ffee", nil, 10, nil)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if err != nil || !end || len(statuses) != objectsPerPage || len(fake.requests) != 1 {
		t.Fatalf("got %d statuses over %d requests, end %t, %v; want %d in one page, which is the end", len(statuses), len(fake.requests), end, err, objectsPerPage)
	}
}
