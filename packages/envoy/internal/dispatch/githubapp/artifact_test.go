package githubapp

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// artifactPath is the download ArtifactZip asks GitHub for, of artifact 7 of acme/web.
const artifactPath = "/repos/acme/web/actions/artifacts/7/zip"

// artifactSignature stands for the query of a storage location, which grants its read and so
// appears in no error.
const artifactSignature = "sig=storage-signature"

// tokenlessStorage stands in for GitHub's artifact storage: it refuses any request that carries an
// Authorization header, as a host that must never be handed the installation token, and answers
// every other request with answer. It returns the location GitHub's stand-in redirects to and the
// number of requests that carried the header.
func tokenlessStorage(t *testing.T, answer http.HandlerFunc) (location string, carried func() int) {
	t.Helper()
	var mu sync.Mutex
	refused := 0
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if _, ok := r.Header["Authorization"]; ok {
			mu.Lock()
			refused++
			mu.Unlock()
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		answer(w, r)
	}})
	return base + "/blobs/7?" + artifactSignature, func() int {
		mu.Lock()
		defer mu.Unlock()
		return refused
	}
}

// artifactAPI serves handler as the GitHub API and answers its base and a client pointed at it.
func artifactAPI(t *testing.T, handler http.HandlerFunc) (string, *Client) {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: handler})
	_, pemText := testKeyPEM(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return base, client
}

// redirectTo answers GitHub's download of artifact 7 with its redirect to location, failing the
// test for any other request and for one that does not carry the installation token.
func redirectTo(t *testing.T, location string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != artifactPath || r.Header.Get("Authorization") != "Bearer ghs_installation" {
			t.Errorf("GitHub was asked %s %s with Authorization %q, want GET %s with the installation token", r.Method, r.URL.Path, r.Header.Get("Authorization"), artifactPath)
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}
}

// ArtifactZip sends the installation token to GitHub and none to the storage GitHub redirects to,
// whose answer is the zip. Both stand-ins listen on the loopback address, where Go's own redirect
// keeps the header: the control sends a request with a token through a client that follows the
// redirect as Go does, and storage refuses it, so the stand-in sees a client that relies on Go.
func TestArtifactZipCarriesTheTokenToGitHubAndNoneToStorage(t *testing.T) {
	zip := []byte("PK\x05\x06 a zip's bytes")
	location, carried := tokenlessStorage(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != artifactSignature {
			t.Errorf("storage was asked %q, want the location GitHub named", r.URL.String())
		}
		w.Write(zip)
	})
	base, client := artifactAPI(t, redirectTo(t, location))

	body, status, _, err := client.ArtifactZip(t.Context(), "ghs_installation", "acme", "web", 7, 1<<20)
	if err != nil || status != http.StatusOK || !bytes.Equal(body, zip) {
		t.Fatalf("ArtifactZip = %q, %d, %v; want the zip storage answered at 200", body, status, err)
	}
	if carried() != 0 {
		t.Fatalf("storage was sent %d requests carrying an Authorization header, want none", carried())
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+artifactPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer ghs_installation")
	followed, err := (&http.Client{}).Do(request)
	if err != nil {
		t.Fatalf("the control's request: %v", err)
	}
	followed.Body.Close()
	if followed.StatusCode != http.StatusUnauthorized || carried() != 1 {
		t.Fatalf("the control followed Go's redirect to %d with %d requests carrying the header, want storage's 401 to the one", followed.StatusCode, carried())
	}
}

// ArtifactZip refuses a context held to a repository (HoldToRepository) with
// ErrHeldArtifactDownload and asks neither GitHub nor storage anything, since its download follows
// GitHub's redirect itself and no redirect policy would hold it; on a context that is not held,
// the same client reads the zip as before.
func TestArtifactZipRefusesAHeldContextAndSendsNothing(t *testing.T) {
	zip := []byte("PK\x05\x06 a zip's bytes")
	var mu sync.Mutex
	asked := map[string]int{}
	count := func(side string) {
		mu.Lock()
		defer mu.Unlock()
		asked[side]++
	}
	counts := func() (github, storage int) {
		mu.Lock()
		defer mu.Unlock()
		return asked["github"], asked["storage"]
	}
	location, _ := tokenlessStorage(t, func(w http.ResponseWriter, _ *http.Request) {
		count("storage")
		w.Write(zip)
	})
	redirect := redirectTo(t, location)
	_, client := artifactAPI(t, func(w http.ResponseWriter, r *http.Request) {
		count("github")
		redirect(w, r)
	})

	held := HoldToRepository(t.Context(), "acme", "web")
	body, status, header, err := client.ArtifactZip(held, "ghs_installation", "acme", "web", 7, 1<<20)
	if !errors.Is(err, ErrHeldArtifactDownload) || body != nil || status != 0 || header != nil {
		t.Fatalf("ArtifactZip on a held context = %q, %d, %v, %v; want ErrHeldArtifactDownload and nothing else", body, status, header, err)
	}
	if github, storage := counts(); github != 0 || storage != 0 {
		t.Fatalf("ArtifactZip on a held context asked GitHub %d times and storage %d times, want neither", github, storage)
	}

	body, status, _, err = client.ArtifactZip(t.Context(), "ghs_installation", "acme", "web", 7, 1<<20)
	if err != nil || status != http.StatusOK || !bytes.Equal(body, zip) {
		t.Fatalf("ArtifactZip on a context that is not held = %q, %d, %v; want the zip storage answered at 200", body, status, err)
	}
	if github, storage := counts(); github != 1 || storage != 1 {
		t.Fatalf("ArtifactZip on a context that is not held asked GitHub %d times and storage %d times, want once each", github, storage)
	}
}

// Where GitHub answers anything but a redirect, ArtifactZip returns its answer as Read does, for
// the caller to read, and asks storage nothing: a 404 for an artifact GitHub does not hold, a 410
// for one past its retention, a 403 for a refusal, a 502 a page reader asks again for.
func TestArtifactZipAnswersGitHubsOwnAnswerAsReadDoes(t *testing.T) {
	location, carried := tokenlessStorage(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("storage was asked for an artifact GitHub did not redirect to")
	})
	for _, status := range []int{http.StatusNotFound, http.StatusGone, http.StatusForbidden, http.StatusBadGateway} {
		_, client := artifactAPI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(status)
			w.Write([]byte(`{"message":"` + http.StatusText(status) + `"}`))
		})
		body, answered, _, err := client.ArtifactZip(t.Context(), "ghs_installation", "acme", "web", 7, 1<<20)
		if err != nil || answered != status || !strings.Contains(string(body), http.StatusText(status)) {
			t.Errorf("GitHub answered %d: ArtifactZip = %q, %d, %v; want GitHub's answer and no error", status, body, answered, err)
		}
	}
	if carried() != 0 {
		t.Fatalf("storage was sent %d requests carrying an Authorization header", carried())
	}
}

// Storage's answer is read within the caller's limit: a zip at the limit reads whole, and one past
// it is a *ResponseTooLargeError, whether storage names its length or sends it in chunks.
func TestArtifactZipHoldsStoragesAnswerToTheLimit(t *testing.T) {
	const limit = 64
	for _, row := range []struct {
		size    int
		chunked bool
		whole   bool
	}{{limit, false, true}, {limit, true, true}, {limit + 1, false, false}, {limit + 1, true, false}} {
		location, _ := tokenlessStorage(t, func(w http.ResponseWriter, _ *http.Request) {
			if !row.chunked {
				w.Header().Set("Content-Length", strconv.Itoa(row.size))
			}
			w.Write(bytes.Repeat([]byte("z"), row.size))
		})
		_, client := artifactAPI(t, redirectTo(t, location))
		body, _, _, err := client.ArtifactZip(t.Context(), "ghs_installation", "acme", "web", 7, limit)
		var tooLarge *ResponseTooLargeError
		if row.whole && (err != nil || len(body) != row.size) {
			t.Errorf("a zip of %d bytes at a limit of %d (chunked %v): ArtifactZip = %d bytes, %v; want it whole", row.size, limit, row.chunked, len(body), err)
		}
		if !row.whole && !errors.As(err, &tooLarge) {
			t.Errorf("a zip of %d bytes at a limit of %d (chunked %v): err = %v, want a *ResponseTooLargeError", row.size, limit, row.chunked, err)
		}
	}
}

// A storage answer but 200, a redirect of storage's own among them, is an error, and so are
// GitHub's 200 in place of a redirect and a redirect that names no location. No error names the
// storage location, whose query grants the read, and an error of a storage that answers nothing
// does not either.
func TestArtifactZipRefusesAnotherAnswerAndNamesNoLocation(t *testing.T) {
	refusing, _ := tokenlessStorage(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte("<Error><Code>AuthenticationFailed</Code></Error>"))
	})
	redirecting, _ := tokenlessStorage(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere?"+artifactSignature, http.StatusFound)
	})
	// silent closes each connection before it answers. It listens until the test ends: a server
	// closed here would free its port for the GitHub stand-ins below to take, and a read of storage
	// would then reach one of them.
	silent := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("storage that answers nothing could not take its connection: %v", err)
			return
		}
		conn.Close()
	}})
	for _, row := range []struct {
		name   string
		github http.HandlerFunc
		says   string
	}{
		{"storage refuses the read", redirectTo(t, refusing), "storage answered status 403"},
		{"storage redirects again", redirectTo(t, redirecting), "storage answered status 302"},
		{"storage answers nothing", redirectTo(t, silent+"/blobs/7?"+artifactSignature), "ask storage for artifact 7 of acme/web"},
		{"GitHub answers 200", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("PK")) }, "not a redirect"},
		{"GitHub names no location", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusFound) }, "naming no location"},
	} {
		_, client := artifactAPI(t, row.github)
		body, _, _, err := client.ArtifactZip(t.Context(), "ghs_installation", "acme", "web", 7, 1<<20)
		if err == nil || !strings.Contains(err.Error(), row.says) || strings.Contains(err.Error(), artifactSignature) || body != nil {
			t.Errorf("%s: ArtifactZip = %q, %v; want no body and an error saying %q that names no storage location", row.name, body, err, row.says)
		}
	}
}

// A redirect whose location does not parse is an error that names the artifact and the failure,
// and neither the location nor its query, which grants the read, and nothing the client notes on
// the attempt names them either. net/http's Client.Do reads that location before CheckRedirect is
// asked and fails with an error that quotes it, which a read sent through it would return and note.
func TestArtifactZipNamesNoLocationThatDoesNotParse(t *testing.T) {
	const location = "https://[storage.test/blobs/7?" + artifactSignature
	_, client := artifactAPI(t, redirectTo(t, location))
	ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
	body, _, _, err := client.ArtifactZip(ctx, "ghs_installation", "acme", "web", 7, 1<<20)
	if err == nil || body != nil {
		t.Fatalf("ArtifactZip = %q, %v; want no body and an error", body, err)
	}
	for _, says := range []string{"artifact 7 of acme/web", "storage location", "does not parse"} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("ArtifactZip's error %q does not say %q", err, says)
		}
	}
	if strings.Contains(err.Error(), artifactSignature) || strings.Contains(err.Error(), location) {
		t.Errorf("ArtifactZip's error %q names the storage location", err)
	}
	sent, _, cause := attempt.Outcome()
	if !sent || strings.Contains(cause, artifactSignature) || strings.Contains(cause, location) {
		t.Errorf("sent %v, cause %q; want GitHub asked and no note that names the storage location", sent, cause)
	}
}

// A redirect of storage's own whose location does not parse is an error that names the artifact
// and storage's status, and neither the location GitHub named nor the one storage named, nor the
// query of either, and nothing the client notes on the attempt names them either. net/http's
// Client.Do reads storage's location before CheckRedirect is asked and fails with an error that
// quotes it, which withoutLocation, cutting only the URL of the request, would keep.
func TestArtifactZipNamesNoLocationOfStoragesRedirectThatDoesNotParse(t *testing.T) {
	const secret = "sig=storage-redirect-secret"
	const redirected = "https://[elsewhere.test/blobs/7?" + secret
	location, carried := tokenlessStorage(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", redirected)
		w.WriteHeader(http.StatusFound)
	})
	_, client := artifactAPI(t, redirectTo(t, location))
	ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
	body, _, _, err := client.ArtifactZip(ctx, "ghs_installation", "acme", "web", 7, 1<<20)
	if err == nil || body != nil {
		t.Fatalf("ArtifactZip = %q, %v; want no body and an error", body, err)
	}
	for _, says := range []string{"artifact 7 of acme/web", "storage answered status 302"} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("ArtifactZip's error %q does not say %q", err, says)
		}
	}
	sent, _, cause := attempt.Outcome()
	if !sent {
		t.Errorf("GitHub was not asked: sent %v", sent)
	}
	for _, named := range []string{secret, redirected, artifactSignature, location} {
		if strings.Contains(err.Error(), named) {
			t.Errorf("ArtifactZip's error %q names %q", err, named)
		}
		if strings.Contains(cause, named) {
			t.Errorf("the attempt's cause %q names %q", cause, named)
		}
	}
	if refused := carried(); refused != 0 {
		t.Errorf("storage was handed the installation token %d times, want never", refused)
	}
}
