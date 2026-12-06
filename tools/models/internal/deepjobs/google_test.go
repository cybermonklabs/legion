package deepjobs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
)

const testProvider = "projects/123456789/locations/global/workloadIdentityPools/example/providers/example"
const testAccount = "submitter@example.iam.gserviceaccount.com"

func serveJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(value)
}

func testGoogle(server *httptest.Server) *Google {
	return &Google{HTTP: server.Client(), STSBase: server.URL, IAMBase: server.URL, ContainerBase: server.URL, GCSBase: server.URL}
}

func TestIdentityExchangeAndDiscoveredTLS(t *testing.T) {
	ctx := context.Background()
	var calls []string
	kubeServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer <iam>" || req.URL.Path != "/apis/batch/v1/namespaces/example/jobs" {
			t.Errorf("unexpected Kubernetes request: %s", req.URL.Path)
		}
		calls = append(calls, "kubernetes")
		serveJSON(w, map[string]any{"items": []Job{}})
	}))
	defer kubeServer.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: kubeServer.Certificate().Raw})
	googleServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls = append(calls, req.URL.Path)
		if req.Method == http.MethodPost && req.Header.Get("Content-Type") != "application/json" {
			t.Error("POST lacks JSON Content-Type")
		}
		switch req.URL.Path {
		case "/oidc":
			if req.Method != http.MethodGet || req.Header.Get("Authorization") != "bearer <request>" || req.URL.Query().Get("existing") != "kept" || req.URL.Query().Get("audience") != "https://iam.googleapis.com/"+testProvider {
				t.Error("OIDC request did not preserve the query, audience or authorization")
			}
			serveJSON(w, map[string]string{"value": "<jwt>"})
		case "/v1/token":
			var got map[string]string
			if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			want := map[string]string{
				"audience": "//iam.googleapis.com/" + testProvider, "grantType": "urn:ietf:params:oauth:grant-type:token-exchange",
				"requestedTokenType": "urn:ietf:params:oauth:token-type:access_token", "scope": cloudScope,
				"subjectTokenType": "urn:ietf:params:oauth:token-type:jwt", "subjectToken": "<jwt>",
			}
			if !reflect.DeepEqual(got, want) || req.Method != http.MethodPost {
				t.Error("STS request differs from the token-exchange contract")
			}
			serveJSON(w, map[string]string{"access_token": "<sts>"})
		case "/v1/projects/-/serviceAccounts/" + testAccount + ":generateAccessToken":
			var got struct {
				Scope    []string
				Lifetime string
			}
			if err := json.NewDecoder(req.Body).Decode(&got); err != nil {
				t.Error(err)
			}
			if req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer <sts>" || !reflect.DeepEqual(got.Scope, []string{cloudScope, "https://www.googleapis.com/auth/userinfo.email"}) || got.Lifetime != "3600s" {
				t.Error("IAM impersonation omitted its identity scope, lifetime or authorization")
			}
			serveJSON(w, map[string]string{"accessToken": "<iam>", "expireTime": "2030-01-01T00:00:00Z"})
		case "/v1/projects/example-project/locations/example-region/clusters/example-cluster":
			if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer <iam>" {
				t.Error("cluster discovery lacks authorization")
			}
			serveJSON(w, map[string]any{"endpoint": strings.TrimPrefix(kubeServer.URL, "https://"), "masterAuth": map[string]string{"clusterCaCertificate": base64.StdEncoding.EncodeToString(ca)}})
		default:
			t.Errorf("unexpected API path: %s", req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	defer googleServer.Close()
	g := testGoogle(googleServer)
	token, err := g.Authenticate(ctx, testProvider, testAccount, googleServer.URL+"/oidc?existing=kept&audience=old", "<request>")
	if err != nil {
		t.Fatal(err)
	}
	kube, err := g.Kubernetes(ctx, token, "example-project", "example-region", "example-cluster", "example")
	if err != nil {
		t.Fatal(err)
	}
	defer kube.HTTP.CloseIdleConnections()
	if _, err := kube.ListJobs(ctx, "fixture"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 5 || calls[0] != "/oidc" || calls[1] != "/v1/token" || calls[4] != "kubernetes" {
		t.Fatalf("exchange order = %v", calls)
	}
	transport := kube.HTTP.Transport.(*http.Transport)
	if transport.TLSClientConfig.RootCAs == nil || transport.TLSClientConfig.InsecureSkipVerify {
		t.Fatal("discovered CA was not used for TLS verification")
	}
}

func TestOIDCEnvironmentRequiresPermission(t *testing.T) {
	for _, values := range []map[string]string{
		{}, {"ACTIONS_ID_TOKEN_REQUEST_URL": "https://example.invalid/oidc"}, {"ACTIONS_ID_TOKEN_REQUEST_TOKEN": "<request>"},
		{"ACTIONS_ID_TOKEN_REQUEST_URL": "\n<request>", "ACTIONS_ID_TOKEN_REQUEST_TOKEN": "<request>"},
	} {
		_, _, err := OIDCEnvironment(func(key string) string { return values[key] })
		if err == nil || !strings.Contains(err.Error(), "permissions: id-token: write") || strings.Contains(err.Error(), "<request>") {
			t.Fatalf("missing/invalid OIDC configuration = %v", err)
		}
	}
}

func TestIdentityErrorsNeverDiscloseTokens(t *testing.T) {
	for _, failure := range []string{"oidc", "sts", "iam", "json", "empty"} {
		t.Run(failure, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				stage := "iam"
				if req.URL.Path == "/oidc" {
					stage = "oidc"
				} else if req.URL.Path == "/v1/token" {
					stage = "sts"
				}
				if failure == stage {
					w.WriteHeader(http.StatusForbidden)
					fmt.Fprint(w, "<request>\n<jwt> <sts> <iam>"+strings.Repeat("x", 800))
					return
				}
				if failure == "json" {
					fmt.Fprint(w, "<request> is not JSON")
					return
				}
				if failure == "empty" {
					fmt.Fprint(w, `{}`)
					return
				}
				switch stage {
				case "oidc":
					fmt.Fprint(w, `{"value":"<jwt>"}`)
				case "sts":
					fmt.Fprint(w, `{"access_token":"<sts>"}`)
				default:
					fmt.Fprint(w, `{"accessToken":"<iam>"}`)
				}
			}))
			defer server.Close()
			_, err := testGoogle(server).Authenticate(context.Background(), testProvider, testAccount, server.URL+"/oidc", "<request>")
			if err == nil {
				t.Fatal("identity failure was accepted")
			}
			for _, secret := range []string{"<request>", "<jwt>", "<sts>", "<iam>"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatal("credential appeared in an identity error")
				}
			}
			if (failure == "oidc" || failure == "sts" || failure == "iam") && !strings.Contains(err.Error(), "403") {
				t.Fatalf("HTTP status missing from %v", err)
			}
		})
	}
}

func TestClusterDiscoveryRejectsInvalidCAAndEndpoint(t *testing.T) {
	for _, answer := range []string{
		`{"endpoint":"example.invalid","masterAuth":{"clusterCaCertificate":"not-base64"}}`,
		`{"endpoint":"example.invalid","masterAuth":{"clusterCaCertificate":"bm90LXBlbQ=="}}`,
		`{"endpoint":"example.invalid/path","masterAuth":{}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { fmt.Fprint(w, answer) }))
		_, err := testGoogle(server).Kubernetes(context.Background(), "<iam>", "example", "example", "example", "example")
		server.Close()
		if err == nil {
			t.Fatalf("invalid discovery accepted: %s", answer)
		}
	}
}

func TestOutcomePathIdentityAndMissingObject(t *testing.T) {
	commit, row := strings.Repeat("a", 64), "holds:fixture.qnt:fixture"
	object := "proofs/fixture/" + commit + "/" + buildjob.Slug(row) + "/outcome.json"
	status, mismatch := http.StatusOK, false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.EscapedPath() != "/storage/v1/b/example-bucket/o/"+url.PathEscape(object) || req.URL.Query().Get("alt") != "media" || req.Header.Get("Authorization") != "Bearer <iam>" {
			t.Error("outcome GET path, query or authorization differs")
		}
		w.WriteHeader(status)
		if status != http.StatusOK {
			return
		}
		model := "fixture"
		if mismatch {
			model = "other"
		}
		serveJSON(w, map[string]any{"Model": model, "Depth": "deep", "Commit": commit, "Row": row, "Status": "pass", "Written": "2030-01-01T00:00:00Z", "Rows": []map[string]string{{"Status": "PASS", "Line": "a report row"}}})
	}))
	defer server.Close()
	store := Store{Google: testGoogle(server), Token: "<iam>", Bucket: "example-bucket", Prefix: "proofs"}
	got, err := store.ReadOutcome(context.Background(), "fixture", commit, row)
	if err != nil || got == nil || got.Status != "pass" || len(got.Rows) != 1 || got.Rows[0].Line != "a report row" || got.Written.IsZero() {
		t.Fatalf("outcome = %+v, %v", got, err)
	}
	mismatch = true
	if _, err := store.ReadOutcome(context.Background(), "fixture", commit, row); err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Fatalf("identity mismatch = %v", err)
	}
	status = http.StatusNotFound
	if got, err := store.ReadOutcome(context.Background(), "fixture", commit, row); got != nil || err != nil {
		t.Fatalf("404 = %+v, %v", got, err)
	}
}

func TestHTTPErrorBodyIsBoundedAndRedacted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, "<iam>\n"+strings.Repeat("x", 900))
	}))
	defer server.Close()
	_, err := requestJSON(context.Background(), server.Client(), "example", http.MethodGet, server.URL, "Bearer <iam>", nil, nil, []string{"<iam>"}, false)
	if err == nil || strings.Contains(err.Error(), "<iam>") || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), "503") || len(err.Error()) > len("example: HTTP 503: ")+400 {
		t.Fatalf("HTTP error = %v", err)
	}
	server.Close()
	_, err = requestJSON(context.Background(), server.Client(), "example", http.MethodGet, server.URL+"?secret=<iam>", "", nil, nil, nil, false)
	if err == nil || strings.Contains(err.Error(), "<iam>") {
		t.Fatal("transport error disclosed a URL credential")
	}
}

func TestInvalidOutcomeJSONDoesNotDiscloseResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { io.WriteString(w, "<iam>") }))
	defer server.Close()
	store := Store{Google: testGoogle(server), Bucket: "example-bucket"}
	if _, err := store.ReadOutcome(context.Background(), "fixture", strings.Repeat("a", 40), "row"); err == nil || strings.Contains(err.Error(), "<iam>") {
		t.Fatal("invalid JSON did not produce a safe error")
	}
}

func TestStartRecordPathIdentityTimeAndSafeErrors(t *testing.T) {
	commit, row := strings.Repeat("a", 64), "holds:fixture.qnt:fixture"
	object := "proofs/fixture/" + commit + "/" + buildjob.Slug(row) + "/started.json"
	status := http.StatusOK
	var body any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.EscapedPath() != "/storage/v1/b/example-bucket/o/"+url.PathEscape(object) ||
			req.URL.Query().Get("alt") != "media" || req.Header.Get("Authorization") != "Bearer <iam>" {
			t.Error("start record GET path, query or authorization differs")
		}
		w.WriteHeader(status)
		if text, ok := body.(string); ok {
			io.WriteString(w, text)
		} else {
			serveJSON(w, body)
		}
	}))
	defer server.Close()
	store := Store{Google: testGoogle(server), Token: "<iam>", Bucket: "example-bucket", Prefix: "proofs"}
	for _, tc := range []struct {
		name, field, value string
		status             int
		raw                string
	}{
		{name: "valid"},
		{name: "missing legacy", status: http.StatusNotFound},
		{name: "model", field: "Model", value: "other"},
		{name: "depth", field: "Depth", value: "ci"},
		{name: "row", field: "Row", value: "other"},
		{name: "commit", field: "Commit", value: strings.Repeat("b", 64)},
		{name: "missing time", field: "Written"},
		{name: "zero time", field: "Written", value: "0001-01-01T00:00:00Z"},
		{name: "invalid time", field: "Written", value: "<iam>"},
		{name: "invalid JSON", raw: "<iam>"},
		{name: "null JSON", raw: "null"},
		{name: "forbidden", status: http.StatusForbidden, raw: "<iam>"},
		{name: "unavailable", status: http.StatusServiceUnavailable, raw: "<iam>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status = tc.status
			if status == 0 {
				status = http.StatusOK
			}
			fields := map[string]string{"Model": "fixture", "Depth": "deep", "Row": row, "Commit": commit, "Written": testWritten.Format(time.RFC3339Nano)}
			if tc.field != "" {
				delete(fields, tc.field)
				if tc.value != "" {
					fields[tc.field] = tc.value
				}
			}
			body = fields
			if tc.raw != "" {
				body = tc.raw
			}
			got, err := store.ReadStart(context.Background(), "fixture", commit, row)
			switch tc.name {
			case "valid":
				if err != nil || got == nil || got.Model != "fixture" || got.Depth != "deep" || got.Row != row ||
					got.Commit != commit || !got.Written.Equal(testWritten) {
					t.Fatalf("start record=%+v err=%v", got, err)
				}
			case "missing legacy":
				if got != nil || err != nil {
					t.Fatalf("missing legacy record=%+v err=%v", got, err)
				}
			default:
				if got != nil || err == nil || strings.Contains(err.Error(), "<iam>") {
					t.Fatalf("invalid start record=%+v err=%v", got, err)
				}
			}
		})
	}
}
