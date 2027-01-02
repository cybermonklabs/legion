//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

// TestADispatchRegistrationTakesOnlyASessionOfItsOwnPersonOrProject holds Dispatch's registration
// of a session's assignment to the persons that session_owners ties the session to
// (core.WorkloadSessionTiedElsewhere): a person's account registers a session no person proved or
// one its own person proved, and is refused one another person proved; a project's account, whose
// sessions act for no person, is refused a session any person proved.
func TestADispatchRegistrationTakesOnlyASessionOfItsOwnPersonOrProject(t *testing.T) {
	t.Parallel()
	const (
		owner  = "system:serviceaccount:watch:watch"
		issuer = "https://actors.example"
	)
	database := storetest.Open(t)
	values := map[string]string{
		"ISSUERS": "actors=" + issuer + "=https://dispatch.example=/actor.example/space=/actor.example/uid",
		"ACCOUNTS": "oidc:actors:team-a=" + workloadsession.PersonPrefix + apitest.BrokerTestPerson + "=" + owner +
			" oidc:actors:team-b=" + workloadsession.ProjectPrefix + apitest.BrokerTestProject + "=" + owner,
	}
	config, err := workloadsession.LoadConfig(func(name string) string { return values[name] }, workloadsession.Settings{
		Issuers: "ISSUERS", Accounts: "ACCOUNTS", Owner: workloadsession.KubernetesOwner, OwnerForm: workloadsession.KubernetesOwnerForm,
	})
	if err != nil {
		t.Fatalf("read the workload settings: %v", err)
	}
	assignments := &workloadsession.Store{DB: database.Pool, Table: "session_assignments"}
	routes := &workloadsession.Routes{Config: config, Store: assignments,
		Caller:        func(http.ResponseWriter, *http.Request) (string, bool) { return owner, true },
		TiedElsewhere: core.WorkloadSessionTiedElsewhere(database.Pool)}
	for _, row := range []struct {
		name, session, account, tiedTo string
		status                         int
		code                           string
	}{
		{"a person's account and a session no person proved", "ses_tie_none_person", "team-a", "", http.StatusOK, ""},
		{"a person's account and a session its person proved", "ses_tie_own_person", "team-a", apitest.BrokerTestPerson, http.StatusOK, ""},
		{"a person's account and a session another person proved", "ses_tie_other_person", "team-a", "bob", http.StatusConflict, "SESSION_OF_ANOTHER_OWNER"},
		{"a project's account and a session no person proved", "ses_tie_none_project", "team-b", "", http.StatusOK, ""},
		{"a project's account and a session a person proved", "ses_tie_person_project", "team-b", apitest.BrokerTestPerson, http.StatusConflict, "SESSION_OF_ANOTHER_OWNER"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.tiedTo != "" {
				apitest.SeedExec(t, database, "the session's tie to the person who proved it",
					`insert into session_owners (session_id, login) values ($1, $2)`, row.session, row.tiedTo)
			}
			principal := workloadsession.PersonPrefix + apitest.BrokerTestPerson
			if row.account == "team-b" {
				principal = workloadsession.ProjectPrefix + apitest.BrokerTestProject
			}
			raw, err := json.Marshal(map[string]any{"session": row.session, "principal": principal, "runtime": workloadsession.RuntimeActor,
				"issuer": issuer, "account": row.account, "workload_uid": "actor-1", "thumbprint": strings.Repeat("A", 43), "generation": 1})
			if err != nil {
				t.Fatal(err)
			}
			recorder := httptest.NewRecorder()
			routes.Register(recorder, httptest.NewRequest(http.MethodPost, "/api/session-assignments", bytes.NewReader(raw)))
			var answer struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(recorder.Body.Bytes(), &answer)
			if recorder.Code != row.status || answer.Code != row.code {
				t.Fatalf("the registration = %d %s; want %d %q", recorder.Code, recorder.Body.String(), row.status, row.code)
			}
			_, found, err := assignments.Read(t.Context(), assignments.DB, row.session, false)
			if err != nil {
				t.Fatalf("read the session's assignment: %v", err)
			}
			if found != (row.status == http.StatusOK) {
				t.Fatalf("the session's assignment is stored: %v; want %v", found, row.status == http.StatusOK)
			}
		})
	}
}
