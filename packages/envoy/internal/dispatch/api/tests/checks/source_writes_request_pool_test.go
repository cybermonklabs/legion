//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const writtenSource = "acme/written-notes"

type sourceWrite struct {
	method, suffix string
	body           any
	// asks is RequireNoStatement for a route that only calls the importer, which has a pool of its own.
	asks func(testserver.RowSecurityState, *testing.T, string, func())
}

func (write sourceWrite) syncs() bool { return write.method == http.MethodPost }

func sourceWrites(version string) []sourceWrite {
	role, none := testserver.RowSecurityState.RequireRole, testserver.RowSecurityState.RequireNoStatement
	architecture, spec := "/architecture-sources/"+writtenSource, "/spec-sources/"+writtenSource
	branch := map[string]any{"branch": "main"}
	syncs := []sourceWrite{
		{http.MethodPost, architecture + "/sync", nil, none},
		{http.MethodPost, "/architecture-sources/sync", nil, none},
		{http.MethodPost, "/architecture-source/sync", nil, none},
	}
	if version == "v2" {
		syncs = []sourceWrite{
			{http.MethodPost, "/architecture-syncs", map[string]any{"repos": []string{writtenSource}}, role},
			{http.MethodPost, "/architecture-syncs", nil, none},
		}
	}
	return slices.Concat([]sourceWrite{{http.MethodPut, architecture, branch, role}}, syncs, []sourceWrite{
		{http.MethodPut, architecture, branch, role},
		{http.MethodPut, spec, branch, role},
		{http.MethodPut, spec, branch, role},
		{http.MethodDelete, spec, nil, role},
		{http.MethodDelete, architecture, nil, role},
	})
}

var writtenEventIDs = regexp.MustCompile(`"event_ids":\[[^\]]*\]`)

func maskedSourceWrite(answer string) string {
	answer = apitest.KeywordTime.ReplaceAllString(apitest.KeywordUUID.ReplaceAllString(answer, "<id>"), "<time>")
	return writtenEventIDs.ReplaceAllString(answer, `"event_ids":[]`)
}

func withoutRecipients(t *testing.T, answer string) string {
	t.Helper()
	var fields map[string]any
	if json.Unmarshal([]byte(answer), &fields) != nil {
		return answer
	}
	delete(fields, "write_recipients")
	return apitest.AsJSON(t, fields)
}

func storeWrittenSourcesCheckMap(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		with version as (
			insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps, entries, workflows)
			values ($1, $2, 'blob-' || gen_random_uuid(), null, '{}', '{}', '{}')
			returning id
		)
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq)
		select $1, id, $2, nextval('ci_check_map_read_seq') from version
		on conflict (repo) do update set map_id = excluded.map_id, commit_sha = excluded.commit_sha, read_seq = excluded.read_seq
	`, writtenSource, apitest.ShaOne); err != nil {
		t.Fatalf("store the check map of %s: %v", writtenSource, err)
	}
}

// TestSourceWritesAnswerTheSameInEachStateOfRowSecurity adds, imports, saves again and removes an architecture source and a
// spec source of a public project and of a private one, beside a request pool: with row security off, with it off and a member
// limited, and with it on. A full member gets the same answers and stores the same events in all three, and a repeat with the
// same Idempotency-Key gets the kept answer and stores nothing. A limited member of the public project imports as a full
// member does and changes no setting. A caller who may not see a project gets what a project that doesn't exist answers, and
// stores nothing. The stored check maps are hidden from the role of requests all the while, and a save that repeats the
// imported head keeps its import: the server judges that as the owner. At the end the sources are hidden from that role, and
// no write finds one.
func TestSourceWritesAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, inPrivate, inPublic = "erin@example.com", "carol@example.com", "dave@example.com"
		missing                       = "NOSUCH"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	serving := testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake(writtenSource))
	serving.Register = testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest)
	rig := testserver.NewPrivateProjectRig(t, serving)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	storetest.HideFromRequests(t, rig.Database, "ci_check_map_heads", "true")

	sendKeyed := func(version, project, login, key string, write sourceWrite) *httptest.ResponseRecorder {
		t.Helper()
		answer := apitest.KeyedRequest(t, rig.Handler, write.method, "/api/"+version+"/projects/"+project+write.suffix, write.body, login, key)
		testserver.AwaitBackgroundWrites(t, rig.Served)
		return answer
	}
	send := func(version, project, login string, write sourceWrite) *httptest.ResponseRecorder {
		t.Helper()
		return sendKeyed(version, project, login, "", write)
	}
	var last int64
	stored := func() string {
		t.Helper()
		rows, err := rig.Database.Pool.Query(t.Context(), `select id, type || ' of ' || project_key || ' by ' || actor || ': ' || payload from events
			where id > $1 and type = any($2) order by id`, last, []string{model.ArchitectureSourceUpdated.Type(), model.SpecSourceUpdated.Type()})
		if err != nil {
			t.Fatalf("read the events of the writes: %v", err)
		}
		var events []string
		var event string
		if _, err := pgx.ForEachRow(rows, []any{&last, &event}, func() error {
			events = append(events, maskedSourceWrite(event))
			return nil
		}); err != nil {
			t.Fatalf("read the events of the writes: %v", err)
		}
		return strings.Join(events, "\n")
	}

	type writer struct{ login, project string }
	writers := []writer{
		{apitest.BrokerTestPerson, apitest.BrokerTestProject}, {apitest.BrokerTestPerson, apitest.PrivateTestProject}, {outsider, apitest.BrokerTestProject},
	}
	first := map[string]string{}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, inPrivate, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, inPublic, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, version := range []string{"v1", "v2"} {
			writes := sourceWrites(version)
			for _, writer := range writers {
				for at, write := range writes {
					what := fmt.Sprintf("%s sends %s /api/%s of %s%s (%d)", writer.login, write.method, version, writer.project, write.suffix, at)
					repeated := at > 0 && write.method == http.MethodPut && write.suffix == writes[0].suffix
					if repeated {
						storeWrittenSourcesCheckMap(t, rig.Database)
					}
					var key string
					if version == "v2" || write.syncs() {
						key = uuid.NewString()
					}
					var answer *httptest.ResponseRecorder
					write.asks(state, t, what, func() { answer = sendKeyed(version, writer.project, writer.login, key, write) })
					want := http.StatusOK
					if write.method == http.MethodDelete {
						want = http.StatusNoContent
					}
					apitest.RequireTaken(t, what+" while "+state.Name, answer, want)
					if repeated && !strings.Contains(answer.Body.String(), `"last_commit":"`+apitest.ShaOne+`"`) {
						t.Errorf("%s while %s: %s, want the import of %s kept", what, state.Name, answer.Body, apitest.ShaOne)
					}
					got := maskedSourceWrite(answer.Body.String()) + "\n" + stored()
					if before, known := first[what]; !known {
						first[what] = got
					} else if got != before {
						t.Errorf("%s while %s:\n%s\nwant\n%s", what, state.Name, got, before)
					}
					if key != "" {
						apitest.RequireAnswerAgain(t, "the repeat of "+what+" while "+state.Name, answer, sendKeyed(version, writer.project, writer.login, key, write))
						if again := stored(); again != "" {
							t.Errorf("the repeat of %s while %s stores %s", what, state.Name, again)
						}
					}
					if !state.Policies || writer != writers[0] || at == len(writes)-1 {
						continue
					}
					limited := send(version, writer.project, inPublic, write)
					if !write.syncs() {
						apitest.RequireRefused(t, limited, http.StatusForbidden, apicode.RestrictedMember.Name())
					} else if got, want := withoutRecipients(t, maskedSourceWrite(limited.Body.String())), withoutRecipients(t, maskedSourceWrite(answer.Body.String())); limited.Code != answer.Code || got != want {
						t.Errorf("a limited member of the project, as %s, while %s: %d %s, want %d %s", what, state.Name, limited.Code, got, answer.Code, want)
					}
				}
			}
			for _, write := range writes {
				for _, blind := range []writer{{outsider, apitest.PrivateTestProject}, {inPrivate, apitest.BrokerTestProject}} {
					if blind.login == inPrivate && !state.Policies {
						continue
					}
					gone, answer := send(version, missing, blind.login, write), send(version, blind.project, blind.login, write)
					if got := strings.ReplaceAll(answer.Body.String(), blind.project, missing); answer.Code != gone.Code || got != gone.Body.String() || answer.Code < http.StatusBadRequest {
						t.Errorf("%s sends %s %s of %s while %s: %d %s, want what a project that doesn't exist answers, %d %s",
							blind.login, write.method, write.suffix, blind.project, state.Name, answer.Code, answer.Body, gone.Code, gone.Body)
					}
				}
			}
			if left := stored(); left != "" {
				t.Errorf("the refused writes while %s store %s", state.Name, left)
			}
		}
	})

	for _, write := range sourceWrites("v1") {
		if write.method == http.MethodPut {
			apitest.RequireTaken(t, "add "+write.suffix, send("v1", apitest.BrokerTestProject, apitest.BrokerTestPerson, write), http.StatusOK)
		}
	}
	for _, table := range []string{"architecture_sources", "spec_sources"} {
		storetest.HideFromRequests(t, rig.Database, table, `project_key = '`+apitest.BrokerTestProject+`'`)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, write := range sourceWrites(version) {
			if named, _ := write.body.(map[string]any); write.method == http.MethodDelete || write.syncs() && named != nil {
				apitest.RequireRefused(t, send(version, apitest.BrokerTestProject, apitest.BrokerTestPerson, write), http.StatusNotFound, apicode.SourceNotFound.Name())
			}
		}
	}
}
