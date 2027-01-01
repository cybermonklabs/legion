//go:build testhooks

package routes_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
)

//nolint:paralleltest // it sets the process-wide TMPDIR with t.Setenv.
func TestPreparedKeyedRequestRetainsCleanupUntilOwnershipTransfers(t *testing.T) {
	files := &apitest.AgentUploadRepeatFiles{Memory: filestest.NewMemory()}
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Files: files})
	mounted := api.V1RouteForTest(served, testserver.KeyedRigRoute("/api/v1/projects/{key}/artifacts"))
	wildcards := core.PatternWildcards(mounted.Pattern)
	content := strings.Repeat("x", requestkit.KeyedBodyInMemoryForTest+1)
	if int64(len(content)) > mounted.BodyLimit.Bytes {
		t.Fatal("the spool fixture exceeds the upload route's body limit")
	}
	spool := t.TempDir()
	t.Setenv("TMPDIR", spool)
	beforeKeys := apitest.CountRequestKeys(t, database)
	beforeArtifacts := apitest.CountRows(t, database, `select count(*) from artifacts`)
	beforeVersions := apitest.CountRows(t, database, `select count(*) from artifact_versions`)
	beforeFiles, beforePuts := files.Len(), files.Puts.Load()
	request := func(t *testing.T, key string, body io.Reader) *http.Request {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/projects/TEST/artifacts", body)
		r.ContentLength = int64(len(content))
		r.SetPathValue("key", "TEST")
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("X-Dispatch-User", "alice")
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
		return testserver.WithAdmittedCaller(t, served, r)
	}
	requireSpool := func(t *testing.T) string {
		t.Helper()
		entries, err := os.ReadDir(spool)
		if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "dispatch-keyed-body-") {
			t.Fatalf("raw spool: entries=%v err=%v, want one keyed body file", entries, err)
		}
		path := filepath.Join(spool, entries[0].Name())
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat raw spool: %v", err)
		}
		if info.Size() != 1 {
			t.Fatalf("raw spool size=%d, want the one byte beyond the in-memory body", info.Size())
		}
		return path
	}
	requireClean := func(t *testing.T, key string, wantKeys int) {
		t.Helper()
		if entries, err := os.ReadDir(spool); err != nil || len(entries) != 0 {
			t.Errorf("after cleanup: entries=%v err=%v, want no spool", entries, err)
		}
		if read, length, ok := core.ReceivingBodiesReceivedForTest(api.ServerReceivingForTest(served), *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: key})); ok {
			t.Errorf("after cleanup: receiving=%d of %d, want no receiving count", read, length)
		}
		if keys := apitest.CountRequestKeys(t, database); keys != wantKeys {
			t.Errorf("request keys=%d, want unchanged %d", keys, wantKeys)
		}
		if artifacts := apitest.CountRows(t, database, `select count(*) from artifacts`); artifacts != beforeArtifacts {
			t.Errorf("artifacts=%d, want unchanged %d", artifacts, beforeArtifacts)
		}
		if versions := apitest.CountRows(t, database, `select count(*) from artifact_versions`); versions != beforeVersions {
			t.Errorf("artifact versions=%d, want unchanged %d", versions, beforeVersions)
		}
		if files.Len() != beforeFiles || files.Puts.Load() != beforePuts {
			t.Errorf("file count=%d puts=%d, want unchanged %d files and %d puts", files.Len(), files.Puts.Load(), beforeFiles, beforePuts)
		}
	}

	t.Run("inspector panic after raw spooling", func(t *testing.T) {
		const key = "prepared-inspector-panic"
		sentinel := errors.New("inspector panic after raw spooling")
		inspected := false
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_, prepared, _ := api.ServerPrepareKeyedRequestForTest(served, httptest.NewRecorder(), request(t, key, strings.NewReader(content)), &mounted, wildcards, core.KeyedRouteForTest{}, func(_ *http.Request, discarded bool) (bool, error) {
				inspected = true
				if discarded {
					t.Fatal("the first request was inspected as a discarded repeat")
				}
				requireSpool(t)
				panic(sentinel)
			})
			defer requestkit.PreparedKeyedRequestCloseForTest(prepared)
		}()
		if recovered != sentinel {
			t.Errorf("recovered=%v, want the original inspector panic %v", recovered, sentinel)
		}
		if !inspected {
			t.Error("the inspector was not reached")
		}
		requireClean(t, key, beforeKeys)
	})

	t.Run("normal return transfers cleanup to caller", func(t *testing.T) {
		const key = "prepared-normal-return"
		inspected := false
		func() {
			var inspectedSpool string
			r, prepared, ready := api.ServerPrepareKeyedRequestForTest(served, httptest.NewRecorder(), request(t, key, strings.NewReader(content)), &mounted, wildcards, core.KeyedRouteForTest{}, func(_ *http.Request, discarded bool) (bool, error) {
				inspected = true
				if discarded {
					t.Fatal("the first request was inspected as a discarded repeat")
				}
				inspectedSpool = requireSpool(t)
				return true, nil
			})
			defer requestkit.PreparedKeyedRequestCloseForTest(prepared)
			if !ready || !inspected || prepared == nil {
				t.Fatalf("normal preparation: ready=%v inspected=%v prepared=%v, want inspected owned preparation", ready, inspected, prepared)
			}
			if path := requireSpool(t); path != inspectedSpool {
				t.Fatalf("normal return retained spool %q, want the inspector's %q", path, inspectedSpool)
			}
			if got, err := io.ReadAll(r.Body); err != nil || string(got) != content {
				t.Fatalf("body after normal return: bytes=%d err=%v, want the original %d bytes", len(got), err, len(content))
			}
		}()
		requireClean(t, key, beforeKeys)
	})

	t.Run("discarded repeat inspector panic before drain", func(t *testing.T) {
		const key = "prepared-repeat-inspector-panic"
		testserver.HoldRequestKey(t, database, apitest.HeldKey{
			Login: "alice", Key: key, Request: request(t, key, strings.NewReader(content)), Pattern: mounted.Pattern,
		})
		sentinel := errors.New("discarded repeat inspector panic before drain")
		inspected := false
		body := &apitest.AgentUploadRepeatBody{Reader: strings.NewReader(content)}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			_, prepared, _ := api.ServerPrepareKeyedRequestForTest(served, httptest.NewRecorder(), request(t, key, body), &mounted, wildcards, core.KeyedRouteForTest{}, func(_ *http.Request, discarded bool) (bool, error) {
				inspected = true
				if !discarded {
					t.Fatal("the held key was not inspected as a discarded repeat")
				}
				if read, length, ok := core.ReceivingBodiesReceivedForTest(api.ServerReceivingForTest(served), *core.NewReceivingKeyForTest(core.ReceivingKeyFieldsForTest{Login: "alice", Key: key})); !ok || read != 0 || length != int64(len(content)) {
					t.Fatalf("before the repeat drain: receiving=%d of %d (%v), want 0 of %d", read, length, ok, len(content))
				}
				panic(sentinel)
			})
			defer requestkit.PreparedKeyedRequestCloseForTest(prepared)
		}()
		if recovered != sentinel {
			t.Errorf("recovered=%v, want the original inspector panic %v", recovered, sentinel)
		}
		if !inspected || body.Reads != 0 {
			t.Errorf("inspector reached=%v body reads=%d, want inspection before any body read", inspected, body.Reads)
		}
		requireClean(t, key, beforeKeys+1)
	})
}
