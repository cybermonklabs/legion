//go:build switchharness

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

type switchHarnessHTTPClient struct {
	t                        *testing.T
	dispatch, issuer, minter string
	http                     *http.Client
}

func (c switchHarnessHTTPClient) request(method, target, token string, body any, want int) []byte {
	c.t.Helper()
	return c.send(method, target, body, want, func(request *http.Request) {
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
	})
}

func (c switchHarnessHTTPClient) send(method, target string, body any, want int, authenticate func(*http.Request)) []byte {
	c.t.Helper()
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(c.t.Context(), method, target, bytes.NewReader(payload))
	if err != nil {
		c.t.Fatal(err)
	}
	authenticate(request)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, target, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	if response.StatusCode != want {
		c.t.Fatalf("%s %s = %d: %s; want %d", method, target, response.StatusCode, answer, want)
	}
	return answer
}

func (c switchHarnessHTTPClient) token(body any) string {
	c.t.Helper()
	var answer struct {
		Token     string     `json:"token"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(c.request(http.MethodPost, c.minter+"/v1/tokens", "", body, 200), &answer); err != nil {
		c.t.Fatal(err)
	}
	if answer.Token == "" {
		c.t.Fatal("minter returned no token")
	}
	return answer.Token
}

func (c switchHarnessHTTPClient) privacy(key, token string) projectPrivacy {
	c.t.Helper()
	var answer projectPrivacy
	if err := json.Unmarshal(c.request(http.MethodGet, c.dispatch+"/api/v2/projects/"+key+"/privacy", token, nil, 200), &answer); err != nil {
		c.t.Fatal(err)
	}
	return answer
}

// browserPrivacy reads key's privacy as person through the harness Dispatch's browser identity,
// header:X-Dispatch-User. A personal bearer is a session credential, and row security gives a
// private project's owner arm only to a person's browser credential.
func (c switchHarnessHTTPClient) browserPrivacy(key, person string) projectPrivacy {
	c.t.Helper()
	var answer projectPrivacy
	body := c.send(http.MethodGet, c.dispatch+"/api/v2/projects/"+key+"/privacy", nil, 200, func(request *http.Request) {
		request.Header.Set(identity.UserHeader, person)
	})
	if err := json.Unmarshal(body, &answer); err != nil {
		c.t.Fatal(err)
	}
	return answer
}

func (c switchHarnessHTTPClient) repositories(key, token string) projectRepositoriesAnswer {
	c.t.Helper()
	var answer projectRepositoriesAnswer
	if err := json.Unmarshal(c.request(http.MethodGet, c.dispatch+"/api/v1/access/projects/"+key+"/repositories", token, nil, 200), &answer); err != nil {
		c.t.Fatal(err)
	}
	return answer
}

func requireHarnessCode(t *testing.T, body []byte, want string) {
	t.Helper()
	var answer struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode refusal: %v: %s", err, body)
	}
	if answer.Code != want {
		t.Fatalf("refusal code = %q; want %q: %s", answer.Code, want, body)
	}
}

func TestTheSwitchHarnessServesOverHTTP(t *testing.T) {
	// Not parallel: these ordered subcases drive one externally owned harness through a complete transition.
	input := make([]string, 3)
	for i, name := range []string{"SWITCH_HARNESS_DISPATCH_URL", "SWITCH_HARNESS_ISSUER_URL", "SWITCH_HARNESS_MINTER_URL"} {
		input[i] = strings.TrimRight(os.Getenv(name), "/")
		if input[i] == "" {
			t.Fatalf("%s is required", name)
		}
		parsed, err := url.Parse(input[i])
		if err != nil || parsed.Host == "" {
			t.Fatalf("%s is not an HTTP URL", name)
		}
	}
	c := switchHarnessHTTPClient{t: t, dispatch: input[0], issuer: input[1], minter: input[2], http: &http.Client{Timeout: 45 * time.Second}}
	var configuration struct {
		Confirmers         map[string]string `json:"confirmers"`
		RepositoryStoppers []string          `json:"repository_stoppers"`
	}
	var owner, writer, accessToken string
	tokens := map[string]string{}
	digest := sha256.Sum256([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
	key := "SH" + strings.ToUpper(hex.EncodeToString(digest[:3]))
	repository := "example/" + strings.ToLower(key)
	joined := "example/" + strings.ToLower(key) + "-joined"
	base := c.dispatch + "/harness/projects/" + key
	var closing time.Time
	proofBody := func(stopper string, since time.Time, names []string) map[string]any {
		body := map[string]any{"closing_since": since}
		if slices.Contains(configuration.RepositoryStoppers, stopper) {
			body["repositories"] = names
		}
		switch stopper {
		case "daemon", "broker", "session-watch", "store-fence", "ci-exchange":
		default:
			body["resources"] = 0
		}
		return body
	}
	confirm := func(stopper string) {
		names := c.repositories(key, accessToken).Repositories
		c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/privacy/confirmations/"+stopper, tokens[stopper], proofBody(stopper, closing, names), 200)
	}
	t.Run("readyOnTheGivenPorts", func(t *testing.T) {
		c.t = t
		if err := json.Unmarshal(c.request(http.MethodGet, c.dispatch+"/harness/confirmers", "", nil, 200), &configuration); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"session-watch", "store-fence", "scheduler", "scheduler-transcripts", "ctx-publish", "ci-exchange"} {
			if configuration.Confirmers[name] == "" {
				t.Fatalf("harness must declare %s", name)
			}
		}
		if !slices.Contains(configuration.RepositoryStoppers, "ci-exchange") {
			t.Fatal("ci-exchange is missing from repository_stoppers")
		}
		var discovery struct {
			Issuer string `json:"issuer"`
			Keys   string `json:"jwks_uri"`
		}
		if err := json.Unmarshal(c.request(http.MethodGet, c.issuer+"/.well-known/openid-configuration", "", nil, 200), &discovery); err != nil {
			t.Fatal(err)
		}
		if discovery.Issuer != c.issuer || discovery.Keys != c.issuer+"/keys" {
			t.Fatalf("discovery did not use the given issuer URL: %+v", discovery)
		}
		c.request(http.MethodGet, discovery.Keys, "", nil, 200)
		owner = c.token(map[string]string{"person": switchHarnessOwner})
		writer = c.token(map[string]string{"person": switchHarnessWriter})
		accessToken = c.token(map[string]string{"subject": switchHarnessAccessSubject})
		for stopper, subject := range configuration.Confirmers {
			tokens[stopper] = c.token(map[string]string{"subject": subject})
		}
	})
	if t.Failed() {
		return
	}
	t.Run("privacyReadOverHTTP", func(t *testing.T) {
		c.t = t
		c.request(http.MethodPost, c.dispatch+"/harness/projects", "", map[string]string{"project": key, "default_repository": repository}, 200)
		public := c.privacy(key, owner)
		if public.Project != key || public.State != "public" || public.ClosingSince != nil || public.PublicSince != nil || len(public.Confirmations) != 0 || len(public.ReturnConfirmations) != 0 || public.AdmittedRepositories != nil || public.RepositoryJoins != nil {
			t.Fatalf("bad public privacy answer: %+v", public)
		}
		var v1 projectPrivacy
		if err := json.Unmarshal(c.request(http.MethodGet, c.dispatch+"/api/v1/projects/"+key+"/privacy", writer, nil, 200), &v1); err != nil {
			t.Fatal(err)
		}
		if v1.State != "public" || v1.Project != key {
			t.Fatalf("v1 privacy differs: %+v", v1)
		}
	})
	t.Run("repositoriesRouteOverHTTP", func(t *testing.T) {
		c.t = t
		// R7's public answer contains resolved issue repositories, not the unused default.
		before := c.repositories(key, accessToken)
		if before.RepositoryIDs != nil || len(before.Repositories) != 0 {
			t.Fatalf("unused public default leaked into R7: %+v", before)
		}
		body := map[string]any{"project": key, "title": "Harness public issue", "actor": map[string]string{"kind": "session", "id": "switchharness-client"}}
		c.request(http.MethodPost, c.dispatch+"/api/v2/issues", writer, body, 201)
		answer := c.repositories(key, accessToken)
		if !slices.Equal(answer.Repositories, []string{repository}) || answer.RepositoryIDs != nil {
			t.Fatalf("public R7 answer: %+v", answer)
		}
	})
	t.Run("closingTransitionOverHTTP", func(t *testing.T) {
		c.t = t
		control := c.dispatch + "/harness/github/repositories"
		c.request(http.MethodPost, control, "", map[string]any{"repository": repository, "full_name": "example/another-name"}, 200)
		requireHarnessCode(t, c.request(http.MethodPost, base+"/close", "", nil, 409), "REPOSITORY_ID_UNVERIFIED")
		if answer := c.privacy(key, owner); answer.State != "public" {
			t.Fatalf("unverified identity started closing: %+v", answer)
		}
		c.request(http.MethodPost, control, "", map[string]any{"repository": repository, "full_name": repository, "unavailable": true}, 200)
		requireHarnessCode(t, c.request(http.MethodPost, base+"/close", "", nil, 503), "REPOSITORY_ID_UNAVAILABLE")
		if answer := c.privacy(key, owner); answer.State != "public" {
			t.Fatalf("unanswered identity started closing: %+v", answer)
		}
		c.request(http.MethodPost, control, "", map[string]any{"repository": repository, "unavailable": false, "repository_id": 810219}, 200)
		c.request(http.MethodPost, base+"/close", "", nil, 200)
		answer := c.privacy(key, owner)
		if answer.State != "closing" || answer.ClosingSince == nil || answer.AdmittedRepositories == nil || len(*answer.AdmittedRepositories) != 1 || (*answer.AdmittedRepositories)[0].RepositoryID != 810219 {
			t.Fatalf("closing did not read and admit the fake GitHub id: %+v", answer)
		}
		closing = *answer.ClosingSince
		requireHarnessCode(t, c.request(http.MethodPost, base+"/switch", "", nil, 409), "OUTSIDE_TOKENS_LIVE")
	})
	if t.Failed() {
		return
	}
	t.Run("wrongSubjectConfirmationHolds", func(t *testing.T) {
		c.t = t
		wrong := c.token(map[string]string{"subject": "system:serviceaccount:harness:wrong"})
		body := proofBody("store-fence", closing, c.repositories(key, accessToken).Repositories)
		requireHarnessCode(t, c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/privacy/confirmations/store-fence", wrong, body, 403), "CLOSING_CONFIRMER_REQUIRED")
		answer := c.privacy(key, owner)
		if answer.State != "closing" || len(answer.Confirmations) != 0 {
			t.Fatalf("wrong subject changed the barrier: %+v", answer)
		}
	})
	t.Run("staleConfirmationHolds", func(t *testing.T) {
		c.t = t
		body := proofBody("store-fence", closing.Add(-time.Second), c.repositories(key, accessToken).Repositories)
		requireHarnessCode(t, c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/privacy/confirmations/store-fence", tokens["store-fence"], body, 409), "CLOSING_STATE_CHANGED")
		answer := c.privacy(key, owner)
		if answer.State != "closing" || len(answer.Confirmations) != 0 {
			t.Fatalf("stale proof changed the barrier: %+v", answer)
		}
	})
	t.Run("missingConfirmationHolds", func(t *testing.T) {
		c.t = t
		for stopper := range configuration.Confirmers {
			if stopper != "session-watch" {
				confirm(stopper)
			}
		}
		deadline := time.NewTimer(90 * time.Second)
		defer deadline.Stop()
		pace := time.NewTicker(250 * time.Millisecond)
		defer pace.Stop()
		for {
			answer := c.request(http.MethodPost, base+"/complete", "", nil, 409)
			var refusal struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			json.Unmarshal(answer, &refusal)
			if refusal.Code == "CLOSING_CONFIRMATIONS_MISSING" {
				if !strings.Contains(refusal.Error, "session-watch") {
					t.Fatalf("missing stopper not named: %s", answer)
				}
				break
			}
			if refusal.Code != "OUTSIDE_TOKENS_LIVE" {
				t.Fatalf("unexpected barrier refusal: %s", answer)
			}
			select {
			case <-deadline.C:
				t.Fatal("the production settle floor did not end within 90 seconds")
			case <-pace.C:
			}
		}
		if answer := c.privacy(key, owner); answer.State != "closing" {
			t.Fatalf("missing proof completed the switch: %+v", answer)
		}
	})
	var issueKey string
	t.Run("joinRequestedRefusedThenConfirmedAndTaken", func(t *testing.T) {
		c.t = t
		write := map[string]any{"project": key, "title": "Joined repository admission", "repo": joined, "actor": map[string]string{"kind": "session", "id": "switchharness-client"}}
		requireHarnessCode(t, c.request(http.MethodPost, c.dispatch+"/api/v2/issues", writer, write, 409), "REPOSITORY_JOIN_NOT_READY")
		var join access.RepositoryJoin
		if err := json.Unmarshal(c.request(http.MethodPost, c.dispatch+"/api/v2/projects/"+key+"/privacy/repository-joins", writer, map[string]string{"repository": joined}, 201), &join); err != nil {
			t.Fatal(err)
		}
		if join.Repository != joined || join.RepositoryID <= 0 || join.RequestedAt == "" || join.State != "pending" || len(join.Confirmations) != 0 {
			t.Fatalf("bad pending join: %+v", join)
		}
		if answer := c.privacy(key, owner); answer.RepositoryJoins == nil || len(*answer.RepositoryJoins) != 1 || (*answer.RepositoryJoins)[0].State != "pending" {
			t.Fatalf("pending join not discovered: %+v", answer)
		}
		requireHarnessCode(t, c.request(http.MethodPost, c.dispatch+"/api/v2/issues", writer, write, 409), "REPOSITORY_JOIN_NOT_READY")
		for i, stopper := range configuration.RepositoryStoppers {
			token, exists := tokens[stopper]
			if !exists {
				t.Fatalf("repository stopper %s has no declared subject", stopper)
			}
			c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/privacy/repository-joins/confirmations/"+stopper, token, map[string]any{"repository": joined, "requested_at": join.RequestedAt, "count": 0}, 200)
			if i+1 < len(configuration.RepositoryStoppers) {
				requireHarnessCode(t, c.request(http.MethodPost, c.dispatch+"/api/v2/issues", writer, write, 409), "REPOSITORY_JOIN_NOT_READY")
			}
		}
		if answer := c.privacy(key, owner); answer.RepositoryJoins == nil || len(*answer.RepositoryJoins) != 1 || (*answer.RepositoryJoins)[0].State != "ready" {
			t.Fatalf("every stopper did not ready the join: %+v", answer)
		}
		// A ready name/id proof cannot be consumed by a repository that reused its name.
		c.request(http.MethodPost, c.dispatch+"/harness/github/repositories", "", map[string]any{"repository": joined, "repository_id": join.RepositoryID + 1}, 200)
		requireHarnessCode(t, c.request(http.MethodPost, c.dispatch+"/api/v2/issues", writer, write, 409), "REPOSITORY_JOIN_NOT_READY")
		c.request(http.MethodPost, c.dispatch+"/harness/github/repositories", "", map[string]any{"repository": joined, "repository_id": join.RepositoryID}, 200)
		var created struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(c.request(http.MethodPost, c.dispatch+"/api/v2/issues", writer, write, 201), &created); err != nil {
			t.Fatal(err)
		}
		issueKey = created.Key
		if issueKey == "" {
			t.Fatal("joining create returned no issue key")
		}
		answer := c.privacy(key, owner)
		if answer.RepositoryJoins == nil || len(*answer.RepositoryJoins) != 0 || answer.AdmittedRepositories == nil || !slices.ContainsFunc(*answer.AdmittedRepositories, func(identity access.RepositoryIdentity) bool {
			return identity.Repository == joined && identity.RepositoryID == join.RepositoryID
		}) {
			t.Fatalf("write did not atomically admit and consume its join: %+v", answer)
		}
		c.request(http.MethodPatch, c.dispatch+"/api/v2/issues/"+issueKey, writer, map[string]any{"repo": joined, "actor": map[string]string{"kind": "session", "id": "switchharness-client"}}, 200)
	})
	if t.Failed() {
		return
	}
	t.Run("switchCompletes", func(t *testing.T) {
		c.t = t
		// missingConfirmationHolds left session-watch alone unconfirmed, and the joining write
		// grew the fenced set, which voids each repository-scoped proof. Production completes the
		// switch by itself once the last required proof lands, so the voided proofs go first,
		// session-watch last, and nothing is confirmed after it.
		if configuration.Confirmers["session-watch"] == "" {
			t.Fatal("the harness declares no session-watch confirmer")
		}
		names := c.repositories(key, accessToken).Repositories
		current := map[string]bool{}
		for _, confirmation := range c.privacy(key, owner).Confirmations {
			if !slices.Contains(configuration.RepositoryStoppers, confirmation.Stopper) || (confirmation.Repositories != nil && slices.Equal(*confirmation.Repositories, names)) {
				current[confirmation.Stopper] = true
			}
		}
		for stopper := range configuration.Confirmers {
			repositoryScoped := slices.Contains(configuration.RepositoryStoppers, stopper)
			if want := stopper != "session-watch" && !repositoryScoped; current[stopper] != want {
				t.Fatalf("before the switch completes, %s current=%t; want %t (the join voids each repository-scoped proof): %v", stopper, current[stopper], want, current)
			}
		}
		for _, stopper := range configuration.RepositoryStoppers {
			confirm(stopper)
		}
		requireHarnessCode(t, c.request(http.MethodPost, base+"/complete", "", nil, 409), "CLOSING_CONFIRMATIONS_MISSING")
		confirm("session-watch")
		c.request(http.MethodPost, base+"/complete", "", nil, 200)
		answer := c.browserPrivacy(key, switchHarnessOwner)
		if answer.State != "private" {
			t.Fatalf("all current proofs and broker fence/count did not complete: %+v", answer)
		}
		if answer.PublicSince != nil || answer.AdmittedRepositories == nil || len(*answer.AdmittedRepositories) < 2 {
			t.Fatalf("private discovery lost admissions: %+v", answer)
		}
	})
	t.Run("returnConfirmationsAndReturnToPublic", func(t *testing.T) {
		c.t = t
		c.request(http.MethodPost, base+"/public", "", nil, 200)
		answer := c.privacy(key, owner)
		if answer.State != "public" || answer.PublicSince == nil || answer.AdmittedRepositories != nil || answer.RepositoryJoins != nil {
			t.Fatalf("return did not end the admissions: %+v", answer)
		}
		path := c.dispatch + "/api/v2/projects/" + key + "/privacy/return-confirmations/store-fence"
		c.request(http.MethodPut, path, tokens["store-fence"], map[string]any{"public_since": answer.PublicSince}, 200)
		requireHarnessCode(t, c.request(http.MethodPut, path, tokens["store-fence"], map[string]any{"public_since": answer.PublicSince.Add(-time.Second)}, 409), "RETURN_STATE_CHANGED")
		answer = c.privacy(key, owner)
		if len(answer.ReturnConfirmations) != 1 || answer.ReturnConfirmations[0].Stopper != "store-fence" || !answer.ReturnConfirmations[0].PublicSince.Equal(*answer.PublicSince) {
			t.Fatalf("return proof not discovered: %+v", answer)
		}
	})
	t.Run("ordinaryRouteStillOff", func(t *testing.T) {
		c.t = t
		body := c.request(http.MethodPut, c.dispatch+"/api/v2/projects/"+key+"/access", owner, map[string]string{"visibility": "private"}, 409)
		requireHarnessCode(t, body, "PRIVATE_PROJECTS_OFF")
		if answer := c.privacy(key, owner); answer.State != "public" {
			t.Fatalf("ordinary route started a switch: %+v", answer)
		}
	})
	fmt.Printf("switchharness HTTP client used external process at %s\n", c.dispatch)
}
