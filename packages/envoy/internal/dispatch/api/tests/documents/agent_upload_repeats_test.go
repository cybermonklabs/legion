//go:build testhooks

package documents_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // it sets the process-wide TMPDIR with t.Setenv.
func TestAgentUploadRepeatKeepsItsInFlightDecision(t *testing.T) {
	spool := t.TempDir()
	blockedSpool := filepath.Join(spool, "not-a-directory")
	const sentinel = "a repeat must not create a temporary file"
	if err := os.WriteFile(blockedSpool, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	memory := &apitest.AgentUploadRepeatFiles{Memory: filestest.NewMemory()}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Files: memory})
	caller := testserver.NewBrokerCaller(t)
	t.Setenv("TMPDIR", spool)
	const sessionA, sessionB = apitest.AgentSession, "01a1058e-f14f-7684-87eb-3dc885955552"
	const token = "agent-upload-repeat-session-a"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = sessionA
	rig.Broker.Says(token, answer)
	const pattern = "/api/v1/agents/{session_id}/artifacts"
	target := "/api/v1/agents/" + sessionA + "/artifacts"
	content := apitest.PngBytes(strings.Repeat("x", 2<<20))
	type repeatCase struct {
		name         string
		bodySession  string
		query        string
		secondActor  string
		fileActor    bool
		headerBytes  int
		format       string
		seed         bool
		expect       bool
		different    bool
		refusedRun   bool
		recoveryOnly bool
		transition   string
		status       int
		code         string
	}
	actorJSON := func(session string) string {
		return `{"kind":"session","id":"` + session + `"}`
	}
	actorQuery := func(session string) string {
		return "actor=" + url.QueryEscape(actorJSON(session))
	}
	multipartBody := func(t *testing.T, name string, test repeatCase, file []byte) ([]byte, string) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if test.format == "unnamed-quoted-printable" {
			part, err := writer.CreatePart(textproto.MIMEHeader{
				"Content-Disposition":       {"form-data"},
				"Content-Transfer-Encoding": {"quoted-printable"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write([]byte{0x01}); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.WriteField("name", name); err != nil {
			t.Fatal(err)
		}
		header := textproto.MIMEHeader{
			"Content-Disposition": {`form-data; name="file"; filename="` + name + `"`},
			"Content-Type":        {"application/octet-stream"},
		}
		if test.headerBytes > 0 {
			header.Set("X-Upload-Metadata", strings.Repeat("h", test.headerBytes))
		}
		part, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(file); err != nil {
			t.Fatal(err)
		}
		if test.fileActor {
			part, err := writer.CreateFormFile("actor", "actor.json")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(part, actorJSON(sessionB)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.WriteField("actor", actorJSON(test.bodySession)); err != nil {
			t.Fatal(err)
		}
		if test.secondActor != "" {
			if err := writer.WriteField("actor", actorJSON(test.secondActor)); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		bodyBytes := body.Bytes()
		switch test.format {
		case "folded":
			bodyBytes = bytes.Replace(bodyBytes, []byte(`form-data; name="actor"`), []byte("form-data;\r\n\tname=\"actor\""), 1)
		case "quoted-printable":
			plain := "Content-Disposition: form-data; name=\"actor\"\r\n\r\n" + actorJSON(test.bodySession)
			encoded := strings.NewReplacer("{", "=7B", "}", "=7D", "\"", "=22").Replace(actorJSON(test.bodySession))
			bodyBytes = bytes.Replace(bodyBytes, []byte(plain), []byte("Content-Disposition: form-data; name=\"actor\"\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"+encoded), 1)
		case "lf-only":
			const placeholder = "agent-upload-file-placeholder"
			bodyBytes = bytes.Replace(bodyBytes, file, []byte(placeholder), 1)
			bodyBytes = bytes.ReplaceAll(bodyBytes, []byte("\r\n"), []byte("\n"))
			bodyBytes = bytes.Replace(bodyBytes, []byte(placeholder), file, 1)
		case "preamble":
			bodyBytes = append([]byte("ignored multipart preamble\r\n"), bodyBytes...)
		case "epilogue":
			bodyBytes = append(bodyBytes, []byte("ignored multipart epilogue")...)
		}
		return bodyBytes, writer.FormDataContentType()
	}
	request := func(t *testing.T, path, contentType, key string, body io.Reader, size int, browser bool, run string) *http.Request {
		t.Helper()
		var r *http.Request
		if browser {
			r = apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, nil, "", ""), apitest.BrokerTestPerson)
		} else {
			r = caller.Presenting(t, http.MethodPost, path, token, nil)
		}
		r.Body = io.NopCloser(body)
		r.ContentLength = int64(size)
		r.Header.Set("Content-Type", contentType)
		if key != "" {
			r.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		if run != "" {
			r.Header.Set(contracts.GoingRunHeader, run)
		}
		return r
	}
	keyRow := func(t *testing.T, key string) string {
		t.Helper()
		var row string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select to_jsonb(k)::text from request_keys k
			where login = $1 and idempotency_key = $2
		`, apitest.BrokerTestPerson, key).Scan(&row); err != nil {
			t.Fatalf("read key %s: %v", key, err)
		}
		return row
	}
	versionCount := func(t *testing.T) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `
			select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
			where a.session_id = $1
		`, sessionA)
	}
	for _, test := range []repeatCase{
		{name: "expect-continue", bodySession: sessionA, expect: true, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
		{name: "released-during-body-read", bodySession: sessionA, transition: "release", status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
		{name: "still-in-flight", bodySession: sessionA, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight},
		{name: "saved-success-during-body-read", bodySession: sessionA, seed: true, transition: "settle", status: http.StatusCreated},
		{name: "recovered-success-during-body-read", bodySession: sessionA, seed: true, transition: "recover", status: http.StatusCreated},
		{name: "other-body-session-cannot-replay-browser-success", bodySession: sessionB, seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "different-body-while-first-runs", bodySession: sessionA, seed: true, different: true, status: http.StatusUnprocessableEntity, code: contracts.IdempotencyKeyReused},
		{name: "different-body-after-first-settles", bodySession: sessionA, seed: true, different: true, transition: "settle", status: http.StatusUnprocessableEntity, code: contracts.IdempotencyKeyReused},
		{name: "query-b-overrides-body-a", bodySession: sessionA, query: actorQuery(sessionB), seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "query-a-overrides-body-b", bodySession: sessionB, query: actorQuery(sessionA), seed: true, transition: "settle", status: http.StatusCreated},
		{name: "header-above-nextpart-limit", bodySession: sessionA, headerBytes: (10 << 20) + (256 << 10), seed: true, transition: "settle", status: http.StatusCreated},
		{name: "folded-actor-header-admits", bodySession: sessionA, format: "folded", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "folded-actor-header-refuses", bodySession: sessionB, format: "folded", seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "quoted-printable-actor-admits", bodySession: sessionA, format: "quoted-printable", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "quoted-printable-actor-refuses", bodySession: sessionB, format: "quoted-printable", seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "unnamed-quoted-printable-before-file-and-actor", bodySession: sessionA, format: "unnamed-quoted-printable", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "lf-only-admits", bodySession: sessionA, format: "lf-only", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "lf-only-refuses", bodySession: sessionB, format: "lf-only", seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "preamble-admits", bodySession: sessionA, format: "preamble", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "preamble-refuses", bodySession: sessionB, format: "preamble", seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "epilogue-admits", bodySession: sessionA, format: "epilogue", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "epilogue-refuses", bodySession: sessionB, format: "epilogue", seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "bad-query-with-admitted-actor", bodySession: sessionA, query: "x=;", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "bad-query-with-wrong-actor", bodySession: sessionB, query: "x=;", seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "bad-query-with-admitted-actor-recovered", bodySession: sessionA, query: "x=;", seed: true, transition: "recover", status: http.StatusCreated},
		{name: "bad-query-with-wrong-actor-recovered", bodySession: sessionB, query: "x=;", seed: true, transition: "recover", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "empty-query-actor-masks-body-b", bodySession: sessionB, query: "actor=", seed: true, transition: "settle", status: http.StatusCreated},
		{name: "first-query-actor-wins", bodySession: sessionB, query: actorQuery(sessionA) + "&" + actorQuery(sessionB), seed: true, transition: "settle", status: http.StatusCreated},
		{name: "first-form-actor-admits", bodySession: sessionA, secondActor: sessionB, seed: true, transition: "settle", status: http.StatusCreated},
		{name: "first-form-actor-refuses", bodySession: sessionB, secondActor: sessionA, seed: true, transition: "settle", status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "filename-bearing-actor-is-not-a-value", bodySession: sessionA, fileActor: true, seed: true, transition: "settle", status: http.StatusCreated},
		{name: "refused-run-kept-a", bodySession: sessionA, seed: true, refusedRun: true, status: http.StatusCreated},
		{name: "refused-run-kept-b", bodySession: sessionB, seed: true, refusedRun: true, status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
		{name: "refused-run-recovery-a", bodySession: sessionA, seed: true, refusedRun: true, recoveryOnly: true, status: http.StatusCreated},
		{name: "refused-run-recovery-b", bodySession: sessionB, seed: true, refusedRun: true, recoveryOnly: true, status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := "agent-repeat-" + test.name
			path := target
			if test.query != "" {
				path += "?" + test.query
			}
			var run string
			if test.refusedRun {
				recorded, err := api.ServerRecordGoingRequestForTest(rig.Served, t.Context(), model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, "", "Upload a file for this run.")
				if err != nil {
					t.Fatalf("record the browser's going run: %v", err)
				}
				run = recorded.ID
				apitest.RunWindowAhead(t, rig.Database, run)
			}
			body, contentType := multipartBody(t, test.name+".png", test, content)
			if test.format != "" {
				controlBody, controlType := multipartBody(t, "ordinary-"+test.name+".png", test, content)
				control := rig.Serve(request(t, target, controlType, "", bytes.NewReader(controlBody), len(controlBody), false, ""))
				if control.Code != test.status || apitest.Replayed(control) || control.Header().Get(contracts.IdempotencyKeyHeader) != "" {
					t.Fatalf("ordinary multipart control: status=%d headers=%v body=%s, want unkeyed %d",
						control.Code, control.Header(), control.Body.String(), test.status)
				}
				if test.code != "" {
					if code, _ := testserver.RefusalOf(t, control); code != test.code {
						t.Fatalf("ordinary multipart control: code=%s, want %s", code, test.code)
					}
				}
			}
			digestRequest := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
			digestRequest.Header.Set("Content-Type", contentType)
			digestRequest.SetPathValue("session_id", sessionA)
			if run != "" {
				digestRequest.Header.Set(contracts.GoingRunHeader, run)
			}
			digest := testserver.RequestDigestOf(t, digestRequest, pattern)
			var seed *httptest.ResponseRecorder
			var landed documents.ArtifactUploadResponseForTest
			var savedHeaders, savedResponse []byte
			if test.seed {
				seedPath := target
				if query := digestRequest.URL.Query().Encode(); query != "" {
					seedPath += "?" + query
				}
				seed = rig.Serve(request(t, seedPath, contentType, key, bytes.NewReader(body), len(body), true, run))
				if seed.Code != http.StatusCreated || apitest.Replayed(seed) || seed.Header().Get(contracts.IdempotencyKeyHeader) != key {
					t.Fatalf("the same owner's browser seed: status=%d headers=%v body=%s, want a new keyed 201", seed.Code, seed.Header(), seed.Body.String())
				}
				landed = apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, seed)
				if landed.Artifact.ID == "" || core.DerefForTest(landed.Artifact.SessionID) != sessionA || landed.Artifact.CreatedBy.Kind != "user" ||
					landed.Artifact.CreatedBy.ID != apitest.BrokerTestPerson || landed.Version.Number != 1 {
					t.Fatalf("the browser seed = %+v, want its user's version 1 in session A", landed)
				}
				var savedDigest string
				var status int
				var committed, recoverable bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select request_digest, status, headers, response, committed_at is not null, recovery is not null
					from request_keys where login = $1 and idempotency_key = $2
				`, apitest.BrokerTestPerson, key).Scan(&savedDigest, &status, &savedHeaders, &savedResponse, &committed, &recoverable); err != nil {
					t.Fatalf("read the browser's saved answer: %v", err)
				}
				if savedDigest != digest || status != http.StatusCreated || !bytes.Equal(savedResponse, seed.Body.Bytes()) || !committed || !recoverable {
					t.Fatalf("the browser key: digest=%q status=%d committed=%v recoverable=%v body=%s, want the original digest %q and recoverable saved 201 %s",
						savedDigest, status, committed, recoverable, savedResponse, digest, seed.Body.String())
				}
				if test.refusedRun {
					if test.recoveryOnly {
						apitest.LoseAnswer(t, rig.Database, key)
					}
					if tag, err := rig.Database.Pool.Exec(t.Context(), `
						update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid
					`, run); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("end the browser's going run: rows=%d err=%v", tag.RowsAffected(), err)
					}
					control := rig.Serve(request(t, path, contentType, "", bytes.NewReader(body), len(body), false, run))
					if code, _ := testserver.RefusalOf(t, control); control.Code != http.StatusNotFound || code != apicode.GoingRequestNotFound.V1Name() {
						t.Fatalf("the ended run without a held key: status=%d body=%s, want 404 %s", control.Code, control.Body.String(), apicode.GoingRequestNotFound.V1Name())
					}
				} else if tag, err := rig.Database.Pool.Exec(t.Context(), `
					update request_keys set status = null, headers = null, response = null, leased_at = now()
					where login = $1 and idempotency_key = $2
				`, apitest.BrokerTestPerson, key); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("hold the browser's key in flight: rows=%d err=%v", tag.RowsAffected(), err)
				}
			} else {
				apitest.HoldKeyInFlight(t, rig.Database, apitest.BrokerTestPerson, key, target, digest)
			}
			if test.different {
				body, contentType = multipartBody(t, test.name+".png", test, append(bytes.Clone(content), '!'))
			}
			beforeArtifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, sessionA)
			beforeVersions, beforeKeys := versionCount(t), apitest.CountRequestKeys(t, rig.Database)
			beforeFiles, beforePuts := memory.Len(), memory.Puts.Load()
			terminalRow := keyRow(t, key)
			observed, transitioned := 0, false
			wantObserved := 1
			if test.refusedRun {
				wantObserved = 0
			}
			(*api.ServerRepeatFoundInFlightForTest(rig.Served)) = func() { observed++ }
			sent := &apitest.AgentUploadRepeatBody{Reader: bytes.NewReader(body)}
			sent.BeforeRead = func() {
				if observed != wantObserved {
					t.Errorf("the body was read after %d in-flight observations, want %d", observed, wantObserved)
				}
			}
			sent.AtEOF = func() {
				if observed != wantObserved {
					t.Errorf("the EOF hook ran after %d in-flight observations, want %d before changing the key", observed, wantObserved)
					return
				}
				switch test.transition {
				case "release":
					if tag, err := rig.Database.Pool.Exec(t.Context(), `
						delete from request_keys where login = $1 and idempotency_key = $2
					`, apitest.BrokerTestPerson, key); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("release the first request's key during the body read: rows=%d err=%v", tag.RowsAffected(), err)
					}
					terminalRow = ""
				case "settle":
					if tag, err := rig.Database.Pool.Exec(t.Context(), `
						update request_keys set status = 201, headers = $3::jsonb, response = $4, leased_at = null
						where login = $1 and idempotency_key = $2
					`, apitest.BrokerTestPerson, key, string(savedHeaders), savedResponse); err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("settle the first request during the body read: rows=%d err=%v", tag.RowsAffected(), err)
					}
					terminalRow = keyRow(t, key)
				case "recover":
					apitest.LoseAnswer(t, rig.Database, key)
					terminalRow = keyRow(t, key)
				}
				transitioned = true
			}
			repeatRequest := request(t, path, contentType, key, sent, len(body), false, run)
			if test.expect {
				repeatRequest.Header.Set("Expect", "100-continue")
			}
			t.Setenv("TMPDIR", blockedSpool)
			repeat := rig.Serve(repeatRequest)
			t.Setenv("TMPDIR", spool)
			if observed != wantObserved {
				t.Errorf("the repeat observed its key in flight %d times, want %d", observed, wantObserved)
			}
			if test.expect {
				if sent.Reads != 0 || sent.ReadField != 0 || sent.Ended || transitioned {
					t.Errorf("Expect: 100-continue read calls=%d bytes=%d EOF=%v hook=%v, want no body read", sent.Reads, sent.ReadField, sent.Ended, transitioned)
				}
			} else if sent.ReadField != int64(len(body)) || !sent.Ended || !transitioned {
				t.Errorf("the repeat read %d/%d bytes, EOF=%v hook=%v, want the whole body and its EOF hook", sent.ReadField, len(body), sent.Ended, transitioned)
			}
			if repeat.Code != test.status {
				t.Errorf("the repeat: status=%d headers=%v body=%s, want %d %s", repeat.Code, repeat.Header(), repeat.Body.String(), test.status, test.code)
			}
			if test.code != "" {
				code, message := testserver.RefusalOf(t, repeat)
				if code != test.code || message == "" {
					t.Errorf("the repeat refusal: code=%q message=%q, want %s with an explanation", code, message, test.code)
				}
				if repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
					t.Errorf("the refusal carries replay=%q, want no replay", repeat.Header().Get(contracts.IdempotencyReplayedHeader))
				}
				if test.status == http.StatusForbidden && (!strings.Contains(message, "/api/v1/whoami") || strings.Contains(message, key)) {
					t.Errorf("the actor refusal %q, want the whoami remedy without the key", message)
				}
			}
			wantKey := key
			if test.status == http.StatusForbidden {
				wantKey = ""
			}
			if echoed := repeat.Header().Get(contracts.IdempotencyKeyHeader); echoed != wantKey {
				t.Errorf("the repeat echoes key %q, want %q", echoed, wantKey)
			}
			wantWait := ""
			if test.status == http.StatusConflict {
				wantWait = "1"
			}
			if wait := repeat.Header().Get("Retry-After"); wait != wantWait {
				t.Errorf("the repeat carries Retry-After %q, want %q", wait, wantWait)
			}
			if test.status == http.StatusCreated {
				requireReplayedUpload(t, landed, sentUpload{ResponseRecorder: repeat, readWhole: sent.ReadField == int64(len(body))})
				if test.transition != "recover" && !test.recoveryOnly && !bytes.Equal(repeat.Body.Bytes(), savedResponse) {
					t.Errorf("the saved replay body=%s, want the browser's exact saved body %s", repeat.Body.String(), savedResponse)
				}
			}
			artifacts, versions := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, sessionA), versionCount(t)
			if artifacts != beforeArtifacts || versions != beforeVersions || memory.Len() != beforeFiles || memory.Puts.Load() != beforePuts {
				t.Errorf("the repeat wrote: artifacts=%d/%d versions=%d/%d files=%d/%d puts=%d/%d, want no new artifact, version or file write",
					artifacts, beforeArtifacts, versions, beforeVersions, memory.Len(), beforeFiles, memory.Puts.Load(), beforePuts)
			}
			wantKeys := beforeKeys
			if test.transition == "release" && transitioned {
				wantKeys--
			}
			if keys := apitest.CountRequestKeys(t, rig.Database); keys != wantKeys {
				t.Errorf("the repeat left %d request keys, want %d without a new claim", keys, wantKeys)
			}
			if terminalRow == "" {
				if keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where login = $1 and idempotency_key = $2`, apitest.BrokerTestPerson, key); keys != 0 {
					t.Errorf("the released key has %d rows, want none until the next retry", keys)
				}
			} else if after := keyRow(t, key); after != terminalRow {
				t.Errorf("the repeat changed its terminal key row:\nbefore %s\nafter %s", terminalRow, after)
			}
			if held, err := os.ReadFile(blockedSpool); err != nil || string(held) != sentinel {
				t.Errorf("the no-temp sentinel: contents=%q err=%v, want its unchanged regular file", held, err)
			}
			if entries, err := os.ReadDir(spool); err != nil || len(entries) != 1 || entries[0].Name() != "not-a-directory" {
				t.Errorf("the repeat's temporary directory: entries=%v err=%v, want only the no-temp sentinel", entries, err)
			}
			if test.transition == "release" {
				(*api.ServerRepeatFoundInFlightForTest(rig.Served)) = nil
				retry := rig.Serve(request(t, path, contentType, key, bytes.NewReader(body), len(body), false, run))
				if retry.Code != http.StatusCreated || retry.Header().Get(contracts.IdempotencyReplayedHeader) != "" || retry.Header().Get(contracts.IdempotencyKeyHeader) != key {
					t.Fatalf("the next retry after the release: status=%d headers=%v body=%s, want a new keyed 201", retry.Code, retry.Header(), retry.Body.String())
				}
				made := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, retry)
				if made.Artifact.ID == "" || core.DerefForTest(made.Artifact.SessionID) != sessionA || made.Artifact.CreatedBy.Kind != "session" ||
					made.Artifact.CreatedBy.ID != sessionA || made.Version.Number != 1 {
					t.Fatalf("the next retry wrote %+v, want session A's version 1", made)
				}
				if !made.Artifact.CreatedBy.Proven {
					t.Fatalf("the next upload's author = %+v, want the proved session %s", made.Artifact.CreatedBy, sessionA)
				}
				read := rig.AsPerson(t, http.MethodGet, "/api/v2/artifacts/"+made.Artifact.ID+"/versions/1", nil)
				if read.Code != http.StatusOK || !bytes.Equal(read.Body.Bytes(), content) {
					t.Errorf("read the next retry's file: status=%d bytes=%d, want all %d uploaded bytes", read.Code, read.Body.Len(), len(content))
				}
				artifacts, versions := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, sessionA), versionCount(t)
				if artifacts != beforeArtifacts+1 || versions != beforeVersions+1 || memory.Puts.Load() != beforePuts+1 || apitest.CountRequestKeys(t, rig.Database) != beforeKeys {
					t.Errorf("the next retry: artifacts=%d versions=%d puts=%d keys=%d, want exactly one new upload and its key",
						artifacts, versions, memory.Puts.Load(), apitest.CountRequestKeys(t, rig.Database))
				}
			}
		})
	}
}

//nolint:paralleltest // it sets the process-wide TMPDIR with t.Setenv.
func TestAgentUploadRejectsInvalidKeyWithoutReadingBody(t *testing.T) {
	memory := &apitest.AgentUploadRepeatFiles{Memory: filestest.NewMemory()}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Files: memory})
	caller := testserver.NewBrokerCaller(t)
	const token = "agent-upload-invalid-key"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = apitest.AgentSession
	rig.Broker.Says(token, answer)
	target := "/api/v2/agents/" + apitest.AgentSession + "/artifacts"
	content := apitest.PngBytes(strings.Repeat("x", (1<<20)+1))
	body, contentType, err := apitest.MultipartUpload(map[string]string{
		"name": "invalid-key.png", "actor": `{"kind":"session","id":"` + apitest.AgentSession + `"}`,
	}, "invalid-key.png", "image/png", content)
	if err != nil {
		t.Fatal(err)
	}
	if len(content) <= 1<<20 || int64(body.Len()) > core.KeyedBodyMaxForTest {
		t.Fatalf("multipart fixture has %d file bytes and %d wire bytes, want a file above 1 MiB within the upload limit", len(content), body.Len())
	}
	request := func(t *testing.T, key string, reader io.Reader) *http.Request {
		t.Helper()
		r := caller.Presenting(t, http.MethodPost, target, token, nil)
		r.Body = io.NopCloser(reader)
		r.ContentLength = int64(body.Len())
		r.Header.Set("Content-Type", contentType)
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
		return r
	}
	control := rig.Serve(request(t, "agent-upload-valid-key-control", bytes.NewReader(body.Bytes())))
	if control.Code != http.StatusCreated || apitest.Replayed(control) {
		t.Fatalf("valid-key control: status=%d headers=%v body=%s, want a new 201 for the same multipart body",
			control.Code, control.Header(), control.Body.String())
	}
	beforeArtifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
	beforeVersions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
	beforeKeys, beforeFiles, beforePuts := apitest.CountRequestKeys(t, rig.Database), memory.Len(), memory.Puts.Load()
	spool := t.TempDir()
	blockedSpool := filepath.Join(spool, "not-a-directory")
	const sentinel = "an invalid key must not spool an upload"
	if err := os.WriteFile(blockedSpool, []byte(sentinel), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blockedSpool)
	const invalidKey = "not a key"
	t.Run("mounted-route", func(t *testing.T) {
		sent := &apitest.AgentUploadRepeatBody{Reader: bytes.NewReader(body.Bytes())}
		r := request(t, invalidKey, sent)
		r.Header.Set("Expect", "100-continue")
		response := rig.Serve(r)
		code, message := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != contracts.IdempotencyKeyInvalid || message == "" {
			t.Errorf("invalid-key upload: status=%d body=%s, want 400 KEY_INVALID with an explanation", response.Code, response.Body.String())
		}
		if sent.Reads != 0 || sent.ReadField != 0 || sent.Ended {
			t.Errorf("invalid-key upload read calls=%d bytes=%d EOF=%v, want no body read", sent.Reads, sent.ReadField, sent.Ended)
		}
		if echo, replay := response.Header().Get(contracts.IdempotencyKeyHeader), response.Header().Get(contracts.IdempotencyReplayedHeader); echo != "" || replay != "" {
			t.Errorf("invalid-key upload: key=%q replay=%q, want neither header", echo, replay)
		}
	})
	t.Run("no-provisional-continue", func(t *testing.T) {
		server := httptest.NewServer(rig.Handler)
		testcleanup.Add(t, server.Close)
		header := request(t, invalidKey, http.NoBody).Header
		header.Set("Expect", "100-continue")
		pending := apitest.SendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, target, header, body.Len(), nil)
		response, received := pending.Answer()
		if response.StatusCode == http.StatusContinue {
			t.Fatal("the invalid-key upload requested its body with a provisional 100 Continue")
		}
		if response.StatusCode != http.StatusBadRequest || apitest.RefusalCode(received) != contracts.IdempotencyKeyInvalid {
			t.Errorf("invalid-key wire upload: status=%d body=%s, want 400 KEY_INVALID", response.StatusCode, received)
		}
		if echo, replay := response.Header.Get(contracts.IdempotencyKeyHeader), response.Header.Get(contracts.IdempotencyReplayedHeader); echo != "" || replay != "" {
			t.Errorf("invalid-key wire upload: key=%q replay=%q, want neither header", echo, replay)
		}
		if !response.Close || !pending.ClosedByServer() {
			t.Error("the invalid-key refusal left its unsent request body on an open connection")
		}
	})
	artifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
	versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
	if artifacts != beforeArtifacts || versions != beforeVersions || apitest.CountRequestKeys(t, rig.Database) != beforeKeys ||
		memory.Len() != beforeFiles || memory.Puts.Load() != beforePuts {
		t.Errorf("invalid-key uploads wrote: artifacts=%d/%d versions=%d/%d keys=%d/%d files=%d/%d puts=%d/%d, want no writes",
			artifacts, beforeArtifacts, versions, beforeVersions, apitest.CountRequestKeys(t, rig.Database), beforeKeys,
			memory.Len(), beforeFiles, memory.Puts.Load(), beforePuts)
	}
	if held, err := os.ReadFile(blockedSpool); err != nil || string(held) != sentinel {
		t.Errorf("the no-temp sentinel: contents=%q err=%v, want its unchanged regular file", held, err)
	}
	if entries, err := os.ReadDir(spool); err != nil || len(entries) != 1 || entries[0].Name() != "not-a-directory" {
		t.Errorf("the temporary directory: entries=%v err=%v, want only the no-temp sentinel", entries, err)
	}
}

//nolint:paralleltest // it sets the process-wide TMPDIR with t.Setenv.
func TestAgentUploadParserErrorsDoNotHideHeldKeyMismatch(t *testing.T) {
	memory := &apitest.AgentUploadRepeatFiles{Memory: filestest.NewMemory()}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Files: memory})
	(*api.ServerRequestKeyLeaseForTest(rig.Served)) = apitest.PastTheRun
	caller := testserver.NewBrokerCaller(t)
	const token = "agent-upload-parser-errors"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = apitest.AgentSession
	rig.Broker.Says(token, answer)
	target := "/api/v1/agents/" + apitest.AgentSession + "/artifacts"
	const pattern = "/api/v1/agents/{session_id}/artifacts"
	actor := `{"kind":"session","id":"` + apitest.AgentSession + `"}`
	wrongActor := `{"kind":"session","id":"01a1058e-f14f-7684-87eb-3dc885955552"}`
	valid, validType, err := apitest.MultipartUpload(map[string]string{
		"name": "parser-control.png", "actor": actor,
	}, "parser-control.png", "image/png", apitest.PngBytes("parser-error control"))
	if err != nil {
		t.Fatal(err)
	}
	request := func(t *testing.T, body io.Reader, size int, contentType, key string, browser bool) *http.Request {
		t.Helper()
		var r *http.Request
		if browser {
			r = apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, target, nil, "", ""), apitest.BrokerTestPerson)
		} else {
			r = caller.Presenting(t, http.MethodPost, target, token, nil)
		}
		r.Body = io.NopCloser(body)
		r.ContentLength = int64(size)
		r.Header.Set("Content-Type", contentType)
		if key != "" {
			r.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return r
	}
	const seedKey = "agent-parser-error-saved-control"
	seed := rig.Serve(request(t, bytes.NewReader(valid.Bytes()), valid.Len(), validType, seedKey, true))
	if seed.Code != http.StatusCreated || apitest.Replayed(seed) || seed.Header().Get(contracts.IdempotencyKeyHeader) != seedKey {
		t.Fatalf("browser control: status=%d headers=%v body=%s, want a new keyed 201", seed.Code, seed.Header(), seed.Body.String())
	}
	var seedDigest string
	var savedHeaders, savedResponse, savedRecovery []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select request_digest, headers, response, recovery from request_keys where login = $1 and idempotency_key = $2
	`, apitest.BrokerTestPerson, seedKey).Scan(&seedDigest, &savedHeaders, &savedResponse, &savedRecovery); err != nil {
		t.Fatalf("read the browser's saved upload: %v", err)
	}
	if seedDigest == "" || !bytes.Equal(savedResponse, seed.Body.Bytes()) || len(savedRecovery) == 0 {
		t.Fatalf("browser control: digest=%q response=%s recovery=%s, want its original digest, recovery and saved response %s", seedDigest, savedResponse, savedRecovery, seed.Body.String())
	}
	keyRow := func(t *testing.T, key string) string {
		t.Helper()
		var row string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select to_jsonb(k)::text from request_keys k where login = $1 and idempotency_key = $2
		`, apitest.BrokerTestPerson, key).Scan(&row); err != nil {
			t.Fatalf("read key %s: %v", key, err)
		}
		return row
	}
	multipartActor := func(t *testing.T, value string, truncated bool, fields ...[2]string) ([]byte, string) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.SetBoundary("agent-parser-error"); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("actor", value); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("name", "malformed.png"); err != nil {
			t.Fatal(err)
		}
		for _, field := range fields {
			if err := writer.WriteField(field[0], field[1]); err != nil {
				t.Fatal(err)
			}
		}
		part, err := writer.CreateFormFile("file", "malformed.png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(apitest.PngBytes("truncated after the complete actor")); err != nil {
			t.Fatal(err)
		}
		if !truncated {
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return body.Bytes(), writer.FormDataContentType()
	}
	badMultipartActor, badMultipartType := multipartActor(t, `{"kind":`, false)
	truncated, truncatedType := multipartActor(t, actor, true)
	nonactorNUL, nonactorNULType := multipartActor(t, actor, false, [2]string{"metadata", "not\x00storable"})
	nonactorUTF8, nonactorUTF8Type := multipartActor(t, wrongActor, false, [2]string{"metadata", "not\xffstorable"})
	sortedInvalid, sortedInvalidType := multipartActor(t, wrongActor, false,
		[2]string{"z-field", "\x00"}, [2]string{"a-field", "🙂\xff\x00"})
	duplicateInvalid, duplicateInvalidType := multipartActor(t, actor, false,
		[2]string{"metadata", "valid"}, [2]string{"metadata", "🙂\xff"}, [2]string{"metadata", "\x00"})
	truncatedInvalid, truncatedInvalidType := multipartActor(t, wrongActor, true, [2]string{"metadata", "\x00"})
	mediaJSON := []byte(`{"name":"note.md","content":"text","actor":` + actor + `}`)
	wrongMediaJSON := []byte(`{"name":"note.md","content":"text","actor":` + wrongActor + `}`)
	mediaMultipart, _ := multipartActor(t, actor, false)
	wrongMediaMultipart, _ := multipartActor(t, wrongActor, false)
	overTextOwn, overTextType := multipartActor(t, actor, false, [2]string{"metadata", strings.Repeat("x", 12<<20)})
	countBody := func(value string, headers bool) []byte {
		parts := []artifactMultipartEligibilityPart{artifactMultipartEligibilityText("actor", value)}
		if headers {
			part := artifactMultipartEligibilityText("metadata", "")
			part.headers += strings.Repeat("X-Count:\r\n", 10000)
			parts = append(parts, part)
		} else {
			for range 1000 {
				parts = append(parts, artifactMultipartEligibilityText("metadata", ""))
			}
		}
		body, _ := artifactMultipartEligibilityBody(parts...)
		return body
	}
	const countType = "multipart/form-data; boundary=artifact-eligibility"
	for _, input := range []struct {
		name, contentType, code string
		body                    []byte
		message                 string
		query                   string
		status                  int
		noHeldKey               bool
	}{
		{
			name: "trailing-json", contentType: "application/json", code: "INVALID_JSON",
			body: []byte(`{"name":"note.md","content":"text","actor":` + actor + `} {`),
		},
		{
			name: "bad-actor-json", contentType: "application/json", code: "INVALID_JSON",
			body: []byte(`{"name":"note.md","content":"text","actor":"not-an-actor"}`),
		},
		{
			name: "json-actor-nul", contentType: "application/json", code: "NUL_CHARACTER",
			body: []byte(`{"name":"note.md","actor":{"kind":"session","id":"` + apitest.AgentSession + `\u0000"}}`),
		},
		{
			name: "json-typed-field-before-wrong-actor", contentType: "application/json", code: "INVALID_JSON",
			body: []byte(`{"name":42,"actor":` + wrongActor + `}`),
		},
		{
			name: "json-unknown-field-nul", contentType: "application/json", code: "NUL_CHARACTER",
			body: []byte(`{"name":"note.md","actor":` + actor + `,"metadata":"\u0000"}`),
		},
		{name: "bad-multipart-actor-json", contentType: badMultipartType, code: "INVALID_JSON", body: badMultipartActor},
		{name: "truncated-multipart-after-actor", contentType: truncatedType, code: "ARTIFACT_INPUT", body: truncated},
		{name: "multipart-nonactor-nul", contentType: nonactorNULType, code: "NUL_CHARACTER", body: nonactorNUL},
		{name: "multipart-nonactor-invalid-utf8", contentType: nonactorUTF8Type, code: "INVALID_UTF8", body: nonactorUTF8},
		{name: "multipart-invalid-fields-sort-before-wire-order", contentType: sortedInvalidType, code: "INVALID_UTF8", body: sortedInvalid},
		{name: "multipart-first-invalid-duplicate-value", contentType: duplicateInvalidType, code: "INVALID_UTF8", body: duplicateInvalid},
		{name: "multipart-parser-error-before-text-invalidity", contentType: truncatedInvalidType, code: "ARTIFACT_INPUT", body: truncatedInvalid},
		{
			name: "media-json-invalid-parameter-own", contentType: "application/json; charset", code: "ARTIFACT_INPUT",
			body: mediaJSON, message: "invalid artifact input type",
		},
		{
			name: "media-json-invalid-parameter-wrong", contentType: "application/json; charset", code: "ARTIFACT_INPUT",
			body: wrongMediaJSON, message: "invalid artifact input type",
		},
		{
			name: "media-multipart-invalid-parameter-own", contentType: "multipart/form-data; boundary=agent-parser-error; charset", code: "ARTIFACT_INPUT",
			body: mediaMultipart, message: "invalid artifact input type",
		},
		{
			name: "media-multipart-invalid-parameter-wrong", contentType: "multipart/form-data; boundary=agent-parser-error; charset", code: "ARTIFACT_INPUT",
			body: wrongMediaMultipart, message: "invalid artifact input type",
		},
		{
			name: "media-json-conflicting-parameters", contentType: "application/json; charset=utf-8; charset=us-ascii", code: "ARTIFACT_INPUT",
			body: wrongMediaJSON, message: "invalid artifact input type",
		},
		{
			name: "media-type-absent", code: "ARTIFACT_INPUT",
			body: wrongMediaJSON, message: "invalid artifact input type",
		},
		{
			name: "media-type-unsupported", contentType: "text/plain", code: "ARTIFACT_INPUT",
			body: wrongMediaJSON, message: "artifact input must be JSON or multipart",
		},
		{
			name: "media-multipart-invalid-parameter-before-query", contentType: "multipart/form-data; boundary=agent-parser-error; charset", code: "ARTIFACT_INPUT",
			body: wrongMediaMultipart, message: "invalid artifact input type", query: "actor=" + url.QueryEscape(actor) + "&x=;",
		},
		{
			name: "media-multipart-boundary-absent-before-query", contentType: "multipart/form-data", code: "ARTIFACT_INPUT",
			body: wrongMediaMultipart, message: "invalid multipart body: no multipart boundary param in Content-Type", query: "x=;",
		},
		{
			name: "media-multipart-boundary-empty-before-query", contentType: `multipart/form-data; boundary=""`, code: "ARTIFACT_INPUT",
			body: wrongMediaMultipart, message: "invalid multipart body: multipart: boundary is empty", query: "x=;",
		},
		{
			name: "media-json-valid-parameters", contentType: `Application/JSON; charset="utf-8"`, code: "INVALID_JSON",
			body: []byte(`{"name":42,"actor":` + wrongActor + `}`), message: "invalid JSON body",
		},
		{
			name: "media-multipart-extended-boundary", contentType: "multipart/form-data; boundary*=utf-8''agent-parser-error", code: "ARTIFACT_INPUT",
			body: badMultipartActor, message: "invalid multipart body: no multipart boundary param in Content-Type",
		},
		{
			name: "media-multipart-both-boundaries", contentType: `multipart/form-data; x="; boundary=other"; Boundary = "agent-parser-error"; boundary*=utf-8''other`, code: "INVALID_JSON",
			body: badMultipartActor, message: "invalid multipart actor",
		},
		{
			name: "media-multipart-numbered-boundary", contentType: "multipart/form-data; boundary=agent-parser-error; boundary*0=other", code: "INVALID_JSON",
			body: badMultipartActor, message: "invalid multipart actor",
		},
		{
			name: "multipart-text-budget-own", contentType: overTextType, code: "CAP_EXCEEDED",
			body: overTextOwn, status: http.StatusRequestEntityTooLarge, noHeldKey: true,
		},
		{
			name: "multipart-part-count-own", contentType: countType, code: "CAP_EXCEEDED",
			body: countBody(actor, false), status: http.StatusRequestEntityTooLarge,
		},
		{
			name: "multipart-part-count-wrong", contentType: countType, code: "CAP_EXCEEDED",
			body: countBody(wrongActor, false), status: http.StatusRequestEntityTooLarge,
		},
		{
			name: "multipart-header-count-own", contentType: countType, code: "CAP_EXCEEDED",
			body: countBody(actor, true), status: http.StatusRequestEntityTooLarge,
		},
		{
			name: "multipart-header-count-wrong", contentType: countType, code: "CAP_EXCEEDED",
			body: countBody(wrongActor, true), status: http.StatusRequestEntityTooLarge,
		},
	} {
		t.Run(input.name, func(t *testing.T) {
			parserStatus := input.status
			if parserStatus == 0 {
				parserStatus = http.StatusBadRequest
			}
			digestRequest := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(input.body))
			digestRequest.URL.RawQuery = input.query
			digestRequest.Header.Set("Content-Type", input.contentType)
			digestRequest.SetPathValue("session_id", apitest.AgentSession)
			digest := testserver.RequestDigestOf(t, digestRequest, pattern)
			if len(input.body) == 0 || int64(len(input.body)) > core.KeyedBodyMaxForTest || digest == seedDigest {
				t.Fatal("the malformed body must be complete, within the upload limit and different from the saved upload")
			}
			baselineRequest := request(t, bytes.NewReader(input.body), len(input.body), input.contentType, "", false)
			baselineRequest.URL.RawQuery = input.query
			baseline := rig.Serve(baselineRequest)
			baseCode, baseMessage := testserver.RefusalOf(t, baseline)
			if baseline.Code != parserStatus || baseCode != input.code || baseMessage == "" {
				t.Fatalf("unkeyed parser control: status=%d body=%s, want %d %s with an explanation", baseline.Code, baseline.Body.String(), parserStatus, input.code)
			}
			if input.message != "" && baseMessage != input.message {
				t.Fatalf("unkeyed parser refusal=%q, want %q", baseMessage, input.message)
			}
			for _, state := range []struct {
				name               string
				held               bool
				saved              bool
				recovered          bool
				different          bool
				refusedRun         bool
				expireAfterFailure bool
				transition         string
			}{
				{name: "fresh"},
				{name: "stored-parser-failure-refused-run", expireAfterFailure: true},
				{name: "in-flight-different", held: true, different: true},
				{name: "saved-different", held: true, saved: true, different: true},
				{name: "in-flight-matching", held: true},
				{name: "released-while-reading", held: true, transition: "release"},
				{name: "saved-matching", held: true, saved: true},
				{name: "recovered-matching", held: true, recovered: true},
				{name: "settled-success-while-reading", held: true, transition: "settle"},
				{name: "recovered-success-while-reading", held: true, transition: "recover"},
				{name: "saved-matching-refused-run", held: true, saved: true, refusedRun: true},
				{name: "recovered-matching-refused-run", held: true, recovered: true, refusedRun: true},
			} {
				if input.noHeldKey && state.held {
					continue
				}
				t.Run(state.name, func(t *testing.T) {
					key := "agent-parser-" + input.name + "-" + state.name
					var terminalRow string
					var run string
					heldDigest := digest
					if state.refusedRun || state.expireAfterFailure {
						author := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
						if state.expireAfterFailure {
							owner := apitest.BrokerTestPerson
							author = model.Actor{Kind: "session", ID: apitest.AgentSession, Owner: &owner}
						}
						recorded, err := api.ServerRecordGoingRequestForTest(rig.Served, t.Context(), author, "", "Upload a file for this run.")
						if err != nil {
							t.Fatalf("record the refused upload's run: %v", err)
						}
						run = recorded.ID
						if state.expireAfterFailure {
							apitest.RunWindowAhead(t, rig.Database, run)
						} else if tag, err := rig.Database.Pool.Exec(t.Context(), `
							update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid
						`, run); err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("end the upload's run: rows=%d err=%v", tag.RowsAffected(), err)
						}
						heldRequest := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(input.body))
						heldRequest.URL.RawQuery = input.query
						heldRequest.Header.Set("Content-Type", input.contentType)
						heldRequest.Header.Set(contracts.GoingRunHeader, run)
						heldRequest.SetPathValue("session_id", apitest.AgentSession)
						heldDigest = testserver.RequestDigestOf(t, heldRequest, pattern)
					}
					recoverSuccess := func(t *testing.T) {
						t.Helper()
						apitest.LoseAnswer(t, rig.Database, key)
						if tag, err := rig.Database.Pool.Exec(t.Context(), `
							update request_keys set leased_at = null
							where login = $1 and idempotency_key = $2
						`, apitest.BrokerTestPerson, key); err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("leave the saved success for recovery: rows=%d err=%v", tag.RowsAffected(), err)
						}
					}
					settleSuccess := func(t *testing.T) {
						t.Helper()
						recovery := any(string(savedRecovery))
						if state.saved {
							recovery = nil
						}
						if tag, err := rig.Database.Pool.Exec(t.Context(), `
							update request_keys set status = 201, headers = $3::jsonb, response = $4,
								leased_at = null, committed_at = now(), recovery = $5::jsonb
							where login = $1 and idempotency_key = $2
						`, apitest.BrokerTestPerson, key, string(savedHeaders), savedResponse, recovery); err != nil || tag.RowsAffected() != 1 {
							t.Fatalf("keep the browser's saved success: rows=%d err=%v", tag.RowsAffected(), err)
						}
						if state.saved {
							held, found, err := api.ServerReadHeldRequestKeyForTest(rig.Served, t.Context(), apitest.BrokerTestPerson, key)
							if err != nil || !found {
								t.Fatalf("read the stored success without recovery: found=%v err=%v", found, err)
							}
							declaration, _ := core.DeclaredRouteForTest(http.MethodPost + " " + pattern)
							if got := core.HeldRequestKeyStateForTest(held, heldDigest, core.ApiRouteKeyedForTest(api.V1RouteForTest(rig.Served, declaration))); got != core.KeyAnsweredForTest {
								t.Fatalf("stored success without recovery selects %v, want keyAnswered", got)
							}
						}
					}
					if state.held {
						if state.different {
							heldDigest = seedDigest
						}
						apitest.HoldKeyInFlight(t, rig.Database, apitest.BrokerTestPerson, key, target, heldDigest)
						if state.saved || state.recovered {
							settleSuccess(t)
							if state.recovered {
								recoverSuccess(t)
							}
						}
						terminalRow = keyRow(t, key)
					}
					beforeArtifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
					beforeVersions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
					beforeKeys, beforeFiles, beforePuts := apitest.CountRequestKeys(t, rig.Database), memory.Len(), memory.Puts.Load()
					noProductWrite := func(t *testing.T, wantKeys int) {
						t.Helper()
						artifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
						versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
						keys := apitest.CountRequestKeys(t, rig.Database)
						if artifacts != beforeArtifacts || versions != beforeVersions || keys != wantKeys ||
							memory.Len() != beforeFiles || memory.Puts.Load() != beforePuts {
							t.Errorf("parser-key request wrote: artifacts=%d/%d versions=%d/%d keys=%d/%d files=%d/%d puts=%d/%d",
								artifacts, beforeArtifacts, versions, beforeVersions, keys, wantKeys,
								memory.Len(), beforeFiles, memory.Puts.Load(), beforePuts)
						}
					}
					observed := 0
					(*api.ServerRepeatFoundInFlightForTest(rig.Served)) = func() { observed++ }
					t.Cleanup(func() { (*api.ServerRepeatFoundInFlightForTest(rig.Served)) = nil })
					sent := &apitest.AgentUploadRepeatBody{Reader: bytes.NewReader(input.body)}
					sent.AtEOF = func() {
						switch state.transition {
						case "release":
							if tag, err := rig.Database.Pool.Exec(t.Context(), `
								delete from request_keys where login = $1 and idempotency_key = $2
							`, apitest.BrokerTestPerson, key); err != nil || tag.RowsAffected() != 1 {
								t.Fatalf("release the key during the malformed repeat: rows=%d err=%v", tag.RowsAffected(), err)
							}
							terminalRow = ""
						case "settle", "recover":
							settleSuccess(t)
							if state.transition == "recover" {
								recoverSuccess(t)
							}
							terminalRow = keyRow(t, key)
						}
					}
					sentRequest := request(t, sent, len(input.body), input.contentType, key, false)
					sentRequest.URL.RawQuery = input.query
					if run != "" {
						sentRequest.Header.Set(contracts.GoingRunHeader, run)
					}
					response := rig.Serve(sentRequest)
					wantStatus, wantCode, wantKey, wantWait := parserStatus, input.code, "", ""
					wantKeys, wantObserved := beforeKeys, 0
					switch {
					case !state.held:
						wantKey, wantKeys = key, beforeKeys+1
					case state.different:
						wantStatus, wantCode, wantKey = http.StatusUnprocessableEntity, contracts.IdempotencyKeyReused, key
					case !state.saved && !state.recovered && (state.transition == "" || state.transition == "release"):
						wantStatus, wantCode, wantKey, wantWait = http.StatusConflict, contracts.IdempotencyKeyInFlight, key, "1"
					}
					if state.held && !state.saved && !state.recovered {
						wantObserved = 1
					}
					if state.transition == "release" {
						wantKeys--
					}
					code, message := testserver.RefusalOf(t, response)
					if response.Code != wantStatus || code != wantCode || message == "" {
						t.Errorf("malformed upload: status=%d headers=%v body=%s, want %d %s with an explanation",
							response.Code, response.Header(), response.Body.String(), wantStatus, wantCode)
					}
					if wantStatus == parserStatus && message != baseMessage {
						t.Errorf("parser refusal=%q, want the unkeyed parser refusal %q", message, baseMessage)
					}
					if echo, replay := response.Header().Get(contracts.IdempotencyKeyHeader), response.Header().Get(contracts.IdempotencyReplayedHeader); echo != wantKey || replay != "" {
						t.Errorf("malformed upload: key=%q replay=%q, want key=%q without replay", echo, replay, wantKey)
					}
					if wait := response.Header().Get("Retry-After"); wait != wantWait || bytes.Equal(response.Body.Bytes(), savedResponse) {
						t.Errorf("malformed upload: Retry-After=%q body=%s, want Retry-After=%q and no saved success", wait, response.Body.String(), wantWait)
					}
					if sent.ReadField != int64(len(input.body)) || !sent.Ended || observed != wantObserved {
						t.Errorf("malformed upload read %d/%d bytes, EOF=%v in-flight observations=%d, want the complete body and %d observations",
							sent.ReadField, len(input.body), sent.Ended, observed, wantObserved)
					}
					noProductWrite(t, wantKeys)
					if !state.held {
						var storedDigest string
						var status int
						var storedResponse []byte
						var unleased, committed, recoverable bool
						if err := rig.Database.Pool.QueryRow(t.Context(), `
							select request_digest, status, response, leased_at is null,
								committed_at is not null, recovery is not null
							from request_keys where login = $1 and idempotency_key = $2
						`, apitest.BrokerTestPerson, key).Scan(&storedDigest, &status, &storedResponse, &unleased, &committed, &recoverable); err != nil {
							t.Fatalf("read the first request's stored parser failure: %v", err)
						}
						if storedDigest != heldDigest || status != parserStatus || !bytes.Equal(storedResponse, response.Body.Bytes()) ||
							!unleased || committed || recoverable {
							t.Fatalf("stored parser failure: digest=%q status=%d response=%s unleased=%v committed=%v recoverable=%v, want original digest %q and the exact uncommitted %d %s",
								storedDigest, status, storedResponse, unleased, committed, recoverable, heldDigest, parserStatus, response.Body.String())
						}
						terminalRow = keyRow(t, key)
						if state.expireAfterFailure {
							if tag, err := rig.Database.Pool.Exec(t.Context(), `
								update going_requests set ends_at = now() - interval '1 second' where id = $1::uuid
							`, run); err != nil || tag.RowsAffected() != 1 {
								t.Fatalf("end the stored parser failure's run: rows=%d err=%v", tag.RowsAffected(), err)
							}
							controlRequest := request(t, bytes.NewReader(input.body), len(input.body), input.contentType, "", false)
							controlRequest.URL.RawQuery = input.query
							controlRequest.Header.Set(contracts.GoingRunHeader, run)
							control := rig.Serve(controlRequest)
							if code, _ := testserver.RefusalOf(t, control); control.Code != http.StatusNotFound || code != apicode.GoingRequestNotFound.V1Name() {
								t.Fatalf("expired run without its saved parser key: status=%d body=%s, want 404 %s",
									control.Code, control.Body.String(), apicode.GoingRequestNotFound.V1Name())
							}
						}
						resent := &apitest.AgentUploadRepeatBody{Reader: bytes.NewReader(input.body)}
						repeatRequest := request(t, resent, len(input.body), input.contentType, key, false)
						repeatRequest.URL.RawQuery = input.query
						if run != "" {
							repeatRequest.Header.Set(contracts.GoingRunHeader, run)
						}
						repeat := rig.Serve(repeatRequest)
						if repeat.Code != parserStatus || !bytes.Equal(repeat.Body.Bytes(), response.Body.Bytes()) ||
							repeat.Header().Get(contracts.IdempotencyKeyHeader) != key ||
							repeat.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || repeat.Header().Get("Retry-After") != "" {
							t.Errorf("identical parser retry: status=%d headers=%v body=%s, want the exact echoed, replayed %d %s",
								repeat.Code, repeat.Header(), repeat.Body.String(), parserStatus, response.Body.String())
						}
						if resent.ReadField != int64(len(input.body)) || !resent.Ended {
							t.Errorf("identical parser retry read %d/%d bytes, EOF=%v, want the complete body", resent.ReadField, len(input.body), resent.Ended)
						}
						noProductWrite(t, wantKeys)
						if after := keyRow(t, key); after != terminalRow {
							t.Errorf("the parser replay changed its saved key:\nbefore %s\nafter %s", terminalRow, after)
						}
						correctedBody := &apitest.AgentUploadRepeatBody{Reader: bytes.NewReader(valid.Bytes())}
						correctedRequest := request(t, correctedBody, valid.Len(), validType, key, false)
						correctedRequest.URL.RawQuery = input.query
						if run != "" {
							correctedRequest.Header.Set(contracts.GoingRunHeader, run)
						}
						corrected := rig.Serve(correctedRequest)
						correctedCode, correctedMessage := testserver.RefusalOf(t, corrected)
						if corrected.Code != http.StatusUnprocessableEntity || correctedCode != contracts.IdempotencyKeyReused || correctedMessage == "" ||
							corrected.Header().Get(contracts.IdempotencyKeyHeader) != key ||
							corrected.Header().Get(contracts.IdempotencyReplayedHeader) != "" || corrected.Header().Get("Retry-After") != "" {
							t.Errorf("corrected parser retry: status=%d headers=%v body=%s, want echoed 422 KEY_REUSED without replay",
								corrected.Code, corrected.Header(), corrected.Body.String())
						}
						if correctedBody.ReadField != int64(valid.Len()) || !correctedBody.Ended {
							t.Errorf("corrected parser retry read %d/%d bytes, EOF=%v, want the complete body", correctedBody.ReadField, valid.Len(), correctedBody.Ended)
						}
						noProductWrite(t, wantKeys)
						if input.name == "multipart-text-budget-own" && state.expireAfterFailure {
							surface := httptest.NewServer(rig.Handler)
							testcleanup.Add(t, surface.Close)
							for _, send := range []struct {
								name     string
								body     []byte
								bodyType string
								key      string
								status   int
								replay   string
								code     string
							}{
								{name: "expired-without-key", body: input.body, bodyType: input.contentType, status: http.StatusNotFound, code: apicode.GoingRequestNotFound.V1Name()},
								{name: "expired-identical-413-replay", body: input.body, bodyType: input.contentType, key: key, status: parserStatus, replay: "?1", code: input.code},
								{name: "expired-different-digest-422", body: valid.Bytes(), bodyType: validType, key: key, status: http.StatusUnprocessableEntity, code: contracts.IdempotencyKeyReused},
							} {
								signed := request(t, bytes.NewReader(send.body), len(send.body), send.bodyType, send.key, false)
								outbound, err := http.NewRequestWithContext(t.Context(), http.MethodPost, surface.URL+target, bytes.NewReader(send.body))
								if err != nil {
									t.Fatal(err)
								}
								outbound.Header = signed.Header.Clone()
								outbound.Header.Set(contracts.GoingRunHeader, run)
								got, err := surface.Client().Do(outbound)
								if err != nil {
									t.Fatalf("HTTP %s: %v", send.name, err)
								}
								body, err := io.ReadAll(got.Body)
								_ = got.Body.Close()
								if err != nil {
									t.Fatalf("HTTP %s response: %v", send.name, err)
								}
								recorded := httptest.NewRecorder()
								recorded.Code, recorded.Body = got.StatusCode, bytes.NewBuffer(body)
								code, _ := testserver.RefusalOf(t, recorded)
								if got.StatusCode != send.status || code != send.code ||
									got.Header.Get(contracts.IdempotencyKeyHeader) != send.key ||
									got.Header.Get(contracts.IdempotencyReplayedHeader) != send.replay || got.Header.Get("Retry-After") != "" {
									t.Errorf("HTTP %s: status=%d headers=%v body=%s, want %d %s key=%q replay=%q",
										send.name, got.StatusCode, got.Header, body, send.status, send.code, send.key, send.replay)
								}
								if send.replay != "" && !bytes.Equal(body, response.Body.Bytes()) {
									t.Errorf("HTTP parser replay body=%s, want stored bytes %s", body, response.Body.Bytes())
								}
								noProductWrite(t, wantKeys)
							}
						}
					}
					if terminalRow != "" {
						if after := keyRow(t, key); after != terminalRow {
							t.Errorf("malformed upload changed its terminal key:\nbefore %s\nafter %s", terminalRow, after)
						}
					} else if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where login = $1 and idempotency_key = $2`, apitest.BrokerTestPerson, key); rows != 0 {
						t.Errorf("the released key has %d rows, want none and no new execution", rows)
					}
				})
			}
		})
	}
	t.Run("multipart-parser-spool-5xx-releases", func(t *testing.T) {
		large, largeType, err := apitest.MultipartUpload(map[string]string{
			"name": "spool-release.png", "actor": actor,
		}, "spool-release.png", "image/png", apitest.PngBytes(strings.Repeat("z", (1<<20)+1)))
		if err != nil {
			t.Fatal(err)
		}
		if int64(large.Len()) <= requestkit.KeyedBodyInMemoryForTest || int64(large.Len()) > core.KeyedBodyMaxForTest {
			t.Fatalf("spool fixture has %d bytes, want a body between %d and %d", large.Len(), requestkit.KeyedBodyInMemoryForTest, core.KeyedBodyMaxForTest)
		}
		const key = "agent-parser-spool-5xx-releases"
		beforeArtifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
		beforeVersions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
		beforeKeys, beforeFiles, beforePuts := apitest.CountRequestKeys(t, rig.Database), memory.Len(), memory.Puts.Load()
		spool := t.TempDir()
		blockedSpool := filepath.Join(spool, "not-a-directory")
		if err := os.WriteFile(blockedSpool, []byte("block spool"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TMPDIR", spool)
		sent := &apitest.AgentUploadRepeatBody{
			Reader: bytes.NewReader(large.Bytes()),
			AtEOF:  func() { t.Setenv("TMPDIR", blockedSpool) },
		}
		failed := rig.Serve(request(t, sent, large.Len(), largeType, key, false))
		t.Setenv("TMPDIR", spool)
		if code, message := testserver.RefusalOf(t, failed); failed.Code != http.StatusInternalServerError || code != "INTERNAL" || message == "" {
			t.Fatalf("blocked spool upload: status=%d headers=%v body=%s, want 500 INTERNAL", failed.Code, failed.Header(), failed.Body.String())
		}
		if sent.ReadField != int64(large.Len()) || !sent.Ended {
			t.Fatalf("blocked multipart parser read %d/%d bytes, EOF=%v, want raw keyed spooling to finish before TMPDIR fails",
				sent.ReadField, large.Len(), sent.Ended)
		}
		if echo, replay := failed.Header().Get(contracts.IdempotencyKeyHeader), failed.Header().Get(contracts.IdempotencyReplayedHeader); echo != key || replay != "" {
			t.Errorf("blocked spool upload: key=%q replay=%q, want echoed key %q without replay", echo, replay, key)
		}
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where login = $1 and idempotency_key = $2`, apitest.BrokerTestPerson, key); rows != 0 {
			t.Errorf("blocked spool upload left %d request-key rows, want none", rows)
		}
		artifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
		versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
		if artifacts != beforeArtifacts || versions != beforeVersions || apitest.CountRequestKeys(t, rig.Database) != beforeKeys ||
			memory.Len() != beforeFiles || memory.Puts.Load() != beforePuts {
			t.Errorf("blocked spool upload wrote: artifacts=%d/%d versions=%d/%d keys=%d/%d files=%d/%d puts=%d/%d",
				artifacts, beforeArtifacts, versions, beforeVersions, apitest.CountRequestKeys(t, rig.Database), beforeKeys,
				memory.Len(), beforeFiles, memory.Puts.Load(), beforePuts)
		}
		retry := rig.Serve(request(t, bytes.NewReader(large.Bytes()), large.Len(), largeType, key, false))
		if retry.Code != http.StatusCreated || apitest.Replayed(retry) || retry.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Fatalf("retry after 5xx spool failure: status=%d headers=%v body=%s, want a new keyed 201", retry.Code, retry.Header(), retry.Body.String())
		}
	})
	t.Run("wrong-actor-403-before-key-claim", func(t *testing.T) {
		const otherSession = "01a1058e-f14f-7684-87eb-3dc885955552"
		wrongBody, wrongType := multipartActor(t, `{"kind":"session","id":"`+otherSession+`"}`, false)
		const freshKey = "agent-parser-wrong-actor-fresh"
		beforeArtifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
		beforeVersions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
		beforeKeys, beforeFiles, beforePuts := apitest.CountRequestKeys(t, rig.Database), memory.Len(), memory.Puts.Load()
		fresh := rig.Serve(request(t, bytes.NewReader(wrongBody), len(wrongBody), wrongType, freshKey, false))
		if code, _ := testserver.RefusalOf(t, fresh); fresh.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" ||
			fresh.Header().Get(contracts.IdempotencyKeyHeader) != "" || fresh.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
			t.Errorf("wrong actor on fresh key: status=%d headers=%v body=%s, want unechoed 403 ACTOR_SESSION_MISMATCH",
				fresh.Code, fresh.Header(), fresh.Body.String())
		}
		const heldKey = "agent-parser-wrong-actor-held"
		apitest.HoldKeyInFlight(t, rig.Database, apitest.BrokerTestPerson, heldKey, target, seedDigest)
		beforeHeld := keyRow(t, heldKey)
		held := rig.Serve(request(t, bytes.NewReader(wrongBody), len(wrongBody), wrongType, heldKey, false))
		if code, _ := testserver.RefusalOf(t, held); held.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" ||
			held.Header().Get(contracts.IdempotencyKeyHeader) != "" || held.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
			t.Errorf("wrong actor on held key: status=%d headers=%v body=%s, want unechoed 403 ACTOR_SESSION_MISMATCH",
				held.Code, held.Header(), held.Body.String())
		}
		if after := keyRow(t, heldKey); after != beforeHeld {
			t.Errorf("wrong actor changed held key:\nbefore %s\nafter %s", beforeHeld, after)
		}
		artifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, apitest.AgentSession)
		versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
		if artifacts != beforeArtifacts || versions != beforeVersions || apitest.CountRequestKeys(t, rig.Database) != beforeKeys+1 ||
			memory.Len() != beforeFiles || memory.Puts.Load() != beforePuts {
			t.Errorf("wrong-actor requests wrote: artifacts=%d/%d versions=%d/%d keys=%d/%d files=%d/%d puts=%d/%d",
				artifacts, beforeArtifacts, versions, beforeVersions, apitest.CountRequestKeys(t, rig.Database), beforeKeys+1,
				memory.Len(), beforeFiles, memory.Puts.Load(), beforePuts)
		}
	})
}

// The repeat of an agent's upload reads its body for the actor, so it takes room as a first upload does.
func TestTheLargeRepeatOfAnAgentsUploadTakesRoom(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	caller := testserver.NewBrokerCaller(t)
	const token = "agent-upload-large-repeat"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = apitest.AgentSession
	rig.Broker.Says(token, answer)
	target := "/api/v1/agents/" + apitest.AgentSession + "/artifacts"
	key := uuid.NewString()
	apitest.HoldKeyInFlight(t, rig.Database, apitest.BrokerTestPerson, key, target, "the digest of another upload")
	body := `{"name":"notes.md","content":"` + strings.Repeat("a", 2*core.LargeBodyBytes) + `"}`
	send := func(t *testing.T, contentType, body string, ending func(io.Reader) io.Reader) *httptest.ResponseRecorder {
		t.Helper()
		r := caller.Presenting(t, http.MethodPost, target, token, nil)
		r.Body, r.ContentLength = io.NopCloser(ending(strings.NewReader(body))), int64(len(body))
		r.Header.Set("Content-Type", contentType)
		r.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(r)
	}
	repeat := func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		return send(t, "application/json", body, func(sent io.Reader) io.Reader { return sent })
	}
	if judged := repeat(t); judged.Code != http.StatusUnprocessableEntity || apitest.RefusalCode(judged.Body.Bytes()) != contracts.IdempotencyKeyReused {
		t.Fatalf("with room: answered %d %s, want 422 %s", judged.Code, judged.Body.String(), contracts.IdempotencyKeyReused)
	}
	bodies := api.ServerLargeBodiesForTest(rig.Served)
	bodies.Wait = time.Millisecond
	form, formType, err := apitest.MultipartUpload(map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", bytes.Repeat([]byte("a"), 2*core.LargeBodyBytes))
	if err != nil {
		t.Fatal(err)
	}
	for contentType, sent := range map[string]string{"application/json": body, formType: form.String()} {
		cut := send(t, contentType, sent, func(sent io.Reader) io.Reader {
			return iotest.DataErrReader(io.MultiReader(sent, iotest.ErrReader(io.ErrUnexpectedEOF)))
		})
		leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
		if err != nil {
			t.Errorf("a repeat of %s whose body ended in an error still has room after its answer %d %s: %v", contentType, cut.Code, cut.Body.String(), err)
			continue
		}
		leave()
	}
	leave, err := bodies.Enter(t.Context(), core.LargeBodyRoom)
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	if refused := repeat(t); refused.Code != http.StatusServiceUnavailable || apitest.RefusalCode(refused.Body.Bytes()) != "REQUEST_BODIES_BUSY" {
		t.Errorf("with no room: answered %d %s, want 503 REQUEST_BODIES_BUSY", refused.Code, refused.Body.String())
	}
}
