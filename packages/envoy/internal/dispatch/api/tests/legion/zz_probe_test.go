//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var notInKey = regexp.MustCompile(`[^A-Za-z0-9]+`)

func probeKey(kind, name string) string {
	return "probe-" + notInKey.ReplaceAllString(kind+"-"+name, "-")
}

func TestProbeFenceRefusals(t *testing.T) {
	out, err := os.Create(os.Getenv("PROBE_OUT"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	for _, version := range []string{"v1", "v2"} {
		rig := testserver.NewDelegationAPIRig(t)
		project := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Probe")
		scene := rig.Scene(t, project)
		check := &fenceBarrier{}
		rig.Served.AfterFenceCheck = check.pass
		borrowedRaise(t, rig, version, 2)
		fence := int64(2)
		note := func(kind, name string, n int, response *httptest.ResponseRecorder) {
			var body any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				body = "not JSON: " + response.Body.String()
			}
			line, _ := json.Marshal(map[string]any{"version": version, "kind": kind, "operation": name, "send": n, "status": response.Code,
				"type": response.Header().Get("Content-Type"), "retry": response.Header().Get("Retry-After"), "replayed": response.Header().Get("Idempotency-Replayed"), "body": body})
			fmt.Fprintln(out, string(line))
		}
		send := func(kind string, operation apitest.DelegationOperation, header []string) {
			key := probeKey(kind, operation.Name)
			for n := 1; n <= 2; n++ {
				request := borrowedRequest(t, rig, operation, "", key)
				for _, value := range header {
					request.Header.Add(contracts.LegionEpochHeader, value)
				}
				note(kind, operation.Name, n, rig.Serve(request))
			}
			note(kind+" keys kept", operation.Name, delegationKeyCount(t, rig.Database, key), httptest.NewRecorder())
		}
		for _, operation := range borrowedOperations("/api/"+version, scene) {
			send("below", operation, []string{"ACME/1"})
			send("none named", operation, nil)
			send("above", operation, []string{"ACME/9"})
			send("malformed", operation, []string{"ACME-2"})
			send("two lines", operation, []string{"ACME/2", "ACME/2"})
			send("other project", operation, []string{"OTHER/2"})
			send("past the largest", operation, []string{"ACME/9999999999999999999"})
		}
		first := borrowedOperations("/api/"+version, scene)[0]
		for n := 1; n <= 2; n++ {
			reached, release := check.arm(t)
			answered := sentThrough(rig.Handler, borrowedRequest(t, rig, first, fmt.Sprintf("ACME/%d", fence), "probe-commit"))
			<-reached
			fence++
			borrowedRaise(t, rig, version, fence)
			release()
			note("at the commit", first.Name, n, <-answered)
		}
		note("at the commit keys kept", first.Name, delegationKeyCount(t, rig.Database, "probe-commit"), httptest.NewRecorder())
		current := func() []string { return []string{fmt.Sprintf("ACME/%d", fence)} }
		issue := func(name, key string, body map[string]any) apitest.DelegationOperation {
			return apitest.DelegationOperation{Name: name, Method: http.MethodPost, Path: "/api/" + version + "/issues/" + key + "/comments", Body: body}
		}
		empty := issue("empty comment", project.Issue, map[string]any{"body": ""})
		unknown := issue("unknown member", project.Issue, map[string]any{"body": "probe", "no_such_member": 1})
		missing := issue("missing issue", "ACME-999", map[string]any{"body": "probe"})
		for _, caller := range []string{"borrowed", "daemon's own"} {
			present := func(operation apitest.DelegationOperation, header []string, key string) *http.Request {
				token := rig.Token
				if caller != "borrowed" {
					token = rig.BrokerFixture.Daemon.AccessToken
				}
				request := rig.Caller.Presenting(t, operation.Method, operation.Path, token, operation.Body)
				for _, value := range header {
					request.Header.Add(contracts.LegionEpochHeader, value)
				}
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return request
			}
			for _, operation := range []apitest.DelegationOperation{empty, unknown, missing} {
				kind := caller + ": a refusal past the fence"
				key := probeKey(kind, operation.Name)
				note(kind, operation.Name, 1, rig.Serve(present(operation, current(), key)))
				note(kind, operation.Name, 2, rig.Serve(present(operation, current(), key)))
				note(kind+" keys kept", operation.Name, delegationKeyCount(t, rig.Database, key), httptest.NewRecorder())
				note(caller+": its key below the fence", operation.Name, 1, rig.Serve(present(operation, []string{"ACME/1"}, key)))
				note(caller+": its key malformed", operation.Name, 1, rig.Serve(present(operation, []string{"ACME-2"}, key)))
				note(caller+": its key above the fence", operation.Name, 1, rig.Serve(present(operation, []string{"ACME/99"}, key)))
				fence++
				borrowedRaise(t, rig, version, fence)
				note(caller+": its key after a raise", operation.Name, 1, rig.Serve(present(operation, current(), key)))
			}
			write := issue("comment", project.Issue, map[string]any{"body": "probe"})
			for _, sent := range []struct {
				kind   string
				header []string
			}{{"below", []string{"ACME/1"}}, {"none named", nil}, {"above", []string{"ACME/99"}}, {"malformed", []string{"ACME-2"}},
				{"two lines", []string{"ACME/2", "ACME/2"}}, {"other project", []string{"OTHER/2"}}, {"past the largest", []string{"ACME/9999999999999999999"}}} {
				kind := caller + ", one comment: " + sent.kind
				key := probeKey(kind, "comment")
				note(kind, "comment", 1, rig.Serve(present(write, sent.header, key)))
				note(kind, "comment", 2, rig.Serve(present(write, sent.header, key)))
				note(kind+" keys kept", "comment", delegationKeyCount(t, rig.Database, key), httptest.NewRecorder())
				note(kind+", then the same key at the fence", "comment", 1, rig.Serve(present(write, current(), key)))
			}
		}
	}
}

func TestProbeDeclaredFenceCodes(t *testing.T) {
	testserver.EachOpenAPIVersion(t, func(t *testing.T, version core.ApiVersionForTest) {
		_, document := testserver.ReadOpenAPI(t, version)
		writes, holding, silent := 0, 0, []string{}
		for path, operations := range document.Paths {
			for method, operation := range operations {
				name := strings.ToUpper(method) + " " + path
				held := []string{}
				for _, code := range []string{"STALE_EPOCH", "EPOCH_NOT_RAISED", "EPOCH_INPUT"} {
					if _, listed := operation.RefusalCodes[code]; listed {
						held = append(held, code)
					}
				}
				switch {
				case method == "get":
					if len(held) > 0 {
						t.Errorf("DECLARED v%d: the read %s lists %v", version, name, held)
					}
					continue
				case strings.HasSuffix(path, "/legion/fence"):
					if len(held) > 0 {
						t.Errorf("DECLARED v%d: the raise %s lists %v", version, name, held)
					}
				case len(operation.RefusalCodes) == 0:
					silent = append(silent, name)
				case len(held) != 3:
					t.Errorf("DECLARED v%d: %s lists only %v", version, name, held)
				default:
					holding++
				}
				writes++
			}
		}
		slices.Sort(silent)
		t.Logf("DECLARED v%d: %d writes, %d of them list all three codes, %d list no refusal code at all", version, writes, holding, len(silent))
		if version == core.ApiV2ForTest {
			t.Logf("DECLARED v2, no codes at all: %v", silent)
		}
	})
}
