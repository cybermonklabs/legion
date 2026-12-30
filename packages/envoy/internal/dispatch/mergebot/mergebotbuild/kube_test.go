package mergebotbuild

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"golang.org/x/oauth2"
)

func testKube(t *testing.T, h http.HandlerFunc) *Kube {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := NewKube(Endpoint{Server: srv.URL, CAData: ca}, "builds", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestBuildKubeRefusesAPlainHTTPServer(t *testing.T) {
	t.Parallel()
	if _, err := NewKube(Endpoint{Server: "http://manager.example.invalid"}, "builds", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"})); err == nil {
		t.Fatal("NewKube took an http:// API server")
	}
}

func TestBuildKubeCreateWithNoAnswerIsUnknown(t *testing.T) {
	t.Parallel()
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
	})
	if _, _, err := k.CreateJob(context.Background(), json.RawMessage(`{}`)); !errors.Is(err, mergebot.ErrBuildNoAnswer) {
		t.Fatalf("create with no answer: %v, want ErrBuildNoAnswer", err)
	}
	refused := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"reason":"Forbidden"}`, http.StatusForbidden)
	})
	if _, _, err := refused.CreateJob(context.Background(), json.RawMessage(`{}`)); err == nil || errors.Is(err, mergebot.ErrBuildNoAnswer) {
		t.Fatalf("a refused create: %v, want a refusal that is not unknown", err)
	}
	named := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"metadata":{"name":"mbb-1-plan-q7x2k","uid":"uid-1"}}`))
	})
	if name, uid, err := named.CreateJob(context.Background(), json.RawMessage(`{"metadata":{"generateName":"mbb-1-plan-"}}`)); name != "mbb-1-plan-q7x2k" || uid != "uid-1" || err != nil {
		t.Fatalf("create = %q, %q, %v; want the server's name and UID", name, uid, err)
	}
}

func TestBuildKubeReadsTheWorkloadAtItsServedVersion(t *testing.T) {
	t.Parallel()
	var path string
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if got := r.URL.Query().Get("labelSelector"); got != "kueue.x-k8s.io/job-uid=uid-1" {
			t.Errorf("Workload selector = %q, want the manager Job UID", got)
		}
		_, _ = w.Write([]byte(`{"items":[{"status":{"conditions":[{"type":"Admitted","status":"True","lastTransitionTime":"2026-12-25T12:00:00Z"}]}}]}`))
	})
	w, found, err := k.Workload(context.Background(), "uid-1")
	if err != nil || !found || !w.Admitted || w.AdmittedAt.IsZero() || path != "/apis/kueue.x-k8s.io/v1beta2/namespaces/builds/workloads" {
		t.Fatalf("workload %+v, %v, %v at %s; want v1beta2 where unset", w, found, err, path)
	}
	k.WorkloadAPIVersion = "v1beta1"
	if _, _, err := k.Workload(context.Background(), "uid-1"); err != nil || path != "/apis/kueue.x-k8s.io/v1beta1/namespaces/builds/workloads" {
		t.Fatalf("read at %s (%v), want the set version v1beta1", path, err)
	}
}

func TestBuildKubeDeleteCarriesTheUIDPrecondition(t *testing.T) {
	t.Parallel()
	var method, path, body string
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		method, path, body = r.Method, r.URL.Path, string(data)
		_, _ = w.Write([]byte(`{}`))
	})
	if err := k.DeleteJob(context.Background(), "mbb-1-plan", "uid-1"); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodDelete || path != "/apis/batch/v1/namespaces/builds/jobs/mbb-1-plan" || !strings.Contains(body, `"preconditions":{"uid":"uid-1"}`) {
		t.Fatalf("sent %s %s %s, want a DELETE of the Job with the UID precondition", method, path, body)
	}
	if err := k.DeleteJob(context.Background(), "mbb-1-plan", ""); err == nil {
		t.Fatal("a delete with no UID precondition was sent")
	}
}

func TestBuildKubeReadsOnlyTrueJobTerminalConditions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, conditions string
		complete, failed bool
		failure          string
	}{
		{name: "pending", conditions: `[{"type":"Complete","status":"False"},{"type":"FailureTarget","status":"True"}]`},
		{name: "complete", conditions: `[{"type":"Complete","status":"True"}]`, complete: true},
		{name: "failed", conditions: `[{"type":"Failed","status":"True","reason":"DeadlineExceeded"}]`, failed: true, failure: "DeadlineExceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/apis/batch/v1/namespaces/builds/jobs/plan" {
					t.Errorf("read %s %s, want manager Job plan", r.Method, r.URL)
				}
				_, _ = io.WriteString(w, `{"metadata":{"name":"plan","uid":"manager-uid"},"status":{"conditions":`+tc.conditions+`}}`)
			})
			job, found, err := k.GetJob(t.Context(), "plan")
			if err != nil || !found || job.UID != "manager-uid" || job.Complete != tc.complete || job.Failed != tc.failed || job.FailedReason != tc.failure {
				t.Fatalf("GetJob = %+v, %t, %v", job, found, err)
			}
		})
	}
}
