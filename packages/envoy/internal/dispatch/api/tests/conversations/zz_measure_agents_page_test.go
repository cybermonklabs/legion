//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestMeasureTheAgentsPage(t *testing.T) {
	for _, agents := range []int{961, 22890} {
		t.Run(fmt.Sprint(agents), func(t *testing.T) {
			sessions := make([]map[string]any, agents)
			for index := range sessions {
				sessions[index] = map[string]any{"session_id": fmt.Sprintf("ses-%040d", index+1), "title": "An agent", "machine_id": "example-listener", "last_seen": 1000 + index,
					"roles": []string{}, "capabilities": []string{}}
			}
			listed, err := json.Marshal(sessions)
			if err != nil {
				t.Fatal(err)
			}
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(listed) }))
			testcleanup.Add(t, listener.Close)
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			testserver.SeedMember(t, rig.Database, rig.Deps, "outsider@example.com", "full", "")
			rig.MakePrivate(t)
			for _, statement := range []string{
				`set session_replication_role = replica`,
				`insert into projects(key,name,default_assignee,owner,visibility) select 'P'||g,'P'||g,'a@x','a@x','public' from generate_series(1,30) g`,
				`insert into agent_sessions(id,project_key,target_project_keys) select 'ses-'||lpad(g::text,40,'0'), case when g%100=7 then '` + apitest.PrivateTestProject + `' else 'P'||(1+g%30) end, array[case when g%100=7 then '` + apitest.PrivateTestProject + `' else 'P'||(1+g%30) end] from generate_series(1,91560) g`,
				`insert into session_projects(session_id,project_key) select id, project_key from agent_sessions union select 'ses-'||lpad(g::text,40,'0'),'P'||(1+(g*7)%30) from generate_series(1,91560) g where g%3=0`,
				`insert into session_reached_projects(session_id,project_key) select 'ses-'||lpad(g::text,40,'0'),'P'||(1+(g*11)%30) from generate_series(1,91560) g where g%2=0`,
				`insert into session_owners(session_id,login) select id,'p'||(length(id)%50)||'@x' from agent_sessions`,
				`insert into session_projects_filled default values on conflict do nothing`,
			} {
				conn, err := rig.Database.Pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(t.Context(), `set session_replication_role = replica`); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
				if _, err := conn.Exec(t.Context(), `reset session_replication_role`); err != nil {
					t.Fatal(err)
				}
				conn.Release()
			}
			apitest.SeedExec(t, rig.Database, "analyze", `analyze`)
			own := apitest.LiveNamedToken(rig.Caller.Jkt)
			own.Session, own.Projects = "ses-alone", []string{apitest.PrivateTestProject}
			rig.Broker.Says("token-alone", own)
			apitest.WantStatus(t, "warm the listener's answer", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/agents/states?id=x", nil, apitest.BrokerTestPerson), http.StatusOK)
			for _, reader := range []struct {
				name string
				get  func(path string) *httptest.ResponseRecorder
			}{
				{"a full member outside, who shares", func(path string) *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "outsider@example.com")
				}},
				{"an agent that names the private project, alone", func(path string) *httptest.ResponseRecorder {
					return rig.Send(t, "token-alone", http.MethodGet, path, nil)
				}},
			} {
				for _, limit := range []int{50, 200} {
					path := fmt.Sprintf("/api/v2/agents?limit=%d", limit)
					var took []time.Duration
					var first time.Duration
					until := time.Now().Add(10 * time.Second)
					for index := 0; time.Now().Before(until); index++ {
						began := time.Now()
						apitest.WantStatus(t, reader.name, reader.get(path), http.StatusOK)
						if index == 0 {
							first = time.Since(began)
						} else {
							took = append(took, time.Since(began))
						}
						time.Sleep(20 * time.Millisecond)
					}
					var firsts []string
					for _, each := range took[:min(len(took), 12)] {
						firsts = append(firsts, each.Round(time.Millisecond).String())
					}
					t.Logf("MEASURE %d agents, limit %d, %s: in order after the first: %v", agents, limit, reader.name, firsts)
					slices.Sort(took)
					t.Logf("MEASURE %d agents, limit %d, %s: first %s, then %d requests: p50 %s p95 %s max %s", agents, limit, reader.name,
						first.Round(time.Millisecond), len(took), took[len(took)/2].Round(time.Millisecond), took[len(took)*95/100].Round(time.Millisecond), took[len(took)-1].Round(time.Millisecond))
				}
			}
		})
	}
}
