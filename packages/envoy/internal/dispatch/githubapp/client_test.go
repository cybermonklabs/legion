package githubapp

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/roundtrip"
)

type fakeGitHub struct {
	t                               *testing.T
	installations                   map[string]string
	installationID                  int64
	tokenMints                      int
	tokenExpiresAt                  time.Time
	publicKey                       *rsa.PublicKey
	clientID                        string
	commits                         map[string]string
	missingBranchStatus             int
	largeCommits                    map[string]bool
	ignoresSHAMediaType             bool
	files                           map[string]string
	modes                           map[string]string
	sizes                           map[string]int64
	repoEntries                     int
	truncated                       bool
	missingBlobs                    map[string]bool
	treeReads                       []string
	graphQLResponse                 any
	lastGraphQLQuery                string
	lastGraphQLVariables            map[string]any
	actionsPermissions              map[string]string
	pullRequestsPermissions         map[string]string
	tokenPermissions                map[string]string
	tokenBodies                     []string
	installationGranted             map[string]string
	grantReads                      int
	appInstallations                []map[string]any
	appInstallationsCalls           int
	appInstallationsRateLimitOnCall int
	// listDelay holds each GET /app/installations answer back this long.
	listDelay time.Duration
	// appInstallationsFail answers each GET /app/installations with 502 while it is set.
	appInstallationsFail bool
	// grantReadIDs counts the grant reads of each installation id.
	grantReadIDs map[string]int
}

func (f *fakeGitHub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		f.verifyAppJWT(r)
		name := r.PathValue("owner") + "/" + r.PathValue("repo")
		contents, ok := f.installations[name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		permissions := map[string]string{"metadata": "read"}
		if contents != "" {
			permissions["contents"] = contents
		}
		if actions := f.actionsPermissions[name]; actions != "" {
			permissions["actions"] = actions
		}
		if pullRequests := f.pullRequestsPermissions[name]; pullRequests != "" {
			permissions["pull_requests"] = pullRequests
		}
		if f.installationGranted != nil {
			permissions = f.installationGranted
		}
		response := map[string]any{
			"id":          f.installationID,
			"app_slug":    "dispatch-test",
			"permissions": permissions,
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			f.t.Errorf("encode installation: %v", err)
		}
	})
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.verifyAppJWT(r)
		f.grantReads++
		if f.grantReadIDs == nil {
			f.grantReadIDs = map[string]int{}
		}
		f.grantReadIDs[r.PathValue("id")]++
		permissions := f.installationGranted
		if permissions == nil {
			permissions = map[string]string{
				"actions": "read", "checks": "read", "contents": "read", "issues": "read",
				"metadata": "read", "pull_requests": "read", "statuses": "read",
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"id": f.installationID, "permissions": permissions}); err != nil {
			f.t.Errorf("encode installation grant: %v", err)
		}
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		f.verifyAppJWT(r)
		f.tokenMints++
		body, err := io.ReadAll(r.Body)
		if err != nil {
			f.t.Errorf("read the access_tokens body: %v", err)
		}
		f.tokenBodies = append(f.tokenBodies, string(body))
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		if err := json.Unmarshal(body, &asked); err != nil || len(asked.Permissions) == 0 {
			f.t.Errorf("the access_tokens body %q names no permission: GitHub mints such a token with every permission the installation holds", body)
		}
		if f.installationGranted != nil {
			for permission, access := range asked.Permissions {
				held := f.installationGranted[permission]
				if held != access && !(access == "read" && held == "write") {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(http.StatusUnprocessableEntity)
					fmt.Fprint(w, `{"message":"The permissions requested are not granted to this installation.","documentation_url":"https://docs.github.com/rest/apps/apps#create-an-installation-access-token-for-an-app","status":"422"}`)
					return
				}
			}
		}
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(map[string]any{
			"token":       fmt.Sprintf("ghs_fake_%d_%d", f.installationID, f.tokenMints),
			"expires_at":  f.tokenExpiresAt.Format(time.RFC3339),
			"permissions": f.tokenPermissions,
		}); err != nil {
			f.t.Errorf("encode token: %v", err)
		}
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, r *http.Request) {
		f.verifyAppJWT(r)
		f.appInstallationsCalls++
		time.Sleep(f.listDelay)
		if f.appInstallationsFail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if f.appInstallationsRateLimitOnCall != 0 && f.appInstallationsCalls == f.appInstallationsRateLimitOnCall {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		const perPage = 100
		start, end := (page-1)*perPage, page*perPage
		if start > len(f.appInstallations) {
			start = len(f.appInstallations)
		}
		if end > len(f.appInstallations) {
			end = len(f.appInstallations)
		}
		if end < len(f.appInstallations) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		if err := json.NewEncoder(w).Encode(f.appInstallations[start:end]); err != nil {
			f.t.Errorf("encode installations: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			f.t.Errorf("repository read used %q, want an installation token", r.Header.Get("Authorization"))
		}
		if _, ok := f.installations[r.PathValue("owner")+"/"+r.PathValue("repo")]; !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"full_name":%q}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	requireInstallationToken := func(r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_fake_") {
			f.t.Errorf("%s used %q, want an installation token", r.URL.Path, r.Header.Get("Authorization"))
		}
	}
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		requireInstallationToken(r)
		branch := r.PathValue("branch")
		sha, ok := f.commits[branch]
		if !ok {
			if f.missingBranchStatus == http.StatusUnprocessableEntity {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusUnprocessableEntity)
				fmt.Fprintf(w, `{"message":"No commit found for SHA: %s","documentation_url":"https://docs.github.com/rest/commits/commits#get-a-commit","status":"422"}`, branch)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Accept") == "application/vnd.github.sha" && !f.ignoresSHAMediaType {
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			fmt.Fprint(w, sha)
			return
		}
		commit := map[string]any{"sha": sha}
		if f.largeCommits[branch] {
			patch := strings.Repeat("+a line this commit adds to the file, as its diff shows it\n", 70)
			files := make([]map[string]any, 300)
			for i := range files {
				files[i] = map[string]any{"filename": fmt.Sprintf("file-%03d.txt", i), "status": "added", "patch": patch}
			}
			commit["files"] = files
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err := json.NewEncoder(w).Encode(commit); err != nil {
			f.t.Errorf("encode commit: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		requireInstallationToken(r)
		if r.URL.RawQuery != "" {
			f.t.Errorf("tree read carries a query: %s", r.URL.RawQuery)
		}
		ref := r.PathValue("ref")
		f.treeReads = append(f.treeReads, ref)
		sha, dir, ok := strings.Cut(ref, ":")
		if !ok {
			fmt.Fprintf(w, `{"sha":%q,"truncated":%t,"tree":[`, "tree-"+sha, f.truncated)
			for i := range f.repoEntries {
				if i > 0 {
					fmt.Fprint(w, ",")
				}
				blob := fmt.Sprintf("%040d", i)
				fmt.Fprintf(w, `{"path":"packages/dispatch/web/src/features/issue/file-%d.tsx","mode":"100644","type":"blob","sha":%q,"size":%d,"url":"https://api.github.com/repos/legion/arch/git/blobs/%s"}`, i, blob, 7*i, blob)
			}
			for path := range f.files {
				fmt.Fprintf(w, `,{"path":%q,"mode":"100644","type":"blob","sha":%q,"size":%d}`, path, "blob-"+path, len(f.files[path]))
			}
			fmt.Fprint(w, `]}`)
			return
		}
		entries := []map[string]any{}
		prefix := dir + "/"
		names := []string{}
		for path := range f.files {
			if strings.HasPrefix(path, prefix) {
				names = append(names, strings.TrimPrefix(path, prefix))
			}
		}
		if len(names) == 0 {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		sort.Strings(names)
		digest := sha256.New()
		seenDirs := map[string]bool{}
		for _, name := range names {
			path := prefix + name
			if first, _, nested := strings.Cut(name, "/"); nested {
				if !seenDirs[first] {
					seenDirs[first] = true
					entries = append(entries, map[string]any{
						"path": first, "mode": "040000", "type": "tree", "sha": "tree-" + prefix + first,
					})
				}
				continue
			}
			mode := f.modes[path]
			if mode == "" {
				mode = "100644"
			}
			size, ok := f.sizes[path]
			if !ok {
				size = int64(len(f.files[path]))
			}
			fmt.Fprintf(digest, "%s %s %s\n", mode, name, f.files[path])
			entries = append(entries, map[string]any{
				"path": name, "mode": mode, "type": "blob", "sha": "blob-" + path, "size": size,
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"sha": "tree-" + sha + "-" + fmt.Sprintf("%x", digest.Sum(nil))[:12], "truncated": f.truncated, "tree": entries,
		}); err != nil {
			f.t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		requireInstallationToken(r)
		path := strings.TrimPrefix(r.PathValue("sha"), "blob-")
		content, ok := f.files[path]
		if !ok || f.missingBlobs[path] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(content))
		var wrapped strings.Builder
		for len(encoded) > 60 {
			wrapped.WriteString(encoded[:60] + "\n")
			encoded = encoded[60:]
		}
		wrapped.WriteString(encoded + "\n")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": wrapped.String(), "encoding": "base64", "size": len(content),
		}); err != nil {
			f.t.Errorf("encode blob: %v", err)
		}
	})
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		requireInstallationToken(r)
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			f.t.Errorf("GraphQL request Content-Type = %q, want application/json", ct)
		}
		var decoded struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&decoded); err != nil {
			f.t.Errorf("decode GraphQL request body: %v", err)
		}
		f.lastGraphQLQuery = decoded.Query
		f.lastGraphQLVariables = decoded.Variables
		if err := json.NewEncoder(w).Encode(f.graphQLResponse); err != nil {
			f.t.Errorf("encode GraphQL response: %v", err)
		}
	})
	return mux
}

func (f *fakeGitHub) verifyAppJWT(r *http.Request) {
	f.t.Helper()
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		f.t.Errorf("app endpoint called with %s, want a bearer JWT",
			githubtest.DescribeAuthorization(r.Header.Get("Authorization")))
		return
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		f.t.Errorf("JWT has %d segments, want 3", len(parts))
		return
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		f.t.Errorf("decode JWT header: %v", err)
		return
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil || header.Alg != "RS256" || header.Typ != "JWT" {
		f.t.Errorf("JWT header %s, want RS256/JWT", headerJSON)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		f.t.Errorf("decode JWT signature: %v", err)
		return
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(f.publicKey, crypto.SHA256, digest[:], signature); err != nil {
		f.t.Errorf("JWT signature does not verify against the fixture key: %v", err)
	}
	claimsJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		f.t.Errorf("decode JWT claims: %v", err)
		return
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(claimsJSON, &claims); err != nil {
		f.t.Errorf("parse JWT claims: %v", err)
		return
	}
	if claims.Iss != f.clientID {
		f.t.Errorf("JWT iss %q, want client ID %q", claims.Iss, f.clientID)
	}
	now := time.Now().Unix()
	if claims.Iat > now-30 {
		f.t.Errorf("JWT iat %d is not backdated (now %d)", claims.Iat, now)
	}
	if claims.Exp <= now || claims.Exp > now+10*60 {
		f.t.Errorf("JWT exp %d outside (now, now+10m] (now %d)", claims.Exp, now)
	}
}

func newTestClient(t *testing.T, fake *fakeGitHub) *Client {
	t.Helper()
	key, pemText := githubtest.Key(t)
	fake.publicKey = &key.PublicKey
	fake.clientID = "Iv1.testclient"
	base := githubtest.Server(t, githubtest.Spec{Handle: fake.handler().ServeHTTP})
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	if client == nil {
		t.Fatal("new client: got nil for a configured app")
	}
	return client
}

func TestReadRejectsAResponseLargerThanTheLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", responseLimit+1))
	}))
	t.Cleanup(server.Close)
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, server.URL)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	body, status, header, err := client.Read(context.Background(), "installation-token", "/repos/acme/web/pulls/7")
	if err == nil || !strings.Contains(err.Error(), "GET "+server.URL+"/repos/acme/web/pulls/7: ") ||
		!strings.Contains(err.Error(), "1048576-byte limit") {
		t.Fatalf("Read: err = %v, want a response-limit error naming the method and path", err)
	}
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != responseLimit {
		t.Fatalf("Read: err = %v, want a *ResponseTooLargeError with limit %d", err, responseLimit)
	}
	if got, want := tooLarge.Endpoint, "GET /repos/{owner}/{repo}/pulls/{id}"; got != want {
		t.Errorf("Read: endpoint = %q, want %q", got, want)
	}
	if body != nil || status != 0 || header != nil {
		t.Fatalf("Read: body=%d status=%d header=%v, want no truncated response", len(body), status, header)
	}
}

func TestACallThatNamesNoLimitReadsWithinTheDefaultBound(t *testing.T) {
	const prefix = `{"id":1,"slug":"dispatch","pad":"`
	for _, tc := range []struct {
		name    string
		size    int
		refused bool
	}{
		{"an answer of exactly the bound", responseLimit, false},
		{"an answer one byte past the bound", responseLimit + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := prefix + strings.Repeat("x", tc.size-len(prefix)-2) + `"}`
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprint(w, answer)
			}))
			t.Cleanup(server.Close)
			_, pemText := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, server.URL)
			if err != nil {
				t.Fatalf("new client: %v", err)
			}
			id, slug, err := client.AppIdentity(t.Context())
			var tooLarge *ResponseTooLargeError
			if tc.refused {
				if !errors.As(err, &tooLarge) || tooLarge.Limit != responseLimit {
					t.Fatalf("AppIdentity of %d bytes = %d, %q, %v; want a *ResponseTooLargeError with limit %d", tc.size, id, slug, err, responseLimit)
				}
				return
			}
			if err != nil || id != 1 || slug != "dispatch" {
				t.Fatalf("AppIdentity of %d bytes = %d, %q, %v; want 1, \"dispatch\"", tc.size, id, slug, err)
			}
		})
	}
}

func TestABlobReadsWithinItsOwnTwoMiBBound(t *testing.T) {
	answer := fmt.Sprintf(`{"encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString(make([]byte, 1_600_000)))
	if len(answer) <= 2<<20 {
		t.Fatalf("the answer is %d bytes, not past 2 MiB", len(answer))
	}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/git/blobs/abc" {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = fmt.Fprint(w, answer)
	}})
	client := pageTestClient(t, base)
	_, err := client.blob(t.Context(), "token", client.base+RepoPath("acme", "widgets"), "f.txt", "abc")
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != 2<<20 {
		t.Fatalf("a %d-byte answer: %v; want a ResponseTooLargeError at %d bytes", len(answer), err, 2<<20)
	}
}

func TestAReadFailureKeepsTheNonSuccessStatus(t *testing.T) {
	const wantStatus = http.StatusGatewayTimeout
	for _, tc := range []struct {
		name string
		size int
	}{
		{"past the bound", responseLimit + 1},
		{"cut off", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := branchServer(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.size == 1 {
					w.Header().Set("Content-Length", "2")
				}
				w.WriteHeader(wantStatus)
				_, _ = fmt.Fprint(w, strings.Repeat("x", tc.size))
			})
			body, status, header, err := client.Read(context.Background(), "installation-token", "/repos/acme/web/pulls/7")
			if body != nil || status != 0 || header != nil {
				t.Errorf("Read: body=%d status=%d header=%v, want no partial response", len(body), status, header)
			}
			var response *ResponseReadError
			if !errors.As(err, &response) || response.Status != wantStatus {
				t.Errorf("Read error = %v, want GitHub's status %d", err, wantStatus)
			}
			if tc.size == 1 {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Errorf("Read error = %v, want io.ErrUnexpectedEOF", err)
				}
			} else {
				var tooLarge *ResponseTooLargeError
				if !errors.As(err, &tooLarge) || tooLarge.Limit != responseLimit {
					t.Errorf("Read error = %v, want *ResponseTooLargeError at %d", err, responseLimit)
				}
			}
		})
	}
}

// A read GitHub refuses with a rate limit whose body it cut off is the *RateLimitError with no
// partial response, as every cut-off read has none, and the client holds the token's installation
// for the refusal's wait: a 429 with a Retry-After, a 403 with no requests remaining, and a 429
// whose cut-off bytes happen to parse as JSON. A 429 whose JSON ends early at a clean end of the
// transfer is cut off too. The limit is marked incomplete, its text names how many bytes
// arrived, and neither its text nor its Message reads those bytes as GitHub's refusal. The
// controls: the whole 429 is GitHub's status and body to the read, with the same hold, and a
// cut-off 403 whose status and headers name no limit stays the read error, with no hold.
func TestACutOffRateLimitRefusalIsTheLimitWithNoPartialResponse(t *testing.T) {
	reset := strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10)
	for _, tc := range []struct {
		name    string
		status  int
		header  map[string]string
		body    string
		cut     bool
		limited bool
		framed  bool
	}{
		{"a 429 with a wait, cut off", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, `{"message":`, true, true, false},
		{"a 403 with no requests remaining, cut off", http.StatusForbidden,
			map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset}, `{"message":"API rate limit`, true, true, false},
		{"a 429 with a wait, whole", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"}, `{"message":"Too Many Requests"}`, false, true, false},
		{"a 429 whose cut-off bytes parse as JSON", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"},
			`{"message":"API rate limit exceeded"}`, true, true, false},
		{"a 429 whose JSON ends early at a clean end of the transfer", http.StatusTooManyRequests, map[string]string{"Retry-After": "30"},
			`{"message":`, true, true, true},
		{"a 403 naming no limit, cut off", http.StatusForbidden, nil, `{"message":"Resource not`, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
				for key, value := range tc.header {
					w.Header().Set(key, value)
				}
				if tc.cut && !tc.framed {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+100))
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}})
			_, pemText := githubtest.Key(t)
			limits := &holdingLimits{}
			client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, WithLimits(limits))
			if err != nil {
				t.Fatalf("new client: %v", err)
			}
			client.RegisterInstallationToken("installation-token", 7, time.Now().Add(time.Hour))
			body, status, header, err := client.Read(t.Context(), "installation-token", "/repos/acme/web/check-runs/97")
			var wantHolds []string
			if tc.limited {
				wantHolds = []string{InstallationScope(7)}
			}
			if holds := limits.recordedScopes(); !slices.Equal(holds, wantHolds) {
				t.Errorf("the client held %v, want %v", holds, wantHolds)
			}
			if !tc.cut {
				if err != nil || status != tc.status || string(body) != tc.body {
					t.Fatalf("Read = %d %q, %v; want GitHub's %d and its body", status, body, err, tc.status)
				}
				return
			}
			if body != nil || status != 0 || header != nil {
				t.Errorf("Read: body=%q status=%d header=%v, want no partial response", body, status, header)
			}
			limited, isLimit := AsRateLimit(err)
			var incomplete *ResponseReadError
			switch {
			case tc.limited && (!isLimit || limited.Held):
				t.Errorf("Read error = %v, want GitHub's rate limit", err)
			case tc.limited && (!limited.Incomplete || limited.Message() != "" || strings.Contains(limited.Error(), tc.body) ||
				!strings.Contains(limited.Error(), fmt.Sprintf("cut its body off after %d bytes", len(tc.body)))):
				t.Errorf("Read limit %q, incomplete %t, message %q; want it incomplete, naming the %d bytes that arrived and reading none of them as GitHub's refusal",
					limited.Error(), limited.Incomplete, limited.Message(), len(tc.body))
			case !tc.limited && (isLimit || !errors.As(err, &incomplete) || incomplete.Status != tc.status):
				t.Errorf("Read error = %v, want the read error with GitHub's status %d", err, tc.status)
			}
		})
	}
}

func TestReadAcceptsAResponseAtTheLimit(t *testing.T) {
	want := strings.Repeat("x", responseLimit)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, want)
	}))
	t.Cleanup(server.Close)
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, server.URL)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	body, status, _, err := client.Read(context.Background(), "installation-token", "/repos/acme/web/pulls/7")
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if status != http.StatusOK || string(body) != want {
		t.Fatalf("Read: status=%d body length=%d, want 200 and %d bytes", status, len(body), len(want))
	}
}

func TestARedirectSendsNoAuthorizationOutsideTheAPIOrigin(t *testing.T) {
	other := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			t.Errorf("the other origin received Authorization %q, want none", auth)
		}
		_, _ = fmt.Fprint(w, "answer from the other origin")
	}})
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "Bearer installation-token" {
			t.Errorf("the API origin received Authorization %q, want the installation token", auth)
		}
		switch r.URL.Path {
		case "/first":
			http.Redirect(w, r, githubtest.URL(r, "/second"), http.StatusFound)
		case "/second":
			http.Redirect(w, r, other+"/answer", http.StatusFound)
		default:
			githubtest.Unexpected(t, w, r)
		}
	})
	body, status, _, err := client.Read(t.Context(), "installation-token", "/first")
	if err != nil || status != http.StatusOK || string(body) != "answer from the other origin" {
		t.Fatalf("Read followed the redirects: body = %q, status = %d, error = %v", body, status, err)
	}
}

func answeringGitHub(t *testing.T) (*Client, string) {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			fmt.Fprint(w, strings.Repeat("x", 64))
			return
		}
		status, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/answer/"))
		if err != nil {
			githubtest.Unexpected(t, w, r)
			return
		}
		if r.URL.Query().Get("limited") == "1" {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
		}
		w.WriteHeader(status)
		if status != http.StatusNotModified && r.URL.Query().Get("empty") != "1" {
			fmt.Fprintf(w, `{"message":"answered %d"}`, status)
		}
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	return client, base
}

func TestSendNotesTheAnswersNoCallerTakesAsData(t *testing.T) {
	client, base := answeringGitHub(t)
	cases := []struct {
		name  string
		path  string
		etag  string
		limit int64
		cause string
		kind  githubreads.Kind
	}{
		{name: "200", path: "/answer/200"},
		{name: "304", path: "/answer/304", etag: `"abc"`},
		{name: "a 403 that carries no limit", path: "/answer/403"},
		{name: "404", path: "/answer/404"},
		{name: "409", path: "/answer/409"},
		{name: "422", path: "/answer/422"},
		{name: "503", path: "/answer/503", cause: "GET " + base + `/answer/503: status 503: {"message":"answered 503"}`, kind: githubreads.NoAnswer},
		{name: "500", path: "/answer/500", cause: "GET " + base + `/answer/500: status 500: {"message":"answered 500"}`, kind: githubreads.NoAnswer},
		{name: "408", path: "/answer/408", cause: "GET " + base + `/answer/408: status 408: {"message":"answered 408"}`, kind: githubreads.NoAnswer},
		{name: "a 503 with no body", path: "/answer/503?empty=1", cause: "GET " + base + "/answer/503?empty=1: status 503", kind: githubreads.NoAnswer},
		{name: "401", path: "/answer/401", cause: "GET " + base + `/answer/401: status 401: {"message":"answered 401"}`, kind: githubreads.Refused},
		{name: "429", path: "/answer/429?limited=1", cause: "GET " + base + `/answer/429?limited=1: rate-limited by GitHub (status 429), next request in 1m0s: {"message":"answered 429"}`, kind: githubreads.RateLimited},
		{name: "a 429 with no body", path: "/answer/429?limited=1&empty=1", cause: "GET " + base + "/answer/429?limited=1&empty=1: rate-limited by GitHub (status 429), next request in 1m0s", kind: githubreads.RateLimited},
		{name: "a 403 that RateLimit reads as a limit", path: "/answer/403?limited=1", cause: "GET " + base + `/answer/403?limited=1: rate-limited by GitHub (status 403), next request in 1m0s: {"message":"answered 403"}`, kind: githubreads.RateLimited},
		{name: "a body past the caller's limit", path: "/large", limit: 16, cause: "GET " + base + "/large: GitHub response body of GET /large exceeds the 16-byte limit", kind: githubreads.NoAnswer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit := tc.limit
			if limit == 0 {
				limit = responseLimit
			}
			read := func(ctx context.Context) string {
				body, status, _, err := client.ReadConditionalWithin(ctx, "installation-token", tc.path, tc.etag, limit)
				return fmt.Sprintf("status %d, body %q, error %v", status, body, err)
			}
			ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
			withAttempt := read(ctx)
			if without := read(context.Background()); without != withAttempt {
				t.Fatalf("with an attempt the read answers %s, and without one %s; want the same answer", withAttempt, without)
			}
			sent, failed, cause := attempt.Outcome()
			if !sent || failed != (tc.cause != "") || cause != tc.cause {
				t.Fatalf("after %s: sent %v, failed %v, cause %q; want sent and cause %q", withAttempt, sent, failed, cause, tc.cause)
			}
			if kind := attempt.Failure().Kind; kind != tc.kind {
				t.Errorf("after %s the failure is of the kind %q, want %q", withAttempt, kind, tc.kind)
			}
		})
	}
}

func TestAnErrorOfAnAnswerWithNoBodyEndsAtItsStatus(t *testing.T) {
	const refusal = `{"message":"refused"}`
	rows := []struct {
		name   string
		refuse string
		status int
		call   func(ctx context.Context, client *Client) error
		want   string
		data   bool
	}{{
		name:   "an installation lookup",
		refuse: "GET /repos/acme/web/installation",
		status: http.StatusInternalServerError,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.Installation(ctx, "acme", "web")
			return err
		},
		want: "GET {base}/repos/acme/web/installation: status 500",
	}, {
		name:   "a token mint",
		refuse: "POST /app/installations/7/access_tokens",
		status: http.StatusInternalServerError,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.Token(ctx, 7)
			return err
		},
		want: "POST {base}/app/installations/7/access_tokens: status 500",
	}, {
		name:   "a token mint GitHub answered 200",
		refuse: "POST /app/installations/7/access_tokens",
		status: http.StatusOK,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.Token(ctx, 7)
			return err
		},
		want: "POST {base}/app/installations/7/access_tokens: status 200",
		data: true,
	}, {
		name:   "the repository read of a source's check",
		refuse: "GET /repos/acme/web",
		status: http.StatusInternalServerError,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.CheckSource(ctx, "acme", "web")
			return err
		},
		want: "GET {base}/repos/acme/web: status 500",
	}, {
		name:   "a branch's head commit",
		refuse: "GET /repos/acme/web/commits/main",
		status: http.StatusConflict,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.Ref(ctx, "ghs_test", "acme", "web", "main")
			return err
		},
		want: "GET {base}/repos/acme/web/commits/main: status 409",
	}, {
		name:   "a branch's exact ref",
		refuse: "GET /repos/acme/web/git/ref/heads/main",
		status: http.StatusBadGateway,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.Branch(ctx, "ghs_test", "acme", "web", "main")
			return err
		},
		want: "GET {base}/repos/acme/web/git/ref/heads/main: status 502",
	}, {
		name:   "a directory's listing",
		refuse: "GET /repos/acme/web/git/trees/c0ffee:docs",
		status: http.StatusInternalServerError,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.Dir(ctx, "ghs_test", "acme", "web", "c0ffee", "docs", notes.IsNote)
			return err
		},
		want: "GET {base}/repos/acme/web/git/trees/c0ffee:docs: status 500",
	}, {
		name:   "a file's blob",
		refuse: "GET /repos/acme/web/git/blobs/b1",
		status: http.StatusInternalServerError,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.DirFiles(ctx, "ghs_test", "acme", "web", Dir{SHA: "t1", Files: []DirFile{{Name: "a.md", Path: "docs/a.md", SHA: "b1", Size: 1}}})
			return err
		},
		want: "GET {base}/repos/acme/web/git/blobs/b1 (docs/a.md): status 500",
	}, {
		name:   "the App webhook's deliveries",
		refuse: "GET /app/hook/deliveries",
		status: http.StatusInternalServerError,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.DeliveryPage(ctx, "")
			return err
		},
		want: "GET {base}/app/hook/deliveries?per_page=100: status 500",
	}, {
		name:   "a redelivery request",
		refuse: "POST /app/hook/deliveries/5/attempts",
		status: http.StatusUnprocessableEntity,
		call: func(ctx context.Context, client *Client) error {
			return client.Redeliver(ctx, 5)
		},
		want: "POST {base}/app/hook/deliveries/5/attempts: status 422",
	}, {
		name:   "a limit GitHub answered",
		refuse: "GET /app/hook/deliveries",
		status: http.StatusTooManyRequests,
		call: func(ctx context.Context, client *Client) error {
			_, err := client.DeliveryPage(ctx, "")
			return err
		},
		want: "rate-limited by GitHub (status 429), next request in 1m0s",
	}}
	for _, row := range rows {
		for _, answer := range []string{"", refusal} {
			name := row.name + " with no body"
			if answer != "" {
				name = row.name + " with GitHub's body"
			}
			t.Run(name, func(t *testing.T) {
				base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					switch request := r.Method + " " + r.URL.Path; request {
					case row.refuse:
						w.WriteHeader(row.status)
						fmt.Fprint(w, answer)
					case "GET /repos/acme/web/installation", "GET /app/installations/7":
						fmt.Fprint(w, `{"id":7,"app_slug":"dispatch-test","permissions":{"contents":"read"}}`)
					case "POST /app/installations/7/access_tokens":
						w.WriteHeader(http.StatusCreated)
						fmt.Fprintf(w, `{"token":"ghs_test","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
					default:
						githubtest.Unexpected(t, w, r)
					}
				}})
				_, pemText := githubtest.Key(t)
				client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
				if err != nil {
					t.Fatalf("new client: %v", err)
				}
				want := strings.ReplaceAll(row.want, "{base}", base)
				if answer != "" && !row.data {
					want += ": " + answer
				}
				if err := row.call(context.Background(), client); err == nil || err.Error() != want {
					t.Fatalf("the call GitHub answered %d answered %v, want %q", row.status, err, want)
				}
			})
		}
	}
}

func TestSendNotesARequestGitHubDidNotAnswerUnlessItsCallerEnded(t *testing.T) {
	t.Run("a transport error", func(t *testing.T) {
		base := "http://" + testport.Refused(t)
		_, pemText := githubtest.Key(t)
		client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
		if err != nil {
			t.Fatalf("new client: %v", err)
		}
		ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
		_, _, _, readErr := client.Read(ctx, "installation-token", "/repos/acme/web")
		if readErr == nil {
			t.Fatal("a read of a port that refuses every dial succeeded")
		}
		sent, failed, cause := attempt.Outcome()
		if !sent || !failed || cause != readErr.Error() || !strings.HasPrefix(cause, "GET "+base+"/repos/acme/web: ") {
			t.Fatalf("sent %v, failed %v, cause %q; want sent and the read's own error %q", sent, failed, cause, readErr)
		}
		zipped, zip := githubreads.Begin(context.Background(), githubreads.CIReconcile)
		if _, _, _, err := client.ArtifactZip(zipped, "installation-token", "acme", "web", 7, 1<<20); err == nil {
			t.Fatal("a zip from a port that refuses every dial was read")
		}
		for what, refused := range map[string]*githubreads.Attempt{"a read": attempt, "a zip": zip} {
			if kind := refused.Failure().Kind; kind != githubreads.NoAnswer {
				t.Errorf("%s that no one answered is of the kind %q, want %q", what, kind, githubreads.NoAnswer)
			}
		}
	})

	t.Run("the client's own timeout", func(t *testing.T) {
		client := hangingGitHub(t, nil, WithRequestTimeout(50*time.Millisecond))
		ctx, attempt := githubreads.Begin(context.Background(), githubreads.CIReconcile)
		_, _, _, readErr := client.Read(ctx, "installation-token", "/repos/acme/web")
		if !errors.Is(readErr, context.DeadlineExceeded) {
			t.Fatalf("a read past the client's request timeout: err = %v, want the deadline", readErr)
		}
		sent, failed, cause := attempt.Outcome()
		if !sent || !failed || cause != readErr.Error() {
			t.Fatalf("sent %v, failed %v, cause %q; want sent and the read's own error %q", sent, failed, cause, readErr)
		}
		if kind := attempt.Failure().Kind; kind != githubreads.NoAnswer {
			t.Errorf("the failure is of the kind %q, want %q", kind, githubreads.NoAnswer)
		}
	})

	t.Run("a caller that ended", func(t *testing.T) {
		arrived := make(chan struct{}, 1)
		client := hangingGitHub(t, arrived, WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
		caller, end := context.WithCancel(context.Background())
		defer end()
		go func() {
			<-arrived
			end()
		}()
		ctx, attempt := githubreads.Begin(caller, githubreads.CIReconcile)
		_, _, _, readErr := client.Read(ctx, "installation-token", "/repos/acme/web")
		if !errors.Is(readErr, context.Canceled) {
			t.Fatalf("a read whose caller ended: err = %v, want the cancel", readErr)
		}
		if sent, failed, cause := attempt.Outcome(); !sent || failed {
			t.Fatalf("sent %v, failed %v, cause %q; want sent and nothing noted", sent, failed, cause)
		}
		ctx, attempt = githubreads.Begin(context.Background(), githubreads.ArchitectureImport)
		githubreads.NoteFailuref(ctx, "sync the source: %w", readErr)
		if kind := attempt.Failure().Kind; kind != "" {
			t.Errorf("a loop that gives up at its own end is told as %q, want no kind, since GitHub had more time", kind)
		}
	})
}

func TestRequestObserverReportsRedirectsAndUnansweredAttempts(t *testing.T) {
	const rules = "/repos/acme/web/rules/branches/feature%2Ftopic?per_page=100&page=2"
	const pull = "/repos/acme/web/pulls/17"
	refused := "http://" + testport.Refused(t) + pull
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/api/v3/repos/acme/web/rules/branches/feature%2Ftopic":
			w.Header().Set("X-RateLimit-Resource", "core")
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "4999")
			w.Header().Set("X-RateLimit-Used", "1")
			w.Header().Set("X-RateLimit-Reset", "1765000000")
			w.Header().Set("Location", githubtest.URL(r, "/api/v3"+pull))
			w.WriteHeader(http.StatusMovedPermanently)
		case "/api/v3" + pull:
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Used", "many")
			w.Header().Set("X-RateLimit-Resource", "Core budget")
			fmt.Fprint(w, `{"oversize":true}`)
		case "/api/v3/repos/acme/web/pulls/18":
			w.Header().Set("Location", refused)
			w.WriteHeader(http.StatusTemporaryRedirect)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ID: 42, ClientID: "Iv1.testclient", PEM: pemText}, base+"/api/v3")
	if err != nil {
		t.Fatal(err)
	}
	var got []RequestAnswer
	ctx := WithRequestObserver(t.Context(), func(answer RequestAnswer) { got = append(got, answer) })
	if _, _, _, err := client.ReadWithin(ctx, "unregistered-token", rules, 4); err == nil {
		t.Fatal("body past the limit was accepted")
	}
	if _, _, _, err := client.Read(ctx, "unregistered-token", "/repos/acme/web/pulls/18"); err == nil {
		t.Fatal("redirect to a refused port succeeded")
	}
	const pullTemplate = "/repos/{owner}/{repo}/pulls/{number}"
	want := []RequestAnswer{
		{Method: "GET", PathTemplate: "/repos/{owner}/{repo}/rules/branches/{branch}", Answer: 301, AppID: 42, Rate: RateHeaders{
			Resource: "core", Limit: 5000, Remaining: 4999, Used: 1, Reset: 1765000000,
			HasResource: true, HasLimit: true, HasRemaining: true, HasUsed: true, HasReset: true,
		}},
		{Method: "GET", PathTemplate: pullTemplate, Answer: 200, AppID: 42, Rate: RateHeaders{HasRemaining: true}},
		{Method: "GET", PathTemplate: pullTemplate, Answer: 307, AppID: 42},
		{Method: "GET", PathTemplate: pullTemplate, Answer: 0, AppID: 42},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("observed %+v, want %+v", got, want)
	}
}

func hangingGitHub(t *testing.T, arrived chan<- struct{}, options ...Option) *Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(_ http.ResponseWriter, r *http.Request) {
		if arrived != nil {
			select {
			case arrived <- struct{}{}:
			default:
			}
		}
		<-r.Context().Done()
	}})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, options...)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return client
}

type deadlineTransport struct{ deadlines []time.Time }

func (d *deadlineTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	deadline, _ := r.Context().Deadline()
	d.deadlines = append(d.deadlines, deadline)
	recorder := httptest.NewRecorder()
	_, _ = recorder.WriteString("{}")
	return recorder.Result(), nil
}

func TestEachCallIsBoundedByTheClientsRequestTimeout(t *testing.T) {
	_, pemText := githubtest.Key(t)
	for _, row := range []struct {
		name    string
		options []Option
		want    time.Duration
	}{
		{name: "RequestTimeout by default", want: RequestTimeout},
		{name: "a timeout of the client's own", options: []Option{WithRequestTimeout(time.Hour)}, want: time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				transport := &deadlineTransport{}
				options := append([]Option{WithHTTPClient(&http.Client{Transport: transport})}, row.options...)
				client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, "https://github.test", options...)
				if err != nil {
					t.Fatalf("new client: %v", err)
				}
				began := time.Now()
				if _, _, _, err := client.Read(context.Background(), "installation-token", "/repos/acme/web"); err != nil {
					t.Fatalf("read: %v", err)
				}
				if want := began.Add(row.want); len(transport.deadlines) != 1 || !transport.deadlines[0].Equal(want) {
					t.Fatalf("the read's requests carried the deadlines %v, want one at %v, %s past the read's start", transport.deadlines, want, row.want)
				}
			})
		})
	}
}

type limitTransport struct{ reset time.Time }

func (l limitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
	recorder := httptest.NewRecorder()
	recorder.Header().Set("X-RateLimit-Remaining", "0")
	recorder.Header().Set("X-RateLimit-Reset", strconv.FormatInt(l.reset.Unix(), 10))
	recorder.WriteHeader(http.StatusForbidden)
	_, _ = recorder.WriteString(`{"message":"API rate limit exceeded"}`)
	return recorder.Result(), nil
}

func TestAClientReadsARateLimitsWaitAgainstItsRateLimitClock(t *testing.T) {
	_, pemText := githubtest.Key(t)
	start := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)
	const wait = 90 * time.Second
	limits := &holdingLimits{}
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, "https://github.test",
		WithHTTPClient(&http.Client{Transport: limitTransport{reset: start.Add(wait)}}),
		WithLimits(limits), WithRateLimitClock(clocktest.New(start)))
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	ctx := context.Background()
	for _, row := range []struct {
		name  string
		scope string
		call  func() error
	}{
		{name: "a REST call", scope: AppScope, call: func() error {
			_, err := client.Token(ctx, 7)
			return err
		}},
		{name: "a GraphQL query", scope: GraphQLScope, call: func() error {
			_, _, _, err := client.GraphQL(ctx, "ghs_test", "query { viewer { login } }", nil)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := row.call()
			if limited, ok := AsRateLimit(err); !ok || limited.Held || limited.Wait != wait {
				t.Fatalf("err = %v, want GitHub's limit with a wait of %s: the reset %s less the clock's now %s", err, wait, start.Add(wait), start)
			}
			if recorded, ok := limits.recordedWait(row.scope); !ok || recorded != wait {
				t.Fatalf("the limit under %s was recorded with %s (recorded: %v), want %s: the reset less the clock's now", row.scope, recorded, ok, wait)
			}
		})
	}
}

func TestGraphQLPostsQueryAndVariablesWithAnInstallationToken(t *testing.T) {
	fake := &fakeGitHub{t: t}
	fake.graphQLResponse = map[string]any{"data": map[string]any{"ok": true}}
	client, token := newReaderFixture(t, fake)

	body, status, _, err := client.GraphQL(context.Background(), token, "query($q: String!) { search(query: $q, type: ISSUE, first: 1) { issueCount } }", map[string]any{"q": "repo:acme/widgets is:pr"})
	if err != nil {
		t.Fatalf("GraphQL: %v", err)
	}
	if status != http.StatusOK {
		t.Fatalf("GraphQL: status = %d, want 200", status)
	}
	var decoded struct {
		Data struct {
			OK bool `json:"ok"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil || !decoded.Data.OK {
		t.Fatalf("GraphQL response = %s, want {\"data\":{\"ok\":true}}: %v", body, err)
	}
	if !strings.Contains(fake.lastGraphQLQuery, "search(query: $q") {
		t.Errorf("fake received query = %q, want it to carry the search() call", fake.lastGraphQLQuery)
	}
	if fake.lastGraphQLVariables["q"] != "repo:acme/widgets is:pr" {
		t.Errorf("fake received variables = %v, want q = %q", fake.lastGraphQLVariables, "repo:acme/widgets is:pr")
	}
}

func TestGraphQLSendsItsQueryAndVariablesExactly(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `{"data":{}}`)
	})
	const viewer = "query { viewer { login } }"
	if _, _, _, err := client.GraphQL(t.Context(), "installation-token", viewer, nil); err != nil {
		t.Fatalf("GraphQL with nil variables: %v", err)
	}
	if got, want := fake.last(t).body, `{"query":"query { viewer { login } }","variables":null}`; got != want {
		t.Errorf("GraphQL with nil variables sent %s, want exactly %s", got, want)
	}
	for _, row := range []struct {
		name, query string
		variables   map[string]any
		want        string
	}{
		{"a nil map", viewer, nil, `{"query":"query { viewer { login } }","variables":null}`},
		{"an empty map", viewer, map[string]any{}, `{"query":"query { viewer { login } }","variables":{}}`},
		{
			"values of each kind", "query($q: String!) { search(query: $q) }\n",
			map[string]any{"q": "a<b & c>d\u2028", "first": 100, "after": (*string)(nil), "draft": false},
			`{"query":"query($q: String!) { search(query: $q) }\n","variables":{"after":null,"draft":false,"first":100,"q":"a\u003cb \u0026 c\u003ed\u2028"}}`,
		},
	} {
		if _, _, _, err := client.GraphQL(t.Context(), "installation-token", row.query, row.variables); err != nil {
			t.Fatalf("GraphQL with %s: %v", row.name, err)
		}
		if got := fake.last(t).body; got != row.want {
			t.Errorf("GraphQL with %s sent %s, want exactly %s", row.name, got, row.want)
		}
	}
}

// A query refusal whose JSON GitHub ended before it closed, with nothing missing from its declared
// length, is the rate limit with no body, beside GitHub's status and headers, held as the whole
// refusal is held. The limit is marked incomplete, and its text leaves out the bytes that arrived.
// The controls: a whole refusal and a refusal in plain text keep their bodies and are not marked
// incomplete.
func TestGraphQLRefusalWithIncompleteJSONAtEOFKeepsOnlyTheResponseMetadata(t *testing.T) {
	const prefix = `{"data":null,"errors":[{"type":"RATE_LIMITED"}]`
	for _, row := range []struct {
		name       string
		status     int
		body, want string
	}{
		{"incomplete 200", http.StatusOK, prefix, ""},
		{"incomplete 403", http.StatusForbidden, prefix, ""},
		{"incomplete 429", http.StatusTooManyRequests, `{"message":`, ""},
		{"whole refusal", http.StatusOK, prefix + "}", prefix + "}"},
		{"plain-text refusal", http.StatusTooManyRequests, "Too Many Requests", "Too Many Requests"},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}})
			_, pemText := githubtest.Key(t)
			limits := &holdingLimits{}
			client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, WithLimits(limits))
			if err != nil {
				t.Fatal(err)
			}
			body, status, header, err := client.GraphQL(t.Context(), "installation-token", "query { viewer { login } }", nil)
			limited, ok := AsRateLimit(err)
			if !ok || limited.Held || limited.Status != row.status || limited.Wait != 30*time.Second {
				t.Fatalf("GraphQL error = %v, want a fresh %d rate limit with a 30-second wait", err, row.status)
			}
			if string(body) != row.want || row.want == "" && body != nil || status != row.status || header.Get("Retry-After") != "30" {
				t.Fatalf("GraphQL body = %q, status = %d, headers = %v, want %q and the original status and headers", body, status, header, row.want)
			}
			if limited.Incomplete != (row.want == "") || row.want == "" && strings.Contains(limited.Error(), row.body) {
				t.Errorf("GraphQL limit %q, incomplete %t; want incomplete %t and no cut-off bytes in its text", limited.Error(), limited.Incomplete, row.want == "")
			}
			if scopes := limits.recordedScopes(); !slices.Equal(scopes, []string{GraphQLScope}) {
				t.Errorf("GraphQL recorded holds %v, want one hold under %s", scopes, GraphQLScope)
			}
		})
	}
}

// TestAnErrorThatALoopGivesUpOnTellsItsKind: an error of the client reaches the attempt through the words
// of the loop that gave the part up, and still tells what sort of failure it is. A tree too large for
// GitHub's API tells none.
func TestAnErrorThatALoopGivesUpOnTellsItsKind(t *testing.T) {
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }})
	_, pemText := githubtest.Key(t)
	client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	for _, failed := range []struct {
		err  error
		kind githubreads.Kind
	}{
		{&StatusError{Status: http.StatusNotFound}, githubreads.NotFound},
		{&StatusError{Status: http.StatusForbidden}, githubreads.Refused},
		{&StatusError{Status: http.StatusBadGateway}, githubreads.NoAnswer},
		{&StatusError{Status: http.StatusFound}, ""},
		{&ResponseReadError{Status: http.StatusUnprocessableEntity, err: io.ErrUnexpectedEOF}, githubreads.Refused},
		{&RateLimitError{Status: http.StatusForbidden}, githubreads.RateLimited},
		{&mintRefusedError{status: http.StatusForbidden}, githubreads.Refused},
		{&NoFileError{}, githubreads.NotFound},
		{ErrNoBranch, githubreads.NotFound},
		{ErrNoInstallation, githubreads.Refused},
		{ErrNoContentsRead, githubreads.Refused},
		{ErrRepositoryUnreadable, githubreads.Refused},
		{ErrTreeTruncated, ""},
		{client.Redeliver(t.Context(), 7), githubreads.Refused},
	} {
		ctx, attempt := githubreads.Begin(t.Context(), githubreads.DeliveryReconcile)
		githubreads.NoteFailuref(ctx, "complete partial pull request acme/web #7: %w", failed.err)
		if kind := attempt.Failure().Kind; kind != failed.kind {
			t.Errorf("%T %v is of the kind %q, want %q", failed.err, failed.err, kind, failed.kind)
		}
	}
}

// A query GitHub refuses with a rate limit whose body it cut off is noted on its attempt as that
// limit, as a whole refusal and a cut-off REST refusal are, and not as the read that failed. The
// control: a cut-off 200 that names no limit is noted as the read's own error.
func TestACutOffGraphQLRateLimitIsNotedOnItsAttemptAsTheLimit(t *testing.T) {
	for _, row := range []struct {
		name    string
		status  int
		body    string
		limited bool
	}{
		{"a 429 with a wait, cut off", http.StatusTooManyRequests, `{"message":`, true},
		{"an answer, cut off", http.StatusOK, `{"data":{"viewer":`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "30")
				w.Header().Set("Content-Length", strconv.Itoa(len(row.body)+100))
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}})
			_, pemText := githubtest.Key(t)
			client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, base, WithLimits(&holdingLimits{}))
			if err != nil {
				t.Fatal(err)
			}
			ctx, attempt := githubreads.Begin(t.Context(), githubreads.CIReconcile)
			_, _, _, err = client.GraphQL(ctx, "installation-token", "query { viewer { login } }", nil)
			limited, isLimit := AsRateLimit(err)
			if err == nil || isLimit != row.limited || isLimit && limited.Held {
				t.Fatalf("GraphQL error = %v, want a fresh rate limit %t", err, row.limited)
			}
			want := err.Error()
			if row.limited {
				want = "POST " + ShownBody(base+"/graphql") + ": " + err.Error()
			}
			if sent, failed, cause := attempt.Outcome(); !sent || !failed || cause != want {
				t.Errorf("the attempt: sent %t, failed %t, cause %q; want sent and the cause %q", sent, failed, cause, want)
			}
			if kind := attempt.Failure().Kind; (kind == githubreads.RateLimited) != row.limited || !row.limited && kind != githubreads.NoAnswer {
				t.Errorf("the failure is of the kind %q", kind)
			}
		})
	}
}

func TestGraphQLWithoutAnAppKeyIsErrNoAppKey(t *testing.T) {
	var client *Client
	if _, _, _, err := client.GraphQL(context.Background(), "token", "query { viewer { login } }", nil); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("GraphQL on a nil client: err = %v, want ErrNoAppKey", err)
	}
}

func TestCheckSourceVerifiesJWTAndResolvesInstallation(t *testing.T) {
	fake := &fakeGitHub{
		t:              t,
		installations:  map[string]string{"legion/arch": "write"},
		installationID: 4242,
		tokenExpiresAt: time.Now().Add(time.Hour),
	}
	client := newTestClient(t, fake)
	source, err := client.CheckSource(context.Background(), "legion", "arch")
	if err != nil {
		t.Fatalf("check source: %v", err)
	}
	if source.InstallationID != 4242 || source.AppSlug != "dispatch-test" {
		t.Fatalf("source: got %+v", source)
	}
}

func TestInstallationMissingIsErrNoInstallation(t *testing.T) {
	fake := &fakeGitHub{t: t, installations: map[string]string{}, tokenExpiresAt: time.Now().Add(time.Hour)}
	client := newTestClient(t, fake)
	_, err := client.CheckSource(context.Background(), "legion", "missing")
	if !errors.Is(err, ErrNoInstallation) {
		t.Fatalf("missing installation: got %v, want ErrNoInstallation", err)
	}
	if !strings.Contains(err.Error(), "legion/missing") {
		t.Fatalf("error does not name the repository: %v", err)
	}
}

func TestContentsPermissionGatesTheCheck(t *testing.T) {
	for _, test := range []struct {
		contents string
		wantErr  bool
	}{
		{contents: "read"},
		{contents: "write"},
		{contents: "none", wantErr: true},
		{contents: "", wantErr: true},
	} {
		t.Run("contents="+test.contents, func(t *testing.T) {
			fake := &fakeGitHub{
				t:              t,
				installations:  map[string]string{"legion/arch": test.contents},
				installationID: 7,
				tokenExpiresAt: time.Now().Add(time.Hour),
			}
			client := newTestClient(t, fake)
			_, err := client.CheckSource(context.Background(), "legion", "arch")
			if test.wantErr {
				if !errors.Is(err, ErrNoContentsRead) {
					t.Fatalf("contents %q: got %v, want ErrNoContentsRead", test.contents, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("contents %q: %v", test.contents, err)
			}
		})
	}
}

func TestDeliveryPermissionsGatesActionsAndPullRequests(t *testing.T) {
	for _, test := range []struct {
		name                   string
		actionsPermission      string
		pullRequestsPermission string
		wantErr                error
	}{
		{name: "both granted", actionsPermission: "read", pullRequestsPermission: "read"},
		{name: "write satisfies read", actionsPermission: "write", pullRequestsPermission: "write"},
		{name: "actions missing", actionsPermission: "", pullRequestsPermission: "read", wantErr: ErrNoActionsRead},
		{name: "actions none", actionsPermission: "none", pullRequestsPermission: "read", wantErr: ErrNoActionsRead},
		{name: "neither granted, actions checked first", actionsPermission: "", pullRequestsPermission: "", wantErr: ErrNoActionsRead},
		{name: "pull requests missing", actionsPermission: "read", pullRequestsPermission: "", wantErr: ErrNoPullRequestsRead},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeGitHub{
				t:                       t,
				installations:           map[string]string{"legion/delivery": "read"},
				actionsPermissions:      map[string]string{"legion/delivery": test.actionsPermission},
				pullRequestsPermissions: map[string]string{"legion/delivery": test.pullRequestsPermission},
				installationID:          11,
				tokenExpiresAt:          time.Now().Add(time.Hour),
			}
			client := newTestClient(t, fake)
			_, err := client.DeliveryPermissions(context.Background(), "legion", "delivery")
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("got %v, want %v", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestTokenCachesUntilNearExpiry(t *testing.T) {
	fake := &fakeGitHub{
		t:              t,
		installations:  map[string]string{"legion/arch": "read"},
		installationID: 9,
		tokenExpiresAt: time.Now().Add(time.Hour),
	}
	client := newTestClient(t, fake)
	first, err := client.Token(context.Background(), 9)
	if err != nil {
		t.Fatalf("first token: %v", err)
	}
	second, err := client.Token(context.Background(), 9)
	if err != nil {
		t.Fatalf("second token: %v", err)
	}
	if fake.tokenMints != 1 {
		t.Fatalf("token mints: got %d, want 1 (second call served from cache)", fake.tokenMints)
	}
	if first != second {
		t.Fatalf("cached token changed: %q then %q", first, second)
	}

	client.mu.Lock()
	client.tokens[9] = cachedToken{token: first, expires: client.now().Add(4 * time.Minute)}
	client.mu.Unlock()
	if _, err := client.Token(context.Background(), 9); err != nil {
		t.Fatalf("re-mint near expiry: %v", err)
	}
	if fake.tokenMints != 2 {
		t.Fatalf("token mints after expiry: got %d, want 2", fake.tokenMints)
	}
}

func TestTokenAsksForReadsOnly(t *testing.T) {
	const asked = `{"permissions":{"actions":"read","checks":"read","contents":"read","issues":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`
	reads := map[string]string{
		"actions": "read", "checks": "read", "contents": "read", "issues": "read",
		"metadata": "read", "pull_requests": "read", "statuses": "read",
	}
	widened := func(permission, access string) map[string]string {
		answered := maps.Clone(reads)
		answered[permission] = access
		return answered
	}
	ctx := context.Background()

	for _, tc := range []struct {
		name     string
		answered map[string]string
	}{
		{"an answer holding the seven reads", reads},
		{"an answer naming another permission at none, which holds nothing", widened("administration", "none")},
	} {
		t.Run("the mint posts the seven reads: "+tc.name, func(t *testing.T) {
			fake := &fakeGitHub{t: t, installationID: 9, tokenExpiresAt: time.Now().Add(time.Hour), tokenPermissions: tc.answered}
			client := newTestClient(t, fake)
			token, err := client.Token(ctx, 9)
			if err != nil || token == "" {
				t.Fatalf("Token(9) = (%q, %v), want a token", token, err)
			}
			if len(fake.tokenBodies) != 1 || fake.tokenBodies[0] != asked {
				t.Fatalf("the access_tokens bodies = %q, want one, exactly %s", fake.tokenBodies, asked)
			}
		})
	}

	t.Run("an installation without actions keeps its other reads", func(t *testing.T) {
		grant := maps.Clone(reads)
		delete(grant, "actions")
		fake := &fakeGitHub{
			t: t, installations: map[string]string{"acme/web": "read"}, installationID: 9,
			tokenExpiresAt: time.Now().Add(time.Hour), installationGranted: grant, tokenPermissions: grant,
		}
		client := newTestClient(t, fake)
		token, err := client.RepositoryToken(ctx, "acme", "web")
		if err != nil || token == "" {
			t.Fatalf("RepositoryToken(acme/web) = (%q, %v), want a token without actions", token, err)
		}
		const want = `{"permissions":{"checks":"read","contents":"read","issues":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`
		if len(fake.tokenBodies) != 1 || fake.tokenBodies[0] != want {
			t.Fatalf("the access_tokens bodies = %q, want exactly %s", fake.tokenBodies, want)
		}
		if fake.grantReads != 0 {
			t.Fatalf("grant reads by installation ID = %d, want none after the repository lookup", fake.grantReads)
		}
		if _, status, _, err := client.Read(ctx, token, "/repos/acme/web"); err != nil || status != http.StatusOK {
			t.Fatalf("a repository read without actions: status %d, %v", status, err)
		}
	})

	t.Run("refused: a read outside the installation's narrowed ask", func(t *testing.T) {
		grant := maps.Clone(reads)
		delete(grant, "statuses")
		fake := &fakeGitHub{t: t, installationID: 9, tokenExpiresAt: time.Now().Add(time.Hour), installationGranted: grant, tokenPermissions: reads}
		client := newTestClient(t, fake)
		if token, err := client.Token(ctx, 9); err == nil || token != "" {
			t.Fatalf("Token(9) = (%q, %v), want no token: statuses was not asked for", token, err)
		}
		if scope := client.TokenScope("ghs_fake_9_1"); scope != "" {
			t.Fatalf("the refused token has scope %q, want none", scope)
		}
		fake.tokenPermissions = grant
		if token, err := client.Token(ctx, 9); err != nil || token != "ghs_fake_9_2" {
			t.Fatalf("the next Token(9) = (%q, %v), want a new, narrower token", token, err)
		}
		if fake.grantReads != 1 {
			t.Fatalf("grant reads = %d, want one: the retry reuses the cached grant", fake.grantReads)
		}
	})

	t.Run("refused: an installation granting none of the seven reads", func(t *testing.T) {
		fake := &fakeGitHub{
			t: t, installationID: 9, tokenExpiresAt: time.Now().Add(time.Hour),
			installationGranted: map[string]string{"administration": "write", "actions": "none", "workflows": "write"},
			tokenPermissions:    map[string]string{"administration": "write", "workflows": "write"},
		}
		client := newTestClient(t, fake)
		for range 2 {
			token, err := client.Token(ctx, 9)
			if err == nil || token != "" || !strings.Contains(err.Error(), "grants none of the reads") {
				t.Fatalf("Token(9) = (%q, %v), want no token and a refusal naming the missing reads", token, err)
			}
		}
		if fake.tokenMints != 0 || len(fake.tokenBodies) != 0 {
			t.Fatalf("access_tokens calls = %d with bodies %q, want none", fake.tokenMints, fake.tokenBodies)
		}
		if fake.grantReads != 1 {
			t.Fatalf("grant reads = %d, want one: the second refusal reuses the cached grant", fake.grantReads)
		}
	})

	for _, tc := range []struct {
		name     string
		answered map[string]string
		extra    string
	}{
		{"a permission the body did not name", widened("administration", "read"), "administration: read"},
		{"a permission the body did not name, at no access word", widened("administration", ""), "administration at an access GitHub does not give"},
		{"an empty permission name", widened("", "read"), "a permission whose name GitHub does not give"},
		{"a named permission at write", widened("statuses", "write"), "statuses: write"},
		{"a named permission at a level GitHub does not give", widened("contents", "maintain"), "contents at an access GitHub does not give"},
		{"a permission named by the token", widened("ghs_fake_9_1", "write"), "a permission whose name GitHub does not give"},
		{"a permission named by a JWT", widened("eyJhbGciOiJSUzI1NiJ9.e30.c2ln", "read"), "a permission whose name GitHub does not give"},
		{"a named permission at the token", widened("contents", "ghs_fake_9_1"), "contents at an access GitHub does not give"},
		{
			"the installation's whole grant, which a mint whose body was dropped gets",
			map[string]string{
				"actions": "read", "checks": "write", "contents": "write", "issues": "write", "metadata": "read",
				"pull_requests": "write", "statuses": "write", "workflows": "write",
			},
			"checks: write",
		},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			fake := &fakeGitHub{t: t, installationID: 9, tokenExpiresAt: time.Now().Add(time.Hour), tokenPermissions: tc.answered}
			client := newTestClient(t, fake)
			token, err := client.Token(ctx, 9)
			if err == nil || token != "" || !strings.Contains(err.Error(), tc.extra) {
				t.Fatalf("Token(9) = (%q, %v), want no token and a refusal naming %s", token, err, tc.extra)
			}
			if strings.Contains(err.Error(), "ghs_fake") || strings.Contains(err.Error(), "eyJ") {
				t.Fatalf("the refusal %q quotes the token or a JWT", err)
			}
			if scope := client.TokenScope("ghs_fake_9_1"); scope != "" {
				t.Fatalf("the refused token is credited to scope %q, want none", scope)
			}
			fake.tokenPermissions = reads
			again, err := client.Token(ctx, 9)
			if err != nil || again != "ghs_fake_9_2" || fake.tokenMints != 2 {
				t.Fatalf("the next Token(9) = (%q, %v) after %d mints, want a second mint's token: the refused one is not cached", again, err, fake.tokenMints)
			}
			if len(fake.tokenBodies) != 2 || fake.tokenBodies[0] != asked || fake.tokenBodies[1] != asked {
				t.Fatalf("the access_tokens bodies = %q, want two, each exactly %s", fake.tokenBodies, asked)
			}
		})
	}

	t.Run("refused: the token is counted under no installation", func(t *testing.T) {
		counter := githubrate.NewCounter()
		fake, client := startRateGitHub(t, WithRateCounter(counter))
		fake.answerGrant(`{"contents":"read","metadata":"read"}`)
		fake.answerPermissions(`{"contents":"read","metadata":"read","statuses":"read"}`)
		if token, err := client.Token(ctx, 7); err == nil || token != "" {
			t.Fatalf("Token(7) = (%q, %v), want no token and a refusal", token, err)
		}
		if _, status, _, err := client.Read(ctx, "ghs_rate_7_1", "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
			t.Fatalf("a read with the refused token: status %d, %v", status, err)
		}
		if core, graphql := counter.Own("7"); len(core) != 0 || len(graphql) != 0 {
			t.Fatalf("installation 7's own calls after a read with the refused token are core %v and GraphQL %v, want none", core, graphql)
		}
		fake.answerPermissions(`{"contents":"read","metadata":"read"}`)
		token, err := client.Token(ctx, 7)
		if err != nil || token != "ghs_rate_7_2" {
			t.Fatalf("the next Token(7) = (%q, %v), want the second mint's token", token, err)
		}
		if _, status, _, err := client.Read(ctx, token, "/repos/acme/web/pulls/1"); err != nil || status != http.StatusOK {
			t.Fatalf("a read with the accepted token: status %d, %v", status, err)
		}
		if core, _ := counter.Own("7"); fmt.Sprint(core) != "map[UNKNOWN:1]" {
			t.Fatalf("installation 7's own core calls after a read with the accepted token are %v, want map[UNKNOWN:1]", core)
		}
	})
}

func TestTokenReusesFreshInstallationGrants(t *testing.T) {
	for _, lookup := range []string{"repository", "list", "live list", "cold ID"} {
		t.Run(lookup, func(t *testing.T) {
			ctx := context.Background()
			grant := map[string]string{"contents": "write", "metadata": "read", "actions": "none", "administration": "write"}
			fake := &fakeGitHub{
				t: t, installations: map[string]string{"acme/web": "read"}, installationID: 9,
				tokenExpiresAt: time.Now().Add(time.Hour), installationGranted: grant,
				tokenPermissions: map[string]string{"contents": "read", "metadata": "read"},
				appInstallations: []map[string]any{{"id": 9, "permissions": grant}},
			}
			client := newTestClient(t, fake)
			now := time.Now()
			client.grants.now = func() time.Time { return now }
			var err error
			switch lookup {
			case "repository":
				_, err = client.Installed(ctx, "acme", "web")
			case "list":
				_, err = client.ListInstallations(ctx)
			case "live list":
				_, err = client.ReadInstallations(ctx)
			}
			if err != nil {
				t.Fatalf("warm the grant cache: %v", err)
			}
			mint := func() {
				t.Helper()
				client.mu.Lock()
				delete(client.tokens, 9)
				client.mu.Unlock()
				if token, err := client.Token(ctx, 9); err != nil || token == "" {
					t.Fatalf("Token(9) = (%q, %v), want a token", token, err)
				}
			}
			mint()
			wantReads := 0
			if lookup == "cold ID" {
				wantReads = 1
			}
			fake.installationGranted = map[string]string{"contents": "write", "metadata": "read", "statuses": "write"}
			now = now.Add(10*time.Minute - time.Nanosecond)
			mint()
			if fake.grantReads != wantReads {
				t.Fatalf("ID grant lookups before ten minutes = %d, want %d", fake.grantReads, wantReads)
			}
			now = now.Add(time.Nanosecond)
			mint()
			if fake.grantReads != wantReads+1 {
				t.Fatalf("ID grant lookups at ten minutes = %d, want %d", fake.grantReads, wantReads+1)
			}
			const before = `{"permissions":{"contents":"read","metadata":"read"}}`
			const after = `{"permissions":{"contents":"read","metadata":"read","statuses":"read"}}`
			if !reflect.DeepEqual(fake.tokenBodies, []string{before, before, after}) {
				t.Fatalf("mint bodies = %q, want write grants narrowed to reads, then a refreshed grant with statuses", fake.tokenBodies)
			}
		})
	}
}

// A mint whose installation's grant aged out lists the App's installations again when the client
// listed them before but not within ten minutes, so one list refreshes every installation's grant
// and the next installation's mint reads none. A client that never listed, and an installation the
// list does not name, read the grant alone, and no second list goes out within the ten minutes.
// Each list GitHub answers reaches OnInstallationsListed.
func TestAMintPastTheGrantCacheListsOnceForEveryInstallation(t *testing.T) {
	key, pemText := githubtest.Key(t)
	// The test runs in a synctest bubble, so the App JWT, the caches and the fake GitHub read one
	// fake clock.
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		grant := map[string]string{"contents": "read", "metadata": "read"}
		fake := &fakeGitHub{
			t: t, installationID: 9, tokenExpiresAt: time.Now().Add(time.Hour), tokenPermissions: grant,
			publicKey: &key.PublicKey, clientID: "Iv1.testclient",
			appInstallations: []map[string]any{{"id": 9, "permissions": grant}, {"id": 10, "permissions": grant}},
		}
		handler := fake.handler()
		transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w.Result(), nil
		})
		client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, "https://github.test",
			WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil || client == nil {
			t.Fatalf("new client: %v, %v", client, err)
		}
		heard := 0
		client.OnInstallationsListed(func([]Installation) { heard++ })
		mint := func(id int64, lists, grantReads int, why string) {
			t.Helper()
			client.mu.Lock()
			delete(client.tokens, id)
			client.mu.Unlock()
			if token, err := client.Token(ctx, id); err != nil || token == "" {
				t.Fatalf("Token(%d) = (%q, %v), want a token", id, token, err)
			}
			if fake.appInstallationsCalls != lists || fake.grantReads != grantReads {
				t.Fatalf("%s: %d lists and %d grant reads so far, want %d and %d", why, fake.appInstallationsCalls, fake.grantReads, lists, grantReads)
			}
		}
		mint(9, 0, 1, "a client that never listed")
		if _, err := client.ListInstallations(ctx); err != nil {
			t.Fatalf("list installations: %v", err)
		}
		time.Sleep(installationsCacheTTL)
		mint(9, 2, 1, "a mint ten minutes after the list")
		mint(10, 2, 1, "another installation's mint right after that list")
		mint(11, 2, 2, "an installation the list does not name")

		// A list slower than relistWait does not hold the mint: the mint reads its own grant while
		// the list goes on, and the list, once answered, serves the next installation's mint.
		fake.listDelay = 15 * time.Second
		time.Sleep(installationsCacheTTL)
		client.mu.Lock()
		delete(client.tokens, 9)
		client.mu.Unlock()
		start := time.Now()
		if token, err := client.Token(ctx, 9); err != nil || token == "" {
			t.Fatalf("Token(9) during a slow list = (%q, %v), want a token", token, err)
		}
		if waited := time.Since(start); waited > relistWait {
			t.Errorf("a mint waited %v for a slow list, want no more than %v", waited, relistWait)
		}
		time.Sleep(fake.listDelay)
		synctest.Wait()
		// The mint's Token call orders this read after the list's writes (the client's lock).
		mint(10, 3, 3, "another installation's mint after the slow list answered, counting the slow mint's list and grant read")
		if heard != 3 {
			t.Errorf("OnInstallationsListed heard %d lists, want 3", heard)
		}
	})
}

// A failed list of the App's installations holds the relist for the list cache's ten minutes: each
// mint in those ten minutes reads its own installation's grant once, and none lists again. So a
// failed list costs at most one grant read per installation, and the first mint past the ten
// minutes lists again.
func TestAFailedListHoldsTheRelistForTenMinutes(t *testing.T) {
	key, pemText := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		grant := map[string]string{"contents": "read", "metadata": "read"}
		const installations = 10
		var listed []map[string]any
		for id := 1; id <= installations; id++ {
			listed = append(listed, map[string]any{"id": id, "permissions": grant})
		}
		fake := &fakeGitHub{
			t: t, installationID: 1, tokenExpiresAt: time.Now().Add(time.Hour), tokenPermissions: grant,
			publicKey: &key.PublicKey, clientID: "Iv1.testclient", appInstallations: listed,
		}
		handler := fake.handler()
		transport := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			return w.Result(), nil
		})
		client, err := New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText}, "https://github.test",
			WithHTTPClient(&http.Client{Transport: transport}))
		if err != nil || client == nil {
			t.Fatalf("new client: %v, %v", client, err)
		}
		mint := func(id int64) {
			t.Helper()
			client.mu.Lock()
			delete(client.tokens, id)
			client.mu.Unlock()
			if token, err := client.Token(ctx, id); err != nil || token == "" {
				t.Fatalf("Token(%d) = (%q, %v), want a token", id, token, err)
			}
		}
		if _, err := client.ListInstallations(ctx); err != nil {
			t.Fatalf("list installations: %v", err)
		}
		time.Sleep(installationsCacheTTL)
		fake.appInstallationsFail = true
		if _, err := client.ListInstallations(ctx); err == nil {
			t.Fatal("a list GitHub answers 502 succeeded")
		}
		fake.appInstallationsFail = false
		failedAt, lists := time.Now(), fake.appInstallationsCalls
		// Installations 1 to 9 mint twice in the ten minutes after the failed list, and installation
		// 10 mints once, a second before they end.
		for range 2 {
			for id := int64(1); id < installations; id++ {
				mint(id)
				time.Sleep(20 * time.Second)
			}
		}
		time.Sleep(time.Until(failedAt.Add(installationsCacheTTL - time.Second)))
		mint(installations)
		// Each Token call orders these reads after the fake's writes (the client's lock).
		if fake.appInstallationsCalls != lists || fake.grantReads > installations {
			t.Fatalf("%d mints of %d installations in the ten minutes after a failed list sent %d more lists and %d grant reads, want no list and at most %d grant reads",
				2*installations-1, installations, fake.appInstallationsCalls-lists, fake.grantReads, installations)
		}
		for id, reads := range fake.grantReadIDs {
			if reads > 1 {
				t.Errorf("installation %s's grant was read %d times in the ten minutes after a failed list, want once", id, reads)
			}
		}
		// Installation 1's grant, read right after the failed list, has aged out: its mint lists.
		grantReads := fake.grantReads
		time.Sleep(2 * time.Second)
		mint(1)
		if fake.appInstallationsCalls != lists+1 || fake.grantReads != grantReads {
			t.Fatalf("the first mint past the ten minutes sent %d lists and %d grant reads, want one list and no grant read",
				fake.appInstallationsCalls-lists, fake.grantReads-grantReads)
		}
	})
}

func TestARefusedMintReadsTheGrantAgain(t *testing.T) {
	ctx := context.Background()
	fake := &fakeGitHub{
		t: t, installations: map[string]string{"acme/web": "read"}, installationID: 9,
		tokenExpiresAt: time.Now().Add(time.Hour),
		installationGranted: map[string]string{
			"actions": "read", "checks": "read", "contents": "read", "issues": "read",
			"metadata": "read", "pull_requests": "read", "statuses": "read",
		},
		tokenPermissions: map[string]string{"contents": "read", "metadata": "read"},
	}
	client := newTestClient(t, fake)
	if _, err := client.Installed(ctx, "acme", "web"); err != nil {
		t.Fatalf("warm the grant cache: %v", err)
	}
	fake.installationGranted = map[string]string{"contents": "read", "metadata": "read"}
	if token, err := client.Token(ctx, 9); err == nil || token != "" || !strings.Contains(err.Error(), "status 422") {
		t.Fatalf("Token(9) with a grant that lost reads = (%q, %v), want no token and GitHub's 422", token, err)
	}
	token, err := client.Token(ctx, 9)
	if err != nil || token != "ghs_fake_9_2" {
		t.Fatalf("the next Token(9) = (%q, %v), want the second mint's token", token, err)
	}
	if fake.grantReads != 1 {
		t.Fatalf("grant reads by installation ID = %d, want one, after the refused mint", fake.grantReads)
	}
	const stale = `{"permissions":{"actions":"read","checks":"read","contents":"read","issues":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`
	const fresh = `{"permissions":{"contents":"read","metadata":"read"}}`
	if !reflect.DeepEqual(fake.tokenBodies, []string{stale, fresh}) {
		t.Fatalf("mint bodies = %q, want the stale grant's reads, then the reads left", fake.tokenBodies)
	}
}

// A mint GitHub refuses is no *StatusError: the callers that act on GitHub's status of a read
// through a *StatusError (a commit read refused for good, a verify that stops for good, runs read
// as gone, a receipt read as denied) would otherwise take the mint's status for the read's. Its
// log fields still name GitHub's status.
func TestARefusedMintIsNoStatusErrorAndLogsItsStatus(t *testing.T) {
	ctx := context.Background()
	fake := &fakeGitHub{
		t: t, installations: map[string]string{"acme/web": "read"}, installationID: 9,
		tokenExpiresAt: time.Now().Add(time.Hour),
		installationGranted: map[string]string{
			"actions": "read", "checks": "read", "contents": "read", "issues": "read",
			"metadata": "read", "pull_requests": "read", "statuses": "read",
		},
		tokenPermissions: map[string]string{"contents": "read", "metadata": "read"},
	}
	client := newTestClient(t, fake)
	if _, err := client.Installed(ctx, "acme", "web"); err != nil {
		t.Fatalf("warm the grant cache: %v", err)
	}
	fake.installationGranted = map[string]string{"contents": "read", "metadata": "read"}
	_, err := client.Token(ctx, 9)
	if err == nil || !strings.Contains(err.Error(), "status 422") {
		t.Fatalf("Token(9) with a grant that lost reads: error %v, want GitHub's 422", err)
	}
	if status := (*StatusError)(nil); errors.As(err, &status) {
		t.Errorf("a refused mint is a *StatusError of %d: %v", status.Status, err)
	}
	var fielder interface{ RefusalLogFields() []any }
	if !errors.As(err, &fielder) || !reflect.DeepEqual(fielder.RefusalLogFields(), []any{"upstream_status", http.StatusUnprocessableEntity}) {
		t.Errorf("a refused mint gives no log field upstream_status=422: %v", err)
	}
}

func TestNilClientAnswersErrNoAppKey(t *testing.T) {
	client, err := New(nil, "")
	if err != nil || client != nil {
		t.Fatalf("New(nil): got (%v, %v), want (nil, nil)", client, err)
	}
	client, err = New(&auth.AppConfig{ClientID: "Iv1.x"}, "")
	if err != nil || client != nil {
		t.Fatalf("New(no PEM): got (%v, %v), want (nil, nil)", client, err)
	}
	if _, err := client.CheckSource(context.Background(), "legion", "arch"); !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("nil client check: got %v, want ErrNoAppKey", err)
	}
	if token, statuses, err := client.RepositoryTokenWithStatuses(context.Background(), "legion", "arch"); token != "" || statuses || !errors.Is(err, ErrNoAppKey) {
		t.Fatalf("nil client RepositoryTokenWithStatuses: got (%q, %v, %v), want no token, no statuses and ErrNoAppKey", token, statuses, err)
	}
}

func TestNewRejectsMalformedKey(t *testing.T) {
	if _, err := New(&auth.AppConfig{ClientID: "Iv1.x", PEM: "not a key"}, ""); err == nil {
		t.Fatal("malformed PEM accepted")
	}
}

const mainCommit = "c0ffeec0ffeec0ffeec0ffeec0ffeec0ffeec0ff"

func newReaderFixture(t *testing.T, fake *fakeGitHub) (*Client, string) {
	t.Helper()
	fake.installations = map[string]string{"legion/arch": "read"}
	fake.installationID = 7
	fake.tokenExpiresAt = time.Now().Add(time.Hour)
	if fake.commits == nil {
		fake.commits = map[string]string{"main": mainCommit}
	}
	client := newTestClient(t, fake)
	token, err := client.Token(context.Background(), 7)
	if err != nil {
		t.Fatalf("mint token: %v", err)
	}
	return client, token
}

func TestRefResolvesTheBranchCommit(t *testing.T) {
	fake := &fakeGitHub{t: t}
	client, token := newReaderFixture(t, fake)

	sha, err := client.Ref(context.Background(), token, "legion", "arch", "main")
	if err != nil || sha != mainCommit {
		t.Fatalf("ref: sha=%q err=%v", sha, err)
	}

	if _, err := client.Ref(context.Background(), token, "legion", "arch", "gone"); !errors.Is(err, ErrNoBranch) {
		t.Fatalf("missing branch: err=%v, want ErrNoBranch", err)
	}
}

func TestRefMissingBranchIsErrNoBranch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
	}{
		{name: "404 not found", status: http.StatusNotFound},
		{name: "422 no commit found", status: http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGitHub{t: t, missingBranchStatus: tc.status}
			client, token := newReaderFixture(t, fake)
			sha, err := client.Ref(context.Background(), token, "legion", "arch", "gone")
			if !errors.Is(err, ErrNoBranch) {
				t.Fatalf("missing branch answered %d: err=%v, want ErrNoBranch", tc.status, err)
			}
			if sha != "" {
				t.Fatalf("missing branch answered %d: sha=%q, want none", tc.status, sha)
			}
		})
	}
}

func TestRefReadsTheHeadOfALargeCommit(t *testing.T) {
	const large = "dddddddddddddddddddddddddddddddddddddddd"
	fake := &fakeGitHub{
		t:            t,
		commits:      map[string]string{"main": mainCommit, "big/change": large},
		largeCommits: map[string]bool{"big/change": true},
	}
	client, token := newReaderFixture(t, fake)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/repos/legion/arch/commits/big%2Fchange", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	fake.handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Body.Len() <= responseLimit {
		t.Fatalf("large commit's JSON answer is %d bytes (status %d), want more than the %d cap", recorder.Body.Len(), recorder.Code, responseLimit)
	}

	sha, err := client.Ref(context.Background(), token, "legion", "arch", "big/change")
	if err != nil {
		t.Fatalf("Ref: %v", err)
	}
	if sha != large {
		t.Fatalf("Ref = %q, want %q", sha, large)
	}
}

func TestRefRefusesAnAnswerThatIsNotACommitSHA(t *testing.T) {
	for _, tc := range []struct {
		name string
		fake *fakeGitHub
		body []string
	}{
		{
			name: "the commit's JSON",
			fake: &fakeGitHub{ignoresSHAMediaType: true},
			body: []string{mainCommit, `"sha"`, "{"},
		},
		{
			name: "a body that is no SHA",
			fake: &fakeGitHub{commits: map[string]string{"main": "not-a-sha"}},
			body: []string{"not-a-sha"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.fake.t = t
			client, token := newReaderFixture(t, tc.fake)
			sha, err := client.Ref(context.Background(), token, "legion", "arch", "main")
			if err == nil {
				t.Fatalf("Ref = %q, want an error", sha)
			}
			if errors.Is(err, ErrNoBranch) {
				t.Fatalf("Ref error %q is ErrNoBranch, want a failed read", err)
			}
			for _, text := range tc.body {
				if strings.Contains(err.Error(), text) {
					t.Fatalf("Ref error %q quotes the body's %q", err, text)
				}
			}
			if !strings.Contains(err.Error(), "legion/arch@main") {
				t.Fatalf("Ref error %q names no branch", err)
			}
		})
	}
}

func readDir(t *testing.T, client *Client, token string) (Dir, map[string][]byte, error) {
	t.Helper()
	listing, err := client.Dir(context.Background(), token, "legion", "arch", "c0ffee", ".dispatch/architecture", notes.IsNote)
	if err != nil {
		return listing, nil, err
	}
	files, err := client.DirFiles(context.Background(), token, "legion", "arch", listing)
	return listing, files, err
}

func TestDirFilesReadsEveryRegularMarkdownFileInTheDirectory(t *testing.T) {
	fake := &fakeGitHub{
		t: t,
		files: map[string]string{
			".dispatch/architecture/api.md":      "the api\n",
			".dispatch/architecture/store.md":    "the store\n",
			".dispatch/architecture/tool.md":     "executable bit\n",
			".dispatch/architecture/link.md":     "../../README.md",
			".dispatch/architecture/notes.txt":   "not markdown",
			".dispatch/architecture/sub/deep.md": "not a direct child",
			"README.md":                          "not in the directory",
			".dispatch/architecture-adjacent.md": "prefix sibling, not inside the directory",
		},
		modes: map[string]string{
			".dispatch/architecture/tool.md": "100755",
			".dispatch/architecture/link.md": "120000",
		},
	}
	client, token := newReaderFixture(t, fake)

	listing, files, err := readDir(t, client, token)
	if err != nil {
		t.Fatalf("dir files: %v", err)
	}
	want := map[string][]byte{"api.md": []byte("the api\n"), "store.md": []byte("the store\n"), "tool.md": []byte("executable bit\n")}
	if !reflect.DeepEqual(files, want) {
		t.Fatalf("files = %#v, want %#v (a symlink is not a component)", files, want)
	}
	if listing.SHA == "" {
		t.Fatal("listing carries no subtree sha")
	}
	if !reflect.DeepEqual(fake.treeReads, []string{"c0ffee:.dispatch/architecture"}) {
		t.Fatalf("tree reads = %#v, want the one subtree read", fake.treeReads)
	}
}

func TestDirListsTheSubtreeNotTheRepository(t *testing.T) {
	fake := &fakeGitHub{
		t:           t,
		files:       map[string]string{".dispatch/architecture/api.md": "the api\n"},
		repoEntries: 6000,
	}
	client, token := newReaderFixture(t, fake)

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/repos/legion/arch/git/trees/c0ffee", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	fake.handler().ServeHTTP(recorder, request)
	if recorder.Body.Len() <= responseLimit {
		t.Fatalf("whole-repository tree is %d bytes, want more than the %d cap", recorder.Body.Len(), responseLimit)
	}
	fake.treeReads = nil

	_, files, err := readDir(t, client, token)
	if err != nil || len(files) != 1 {
		t.Fatalf("subtree read: files=%v err=%v", files, err)
	}
	if !reflect.DeepEqual(fake.treeReads, []string{"c0ffee:.dispatch/architecture"}) {
		t.Fatalf("tree reads = %#v, want only the subtree", fake.treeReads)
	}
}

func TestDirMissingDirectoryIsAnEmptyListing(t *testing.T) {
	fake := &fakeGitHub{t: t, files: map[string]string{"README.md": "no architecture dir"}}
	client, token := newReaderFixture(t, fake)

	listing, files, err := readDir(t, client, token)
	if err != nil || len(files) != 0 || listing.SHA != "" || len(listing.Files) != 0 {
		t.Fatalf("missing directory: listing=%+v files=%v err=%v, want empty and no error", listing, files, err)
	}
}

func TestDirTruncatedTreeIsTyped(t *testing.T) {
	fake := &fakeGitHub{t: t, truncated: true, files: map[string]string{".dispatch/architecture/api.md": "x"}}
	client, token := newReaderFixture(t, fake)

	if _, _, err := readDir(t, client, token); !errors.Is(err, ErrTreeTruncated) {
		t.Fatalf("truncated tree: err=%v, want ErrTreeTruncated", err)
	}
}

func TestDirFilesBlobVanishingMidFetchFailsTheWholeRead(t *testing.T) {
	fake := &fakeGitHub{
		t: t,
		files: map[string]string{
			".dispatch/architecture/api.md":   "the api\n",
			".dispatch/architecture/store.md": "the store\n",
		},
		missingBlobs: map[string]bool{".dispatch/architecture/api.md": true, ".dispatch/architecture/store.md": true},
	}
	client, token := newReaderFixture(t, fake)

	if _, _, err := readDir(t, client, token); err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Fatalf("vanished blob: err=%v, want a 404 failure", err)
	}
}

func TestDirFilesEnforceMaxFileSize(t *testing.T) {
	atCap := strings.Repeat("x", notes.MaxFileSize)
	fake := &fakeGitHub{t: t, files: map[string]string{".dispatch/architecture/big.md": atCap}}
	client, token := newReaderFixture(t, fake)
	_, files, err := readDir(t, client, token)
	if err != nil || len(files["big.md"]) != notes.MaxFileSize {
		t.Fatalf("file at the cap: len=%d err=%v", len(files["big.md"]), err)
	}

	fake.sizes = map[string]int64{".dispatch/architecture/big.md": notes.MaxFileSize + 1}
	fake.missingBlobs = map[string]bool{".dispatch/architecture/big.md": true}
	_, _, err = readDir(t, client, token)
	if !errors.Is(err, notes.ErrFileTooLarge) || !strings.Contains(err.Error(), ".dispatch/architecture/big.md") {
		t.Fatalf("oversized listing: err=%v, want notes.ErrFileTooLarge naming the file, refused before the blob read", err)
	}
}

func TestListInstallationsPaginatesCachesAndDetectsARateLimit(t *testing.T) {
	fake := &fakeGitHub{t: t, installationID: 1, tokenExpiresAt: time.Now().Add(time.Hour)}
	for i := range 150 {
		fake.appInstallations = append(fake.appInstallations, map[string]any{
			"id": int64(i + 1), "app_slug": "dispatch-test",
			"account":     map[string]any{"login": fmt.Sprintf("account-%d", i+1)},
			"permissions": map[string]string{"contents": "read"},
		})
	}
	client := newTestClient(t, fake)

	installations, err := client.ListInstallations(context.Background())
	if err != nil {
		t.Fatalf("ListInstallations: %v", err)
	}
	if len(installations) != 150 {
		t.Fatalf("len(installations) = %d, want 150 (pagination across 2 pages of 100)", len(installations))
	}
	if fake.appInstallationsCalls != 2 {
		t.Fatalf("GET /app/installations calls = %d, want 2", fake.appInstallationsCalls)
	}
	if installations[0].AccountLogin != "account-1" || installations[149].AccountLogin != "account-150" {
		t.Fatalf("installations[0].AccountLogin=%q installations[149].AccountLogin=%q, want account-1/account-150", installations[0].AccountLogin, installations[149].AccountLogin)
	}

	if _, err := client.ListInstallations(context.Background()); err != nil {
		t.Fatalf("ListInstallations (cached): %v", err)
	}
	if fake.appInstallationsCalls != 2 {
		t.Fatalf("GET /app/installations calls after a cached call = %d, want still 2", fake.appInstallationsCalls)
	}

	rateLimited := &fakeGitHub{t: t, installationID: 1, tokenExpiresAt: time.Now().Add(time.Hour), appInstallationsRateLimitOnCall: 1}
	rateLimitedClient := newTestClient(t, rateLimited)
	_, err = rateLimitedClient.ListInstallations(context.Background())
	var limited *RateLimitError
	if !errors.As(err, &limited) {
		t.Fatalf("ListInstallations with a 403 rate limit: err = %v, want a *RateLimitError", err)
	}
}
