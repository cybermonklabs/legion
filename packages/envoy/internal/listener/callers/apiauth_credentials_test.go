package callers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type googleStandIn struct {
	callerstest.GoogleIssuer
	identities *GoogleIdentities
}

func newGoogleStandIn(t *testing.T, accounts ...string) googleStandIn {
	t.Helper()
	issuer := callerstest.NewGoogleIssuer(t)
	return googleStandIn{GoogleIssuer: issuer, identities: &GoogleIdentities{Audience: callerstest.GoogleAudience, Verifier: issuer.Verifier, Accounts: accounts}}
}

const googleRejectedMessage = "listener: Google identity token rejected"

func TestOIDCAccountsLimitTheProjectedTokenBranch(t *testing.T) {
	t.Parallel()
	cluster := callerstest.NewClusterIssuer(t)
	listedToken := cluster.Token(t, callerstest.ListedSubject)
	unlistedToken := cluster.Token(t, callerstest.UnlistedSubject)

	cases := []struct {
		name                    string
		accounts                []string
		token                   string
		wantStatus              int
		wantReason, wantAccount string
	}{
		{name: "a listed subject is admitted", accounts: []string{callerstest.ListedSubject}, token: listedToken, wantStatus: http.StatusNoContent},
		{name: "an unlisted subject is refused", accounts: []string{callerstest.ListedSubject}, token: unlistedToken, wantStatus: http.StatusUnauthorized, wantReason: "not_listed", wantAccount: callerstest.UnlistedSubject},
		{name: "the list unset admits the listed subject as today", token: listedToken, wantStatus: http.StatusNoContent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			recorder := httptest.NewRecorder()
			authorize := "Bearer " + tc.token
			Admit(Auth{Verifier: cluster.Verifier, accounts: tc.accounts, Logger: logging.NewWithWriter("test-machine", &logged)}, callerstest.NoContent).
				ServeHTTP(recorder, callerstest.BearerRequest("/v1/sessions", authorize))

			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", recorder.Code, tc.wantStatus, recorder.Body.String())
			}
			if tc.wantStatus == http.StatusUnauthorized && recorder.Body.String() != "{\"error\":\"unauthorized\"}\n" {
				t.Fatalf("body = %q, want the one unauthorized body every refused credential gets", recorder.Body.String())
			}
			assertRejectionLines(t, logged.String(), "listener: service-account token rejected", tc.wantReason, tc.wantAccount, tc.token)
		})
	}
}

func TestAListedGoogleIdentityIsAdmitted(t *testing.T) {
	t.Parallel()
	google := newGoogleStandIn(t, callerstest.GoogleAccount)
	cluster := callerstest.NewClusterIssuer(t)
	googleToken := google.Token(t, callerstest.GoogleAccount, true, callerstest.GoogleAudience)
	quotedTrue := google.Token(t, callerstest.GoogleAccount, "true", callerstest.GoogleAudience)

	cases := []struct {
		name       string
		auth       Auth
		authorize  string
		wantStatus int
	}{
		{name: "a listener taking only Google identities admits a listed one", auth: Auth{Google: google.identities}, authorize: "Bearer " + googleToken, wantStatus: http.StatusNoContent},
		{name: "email_verified written as the string true is verified, as Google documents", auth: Auth{Google: google.identities}, authorize: "Bearer " + quotedTrue, wantStatus: http.StatusNoContent},
		{name: "a listed Google address is compared without case", auth: Auth{Google: google.identities}, authorize: "Bearer " + google.Token(t, strings.ToUpper(callerstest.GoogleAccount), true, callerstest.GoogleAudience), wantStatus: http.StatusNoContent},
		{name: "beside a projected-token verifier the Google token reaches the Google branch", auth: Auth{Verifier: cluster.Verifier, accounts: []string{callerstest.ListedSubject}, Google: google.identities}, authorize: "Bearer " + googleToken, wantStatus: http.StatusNoContent},
		{name: "beside Google identities a listed projected token still reaches its own branch", auth: Auth{Verifier: cluster.Verifier, accounts: []string{callerstest.ListedSubject}, Google: google.identities}, authorize: "Bearer " + cluster.Token(t, callerstest.ListedSubject), wantStatus: http.StatusNoContent},
		{name: "a listener taking only Google identities is not open", auth: Auth{Google: google.identities}, wantStatus: http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			auth := tc.auth
			auth.Logger = logging.NewWithWriter("test-machine", &logged)
			recorder := httptest.NewRecorder()
			Admit(auth, callerstest.NoContent).ServeHTTP(recorder, callerstest.BearerRequest("/v1/sessions", tc.authorize))

			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s; log: %s", recorder.Code, tc.wantStatus, recorder.Body.String(), logged.String())
			}
			assertRejectionLines(t, logged.String(), googleRejectedMessage, "", "", "")
			assertRejectionLog(t, logged.String(), "", tc.authorize)
		})
	}
}

func TestGoogleIssuerAliasesReachTheGoogleBranch(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-signing-key")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	google := &GoogleIdentities{
		Audience: callerstest.GoogleAudience,
		Verifier: oidc.DiscoveredVerifier(oidc.NewWithKeys(oidc.GoogleIssuer, callerstest.GoogleAudience, keys), oidc.WithWaitArm(testwait.BoundArm(t))),
		Accounts: []string{callerstest.GoogleAccount},
	}
	cluster := callerstest.NewClusterIssuer(t)
	for _, iss := range []string{"https://accounts.google.com", "accounts.google.com"} {
		for _, both := range []bool{false, true} {
			for _, listed := range []bool{true, false} {
				t.Run(fmt.Sprintf("issuer=%s/projected=%t/listed=%t", iss, both, listed), func(t *testing.T) {
					account := callerstest.GoogleAccount
					wantStatus, wantReason := http.StatusNoContent, ""
					if !listed {
						account = callerstest.GoogleOtherAccount
						wantStatus, wantReason = http.StatusUnauthorized, "not_listed"
					}
					claims := issuer.Claims("118000000000000000001", callerstest.GoogleAudience)
					claims["iss"], claims["email"], claims["email_verified"] = iss, account, true
					raw := issuer.Mint(t, key, claims)
					var logged logtest.Buffer
					auth := Auth{Google: google, Logger: logging.NewWithWriter("test-machine", &logged)}
					if both {
						auth.Verifier = cluster.Verifier
					}
					recorder := httptest.NewRecorder()
					Admit(auth, callerstest.NoContent).ServeHTTP(recorder, callerstest.BearerRequest("/v1/sessions", "Bearer "+raw))
					if recorder.Code != wantStatus {
						t.Fatalf("status = %d, want %d; body = %s; log: %s", recorder.Code, wantStatus, recorder.Body.String(), logged.String())
					}
					assertRejectionLines(t, logged.String(), googleRejectedMessage, wantReason, account, raw)
					assertRejectionLog(t, logged.String(), "", raw)
				})
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnlistedGoogleIdentityIsRefused(t *testing.T) {
	t.Parallel()
	google := newGoogleStandIn(t, callerstest.GoogleAccount)
	cluster := callerstest.NewClusterIssuer(t)

	cases := []struct {
		name        string
		token       string
		wantReason  string
		wantAccount string
	}{
		{name: "an account the list does not name", token: google.Token(t, callerstest.GoogleOtherAccount, true, callerstest.GoogleAudience), wantReason: "not_listed", wantAccount: callerstest.GoogleOtherAccount},
		{name: "a listed account whose address Google has not verified", token: google.Token(t, callerstest.GoogleAccount, false, callerstest.GoogleAudience), wantReason: "email_not_verified", wantAccount: callerstest.GoogleAccount},
		{name: "an address that only Unicode case folding makes the listed one", token: google.Token(t, strings.Replace(callerstest.GoogleAccount, "k", "\u212a", 1), true, callerstest.GoogleAudience), wantReason: "not_listed", wantAccount: strings.Replace(callerstest.GoogleAccount, "k", "\u212a", 1)},
		{name: "a token minted without format=full, which names no account", token: google.Token(t, "", nil, callerstest.GoogleAudience), wantReason: "no_email"},
		{name: "a listed account's token for another audience", token: google.Token(t, callerstest.GoogleAccount, true, "https://other.example"), wantReason: "audience"},
		{name: "a projected token on a listener that takes only Google identities", token: cluster.Token(t, callerstest.ListedSubject), wantReason: "issuer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			recorder := httptest.NewRecorder()
			Admit(Auth{Google: google.identities, Logger: logging.NewWithWriter("test-machine", &logged)}, callerstest.NoContent).
				ServeHTTP(recorder, callerstest.BearerRequest("/v1/sessions", "Bearer "+tc.token))

			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401; body = %s", recorder.Code, recorder.Body.String())
			}
			if body := recorder.Body.String(); body != "{\"error\":\"unauthorized\"}\n" {
				t.Fatalf("body = %q, want the one unauthorized body every refused credential gets", body)
			}
			assertRejectionLines(t, logged.String(), googleRejectedMessage, tc.wantReason, tc.wantAccount, tc.token)
		})
	}
}

func TestResolveListenerOIDCAccounts(t *testing.T) {
	t.Parallel()
	const issuer = "https://oidc.eks.example/id/CLUSTER"
	cases := []struct {
		name      string
		value     string
		issuer    string
		want      []string
		wantError string
	}{
		{name: "unset admits every subject the verifier verifies", issuer: issuer},
		{name: "unset with no verifier", issuer: ""},
		{name: "a value of only spaces", value: "   ", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only white space", value: " \n\t ", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only commas", value: ", ,,", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only a no-break space", value: "\u00a0", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "a value of only spaces with no verifier", value: "  ", wantError: "ENVOY_OIDC_ACCOUNTS is set but names no account"},
		{name: "whitespace-separated subjects", value: " " + callerstest.ListedSubject + "\n\t" + callerstest.UnlistedSubject + " ", issuer: issuer, want: []string{callerstest.ListedSubject, callerstest.UnlistedSubject}},
		{name: "comma-separated subjects", value: callerstest.ListedSubject + "," + callerstest.UnlistedSubject, issuer: issuer, want: []string{callerstest.ListedSubject, callerstest.UnlistedSubject}},
		{name: "subjects separated by a comma and a space", value: callerstest.ListedSubject + ", " + callerstest.UnlistedSubject, issuer: issuer, want: []string{callerstest.ListedSubject, callerstest.UnlistedSubject}},
		{name: "a trailing comma leaves an empty entry", value: callerstest.ListedSubject + ",", issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS holds an empty entry"},
		{name: "two commas leave an empty entry", value: callerstest.ListedSubject + ", ," + callerstest.UnlistedSubject, issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS holds an empty entry"},
		{name: "a leading comma leaves an empty entry", value: "," + callerstest.ListedSubject, issuer: issuer, wantError: "ENVOY_OIDC_ACCOUNTS holds an empty entry"},
		{name: "a list with no verifier to hold to it", value: callerstest.ListedSubject, wantError: "ENVOY_OIDC_ACCOUNTS needs ENVOY_OIDC_ISSUER"},
		{name: "an entry that is not a ServiceAccount subject", value: callerstest.ListedSubject + " dispatch:envoy-broker", issuer: issuer, wantError: `"dispatch:envoy-broker"`},
		{name: "a subject with no name", value: "system:serviceaccount:dispatch:", issuer: issuer, wantError: `"system:serviceaccount:dispatch:"`},
		{name: "a subject with a third part", value: "system:serviceaccount:dispatch:envoy:broker", issuer: issuer, wantError: `"system:serviceaccount:dispatch:envoy:broker"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveListenerOIDCAccounts(func(key string) string {
				if key == "ENVOY_OIDC_ACCOUNTS" {
					return tc.value
				}
				return ""
			}, tc.issuer)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want one carrying %s", err, tc.wantError)
				}
				return
			}
			if err != nil || fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("resolveListenerOIDCAccounts(%q) = %q, %v; want %q", tc.value, got, err, tc.want)
			}
		})
	}
}

func TestResolveListenerGoogleConfig(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		env          map[string]string
		wantAudience string
		wantAccounts []string
		wantError    string
	}{
		{name: "neither set takes no Google identity", env: map[string]string{}},
		{
			name:         "both set, each account compared in lower case",
			env:          map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": " " + callerstest.GoogleAudience + " ", "ENVOY_OIDC_GOOGLE_ACCOUNTS": "Example-Sink@Example-Project.iam.gserviceaccount.com\n" + callerstest.GoogleOtherAccount},
			wantAudience: callerstest.GoogleAudience,
			wantAccounts: []string{callerstest.GoogleAccount, callerstest.GoogleOtherAccount},
		},
		{name: "an audience no account is listed for", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": callerstest.GoogleAudience}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS is required when ENVOY_OIDC_GOOGLE_AUDIENCE is set"},
		{name: "accounts with no audience", env: map[string]string{"ENVOY_OIDC_GOOGLE_ACCOUNTS": callerstest.GoogleAccount}, wantError: "ENVOY_OIDC_GOOGLE_AUDIENCE is required when ENVOY_OIDC_GOOGLE_ACCOUNTS is set"},
		{name: "an entry that is not an address", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": callerstest.GoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": "example-sink"}, wantError: `"example-sink"`},
		{
			name:         "accounts separated by a comma and a space",
			env:          map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": callerstest.GoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": callerstest.GoogleAccount + ", " + callerstest.GoogleOtherAccount},
			wantAudience: callerstest.GoogleAudience,
			wantAccounts: []string{callerstest.GoogleAccount, callerstest.GoogleOtherAccount},
		},
		{name: "a trailing comma leaves an empty entry", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": callerstest.GoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": callerstest.GoogleAccount + ","}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS holds an empty entry"},
		{name: "only commas", env: map[string]string{"ENVOY_OIDC_GOOGLE_AUDIENCE": callerstest.GoogleAudience, "ENVOY_OIDC_GOOGLE_ACCOUNTS": ", ,"}, wantError: "ENVOY_OIDC_GOOGLE_ACCOUNTS holds an empty entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			audience, accounts, err := resolveListenerGoogleConfig(func(key string) string { return tc.env[key] })
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("error = %v, want one carrying %s", err, tc.wantError)
				}
				return
			}
			if err != nil || audience != tc.wantAudience || fmt.Sprint(accounts) != fmt.Sprint(tc.wantAccounts) {
				t.Fatalf("resolveListenerGoogleConfig(%v) = %q, %q, %v; want %q, %q", tc.env, audience, accounts, err, tc.wantAudience, tc.wantAccounts)
			}
		})
	}
}

func TestGoogleIssuerOnAProjectedOnlyListener(t *testing.T) {
	t.Parallel()
	cluster := callerstest.NewClusterIssuer(t)
	keys, err := oidc.NewKeys(testwait.Context(t), cluster.Issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	claims := cluster.Issuer.Claims("118000000000000000001", callerstest.Audience)
	claims["iss"] = "https://accounts.google.com"
	raw := cluster.Issuer.Mint(t, cluster.Key, claims)
	for _, tc := range []struct {
		name       string
		verifier   *oidc.LazyVerifier
		wantStatus int
		wantReason string
	}{
		{name: "the cluster verifier refuses Google's issuer", verifier: cluster.Verifier, wantStatus: http.StatusUnauthorized, wantReason: "issuer"},
		{name: "a verifier configured for Google still admits it without a Google account list", verifier: oidc.DiscoveredVerifier(oidc.NewWithKeys(oidc.GoogleIssuer, callerstest.Audience, keys), oidc.WithWaitArm(testwait.BoundArm(t))), wantStatus: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Buffer
			recorder := httptest.NewRecorder()
			Admit(Auth{Verifier: tc.verifier, Logger: logging.NewWithWriter("test-machine", &logged)}, callerstest.NoContent).
				ServeHTTP(recorder, callerstest.BearerRequest("/v1/sessions", "Bearer "+raw))
			if recorder.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; log: %s", recorder.Code, tc.wantStatus, logged.String())
			}
			assertRejectionLog(t, logged.String(), tc.wantReason, "Bearer "+raw)
			assertRejectionLines(t, logged.String(), googleRejectedMessage, "", "", raw)
		})
	}
}

func TestAdmissionWarningsCountConcurrentAdmissions(t *testing.T) {
	t.Parallel()
	clock := time.Unix(0, 0)
	warnings := newAdmissionWarnings(func() time.Time { return clock })
	var logged parttest.MarkedLog
	logger := logging.NewWithWriter("test-machine", &logged)
	request := callerstest.BearerRequest("/v1/sessions", "")
	var workers sync.WaitGroup
	for range 64 {
		for _, credential := range []string{CredentialSharedToken, CredentialNone} {
			workers.Add(1)
			go func() {
				defer workers.Done()
				warnings.admitted(logger, credential, "/v1/sessions", request)
			}()
		}
	}
	workers.Wait()
	clock = clock.Add(time.Minute)
	for _, credential := range []string{CredentialSharedToken, CredentialNone} {
		warnings.admitted(logger, credential, "/v1/sessions", request)
	}
	decoder := json.NewDecoder(&logged)
	held := map[string][]int{}
	for decoder.More() {
		var line struct {
			Credential string `json:"credential"`
			Held       int    `json:"held"`
		}
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("warning is not JSON: %v", err)
		}
		held[line.Credential] = append(held[line.Credential], line.Held)
	}
	if len(held) != 2 {
		t.Fatalf("warning credentials = %v, want shared_token and none", held)
	}
	for _, credential := range []string{CredentialSharedToken, CredentialNone} {
		if got := held[credential]; len(got) != 2 || got[0] != 0 || got[1] != 63 {
			t.Fatalf("%s held counts = %v, want [0 63]", credential, got)
		}
	}
}

func TestAPIAuthRefusesAnAuthItCannotServe(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", io.Discard)
	for _, tc := range []struct {
		name string
		auth Auth
	}{
		{name: "an open listener with no logger", auth: Auth{}},
		{name: "Google identities with no verifier", auth: Auth{Google: &GoogleIdentities{Audience: callerstest.GoogleAudience, Accounts: []string{callerstest.GoogleAccount}}, Logger: logger}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("apiAuth built a handler from an auth it cannot serve")
				}
			}()
			Admit(tc.auth, callerstest.NoContent)
		})
	}
}
