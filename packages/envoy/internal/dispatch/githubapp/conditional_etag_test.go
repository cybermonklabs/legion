package githubapp

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

type hashingGitHub struct {
	mu      sync.Mutex
	formula string
	version int
	refused string
	seen    []hashedRequest
}

type hashedRequest struct {
	ifNoneMatch, etag string
	status            int
}

func newHashingGitHub(t *testing.T, reads *ConditionalReads) (*Client, *hashingGitHub) {
	t.Helper()
	f := &hashingGitHub{}
	client := branchServer(t, f.serve)
	client.conditional = reads
	return client, f
}

func (f *hashingGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	authorization := r.Header.Get("Authorization")
	status, body := http.StatusOK, fmt.Sprintf(`{"path":%q,"version":%d}`, r.URL.Path, f.version)
	if f.refused != "" && authorization == "Bearer "+f.refused {
		status, body = http.StatusNotFound, `{"message":"Not Found"}`
	}
	digest := sha256.Sum256([]byte(f.formula + r.Header.Get("Accept") + ":" + authorization + ":" + body))
	etag := `"` + hex.EncodeToString(digest[:]) + `"`
	request := hashedRequest{ifNoneMatch: r.Header.Get("If-None-Match"), etag: "W/" + etag, status: status}
	if status == http.StatusOK && strings.TrimPrefix(request.ifNoneMatch, "W/") == etag {
		request.status, request.etag = http.StatusNotModified, etag
	}
	f.seen = append(f.seen, request)
	w.Header().Set("ETag", request.etag)
	if request.status == http.StatusNotModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	w.WriteHeader(status)
	coded := gzip.NewWriter(w)
	_, _ = coded.Write([]byte(body))
	_ = coded.Close()
}

func (f *hashingGitHub) change(change func(*hashingGitHub)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *hashingGitHub) take() []hashedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	taken := f.seen
	f.seen = nil
	return taken
}

func paidOf(requests []hashedRequest) int {
	paid := 0
	for _, request := range requests {
		if request.status != http.StatusNotModified {
			paid++
		}
	}
	return paid
}

func readHashed(t *testing.T, client *Client, token, path string, want int) string {
	t.Helper()
	body, status, _, err := client.Read(t.Context(), token, path)
	if err != nil || status != want {
		t.Fatalf("read %s: status %d, %v; want %d", path, status, err, want)
	}
	return string(body)
}

func TestAReadAfterANewTokenIsFree(t *testing.T) {
	t.Parallel()
	for _, count := range []int{3, 30} {
		t.Run(fmt.Sprintf("%d kept answers", count), func(t *testing.T) {
			t.Parallel()
			client, github := newHashingGitHub(t, newConditionalReads(conditionalReadsBytes))
			tokens := []string{"ghs_first", "ghs_second", "ghs_third"}
			for _, token := range tokens {
				client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
			}
			path := func(i int) string { return fmt.Sprintf("/repos/acme/widgets/pulls/%d", i+1) }
			kept := make([]string, count)
			for i := range kept {
				kept[i] = readHashed(t, client, tokens[0], path(i), http.StatusOK)
			}
			if paid := paidOf(github.take()); paid != count {
				t.Fatalf("the first reads of %d answers paid %d requests, want one each", count, paid)
			}
			for _, token := range tokens[1:] {
				for i := range kept {
					if got := readHashed(t, client, token, path(i), http.StatusOK); got != kept[i] {
						t.Errorf("read %d after a new token answered %q, want the kept answer %q", i+1, got, kept[i])
					}
				}
				sent := github.take()
				t.Logf("%d reads after a new token paid %d requests", len(sent), paidOf(sent))
				if len(sent) != count || paidOf(sent) != 0 {
					t.Errorf("%d reads after a new token sent %d requests and paid %d, want each asked and none paid", count, len(sent), paidOf(sent))
				}
			}
		})
	}
}

func TestAChangedAnswerIsReadAfterANewToken(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/pulls/7"
	client, github := newHashingGitHub(t, newConditionalReads(conditionalReadsBytes))
	for _, token := range []string{"ghs_first", "ghs_second"} {
		client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
	}
	readHashed(t, client, "ghs_first", path, http.StatusOK)
	github.change(func(f *hashingGitHub) { f.version = 2 })
	const changed = `{"path":"/repos/acme/widgets/pulls/7","version":2}`
	for i, token := range []string{"ghs_second", "ghs_first"} {
		if got := readHashed(t, client, token, path, http.StatusOK); got != changed {
			t.Fatalf("read %d after the change answered %q, want %q", i+1, got, changed)
		}
	}
	sent := github.take()
	if len(sent) != 3 || sent[1].ifNoneMatch == "" || sent[1].status != http.StatusOK || sent[2].status != http.StatusNotModified {
		t.Fatalf("GitHub was sent %+v, want the changed answer paid once under a validator, and then free", sent)
	}
}

func TestAnAnswerUnderAnotherETagFormulaIsReadInFull(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/pulls/7"
	for _, row := range []struct {
		name          string
		first         string
		keptValidator bool
	}{
		{name: "the kept answer already had it", first: "another formula", keptValidator: true},
		{name: "it came after the kept answer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, github := newHashingGitHub(t, newConditionalReads(conditionalReadsBytes))
			for _, token := range []string{"ghs_first", "ghs_second"} {
				client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
			}
			github.change(func(f *hashingGitHub) { f.formula = row.first })
			want := readHashed(t, client, "ghs_first", path, http.StatusOK)
			github.change(func(f *hashingGitHub) { f.formula = "another formula" })
			for i, token := range []string{"ghs_second", "ghs_second"} {
				if got := readHashed(t, client, token, path, http.StatusOK); got != want {
					t.Fatalf("read %d with a new token answered %q, want %q", i+1, got, want)
				}
			}
			sent := github.take()
			if len(sent) != 3 || sent[1].status != http.StatusOK || (sent[1].ifNoneMatch == sent[0].etag) != row.keptValidator {
				t.Fatalf("GitHub was sent %+v, want the first read with the new token answered in full, its validator the kept one: %t", sent, row.keptValidator)
			}
			if sent[2].ifNoneMatch != sent[1].etag || sent[2].status != http.StatusNotModified {
				t.Fatalf("the repeat with one token sent %+v, want the ETag %s of its last answer, answered 304", sent[2], sent[1].etag)
			}
		})
	}
}

func TestAKeptAnswerIsNotServedToATokenThatMayNotReadIt(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/pulls/7"
	client, github := newHashingGitHub(t, newConditionalReads(conditionalReadsBytes))
	client.RegisterInstallationToken("ghs_first", 1, time.Now().Add(time.Hour))
	client.RegisterInstallationToken("ghs_narrow", 1, time.Now().Add(time.Hour))
	client.RegisterInstallationToken("ghs_other", 2, time.Now().Add(time.Hour))
	readHashed(t, client, "ghs_first", path, http.StatusOK)
	github.change(func(f *hashingGitHub) { f.refused = "ghs_narrow" })
	if got := readHashed(t, client, "ghs_narrow", path, http.StatusNotFound); got != `{"message":"Not Found"}` {
		t.Fatalf("a token of the same installation that may not read %s was given %q, want GitHub's refusal", path, got)
	}
	readHashed(t, client, "ghs_other", path, http.StatusOK)
	sent := github.take()
	if len(sent) != 3 || sent[1].ifNoneMatch == "" || sent[2].ifNoneMatch != "" || sent[2].status != http.StatusOK {
		t.Fatalf("GitHub was sent %+v, want the narrow token's read validated, and the other installation's first read with no validator", sent)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault) to read that line.
func TestTheConditionalReadsLineCountsTheComputedETags(t *testing.T) {
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	reads := newConditionalReads(conditionalReadsBytes)
	client, github := newHashingGitHub(t, reads)
	const path = "/repos/acme/widgets/pulls/7"
	tokens := []string{"ghs_first", "ghs_second", "ghs_third", "ghs_fourth"}
	for i, token := range tokens {
		client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
		if i == len(tokens)-1 {
			github.change(func(f *hashingGitHub) { f.formula = "another formula" })
		}
		reads.mu.Lock()
		reads.logged = time.Time{}
		reads.mu.Unlock()
		readHashed(t, client, token, path, http.StatusOK)
	}
	var taken, notTaken any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "github conditional reads" {
			taken, notTaken = line["computed_etags_taken"], line["computed_etags_not_taken"]
		}
	}
	if taken != 2.0 || notTaken != 1.0 {
		t.Errorf("the last line counts %v computed ETags taken and %v not taken, want 2 and 1: %s", taken, notTaken, logs.Lines("github conditional reads"))
	}
	for _, token := range tokens {
		digest := sha256.Sum256([]byte(token))
		if strings.Contains(logs.String(), token) || strings.Contains(logs.String(), hex.EncodeToString(digest[:])) {
			t.Errorf("the log names a token or its hash: %s", logs.String())
		}
	}
	for _, request := range github.take() {
		if strings.Contains(logs.String(), strings.Trim(strings.TrimPrefix(request.etag, "W/"), `"`)) {
			t.Errorf("the log names an ETag: %s", logs.String())
		}
	}
}
