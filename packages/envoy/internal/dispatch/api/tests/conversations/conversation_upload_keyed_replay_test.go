//go:build testhooks

package conversations_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestConversationUploadRechecksSessionBeforeReadingAKeyedReplay(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			memory := filestest.NewMemory()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: memory})
			storetest.CompleteSessionHistory(t, rig.Database)
			startConversationFileKeyFill(t, rig.Database)
			testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "restricted", "")
			testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "full", "")
			const session, missing = "keyed-upload-own-session", "keyed-upload-missing-session"
			apitest.SeedExec(t, rig.Database, "the limited member's visible upload session",
				`insert into agent_sessions (id, person) values ($1, 'bob')`, session)
			rig.MakePrivate(t)
			send := func(target, person, key string, malformed bool) (*httptest.ResponseRecorder, int64) {
				t.Helper()
				body, contentType, err := apitest.MultipartUpload(map[string]string{"name": person + ".txt"},
					person+".txt", "text/plain", []byte(person+"'s kept upload."))
				if err != nil {
					t.Fatal(err)
				}
				var reader io.Reader = body
				if malformed {
					reader = strings.NewReader("{")
					contentType = "application/json"
				}
				counted := &apitest.CountingBody{Reader: reader}
				request := httptest.NewRequest(http.MethodPost, "/api/"+version+"/agents/"+target+"/artifacts", counted)
				request.Header.Set("Content-Type", contentType)
				request.Header.Set("X-Dispatch-User", person)
				request.Header.Set("Idempotency-Key", key)
				request.Header.Set("Expect", "100-continue")
				response := rig.Serve(request)
				return response, counted.ReadField.Load()
			}
			first := map[string]*httptest.ResponseRecorder{}
			for _, person := range []string{"bob", "carol"} {
				key := "session-upload-replay-" + person
				created, read := send(session, person, key, false)
				apitest.RequireTaken(t, "keep "+person+"'s visible session upload", created, http.StatusCreated)
				if read == 0 {
					t.Fatal("the admitted upload read no body")
				}
				first[person] = created
				repeated, _ := send(session, person, key, false)
				if repeated.Code != http.StatusCreated || !apitest.Replayed(repeated) || !bytes.Equal(repeated.Body.Bytes(), created.Body.Bytes()) {
					t.Fatalf("%s's visible replay = %d %s, headers=%v; original=%s",
						person, repeated.Code, repeated.Body, repeated.Header(), created.Body)
				}
			}
			apitest.SeedExec(t, rig.Database, "the upload session no longer has a sole person",
				`update agent_sessions set person = null where id = $1`, session)
			for _, malformed := range []bool{false, true} {
				missingResponse, missingRead := send(missing, "bob", "missing-upload-replay", malformed)
				if missingResponse.Code != http.StatusNotFound || apitest.ResponseCode(t, missingResponse) != "NOT_FOUND" || missingRead != 0 {
					t.Fatalf("missing upload malformed=%t = %d %s, read=%d; want 404 NOT_FOUND before reading",
						malformed, missingResponse.Code, missingResponse.Body, missingRead)
				}
				for _, key := range []string{"session-upload-replay-bob", "unclaimed-hidden-upload"} {
					hidden, read := send(session, "bob", key, malformed)
					if hidden.Code != missingResponse.Code || hidden.Body.String() != missingResponse.Body.String() || apitest.Replayed(hidden) || read != 0 {
						t.Errorf("hidden upload malformed=%t key=%s = %d %s, headers=%v, read=%d; missing=%d %s",
							malformed, key, hidden.Code, hidden.Body, hidden.Header(), read, missingResponse.Code, missingResponse.Body)
					}
				}
			}
			fullReplay, _ := send(session, "carol", "session-upload-replay-carol", false)
			if fullReplay.Code != http.StatusCreated || !apitest.Replayed(fullReplay) || !bytes.Equal(fullReplay.Body.Bytes(), first["carol"].Body.Bytes()) {
				t.Errorf("full member's replay changed after the session lost its sole person: %d %s, headers=%v; original=%s",
					fullReplay.Code, fullReplay.Body, fullReplay.Header(), first["carol"].Body)
			}
			if keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = 'unclaimed-hidden-upload'`); keys != 0 {
				t.Errorf("refused uploads claimed %d new keys", keys)
			}
			if artifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, session); artifacts != 2 {
				t.Errorf("retries left %d artifacts, want 2", artifacts)
			}
			if versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.session_id = $1`, session); versions != 2 {
				t.Errorf("retries left %d artifact versions, want 2", versions)
			}
			if objects := memory.Len(); objects != 2 {
				t.Errorf("retries left %d file objects, want 2", objects)
			}
		})
	}
}
