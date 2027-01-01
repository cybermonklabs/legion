//go:build testhooks

package documents_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func artifactMultipartEOFDeliveryBody(actor, name, tail string) ([]byte, string) {
	file := artifactMultipartEligibilityFile(string(apitest.PngBytes("EOF delivery upload")))
	file.headers = strings.Replace(file.headers, "eligibility.bin", name, 1)
	body, contentType := artifactMultipartEligibilityBody(
		artifactMultipartEligibilityText("actor", actor),
		artifactMultipartEligibilityText("name", name),
		file,
		artifactMultipartEligibilityPart{headers: tail},
	)
	start := bytes.LastIndex(body, []byte("--artifact-eligibility\r\n"))
	return body[:start+len("--artifact-eligibility\r\n")+len(tail)], contentType
}

func TestArtifactMultipartEligibilityMatchesKeyedEOFDelivery(t *testing.T) {
	if os.Getenv(artifactMultipartEligibilityChild) != "eof-delivery" {
		t.Parallel()
		setting := artifactMultipartLoweredCounts
		runArtifactMultipartEligibilityProcess(t, "eof-delivery", &setting)
		return
	}
	for _, size := range []int{4095, 4096, 4097, 8192} {
		for _, colon := range []bool{false, true} {
			name := strconv.Itoa(size) + "-no-colon"
			tail := strings.Repeat("a", size)
			if colon {
				name = strconv.Itoa(size) + "-colon"
				tail = "X:" + strings.Repeat("a", size-2)
			}
			t.Run(name, func(t *testing.T) {
				body, contentType := artifactMultipartEOFDeliveryBody(artifactMultipartEligibilityActor, "eof.png", tail)
				compareArtifactMultipartEligibility(t, body, contentType, "", nil, iotest.DataErrReader)
			})
		}
	}
	for _, row := range []struct {
		name    string
		headers int
		status  int
	}{
		{name: "cumulative-file-header-count-exact-eight-at-eof", headers: 7},
		{name: "cumulative-file-header-count-over-eight-at-eof", headers: 8, status: http.StatusRequestEntityTooLarge},
	} {
		t.Run(row.name, func(t *testing.T) {
			tail := strings.Repeat("X-Count:\r\n", row.headers) + "X:" + strings.Repeat("a", 4094)
			body, contentType := artifactMultipartEOFDeliveryBody(artifactMultipartEligibilityActor, "eof-count.png", tail)
			got := compareArtifactMultipartEligibility(t, body, contentType, "", nil, iotest.DataErrReader)
			if got.established != (row.status == 0) || got.status != row.status {
				t.Errorf("ordinary result=%+v, want admission=%v status=%d", got, row.status == 0, row.status)
			}
		})
	}
	for _, colon := range []bool{false, true} {
		name := "non-eof-error-with-data-no-colon"
		tail := strings.Repeat("a", 4096)
		if colon {
			name = "non-eof-error-with-data-colon"
			tail = "X:" + strings.Repeat("a", 4094)
		}
		t.Run(name, func(t *testing.T) {
			sentinel := errors.New("original upload reader failed at header end")
			wrap := func(source io.Reader) io.Reader {
				return iotest.DataErrReader(io.MultiReader(source, iotest.ErrReader(sentinel)))
			}
			body, contentType := artifactMultipartEOFDeliveryBody(artifactMultipartEligibilityActor, "eof-error.png", tail)
			got := compareArtifactMultipartEligibility(t, body, contentType, "", wrap, wrap)
			if got.established || got.status != http.StatusBadRequest || got.code != "ARTIFACT_INPUT" {
				t.Errorf("ordinary result=%+v, want unestablished 400 ARTIFACT_INPUT", got)
			}
		})
	}
}

func TestArtifactMultipartEligibilityKeyedEOFDeliveryOverHTTP(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			artifactMultipartKeyedEOFDeliveryOverHTTP(t, "/api/"+version)
		})
	}
}

func artifactMultipartKeyedEOFDeliveryOverHTTP(t *testing.T, mount string) {
	t.Helper()
	for _, row := range []struct {
		name  string
		actor string
		wrong bool
	}{
		{name: "own-actor", actor: artifactMultipartEligibilityActor},
		{name: "wrong-actor", actor: artifactMultipartEligibilityWrongActor, wrong: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			memory := &apitest.AgentUploadRepeatFiles{Memory: filestest.NewMemory()}
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Files: memory})
			(*api.ServerRequestKeyLeaseForTest(rig.Served)) = apitest.PastTheRun
			caller := testserver.NewBrokerCaller(t)
			const token = "agent-upload-eof-delivery"
			answer := apitest.LiveNamedToken(caller.Jkt)
			answer.Session = apitest.AgentSession
			rig.Broker.Says(token, answer)
			pattern := mount + "/agents/{session_id}/artifacts"
			target := mount + "/agents/" + apitest.AgentSession + "/artifacts"
			body, contentType := artifactMultipartEOFDeliveryBody(row.actor, row.name+".png", strings.Repeat("a", 4096))
			makeRequest := func(key string, raw []byte) *http.Request {
				r := caller.Presenting(t, http.MethodPost, target, token, nil)
				r.Body = io.NopCloser(bytes.NewReader(raw))
				r.ContentLength = int64(len(raw))
				r.Header.Set("Content-Type", contentType)
				r.SetPathValue("session_id", apitest.AgentSession)
				if key != "" {
					r.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				return r
			}
			digest := testserver.RequestDigestOf(t, makeRequest("", body), pattern)
			var observed atomic.Int64
			(*api.ServerRepeatFoundInFlightForTest(rig.Served)) = func() { observed.Add(1) }
			surface := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.ContentLength != int64(len(body)) || len(r.TransferEncoding) != 0 {
					t.Errorf("HTTP request: Content-Length=%d Transfer-Encoding=%v, want %d unchunked bytes", r.ContentLength, r.TransferEncoding, len(body))
				}
				rig.Handler.ServeHTTP(w, r)
			}))
			testcleanup.Add(t, surface.Close)
			send := func(key string) *httptest.ResponseRecorder {
				signed := makeRequest(key, body)
				r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, surface.URL+target, bytes.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				r.Header = signed.Header.Clone()
				r.ContentLength = int64(len(body))
				response, err := surface.Client().Do(r)
				if err != nil {
					t.Fatalf("HTTP upload: %v", err)
				}
				raw, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil {
					t.Fatalf("HTTP upload response: %v", err)
				}
				recorded := httptest.NewRecorder()
				recorded.Code = response.StatusCode
				recorded.Body = bytes.NewBuffer(raw)
				for name, values := range response.Header {
					recorded.Header()[name] = values
				}
				return recorded
			}
			keyRow := func(key string) string {
				var raw string
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select to_jsonb(k)::text from request_keys k where login = $1 and idempotency_key = $2
				`, apitest.BrokerTestPerson, key).Scan(&raw); err != nil {
					t.Fatalf("read key %s: %v", key, err)
				}
				return raw
			}
			seedKey := "agent-eof-saved-" + row.name
			var seed *httptest.ResponseRecorder
			if row.wrong {
				browser := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, target, nil, "", ""), apitest.BrokerTestPerson)
				browser.Body = io.NopCloser(bytes.NewReader(body))
				browser.ContentLength = int64(len(body))
				browser.Header.Set("Content-Type", contentType)
				browser.Header.Set(contracts.IdempotencyKeyHeader, seedKey)
				seed = rig.Serve(browser)
			} else {
				seed = send(seedKey)
			}
			if seed.Code != http.StatusCreated || apitest.Replayed(seed) || seed.Header().Get(contracts.IdempotencyKeyHeader) != seedKey {
				t.Fatalf("ordinary keyed control: status=%d headers=%v body=%s, want a new keyed 201", seed.Code, seed.Header(), seed.Body.String())
			}
			made := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, seed)
			if made.Artifact.ID == "" || core.DerefForTest(made.Artifact.SessionID) != apitest.AgentSession || made.Version.Number != 1 {
				t.Fatalf("ordinary keyed control=%+v, want a real version 1 upload in session A", made)
			}
			var storedDigest string
			var storedStatus int
			var storedResponse []byte
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select request_digest, status, response from request_keys where login = $1 and idempotency_key = $2
			`, apitest.BrokerTestPerson, seedKey).Scan(&storedDigest, &storedStatus, &storedResponse); err != nil {
				t.Fatal(err)
			}
			if storedDigest != digest || storedStatus != http.StatusCreated || !bytes.Equal(storedResponse, seed.Body.Bytes()) {
				t.Fatalf("ordinary key: digest=%q status=%d body=%s, want original digest %q and exact 201 %s", storedDigest, storedStatus, storedResponse, digest, seed.Body.String())
			}
			for _, state := range []struct {
				name      string
				held      bool
				different bool
				saved     bool
			}{
				{name: "fresh"},
				{name: "in-flight-matching", held: true},
				{name: "in-flight-different", held: true, different: true},
				{name: "saved-matching", saved: true},
			} {
				if state.name == "fresh" && !row.wrong {
					continue
				}
				t.Run(state.name, func(t *testing.T) {
					key := "agent-eof-" + row.name + "-" + state.name
					if state.saved {
						key = seedKey
					}
					if state.held {
						heldDigest := digest
						if state.different {
							changed := bytes.Clone(body)
							changed[len(changed)-1] = 'b'
							heldDigest = testserver.RequestDigestOf(t, makeRequest("", changed), pattern)
							if heldDigest == digest {
								t.Fatal("different raw body has the same request digest")
							}
						}
						apitest.HoldKeyInFlight(t, rig.Database, apitest.BrokerTestPerson, key, target, heldDigest)
					}
					var terminalRow string
					if state.held || state.saved {
						terminalRow = keyRow(key)
					}
					beforeArtifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
					beforeVersions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
					beforeKeys, beforeFiles, beforePuts := apitest.CountRequestKeys(t, rig.Database), memory.Len(), memory.Puts.Load()
					beforeObserved := observed.Load()
					response := send(key)
					wantStatus, wantCode, wantKey, wantReplay, wantWait := http.StatusCreated, "", key, "?1", ""
					if row.wrong {
						wantStatus, wantCode, wantKey, wantReplay = http.StatusForbidden, "ACTOR_SESSION_MISMATCH", "", ""
					} else if state.different {
						wantStatus, wantCode, wantReplay = http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused, ""
					} else if state.held {
						wantStatus, wantCode, wantReplay, wantWait = http.StatusConflict, contracts.IdempotencyKeyInFlight, "", "1"
					}
					if response.Code != wantStatus || response.Header().Get(contracts.IdempotencyKeyHeader) != wantKey ||
						response.Header().Get(contracts.IdempotencyReplayedHeader) != wantReplay || response.Header().Get("Retry-After") != wantWait {
						t.Errorf("HTTP upload: status=%d headers=%v body=%s, want %d key=%q replay=%q Retry-After=%q", response.Code, response.Header(), response.Body.String(), wantStatus, wantKey, wantReplay, wantWait)
					}
					if wantCode != "" {
						if code, message := testserver.RefusalOf(t, response); code != wantCode || message == "" {
							t.Errorf("HTTP refusal=%q %q, want %s with an explanation", code, message, wantCode)
						}
					} else if !bytes.Equal(response.Body.Bytes(), seed.Body.Bytes()) {
						t.Errorf("HTTP replay body=%s, want exact ordinary success %s", response.Body.String(), seed.Body.String())
					}
					wantObserved := int64(0)
					if state.held {
						wantObserved = 1
					}
					if got := observed.Load() - beforeObserved; got != wantObserved {
						t.Errorf("in-flight observations=%d, want %d", got, wantObserved)
					}
					artifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
					versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
					if artifacts != beforeArtifacts || versions != beforeVersions || apitest.CountRequestKeys(t, rig.Database) != beforeKeys ||
						memory.Len() != beforeFiles || memory.Puts.Load() != beforePuts {
						t.Errorf("repeat/refusal wrote: artifacts=%d/%d versions=%d/%d keys=%d/%d files=%d/%d puts=%d/%d", artifacts, beforeArtifacts, versions, beforeVersions,
							apitest.CountRequestKeys(t, rig.Database), beforeKeys, memory.Len(), beforeFiles, memory.Puts.Load(), beforePuts)
					}
					if terminalRow != "" {
						if after := keyRow(key); after != terminalRow {
							t.Errorf("request changed its terminal key:\nbefore %s\nafter %s", terminalRow, after)
						}
					} else if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where login = $1 and idempotency_key = $2`, apitest.BrokerTestPerson, key); rows != 0 {
						t.Errorf("fresh wrong actor left %d request-key rows, want none", rows)
					}
				})
			}
		})
	}
}
