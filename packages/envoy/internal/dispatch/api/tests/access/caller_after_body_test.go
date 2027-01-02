//go:build testhooks

package access_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// halfSentBody gives the first half of a body, and runs meanwhile before it gives the rest.
func halfSentBody(t *testing.T, r *http.Request, meanwhile func()) {
	t.Helper()
	whole, err := io.ReadAll(r.Body)
	if err != nil || len(whole) < 2 {
		t.Fatalf("read the %d bytes of the body to send: %v", len(whole), err)
	}
	half := len(whole) / 2
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(whole[:half]), readerFunc(func([]byte) (int, error) {
		meanwhile()
		return 0, io.EOF
	}), bytes.NewReader(whole[half:])))
}

type readerFunc func([]byte) (int, error)

func (read readerFunc) Read(p []byte) (int, error) { return read(p) }

// A write whose body takes long to arrive is refused as the same request is when it is sent after the change of its caller's
// access, and stores nothing. Without a change it goes through.
func TestAWriteWhoseBodyTakesLongReadsItsCallerAgain(t *testing.T) {
	t.Parallel()
	const project, stays, loses, becomes = "LATE", "stays@d.example", "loses@d.example", "becomes@d.example"
	for _, secured := range []bool{false, true} {
		for _, version := range []string{"v1", "v2"} {
			for _, keyed := range []bool{false, true} {
				name := version
				if keyed {
					name += " with an Idempotency-Key"
				}
				if secured {
					name += " under row security"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
					if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "Late"}, "alice"); created.Code != http.StatusCreated {
						t.Fatalf("create the project: %d %s", created.Code, created.Body)
					}
					issue := apitest.CreateIssue(t, handler, map[string]any{"project": project, "title": "The issue written to"}, "alice")
					testserver.SeedMember(t, database, deps, stays, "restricted", project)
					testserver.SeedMember(t, database, deps, loses, "restricted", project)
					testserver.SeedMember(t, database, deps, becomes, "full", "")
					if secured {
						storetest.TurnRowSecurityOn(t, database)
					}
					*api.ServerAgeOfCallerReadForTest(served) = func(time.Duration) time.Duration { return time.Minute }

					send := func(t *testing.T, login, text, key string, meanwhile func()) *httptest.ResponseRecorder {
						t.Helper()
						r := apitest.NewDispatchRequest(t, http.MethodPost, "/api/"+version+"/issues/"+issue.Key+"/comments", map[string]any{"body": text}, login)
						if keyed {
							r.Header.Set(contracts.IdempotencyKeyHeader, key)
						}
						if meanwhile != nil {
							halfSentBody(t, r, meanwhile)
						}
						answer := httptest.NewRecorder()
						handler.ServeHTTP(answer, r)
						return answer
					}
					stored := func(text string) int64 {
						return apitest.CountRows(t, database, `select count(*) from comments where body = $1`, text)
					}

					if answer := send(t, stays, "Nothing changed.", "3f0a7f0e-1111-4000-8000-000000000001", func() {}); answer.Code != http.StatusCreated || stored("Nothing changed.") != 1 {
						t.Errorf("a write whose caller kept the project: %d %s, with %d rows, want 201 and one", answer.Code, answer.Body, stored("Nothing changed."))
					}
					for _, row := range []struct {
						what, login, key string
						change           func()
					}{
						{"a limited member who loses the project", loses, "3f0a7f0e-1111-4000-8000-000000000002", func() {
							apitest.AccessWrite(t, database, "take the project from "+loses, func(tx pgx.Tx) error {
								_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, project, access.PrincipalPerson, loses, model.Actor{Kind: "user", ID: "alice"})
								return err
							})
						}},
						{"a full member who becomes limited", becomes, "3f0a7f0e-1111-4000-8000-000000000003", func() {
							testserver.SeedMember(t, database, deps, becomes, "restricted", "")
						}},
					} {
						text := "Sent by " + row.what + "."
						late := send(t, row.login, text, row.key, row.change)
						now := send(t, row.login, text, row.key+"-now", nil)
						if late.Code < http.StatusBadRequest || late.Code != now.Code || late.Body.String() != now.Body.String() {
							t.Errorf("%s: the late write answers %d %s, and the same one sent now %d %s", row.what, late.Code, late.Body, now.Code, now.Body)
						}
						if rows := stored(text); rows != 0 {
							t.Errorf("%s: %d comments are stored, want none", row.what, rows)
						}
					}
				})
			}
		}
	}
}
