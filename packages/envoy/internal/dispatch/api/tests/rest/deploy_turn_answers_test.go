//go:build testhooks

package rest_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestADeployThatWaitedIsJudgedByWhatItFindsThen(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	deploy := func(name, commit string, ago time.Duration) turnRequest {
		body := apitest.DeployBody("widgets", commit)
		body["deployed_at"] = now.Add(-ago)
		return turnRequest{name: name, method: http.MethodPost, target: "/api/v2/deploys", body: body}
	}
	for _, test := range []struct {
		name    string
		change  turnRequest
		status  int
		refused string
		commits string
		told    int
	}{
		{
			name: "a newer deploy of its program", change: deploy("the newer deploy", apitest.AfterMergeC2, time.Minute),
			status: http.StatusConflict, refused: "DEPLOY_NOT_NEWEST", commits: apitest.AfterMergeC2, told: 1,
		},
		{
			name: "the same deploy", change: deploy("the same deploy", apitest.AfterMergeC1, time.Hour),
			status: http.StatusOK, commits: apitest.AfterMergeC1, told: 1,
		},
		{
			name: "its project's change to another repository", change: turnRequest{
				name: "the change of the project's repository", method: http.MethodPatch, target: "/api/v2/projects/TEST",
				body: map[string]any{"default_repository": "acme/gadgets"},
			},
			status: http.StatusCreated, commits: apitest.AfterMergeC1, told: 0,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			process, other := newTurnProcess(t, database, "turn-one", turnPoolSize), newTurnProcess(t, database, "turn-two", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			if _, err := database.Pool.Exec(testwait.Context(t), `update projects set default_repo = 'acme/widgets' where key = 'TEST'`); err != nil {
				t.Fatalf("give the project its repository: %v", err)
			}
			release := recordHold(t, process.store, store.ProjectOwner("TEST"))
			waited := process.send(t, deploy("the deploy that waits", apitest.AfterMergeC1, time.Hour))
			if place := process.awaitPlaces(t, "the deploy to answer or to wait", waited); place.InMemory != 1 {
				t.Fatalf("the deploy is not in memory while its project is busy: %s", place)
			}
			change := other.send(t, test.change)
			if place := other.awaitPlaces(t, change.name+" to answer or to wait", change); place.AtLock != 1 {
				t.Fatalf("%s does not stand in Postgres's line while the project is busy: %s", change.name, place)
			}
			release()
			requireTurnsSucceed(t, change)
			testwait.Receive(t, "the deploy to answer", waited.done)
			if test.refused != "" {
				apitest.RequireRefused(t, waited.response, test.status, test.refused)
			} else if waited.response.Code != test.status {
				t.Errorf("the deploy that waited: %s, want %d", waited.answer(), test.status)
			}
			var commits string
			var told int
			if err := database.Pool.QueryRow(testwait.ReadingContext(t), `
				select (select string_agg(commit_sha, ' ' order by id) from deploys),
				       (select count(*) from events where project_key = 'TEST' and type = $1)
			`, model.DeployWrittenEventType).Scan(&commits, &told); err != nil {
				t.Fatalf("read the deploys and their events: %v", err)
			}
			if commits != test.commits || told != test.told {
				t.Errorf("the deploys of %s are stored and the project has %d events of them, want %s and %d", commits, told, test.commits, test.told)
			}
		})
	}
}
