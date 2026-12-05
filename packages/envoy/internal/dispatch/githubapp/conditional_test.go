package githubapp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// etagGitHub is a GitHub that mints a token for any installation, and answers every other GET with
// an answer of the path and of the installation whose token asked, under an ETag of that answer.
// It answers 304, with no body, only to a request whose If-None-Match names the ETag it would
// serve that installation for that path, so an ETag kept from another installation's answer, or
// from an answer since changed, gets the whole answer again. A branch's commit read
// (`commits/{ref}`) is answered as GitHub answers it under Accept: application/vnd.github.sha, the
// SHA alone.
type etagGitHub struct {
	t *testing.T

	mu sync.Mutex
	// noETag answers with no ETag at all, as GitHub answers some reads.
	noETag bool
	// padding is how many bytes each answer is padded with, so a test can size what is kept.
	padding int
	seen    []etagRequest
}

// etagRequest is one GET the stand-in answered: its path, the installation whose token asked, the
// If-None-Match it carried, the ETag it served (none where it serves none) and the status it
// answered.
type etagRequest struct {
	path, installation, ifNoneMatch, etag string
	status                                int
}

// newETagGitHub is the stand-in and an App client pointed at it, built with options.
func newETagGitHub(t *testing.T, options ...Option) (*Client, *etagGitHub) {
	t.Helper()
	f := &etagGitHub{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%s,"permissions":{"contents":"read","metadata":"read"}}`, r.PathValue("id"))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_etag_%s","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`,
			r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		f.answer(w, r, mainCommit)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		f.answer(w, r, fmt.Sprintf(`{"path":%q,"installation":%q}`, r.URL.RequestURI(), installationOfToken(r)))
	})
	base := githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	_, pemText := testKeyPEM(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, options...)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client, f
}

// installationOfToken is the installation the stand-in minted the request's token for.
func installationOfToken(r *http.Request) string {
	return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ghs_etag_")
}

// answer answers body under its ETag, which hashes the installation that asked beside the body.
func (f *etagGitHub) answer(w http.ResponseWriter, r *http.Request, body string) {
	installation := installationOfToken(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	body += strings.Repeat(" ", f.padding)
	digest := sha256.Sum256([]byte(installation + "\n" + body))
	etag := `"` + hex.EncodeToString(digest[:8]) + `"`
	request := etagRequest{path: r.URL.RequestURI(), installation: installation, ifNoneMatch: r.Header.Get("If-None-Match"), status: http.StatusOK}
	w.Header().Set("Link", `<`+r.URL.RequestURI()+`&page=2>; rel="next"`)
	if !f.noETag {
		request.etag = etag
		w.Header().Set("ETag", etag)
		if request.ifNoneMatch == etag {
			request.status = http.StatusNotModified
		}
	}
	f.seen = append(f.seen, request)
	if request.status == http.StatusNotModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	fmt.Fprint(w, body)
}

// requests is every GET the stand-in answered so far, in order.
func (f *etagGitHub) requests() []etagRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]etagRequest(nil), f.seen...)
}

// answers counts the stand-in's answers among requests by status.
func answers(requests []etagRequest) (ok, notModified int) {
	for _, request := range requests {
		switch request.status {
		case http.StatusOK:
			ok++
		case http.StatusNotModified:
			notModified++
		}
	}
	return ok, notModified
}

// read reads path with installation's token and fails t unless the client answers 200.
func read(t *testing.T, client *Client, installation int64, path string) ([]byte, http.Header) {
	t.Helper()
	token, err := client.Token(context.Background(), installation)
	if err != nil {
		t.Fatalf("mint a token of installation %d: %v", installation, err)
	}
	body, status, header, err := client.Read(context.Background(), token, path)
	if err != nil || status != http.StatusOK {
		t.Fatalf("read %s as installation %d: status %d, %v; want 200", path, installation, status, err)
	}
	return body, header
}

// A repeated GET sends the ETag of its last answer as If-None-Match, and GitHub answers it 304.
// The answer is kept by installation: a read of the same path with another installation's token
// sends that installation's own ETag, and none before that installation has an answer.
func TestARepeatedGetSendsTheETagOfItsLastAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		reads []int64
	}{
		{name: "one installation", reads: []int64{1, 1}},
		{name: "two installations", reads: []int64{1, 2, 1, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, github := newETagGitHub(t)
			served := map[int64]string{}
			for i, installation := range row.reads {
				read(t, client, installation, "/repos/acme/widgets/pulls/7")
				seen := github.requests()
				last := seen[len(seen)-1]
				want := served[installation]
				if last.ifNoneMatch != want {
					t.Fatalf("read %d, as installation %d, sent If-None-Match %q, want %q: the ETag of that installation's last answer, none before its first",
						i+1, installation, last.ifNoneMatch, want)
				}
				if want != "" && last.status != http.StatusNotModified {
					t.Fatalf("read %d, as installation %d, was answered %d, want 304", i+1, installation, last.status)
				}
				if last.status == http.StatusOK {
					served[installation] = last.etag
				}
			}
		})
	}
}

// A 304 gives the caller the answer kept from the last 200, as that 200 was: status 200, its body
// and its headers.
func TestANotModifiedAnswerGivesTheKeptAnswer(t *testing.T) {
	t.Parallel()
	client, github := newETagGitHub(t)
	body, header := read(t, client, 1, "/repos/acme/widgets/pulls/7?per_page=100")
	again, againHeader := read(t, client, 1, "/repos/acme/widgets/pulls/7?per_page=100")
	if seen := github.requests(); seen[len(seen)-1].status != http.StatusNotModified {
		t.Fatalf("GitHub answered the second read %d, want 304", seen[len(seen)-1].status)
	}
	if string(again) != string(body) {
		t.Fatalf("the second read answered %q, want the kept answer %q", again, body)
	}
	for _, name := range []string{"ETag", "Link", "Content-Type"} {
		if againHeader.Get(name) != header.Get(name) || header.Get(name) == "" {
			t.Fatalf("the second read answered %s %q, want the kept answer's %q", name, againHeader.Get(name), header.Get(name))
		}
	}
}

// An answer GitHub gives no ETag is not kept, so the next read of it sends no If-None-Match.
func TestAnAnswerWithNoETagIsNotKept(t *testing.T) {
	t.Parallel()
	client, github := newETagGitHub(t)
	github.mu.Lock()
	github.noETag = true
	github.mu.Unlock()
	read(t, client, 1, "/repos/acme/widgets/pulls/7")
	read(t, client, 1, "/repos/acme/widgets/pulls/7")
	for i, request := range github.requests() {
		if request.ifNoneMatch != "" || request.status != http.StatusOK {
			t.Fatalf("read %d sent If-None-Match %q and was answered %d, want none and 200: an answer with no ETag was kept",
				i+1, request.ifNoneMatch, request.status)
		}
	}
}

// The architecture import's branch read (Ref) of a branch that has not moved is answered 304 the
// second time, and answers the head both times.
func TestAnUnchangedBranchReadIsANotModified(t *testing.T) {
	t.Parallel()
	client, github := newETagGitHub(t)
	token, err := client.Token(context.Background(), 1)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	for i := range 2 {
		sha, err := client.Ref(context.Background(), token, "legion", "arch", "main")
		if err != nil || sha != mainCommit {
			t.Fatalf("branch read %d answered %q, %v; want %q", i+1, sha, err, mainCommit)
		}
	}
	ok, notModified := answers(github.requests())
	t.Logf("GitHub's answers to two reads of an unchanged branch: %d 200, %d 304", ok, notModified)
	if ok != 1 || notModified != 1 {
		t.Fatalf("GitHub answered two reads of an unchanged branch %d times 200 and %d times 304, want once each", ok, notModified)
	}
}
