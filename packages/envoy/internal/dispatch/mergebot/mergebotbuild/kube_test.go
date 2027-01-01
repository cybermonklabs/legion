package mergebotbuild

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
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

func TestBuildKubeUsesSystemTrustWithoutAnEndpointCA(t *testing.T) {
	t.Parallel()
	k, err := NewKube(Endpoint{Server: "https://manager.example.invalid"}, "builds", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}))
	if err != nil {
		t.Fatal(err)
	}
	transport := k.client.Transport.(*oauth2.Transport).Base.(*http.Transport)
	if transport.TLSClientConfig.RootCAs != nil {
		t.Fatal("the transport overrides the system roots without an endpoint CA")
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
		_, _ = w.Write([]byte(`{"items":[{"status":{"clusterName":"dispatch","conditions":[{"type":"Admitted","status":"True","lastTransitionTime":"2026-12-25T12:00:00Z"}]}}]}`))
	})
	w, found, err := k.Workload(context.Background(), "uid-1")
	if err != nil || !found || !w.Admitted || w.Cluster != "dispatch" || w.AdmittedAt.IsZero() || path != "/apis/kueue.x-k8s.io/v1beta2/namespaces/builds/workloads" {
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

func TestBuildKubeReadsJobCompletionTime(t *testing.T) {
	t.Parallel()
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"test-job","uid":"job-uid"},
"status":{"conditions":[{"type":"Complete","status":"True"}],"completionTime":"2026-12-25T12:00:00Z"}}`)
	})
	job, found, err := k.GetJob(context.Background(), "test-job")
	if err != nil || !found || !job.Complete || job.CompletedAt.Format(time.RFC3339) != "2026-12-25T12:00:00Z" {
		t.Fatalf("Job = %+v, found = %v, error = %v", job, found, err)
	}
}

func TestBuildKubeUsesTheCompleteTransitionTimeWhenCompletionTimeIsAbsent(t *testing.T) {
	t.Parallel()
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"metadata":{"name":"test-job","uid":"job-uid"},"status":{"conditions":[
			{"type":"Complete","status":"False","lastTransitionTime":"2026-12-25T15:14:00Z"},
			{"type":"Complete","status":"True","lastTransitionTime":"2026-12-25T15:16:00Z"}
		]}}`)
	})
	job, found, err := k.GetJob(t.Context(), "test-job")
	if err != nil || !found || !job.Complete || job.CompletedAt.Format(time.RFC3339) != "2026-12-25T15:16:00Z" {
		t.Fatalf("Job = %+v, found = %v, error = %v", job, found, err)
	}
}

func TestBuildKubeReadsTheJobsDeletionTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, metadata, want string
	}{
		{name: "marked_for_deletion", metadata: `"deletionTimestamp":"2026-12-25T12:30:00Z",`, want: "2026-12-25T12:30:00Z"},
		{name: "not_marked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"metadata":{`+tc.metadata+`"name":"test-job","uid":"job-uid"},
"status":{"conditions":[{"type":"Complete","status":"True"}],"completionTime":"2026-12-25T12:00:00Z"}}`)
			})
			job, found, err := k.GetJob(t.Context(), "test-job")
			var got string
			if !job.DeletionAt.IsZero() {
				got = job.DeletionAt.Format(time.RFC3339)
			}
			if err != nil || !found || !job.Complete || got != tc.want {
				t.Fatalf("GetJob = %+v, %t, %v; want deletion time %q", job, found, err, tc.want)
			}
		})
	}
}

func TestBuildWorkersListPodSnapshotAndContainerEnds(t *testing.T) {
	t.Parallel()
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/builds/pods" ||
			r.URL.Query().Get("labelSelector") != "test.example/attempt" {
			t.Errorf("unexpected Pod snapshot request: %s %s", r.Method, r.URL)
		}
		_, _ = w.Write([]byte(`{"metadata":{"resourceVersion":"collection-uid"},"items":[{"metadata":{"name":"p","uid":"uid-p","resourceVersion":"pod-version","labels":{"test.example/attempt":"selected"},"ownerReferences":[{"uid":"uid-w","controller":true}]},
"status":{"phase":"Succeeded","containerStatuses":[{"name":"test","state":{"terminated":{"exitCode":0,"message":"LEGION_REMOTE_TEST_EXIT=0\nLEGION_REMOTE_TEST_MANIFEST_SHA256=ab\n"}}}],
"initContainerStatuses":[{"name":"postgres","state":{"terminated":{"exitCode":0}}}]}}]}`))
	})
	batch, err := k.ListWatch(t.Context(), mergebot.BuildWatchQuery{
		Resource: mergebot.BuildWatchPods, Label: "test.example/attempt",
	})
	if err != nil || batch.Version != "collection-uid" || len(batch.Objects) != 1 {
		t.Fatalf("Pod snapshot = %+v, %v", batch, err)
	}
	object := batch.Objects[0]
	pod := object.Pod
	if object.Version != "pod-version" || object.Token != "selected" || pod == nil || pod.UID != "uid-p" ||
		pod.OwnerUID != "uid-w" || pod.Phase != "Succeeded" || len(pod.Ended) != 2 ||
		pod.Ended[0].Name != "test" || !strings.HasPrefix(pod.Ended[0].Message, "LEGION_REMOTE_TEST_EXIT=0\n") ||
		pod.Ended[1].Name != "postgres" {
		t.Fatalf("Pod snapshot object = %+v, Pod = %+v", object, pod)
	}
}

func TestBuildWorkersListSnapshot(t *testing.T) {
	t.Parallel()
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/apis/batch/v1/namespaces/builds/jobs" ||
			r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("unexpected Job list request: %s %s (authorization present: %v)",
				r.Method, r.URL.Path, r.Header.Get("Authorization") != "")
		}
		query := r.URL.Query()
		if len(query) != 1 || query.Get("labelSelector") != "test.example/attempt" {
			t.Errorf("Job list query = %v, want only the selector of the token label", query)
		}
		_, _ = io.WriteString(w, `{"kind":"JobList","apiVersion":"batch/v1","metadata":{"resourceVersion":"list/0006+?"},"items":[
{"metadata":{"name":"test-job","uid":"job-uid","resourceVersion":"item/0004","labels":{"test.example/attempt":"from-API","other":"kept"}},
"status":{"conditions":[{"type":"Failed","status":"True","reason":"BackoffLimitExceeded"}]}}]}`)
	})
	batch, err := k.ListWatch(context.Background(), mergebot.BuildWatchQuery{
		Resource: mergebot.BuildWatchJobs, Label: "test.example/attempt",
	})
	if err != nil || batch.Version != "list/0006+?" || len(batch.Objects) != 1 {
		t.Fatalf("Job snapshot = %+v, %v", batch, err)
	}
	object := batch.Objects[0]
	if object.Version != "item/0004" || object.Token != "from-API" || object.Pod != nil || object.Job == nil {
		t.Fatalf("snapshot object = %+v", object)
	}
	job := object.Job
	if job.Name != "test-job" || job.UID != "job-uid" || job.Labels["other"] != "kept" ||
		!job.Failed || job.FailedReason != "BackoffLimitExceeded" {
		t.Fatalf("snapshot Job = %+v", job)
	}
}

func TestBuildWorkersWatchStreamsPodEvents(t *testing.T) {
	t.Parallel()
	firstConsumed := make(chan struct{})
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/builds/pods" ||
			r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("unexpected Pod watch request: %s %s (authorization present: %v)",
				r.Method, r.URL.Path, r.Header.Get("Authorization") != "")
		}
		query := r.URL.Query()
		if len(query) != 4 || query.Get("labelSelector") != "test.example/attempt" ||
			query.Get("watch") != "true" || query.Get("allowWatchBookmarks") != "true" ||
			query.Get("resourceVersion") != "list/0006+?" {
			t.Errorf("Pod watch query = %v", query)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"ADDED","object":{"metadata":{"name":"test-pod","uid":"pod-uid","resourceVersion":"pod/0009","labels":{"test.example/attempt":"different"}},"status":{"phase":"Pending"}}}`+"\n")
		w.(http.Flusher).Flush()
		select {
		case <-firstConsumed:
		case <-r.Context().Done():
			t.Error("the watch closed before delivering the first event to the consumer")
			return
		}
		_, _ = io.WriteString(w, `{"type":"MODIFIED","object":{"metadata":{"name":"test-pod","uid":"pod-uid","resourceVersion":"pod/0002","labels":{"test.example/attempt":"selected"}},"status":{"phase":"Running"}}}
{"type":"DELETED","object":{"metadata":{"name":"test-pod","uid":"pod-uid","resourceVersion":"pod/0001","labels":{"test.example/attempt":"selected"},"ownerReferences":[{"uid":"other"},{"uid":"job-uid","controller":true}]},"status":{"phase":"Succeeded","containerStatuses":[{"name":"test","state":{"terminated":{"exitCode":0,"message":"terminal evidence"}}}]}}}
{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"bookmark/0000"}}}
`)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var batches []mergebot.BuildWatchBatch
	err := k.Watch(ctx, mergebot.BuildWatchQuery{
		Resource: mergebot.BuildWatchPods, Label: "test.example/attempt",
	}, "list/0006+?", func(batch mergebot.BuildWatchBatch) error {
		batches = append(batches, batch)
		if len(batches) == 1 {
			close(firstConsumed)
		}
		return nil
	})
	if !errors.Is(err, io.EOF) || len(batches) != 4 {
		t.Fatalf("watch delivered %d batches, returned %v", len(batches), err)
	}
	for i, want := range []struct {
		version, token, phase string
		deleted               bool
	}{
		{"pod/0009", "different", "Pending", false},
		{"pod/0002", "selected", "Running", false},
		{"pod/0001", "selected", "Succeeded", true},
	} {
		batch := batches[i]
		if batch.Version != want.version || len(batch.Objects) != 1 {
			t.Fatalf("batch %d = %+v", i, batch)
		}
		object := batch.Objects[0]
		if object.Version != want.version || object.Token != want.token || object.Deleted != want.deleted || object.Job != nil ||
			object.Pod == nil || object.Pod.UID != "pod-uid" || object.Pod.Phase != want.phase {
			t.Fatalf("event %d object = %+v, pod = %+v", i, object, object.Pod)
		}
	}
	pod := batches[2].Objects[0].Pod
	if pod.OwnerUID != "job-uid" || len(pod.Ended) != 1 || pod.Ended[0] != (mergebot.BuildContainerEnd{
		Name: "test", ExitCode: 0, Message: "terminal evidence",
	}) {
		t.Fatalf("deleted Pod lost terminal evidence: %+v", pod)
	}
	if bookmark := batches[3]; bookmark.Version != "bookmark/0000" || len(bookmark.Objects) != 0 {
		t.Fatalf("bookmark = %+v", bookmark)
	}
}

func TestBuildWorkersWatchStopsOnConsumerError(t *testing.T) {
	t.Parallel()
	k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"first"}}}
{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"second"}}}
`)
	})
	query := mergebot.BuildWatchQuery{
		Resource: mergebot.BuildWatchJobs, Label: "test.example/attempt",
	}
	saveErr := errors.New("could not save cursor")
	var versions []string
	err := k.Watch(context.Background(), query, "cursor", func(batch mergebot.BuildWatchBatch) error {
		versions = append(versions, batch.Version)
		return saveErr
	})
	if !errors.Is(err, saveErr) || !slices.Equal(versions, []string{"first"}) {
		t.Fatalf("watch delivered %v, returned %v", versions, err)
	}
}

func TestBuildWorkersWatchOutlivesTheRequestTimeout(t *testing.T) {
	t.Parallel()
	const limit = 200 * time.Millisecond
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-time.After(3 * limit):
		case <-r.Context().Done():
			return
		}
		if r.URL.Query().Get("watch") != "true" {
			_, _ = io.WriteString(w, `{"metadata":{"resourceVersion":"list"},"items":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"first"}}}`+"\n")
	}))
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := newKube(Endpoint{Server: srv.URL, CAData: ca}, "builds", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}), limit)
	if err != nil {
		t.Fatal(err)
	}
	query := mergebot.BuildWatchQuery{Resource: mergebot.BuildWatchJobs, Label: "test.example/attempt"}
	if _, err := k.ListWatch(t.Context(), query); err == nil {
		t.Fatalf("control: a list whose body came %s after its headers outlived the call limit of %s", 3*limit, limit)
	}
	var versions []string
	err = k.Watch(t.Context(), query, "list", func(batch mergebot.BuildWatchBatch) error {
		versions = append(versions, batch.Version)
		return nil
	})
	if !errors.Is(err, io.EOF) || !slices.Equal(versions, []string{"first"}) {
		t.Fatalf("a watch whose bookmark came %s after its headers, under a call limit of %s, delivered %v and returned %v; want the bookmark, then the stream's end", 3*limit, limit, versions, err)
	}
}

func TestBuildWorkersWatchGivesUpOnAnAnswerWithNoHeaders(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Query().Get("resourceVersion"))
		first := len(asked) == 1
		mu.Unlock()
		if first {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"next"}}}`+"\n")
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	k, err := newKube(Endpoint{Server: srv.URL, CAData: ca}, "builds", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	query := mergebot.BuildWatchQuery{Resource: mergebot.BuildWatchPods, Label: "test.example/attempt"}
	guard, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	err = k.Watch(guard, query, "cursor", func(batch mergebot.BuildWatchBatch) error {
		t.Errorf("a watch with no answer delivered %+v", batch)
		return nil
	})
	var timeout net.Error
	if !errors.Is(err, mergebot.ErrBuildWatchNotOpened) || !errors.As(err, &timeout) || !timeout.Timeout() || guard.Err() != nil {
		t.Fatalf("a watch whose answer gave no headers returned %v with the test's guard %v; want a timeout that it did not open, within its own limit", err, guard.Err())
	}
	var versions []string
	err = k.Watch(t.Context(), query, "cursor", func(batch mergebot.BuildWatchBatch) error {
		versions = append(versions, batch.Version)
		return nil
	})
	mu.Lock()
	defer mu.Unlock()
	if !errors.Is(err, io.EOF) || !slices.Equal(versions, []string{"next"}) || !slices.Equal(asked, []string{"cursor", "cursor"}) {
		t.Fatalf("the next watch delivered %v and returned %v after asking at %v; want the bookmark, then the stream's end, both asked at the same version", versions, err, asked)
	}
}

func TestBuildWorkersWatchGivesUpOnAnErrorBodyThatStalls(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "body_in_time"
		if held {
			name = "body_held"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				if !held {
					_, _ = io.WriteString(w, `{"kind":"Status","code":503,"reason":"ServiceUnavailable","message":"the API server is starting"}`)
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			k, err := newKube(Endpoint{Server: srv.URL, CAData: ca}, "builds", oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "t"}), time.Second)
			if err != nil {
				t.Fatal(err)
			}
			query := mergebot.BuildWatchQuery{Resource: mergebot.BuildWatchPods, Label: "test.example/attempt"}
			guard, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			err = k.Watch(guard, query, "cursor", func(batch mergebot.BuildWatchBatch) error {
				t.Errorf("a watch answered 503 delivered %+v", batch)
				return nil
			})
			if !errors.Is(err, mergebot.ErrBuildWatchNotOpened) || guard.Err() != nil {
				t.Fatalf("a watch answered 503 with its body held %t returned %v with the test's guard %v; want that it did not open, within its own limit", held, err, guard.Err())
			}
			if !held && !strings.Contains(err.Error(), "the API server is starting") {
				t.Fatalf("a watch answered 503 with its body in time returned %v; want the status text in the error", err)
			}
		})
	}
}

func TestBuildWorkersWatchReportsExpiredCursor(t *testing.T) {
	t.Parallel()
	query := mergebot.BuildWatchQuery{
		Resource: mergebot.BuildWatchJobs, Label: "test.example/attempt",
	}
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		expired bool
	}{
		{"HTTP gone", http.StatusGone, `{"kind":"Status","code":410,"reason":"Expired"}`, true},
		{"stream gone", http.StatusOK, `{"type":"ERROR","object":{"kind":"Status","code":410,"reason":"Expired"}}`, true},
		{"HTTP forbidden", http.StatusForbidden, `{"kind":"Status","code":403,"reason":"Forbidden"}`, false},
		{"stream forbidden", http.StatusOK, `{"type":"ERROR","object":{"kind":"Status","code":403,"reason":"Forbidden"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := testKube(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			err := k.Watch(context.Background(), query, "expired-cursor", func(batch mergebot.BuildWatchBatch) error {
				t.Errorf("error response delivered as a batch: %+v", batch)
				return nil
			})
			if err == nil || errors.Is(err, mergebot.ErrBuildWatchExpired) != tc.expired {
				t.Fatalf("watch error = %v, want expiry = %v", err, tc.expired)
			}
		})
	}
}

func TestBuildWorkersWatchSaysWhenItDidNotOpen(t *testing.T) {
	t.Parallel()
	query := mergebot.BuildWatchQuery{Resource: mergebot.BuildWatchJobs, Label: "test.example/attempt"}
	for _, tc := range []struct {
		name      string
		answer    http.HandlerFunc
		notOpened bool
	}{
		{"no answer", func(w http.ResponseWriter, r *http.Request) {
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		}, true},
		{"HTTP too many requests", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"kind":"Status","code":429,"reason":"TooManyRequests"}`)
		}, true},
		{"HTTP gone", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, `{"kind":"Status","code":410,"reason":"Expired"}`)
		}, false},
		{"stream forbidden", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"type":"ERROR","object":{"kind":"Status","code":403,"reason":"Forbidden"}}`)
		}, false},
		{"stream ends", func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"first"}}}`+"\n")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k := testKube(t, tc.answer)
			err := k.Watch(t.Context(), query, "cursor", func(mergebot.BuildWatchBatch) error { return nil })
			if err == nil || errors.Is(err, mergebot.ErrBuildWatchNotOpened) != tc.notOpened {
				t.Fatalf("watch error = %v, want not opened = %v", err, tc.notOpened)
			}
		})
	}
}
