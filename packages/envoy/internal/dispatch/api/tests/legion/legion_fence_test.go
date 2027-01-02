//go:build testhooks

package legion_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheLegionEpochHeaderParses holds ParseLegionEpoch to the header's grammar, one row each, on a
// write of the FENCEA daemon: each request is read off the wire by net/http (http.ReadRequest), so
// a value is what net/http's own trim of a field line leaves. FENCEA/1, FENCEA/2 with a space
// before and after it, and FENCEA/9223372036854775807 take; no field line is a write that names no
// epoch; and every other row's value, two field lines, and another project's epoch on a FENCEA
// session each give 400 EPOCH_INPUT.
func TestTheLegionEpochHeaderParses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		lines   []string
		epoch   int64
		named   bool
		refused bool
	}{
		{name: "FENCEA/1", lines: []string{"FENCEA/1"}, epoch: 1, named: true},
		{name: "FENCEA/2 with a space before and after it", lines: []string{"  FENCEA/2 "}, epoch: 2, named: true},
		{name: "the largest epoch int64 holds", lines: []string{"FENCEA/9223372036854775807"}, epoch: 9223372036854775807, named: true},
		{name: "no field line", lines: nil},
		{name: "an empty value", lines: []string{""}, refused: true},
		{name: "epoch 0", lines: []string{"FENCEA/0"}, refused: true},
		{name: "a negative epoch", lines: []string{"FENCEA/-1"}, refused: true},
		{name: "a sign", lines: []string{"FENCEA/+1"}, refused: true},
		{name: "a leading zero", lines: []string{"FENCEA/01"}, refused: true},
		{name: "an epoch that is no number", lines: []string{"FENCEA/x"}, refused: true},
		{name: "no slash", lines: []string{"FENCEA2"}, refused: true},
		{name: "a second slash", lines: []string{"FENCEA/1/2"}, refused: true},
		{name: "an inner space", lines: []string{"FENCEA /1"}, refused: true},
		{name: "a lower-case project", lines: []string{"fencea/1"}, refused: true},
		{name: "a project of one character", lines: []string{"F/1"}, refused: true},
		{name: "a project over ten characters", lines: []string{"FENCEABCDEFG/1"}, refused: true},
		{name: "an epoch past int64", lines: []string{"FENCEA/9223372036854775808"}, refused: true},
		{name: "two field lines", lines: []string{"FENCEA/1", "FENCEA/2"}, refused: true},
		{name: "a comma list", lines: []string{"FENCEA/1, FENCEA/2"}, refused: true},
		{name: "another project's epoch", lines: []string{"FENCEB/2"}, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var wire strings.Builder
			wire.WriteString("PATCH /api/v1/issues/FENCEA-1 HTTP/1.1\r\nHost: dispatch.example\r\n")
			for _, line := range row.lines {
				wire.WriteString("Legion-Epoch:" + line + "\r\n")
			}
			wire.WriteString("\r\n")
			request, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire.String())))
			if err != nil {
				t.Fatalf("read the request off the wire: %v", err)
			}
			epoch, named, err := requestkit.ParseLegionEpochForTest(request.Header, fenceTestProject)
			if row.refused {
				var refusal *apicode.Refused
				if !errors.As(err, &refusal) || refusal.Code != apicode.EpochInput {
					t.Fatalf("%q answered epoch %d, named %v, error %v, want 400 EPOCH_INPUT", row.lines, epoch, named, err)
				}
				return
			}
			if err != nil || epoch != row.epoch || named != row.named {
				t.Fatalf("%q answered epoch %d, named %v, error %v, want epoch %d, named %v", row.lines, epoch, named, err, row.epoch, row.named)
			}
		})
	}
}

const (
	fenceOtherProject   = "FENCEB"
	fencePrivateProject = "FENCEP"
)

var fenceOutcomes = []string{requestkit.RaiseOutcomeRaisedForTest, requestkit.RaiseOutcomeUnchangedForTest, requestkit.RaiseOutcomeBusyForTest, requestkit.RaiseOutcomeNotCheckedForTest, core.RaiseOutcomeRefusedForTest, core.RaiseOutcomeInputForTest}

const earlierBuildAdmit = `
	with registered as (
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
			legion_state_intake)
		values ($1, 'c0', 'build-c0', '{}', 0, 0, '', false, 1, 1)
		on conflict (instance) do update set heartbeat_at = now()
		returning instance
	), keywords as (
		insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
		select instance, 1 from registered
		on conflict (instance) do nothing
	)
	insert into server_process_excerpts_owed_by_document (instance)
	select instance from registered
	on conflict (instance) do nothing`

type fenceBarrier struct{ armed atomic.Pointer[fenceHold] }

type fenceHold struct {
	reached chan struct{}
	release <-chan struct{}
}

func (b *fenceBarrier) pass() {
	if hold := b.armed.Swap(nil); hold != nil {
		close(hold.reached)
		<-hold.release
	}
}

func (b *fenceBarrier) arm(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	released, release := apitest.HeldUntilReleased(t)
	hold := &fenceHold{reached: make(chan struct{}), release: released}
	b.armed.Store(hold)
	return hold.reached, release
}

type fenceRig struct {
	*testserver.BrokerTokenRig
	caller             *testserver.BrokerCaller
	registry           *metrics.Registry
	check, step, raise *fenceBarrier
	issues             map[string]string
	beatPIDs           chan uint32
}

func newFenceRig(t *testing.T) *fenceRig {
	t.Helper()
	return newFenceRigOn(t, testserver.TestServerOptions{})
}

func newFenceRigOn(t *testing.T, serving testserver.TestServerOptions) *fenceRig {
	t.Helper()
	rig := &fenceRig{
		caller: testserver.NewBrokerCaller(t), registry: metrics.New(),
		check: &fenceBarrier{}, step: &fenceBarrier{}, raise: &fenceBarrier{}, issues: map[string]string{},
	}
	serving.Metrics = rig.registry
	serving.AfterFenceCheck, serving.AfterFenceGate, serving.AfterRaiseGate = rig.check.pass, rig.step.pass, rig.raise.pass
	rig.BrokerTokenRig = testserver.NewBrokerTokenRigOn(t, serving)
	for _, project := range []string{fenceTestProject, fenceOtherProject} {
		rig.createProject(t, project)
		rig.issues[project] = apitest.CreatedIssue(t, "file an issue of "+project, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The work of " + project, "force": true,
		})).Key
		rig.Broker.Says(fenceDaemonTokenOf(project), testserver.LiveDaemonTokenOf(rig.caller.Jkt, project))
	}
	return rig
}

func fenceDaemonTokenOf(project string) string { return "the-daemon-token-of-" + project }

func (rig *fenceRig) createProject(t *testing.T, project string) {
	t.Helper()
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
}

func (rig *fenceRig) makePrivate(t *testing.T, project string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, project+" made private",
		`update projects set owner = $2, visibility = 'private' where key = $1`, project, apitest.BrokerTestPerson)
}

func (rig *fenceRig) raiseRequest(t *testing.T, project, token string, epoch any, key string) *http.Request {
	t.Helper()
	return rig.raiseAt(t, "/api/v2/projects/"+project+"/legion/fence", token, epoch, key)
}

func (rig *fenceRig) raiseAt(t *testing.T, path, token string, epoch any, key string) *http.Request {
	t.Helper()
	request := rig.caller.Presenting(t, http.MethodPut, path, token, map[string]any{"epoch": epoch})
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func (rig *fenceRig) raiseBy(t *testing.T, project string, epoch int64) *http.Request {
	t.Helper()
	return rig.raiseRequest(t, project, fenceDaemonTokenOf(project), epoch, "")
}

func personRaise(t *testing.T, project string, epoch int64, login string) *http.Request {
	t.Helper()
	return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPut, "/api/v2/projects/"+project+"/legion/fence",
		map[string]any{"epoch": epoch}, "", ""), login)
}

func (rig *fenceRig) publishRequest(t *testing.T, project string, epoch int64, session, key string) *http.Request {
	t.Helper()
	path := "/api/v2/issues/" + rig.issues[project] + "/role-holder-set"
	request := rig.caller.Presenting(t, http.MethodPut, path, fenceDaemonTokenOf(project), map[string]any{
		"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: session}},
	})
	request.Header.Set(contracts.LegionEpochHeader, project+"/"+strconv.FormatInt(epoch, 10))
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

func (rig *fenceRig) sent(request *http.Request) <-chan *httptest.ResponseRecorder {
	return sentThrough(rig.Handler, request)
}

func sentThrough(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

type fenceBackend interface {
	pid(t *testing.T, database *store.Store) uint32
}

type backendPID uint32

func (b backendPID) pid(*testing.T, *store.Store) uint32 { return uint32(b) }

type serverIdentity string

func (s serverIdentity) pid(t *testing.T, database *store.Store) uint32 {
	t.Helper()
	var pid uint32
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select pid from pg_stat_activity
			where datname = current_database() and right(application_name, 36) = $1
			order by backend_start desc limit 1), 0)`, string(s)).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

func (rig *fenceRig) oneConnectionServer(t *testing.T) (http.Handler, serverIdentity) {
	t.Helper()
	return rig.oneConnectionServerOn(t, rig.Deps)
}

func (rig *fenceRig) oneConnectionServerOn(t *testing.T, callDeps core.Deps) (http.Handler, serverIdentity) {
	t.Helper()
	config, identity := callDeps.Store.Pool.Config(), uuid.New()
	names := config.ConnConfig.RuntimeParams
	names["application_name"] = store.SessionName(names["application_name"], identity)
	callStore, _ := apitest.OneConnectionStoreOn(t, config)
	callDeps.Store, callDeps.Metrics = callStore, nil
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), callDeps)
	served.ServerFenceState = rig.Served.ServerFenceState
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	return mux, serverIdentity(identity.String())
}

func (rig *fenceRig) fence(t *testing.T, project string) legion.Fence {
	t.Helper()
	fence, err := legion.ReadFence(context.Background(), rig.Database.Pool, project)
	if err != nil {
		t.Fatalf("read %s's fence: %v", project, err)
	}
	return fence
}

func (rig *fenceRig) tester(t *testing.T, project string) string {
	t.Helper()
	var session string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select coalesce((select session from issue_role_session_holders where issue_key = $1 and role = 'tester'), '')
	`, rig.issues[project]).Scan(&session); err != nil {
		t.Fatalf("read the tester of %s: %v", rig.issues[project], err)
	}
	return session
}

func (rig *fenceRig) keyRows(t *testing.T, key string) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key)
}

func (rig *fenceRig) earlierFenceBuilds(t *testing.T) int {
	t.Helper()
	var rows int
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select count(*) from server_processes s
		where not exists (select from server_process_fence_protocols f where f.instance = s.instance and f.fence_protocol = $1)`,
		processes.FenceProtocol).Scan(&rows); err != nil {
		t.Fatalf("count the server processes that registered no fence protocol: %v", err)
	}
	return rows
}

func (rig *fenceRig) checkingRegistration(t *testing.T, clk *clocktest.Fake, admission *fenceBarrier) *processes.Registration {
	t.Helper()
	instance := processes.Instance{
		Commit: "c1", DashboardBuild: "build-c1", SigningKeys: []string{"k0"}, Clock: clk,
		HeartbeatTimeout: apitest.PastTheRun,
	}
	if beatPIDs := rig.beatPIDs; beatPIDs != nil {
		instance.AfterBeatBegin = func(pid uint32) { beatPIDs <- pid }
	}
	if admission != nil {
		instance.AfterFenceRow = admission.pass
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, '', $2)
		on conflict do nothing`, instance.DashboardBuild, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish the dashboard build %s: %v", instance.DashboardBuild, err)
	}
	registration, err := processes.Register(context.Background(), rig.Database.Pool, instance, nil)
	if err != nil {
		t.Fatalf("register a process of this build: %v, want it admitted", err)
	}
	testcleanup.Add(t, func() { _ = registration.Deregister(context.Background()) })
	return registration
}

func fenceTick(t *testing.T, clk *clocktest.Fake, what string) time.Time {
	t.Helper()
	tick := clk.AwaitArmed(t, what+": the heartbeat's next tick", 1)[0]
	clk.Set(tick)
	return tick
}

func beatEnded(clk *clocktest.Fake, at time.Time) bool {
	return slices.ContainsFunc(clk.Armed(), func(deadline time.Time) bool { return deadline.After(at) })
}

func awaitBeatEnded(t *testing.T, clk *clocktest.Fake, at time.Time, registration *processes.Registration, what string) {
	t.Helper()
	clk.AwaitArmedWhere(t, what+": the beat to end and arm the heartbeat's next tick", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(deadline time.Time) bool { return deadline.After(at) })
	})
	select {
	case refusal := <-registration.Lost():
		t.Fatalf("%s: the heartbeat refused to count the process as live again: %v", what, refusal)
	default:
	}
}

func (rig *fenceRig) requireCheckingProcess(t *testing.T, instance, what string) {
	t.Helper()
	ctx := context.Background()
	var marked bool
	if err := rig.Database.Pool.QueryRow(ctx,
		`select exists (select from server_process_fence_protocols where instance = $1 and fence_protocol = $2)`,
		instance, processes.FenceProtocol).Scan(&marked); err != nil {
		t.Fatalf("%s: read process %s's fence row: %v", what, instance, err)
	}
	if !marked {
		t.Fatalf("%s: process %s has no row in server_process_fence_protocols at %d", what, instance, processes.FenceProtocol)
	}
	live, err := processes.Live(ctx, rig.Database.Pool)
	if err != nil {
		t.Fatalf("%s: read the live processes: %v", what, err)
	}
	if !slices.ContainsFunc(live, func(p processes.Process) bool { return p.ID == instance }) {
		t.Fatalf("%s: process %s is not live: its re-admission failed (the heartbeat's log says why)", what, instance)
	}
}

func (rig *fenceRig) raiseCounts(t *testing.T) map[string]int64 {
	t.Helper()
	return fenceSamples(t, rig.registry, requestkit.LegionFenceRaisesMetricForTest)
}

func (rig *fenceRig) requireRaisesCounted(t *testing.T, before, moved map[string]int64) {
	t.Helper()
	after := rig.raiseCounts(t)
	for outcome := range after {
		if !slices.Contains(fenceOutcomes, outcome) {
			t.Errorf("%s counts an outcome %q, which is none of %v", requestkit.LegionFenceRaisesMetricForTest, outcome, fenceOutcomes)
		}
	}
	for _, outcome := range fenceOutcomes {
		if got := after[outcome] - before[outcome]; got != moved[outcome] {
			t.Errorf("%s{outcome=%q} moved by %d, want %d", requestkit.LegionFenceRaisesMetricForTest, outcome, got, moved[outcome])
		}
	}
}

func requireFenceAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, project string, epoch int64) requestkit.LegionFenceAnswerForTest {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200 with %s's fence at epoch %d", what, response.Code, response.Body.String(), project, epoch)
	}
	answer := apitest.DecodeBody[requestkit.LegionFenceAnswerForTest](t, response)
	if answer.Project != project || answer.Epoch != epoch {
		t.Fatalf("%s answered %s, want %s's fence at epoch %d", what, response.Body.String(), project, epoch)
	}
	return answer
}

func requireSameFence(t *testing.T, what string, answer requestkit.LegionFenceAnswerForTest, fence legion.Fence) {
	t.Helper()
	sameTime := (answer.RaisedAt == nil) == (fence.RaisedAt == nil) && (answer.RaisedAt == nil || answer.RaisedAt.Equal(*fence.RaisedAt))
	sameBy := (answer.RaisedBy == nil) == (fence.RaisedBy == nil) && (answer.RaisedBy == nil || *answer.RaisedBy == *fence.RaisedBy)
	if answer.Project != fence.Project || answer.Epoch != fence.Epoch || !sameTime || !sameBy {
		t.Fatalf("%s: the fence is %+v, want %s", what, answer, describeFence(fence))
	}
}

func describeFence(fence legion.Fence) string {
	at, by := "null", "null"
	if fence.RaisedAt != nil {
		at = fence.RaisedAt.Format(time.RFC3339Nano)
	}
	if fence.RaisedBy != nil {
		by = *fence.RaisedBy
	}
	return fmt.Sprintf("%s at epoch %d, raised at %s by %s", fence.Project, fence.Epoch, at, by)
}

func requireFenceRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, retryAfter string) string {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != status || refusal.Code != code {
		t.Fatalf("%s answered %d %s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	if got := response.Header().Get("Retry-After"); got != retryAfter {
		t.Fatalf("%s answered Retry-After %q, want %q", what, got, retryAfter)
	}
	return refusal.Error
}

func awaitFenceLockWait[T any](t *testing.T, database *store.Store, waiter fenceBackend, namespace int32, what string, answered <-chan T) {
	t.Helper()
	testwait.Until(t, what+" to wait for the fence's lock (the backends that block it last read)", func() (string, bool) {
		pid := waiter.pid(t, database)
		select {
		case answer := <-answered:
			t.Fatalf("%s answered %v and never waited for the fence's lock (backend %d)", what, describeAnswer(answer), pid)
		default:
		}
		var behind bool
		var blockers []int32
		if err := database.Pool.QueryRow(context.Background(), `
			with blocking as (select pg_blocking_pids($1) as pids)
			select exists (
				select from pg_locks held
				where held.pid = any(blocking.pids) and held.granted and held.locktype = 'advisory'
					and held.database = (select oid from pg_database where datname = current_database())
					and held.classid = $2::integer::oid and held.objsubid = 2
			), blocking.pids
			from blocking`, pid, namespace).Scan(&behind, &blockers); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("backend %d blocked by backends %v", pid, blockers), behind
	})
}

func describeAnswer(answer any) string {
	if response, ok := answer.(*httptest.ResponseRecorder); ok {
		return fmt.Sprintf("%d %s", response.Code, response.Body.String())
	}
	return fmt.Sprint(answer)
}

func requireSQLState(t *testing.T, what string, err error, state string) string {
	t.Helper()
	read := store.ReadSQLState(err)
	if !read.Is(state) {
		t.Fatalf("%s: %v, want SQLSTATE %s", what, err, state)
	}
	return read.PgError().Message
}

// TestOnlyTheProjectsDaemonRaisesItsFence: with FENCEA's fence at 2, raised by its
// daemon under a key, each of these callers is refused 403 FENCE_WRITER and the fence stays as it
// was: a person at a browser, the session of FENCEB's daemon, and FENCEA's daemon's session on a
// token that holds no legion-status. The daemon's own login (requestKeyLogin: its token's person)
// on a credential that does not prove its session, a browser and a token of another session,
// sending the key of the daemon's raise, is refused 403 FENCE_WRITER too, not answered that raise's
// 200, which the daemon's own repeat of the key is answered. A caller an outer layer refuses gets
// that layer's code and counts no raise: FENCEB's daemon at a private project it does not name 403
// PROJECT_SCOPE, and a read-only token 403 READ_ONLY_TOKEN. FENCEA's daemon on a credential that
// holds person beside legion-status, which no token of the broker's gives (BrokerTokenActor), is
// refused 403 FENCE_WRITER.
func TestOnlyTheProjectsDaemonRaisesItsFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const raiseKey = "the-daemons-raise-to-2"
	first := requireFenceAnswer(t, "the daemon's raise to 2",
		rig.Serve(rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, raiseKey)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	requireSameFence(t, "the daemon's raise to 2", first, stood)

	const unscopedToken, otherSessionToken, readOnly = "a-daemon-token-without-legion-status", "a-token-of-another-session", "a-read-only-token"
	unscoped := testserver.LiveDaemonTokenOf(rig.caller.Jkt, fenceTestProject)
	unscoped.Scope = "dispatch.write"
	rig.Broker.Says(unscopedToken, unscoped)
	otherSession := apitest.LiveNamedToken(rig.caller.Jkt)
	otherSession.Projects = []string{fenceTestProject}
	rig.Broker.Says(otherSessionToken, otherSession)
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.caller.Jkt))
	rig.createProject(t, fencePrivateProject)
	rig.makePrivate(t, fencePrivateProject)

	before := rig.raiseCounts(t)
	refused := int64(0)
	for _, caller := range []struct {
		name    string
		request *http.Request
	}{
		{"a person at a browser", personRaise(t, fenceTestProject, 3, apitest.BrokerTestPerson)},
		{"the session of FENCEB's daemon", rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceOtherProject), 3, "")},
		{"FENCEA's daemon's session on a token without legion-status", rig.raiseRequest(t, fenceTestProject, unscopedToken, 3, "")},
	} {
		requireFenceRefusal(t, caller.name, rig.Serve(caller.request), http.StatusForbidden, apicode.FenceWriter.Name(), "")
		refused++
	}

	response := rig.serveDaemonHoldingPerson(t, fenceRaiseRoute,
		rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 3, ""))
	requireFenceRefusal(t, "FENCEA's daemon on a credential that holds person", response, http.StatusForbidden, apicode.FenceWriter.Name(), "")
	refused++

	keyed := personRaise(t, fenceTestProject, 2, apitest.BrokerTestPerson)
	keyed.Header.Set(contracts.IdempotencyKeyHeader, raiseKey)
	for _, caller := range []struct {
		name    string
		request *http.Request
	}{
		{"the daemon's person at a browser", keyed},
		{"a token of the daemon's person and another session", rig.raiseRequest(t, fenceTestProject, otherSessionToken, 2, raiseKey)},
	} {
		response := rig.Serve(caller.request)
		requireFenceRefusal(t, caller.name+", under the key of the daemon's raise", response, http.StatusForbidden, apicode.FenceWriter.Name(), "")
		if apitest.Replayed(response) {
			t.Errorf("%s was answered a replay under the key of the daemon's raise: %s", caller.name, response.Body.String())
		}
		refused++
	}
	repeat := rig.Serve(rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, raiseKey))
	requireSameFence(t, "the daemon's repeat of its raise", requireFenceAnswer(t, "the daemon's repeat of its raise", repeat, fenceTestProject, 2), stood)
	if !apitest.Replayed(repeat) {
		t.Errorf("the daemon's repeat of its raise under %s was not answered as a replay", raiseKey)
	}

	for _, outer := range []struct {
		name, code string
		request    *http.Request
	}{
		{"FENCEB's daemon raising a private project it does not name", apicode.ProjectScope.Name(),
			rig.raiseRequest(t, fencePrivateProject, fenceDaemonTokenOf(fenceOtherProject), 1, "")},
		{"a read-only token", contracts.DispatchReadOnlyToken, rig.raiseRequest(t, fenceTestProject, readOnly, 3, "")},
	} {
		response := rig.Serve(outer.request)
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code; response.Code != http.StatusForbidden || code != outer.code {
			t.Errorf("%s answered %d %s, want its outer layer's 403 %s", outer.name, response.Code, response.Body.String(), outer.code)
		}
	}
	requireSameFence(t, "FENCEA's fence after the refused raises", requestkit.AnswerLegionFenceForTest(rig.fence(t, fenceTestProject)), stood)
	if private := rig.fence(t, fencePrivateProject); private.Epoch != 0 {
		t.Errorf("the refused raise of %s left its fence %s, want 0", fencePrivateProject, describeFence(private))
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"refused": refused})
}

// An outer layer's refusal comes first on every write: the early part of the role-holder writes'
// caller rule refuses a credential that holds person, a daemon's session among them, 403
// ROLE_HOLDER_FORBIDDEN below the fence and at it, before the fence's check counts the write, and
// no role holder is stored.
func TestAnEarlyCallerRefusalComesBeforeTheFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the daemon's raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	issue := rig.issues[fenceTestProject]
	before := rig.checkCounts(t)
	for _, epoch := range []int64{1, 2} {
		response := rig.serveDaemonHoldingPerson(t, "PUT /api/v2/issues/{key}/role-holder-set",
			rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set", epoch, map[string]any{
				"holders": []map[string]any{{"role": "tester", "session": "s1"}}, "actor": apitest.DaemonSessionOf(fenceTestProject),
			}))
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden || code != apicode.RoleHolderForbidden.Name() {
			t.Errorf("at epoch %d under fence 2: %d %s, want 403 %s", epoch, response.Code, response.Body.String(), apicode.RoleHolderForbidden.Name())
		}
	}
	if stored := apitest.CountRows(t, rig.Database, `select count(*) from issue_role_session_holders where issue_key = $1`, issue); stored != 0 {
		t.Errorf("the refused writes stored %d role holders of %s, want none", stored, issue)
	}
	if after := rig.checkCounts(t); !maps.Equal(before, after) {
		t.Errorf("the fence's checks moved from %v to %v, want none counted for a write the caller rule refuses first", before, after)
	}
}

func (rig *fenceRig) serveDaemonHoldingPerson(t *testing.T, name string, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	routes := api.ServerRoutesForTest(rig.Served)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == name })
	if at < 0 {
		t.Fatalf("the server mounts no %s", name)
	}
	project, layers := fenceTestProject, api.WithAPIVersionForTest(routes[at].Version, api.ServerRouteLayersForTest(rig.Served, routes[at]))
	caller := core.ResolvedCallerForTest{Actor: model.Actor{Kind: "session", ID: fenceTestDaemon, Proven: true, Project: &project,
		Credential: &model.Credential{Session: fenceTestDaemon, Scopes: []string{model.ScopeLegionStatus, model.ScopePerson}}}}
	mux := http.NewServeMux()
	mux.HandleFunc(name, func(w http.ResponseWriter, r *http.Request) {
		layers(w, r.WithContext(context.WithValue(r.Context(), core.ResolvedCallerKeyForTest{}, caller)))
	})
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return response
}

// TestARaiseInputIsAWholeNumber: an epoch of 0, -1, 1.5 or "x" is 400 FENCE_INPUT
// and leaves the fence at 0; under an Idempotency-Key, it stores no request_keys row, since the
// body's check runs before the keyed layer. The control: a raise to 1 under a key of its own is
// taken and its key's row stored.
func TestARaiseInputIsAWholeNumber(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	before := rig.raiseCounts(t)
	inputs := []struct {
		name  string
		epoch any
	}{{"0", 0}, {"-1", -1}, {"1.5", 1.5}, {`"x"`, "x"}}
	for index, input := range inputs {
		key := "an-epoch-that-is-no-whole-number-" + strconv.Itoa(index)
		response := rig.Serve(rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), input.epoch, key))
		requireFenceRefusal(t, "a raise to "+input.name, response, http.StatusBadRequest, apicode.FenceInput.Name(), "")
	}
	keyRows := func(pattern string) int {
		t.Helper()
		var rows int
		if err := rig.Database.Pool.QueryRow(context.Background(),
			`select count(*) from request_keys where idempotency_key like $1`, pattern).Scan(&rows); err != nil {
			t.Fatalf("count the request_keys rows of %s: %v", pattern, err)
		}
		return rows
	}
	if rows := keyRows("an-epoch-that-is-no-whole-number-%"); rows != 0 {
		t.Errorf("the refused raises stored %d request_keys rows, want none", rows)
	}
	if fence := rig.fence(t, fenceTestProject); fence.Epoch != 0 || fence.RaisedAt != nil {
		t.Errorf("the refused raises left the fence %s, want 0 with no raise", describeFence(fence))
	}
	requireFenceAnswer(t, "a raise to 1 under a key",
		rig.Serve(rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 1, "a-whole-epoch")), fenceTestProject, 1)
	if rows := keyRows("a-whole-epoch"); rows != 1 {
		t.Errorf("the raise to 1 under a key stored %d request_keys rows, want its one", rows)
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"input": int64(len(inputs)), "raised": 1})
}

// TestARaiseAtOrBelowTheFenceAnswersAtOnce: a raise to the fence's own epoch and
// one below it each answer 200 with the fence as it stands, change nothing and count unchanged, in
// two states. First while an epoch-2 transaction of FENCEA's daemon holds the gate, held at
// AfterFenceGate: each raise answers while that transaction still holds it, so it
// never waited for the gate, where it would have waited until the transaction ended or answered
// 503 FENCE_BUSY at its bound. Then with the fence row seeded directly beside a server_processes row
// of a build that does not check the fence (it registered no fence protocol), which would answer a
// raise above the fence 503 FENCE_NOT_CHECKED: the process row is seeded first, since the fence's
// trigger refuses such a row once any fence row exists, and the fence row after it.
func TestARaiseAtOrBelowTheFenceAnswersAtOnce(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	before := rig.raiseCounts(t)
	atOrBelow := func(state string, fence legion.Fence) {
		t.Helper()
		for _, epoch := range []int64{fence.Epoch, fence.Epoch - 1} {
			what := fmt.Sprintf("%s, a raise to %d", state, epoch)
			answer := requireFenceAnswer(t, what, testwait.Receive(t, what, rig.sent(rig.raiseBy(t, fenceTestProject, epoch))), fenceTestProject, fence.Epoch)
			requireSameFence(t, what, answer, fence)
			requireSameFence(t, what+", the stored fence", requestkit.AnswerLegionFenceForTest(rig.fence(t, fenceTestProject)), fence)
		}
	}

	reached, release := rig.step.arm(t)
	write := rig.sent(rig.publishRequest(t, fenceTestProject, 2, "ses-held-at-the-gate", ""))
	testwait.Receive(t, "the epoch-2 write's transaction to hold the gate", reached)
	atOrBelow("while an epoch-2 transaction holds the gate", stood)
	select {
	case response := <-write:
		t.Fatalf("the epoch-2 write answered %d %s while its transaction was held at the gate", response.Code, response.Body.String())
	default:
	}
	release()
	if response := testwait.Receive(t, "the epoch-2 write", write); response.Code != http.StatusOK {
		t.Fatalf("the epoch-2 write answered %d %s, want 200 once released", response.Code, response.Body.String())
	}

	apitest.SeedExec(t, rig.Database, "no fence, for the process row's insert", `delete from legion_fences`)
	apitest.SeedExec(t, rig.Database, "a process of a build that does not check the fence", earlierBuildAdmit, uuid.NewString())
	apitest.SeedExec(t, rig.Database, "FENCEA's fence at 2 beside it",
		`insert into legion_fences (project_key, epoch, raised_by) values ($1, 2, $2)`, fenceTestProject, fenceTestDaemon)
	if rows := rig.earlierFenceBuilds(t); rows != 1 {
		t.Fatalf("server_processes holds %d rows that registered no fence protocol, want the one seeded", rows)
	}
	atOrBelow("beside a process that registered no fence protocol", rig.fence(t, fenceTestProject))
	rig.requireRaisesCounted(t, before, map[string]int64{"unchanged": 4})
}

// TestARaiseWaitsForATransactionThatHoldsTheGate checks both commit and rollback.
// First, a transaction of FENCEA's daemon's write at the fence's epoch, held at AfterFenceGate once
// its step holds the gate shared, makes a raise to the next epoch wait on the gate (the raise's
// backend waits for the gate behind the held transaction, and the raise has not answered);
// once released, the transaction commits, and only then does the raise answer 200 at the new epoch:
// the write's tester is stored when the raise answers, and the raise's raised_at, by the database's
// clock, is after the release, since the raise writes it under the gate. Second, the same, with the held transaction
// rolled back after its step by a fault the rig injects: while it is held, a repeat's take-over of
// its Idempotency-Key is written as the keyed layer writes one (request_keys' attempt moved on, its
// lease renewed), so the commit mark, which the transaction takes after the fence's step, finds the
// key no longer its own and rolls the transaction back before its COMMIT (ErrRequestKeyTakenOver,
// 409 KEY_IN_FLIGHT). The raise answers once that rollback is done, and nothing of the write is
// stored. The negative control: with the raise's gate taken out of legion.RaiseFence, the raise
// answers while the transaction holds the gate, and the wait for its lock wait fails.
func TestARaiseWaitsForATransactionThatHoldsTheGate(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	epoch := int64(1)
	requireFenceAnswer(t, "the raise to 1", rig.Serve(rig.raiseBy(t, fenceTestProject, epoch)), fenceTestProject, epoch)
	before := rig.raiseCounts(t)
	held := func(session, key string) (write, raise <-chan *httptest.ResponseRecorder, release func()) {
		t.Helper()
		raiseServer, raiseBackend := rig.oneConnectionServer(t)
		reached, release := rig.step.arm(t)
		write = rig.sent(rig.publishRequest(t, fenceTestProject, epoch, session, key))
		testwait.Receive(t, fmt.Sprintf("the epoch-%d write's transaction to hold the gate", epoch), reached)
		raise = sentThrough(raiseServer, rig.raiseBy(t, fenceTestProject, epoch+1))
		awaitFenceLockWait(t, rig.Database, raiseBackend, legion.FenceGateNamespace,
			fmt.Sprintf("the raise to %d while the epoch-%d transaction holds the gate", epoch+1, epoch), raise)
		if fence := rig.fence(t, fenceTestProject); fence.Epoch != epoch {
			t.Fatalf("the waiting raise left the fence %s, want it at %d until the transaction ends", describeFence(fence), epoch)
		}
		return write, raise, release
	}
	const committed = "ses-committed"
	write, raise, release := held(committed, "")
	var released time.Time
	if err := rig.Database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&released); err != nil {
		t.Fatalf("read the database's clock before the release: %v", err)
	}
	release()
	answer := requireFenceAnswer(t, "the raise once the transaction ends", testwait.Receive(t, "the raise", raise), fenceTestProject, epoch+1)
	if answer.RaisedAt == nil || !answer.RaisedAt.After(released) {
		t.Fatalf("the raise to %d answered raised_at %v, want a time after the held transaction's release at %v: the raise's write comes after its wait for the gate", epoch+1, answer.RaisedAt, released)
	}
	if got := rig.tester(t, fenceTestProject); got != committed {
		t.Fatalf("when the raise to %d answered, the tester stored was %q, want %q: the held transaction had not committed", epoch+1, got, committed)
	}
	if response := testwait.Receive(t, "the held write", write); response.Code != http.StatusOK {
		t.Fatalf("the held write answered %d %s, want 200: its transaction passed its step before the raise", response.Code, response.Body.String())
	}
	epoch++

	const key = "a-write-rolled-back-at-the-gate"
	write, raise, release = held("ses-rolled-back", key)
	tag, err := rig.Database.Pool.Exec(context.Background(), `
		update request_keys set attempt = attempt + 1, leased_at = now()
		where idempotency_key = $1 and status is null`, key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take the held write's key over: %v (%d rows)", err, tag.RowsAffected())
	}
	release()
	requireFenceAnswer(t, "the raise once the transaction rolls back", testwait.Receive(t, "the raise", raise), fenceTestProject, epoch+1)
	if got := rig.tester(t, fenceTestProject); got != committed {
		t.Fatalf("the rolled-back write left the tester %q, want %q as before it", got, committed)
	}
	rolledBack := testwait.Receive(t, "the rolled-back write", write)
	if code := apitest.DecodeBody[apitest.RefusalAnswer](t, rolledBack).Code; rolledBack.Code != http.StatusConflict || code != apicode.KeyInFlight.Name() {
		t.Fatalf("the write whose key was taken over answered %d %s, want 409 %s", rolledBack.Code, rolledBack.Body.String(), apicode.KeyInFlight.Name())
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 2})
}

// TestARaiseGivesUpAfterFiveSeconds: an epoch-2 transaction of FENCEA's daemon
// held at AfterFenceGate past the raise's bound makes a raise to 3 wait on the gate and then answer
// 503 FENCE_BUSY with Retry-After: 1, no sooner than 5 s after it was sent, its bound, and sooner than
// two of them; the fence stays at 2, and the held write commits once released.
//
//nolint:paralleltest // it holds the raise's FENCE_BUSY to between 5 s and 10 s after its send, a wall-clock bound the parallel tests' load could make it miss.
func TestARaiseGivesUpAfterFiveSeconds(t *testing.T) {
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	before := rig.raiseCounts(t)
	raiseServer, raiseBackend := rig.oneConnectionServer(t)
	reached, release := rig.step.arm(t)
	write := rig.sent(rig.publishRequest(t, fenceTestProject, 2, "ses-held-past-the-bound", ""))
	testwait.Receive(t, "the epoch-2 write's transaction to hold the gate", reached)
	sent := time.Now()
	raise := sentThrough(raiseServer, rig.raiseBy(t, fenceTestProject, 3))
	awaitFenceLockWait(t, rig.Database, raiseBackend, legion.FenceGateNamespace, "the raise to 3 while the epoch-2 transaction holds the gate", raise)
	busy := testwait.Receive(t, "the raise to 3", raise)
	waited := time.Since(sent)
	requireFenceRefusal(t, "the raise to 3 past its bound", busy, http.StatusServiceUnavailable, contracts.FenceBusyCode, "1")
	if waited < 5*time.Second || waited >= 10*time.Second {
		t.Errorf("the raise answered FENCE_BUSY %v after it was sent, want no sooner than 5 s, its lock wait's bound, and sooner than two of them", waited)
	}
	requireSameFence(t, "the fence after FENCE_BUSY", requestkit.AnswerLegionFenceForTest(rig.fence(t, fenceTestProject)), stood)
	release()
	if response := testwait.Receive(t, "the held write", write); response.Code != http.StatusOK {
		t.Fatalf("the held write answered %d %s, want 200 once released", response.Code, response.Body.String())
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"busy": 1})
}

// TestARaiseWaitsForEveryProcessToCheckTheFence: while server_processes holds a
// row of a build that does not check the fence (it registered no fence protocol), live, lapsed past
// the live window, and silent past the prune age but not yet pruned, a raise to a higher epoch
// answers 503 FENCE_NOT_CHECKED with Retry-After: 30, naming the process's instance and build,
// and the fence stays at 0. Once the row is deleted, a raise is taken.
func TestARaiseWaitsForEveryProcessToCheckTheFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	instance := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a process of a build that does not check the fence", earlierBuildAdmit, instance)
	before := rig.raiseCounts(t)
	for _, state := range []struct {
		name string
		age  time.Duration
	}{
		{"a live process", 0},
		{"a process lapsed past the live window", processes.LiveWindow + time.Minute},
		{"a process silent past the prune age, not yet pruned", processes.PruneAge + time.Minute},
	} {
		processestest.AgeHeartbeat(t, rig.Database, instance, state.age)
		what := "a raise to 1 beside " + state.name + " that registered no fence protocol"
		message := requireFenceRefusal(t, what, rig.Serve(rig.raiseBy(t, fenceTestProject, 1)),
			http.StatusServiceUnavailable, contracts.FenceNotCheckedCode, "30")
		if !strings.Contains(message, instance) || !strings.Contains(message, "commit c0") {
			t.Errorf("%s: the refusal %q names neither the process %s nor its build, commit c0", what, message, instance)
		}
		if fence := rig.fence(t, fenceTestProject); fence.Epoch != 0 || fence.RaisedAt != nil {
			t.Fatalf("%s: the refused raise left the fence %s, want 0", what, describeFence(fence))
		}
	}
	apitest.SeedExec(t, rig.Database, "the earlier build's row deleted", `delete from server_processes where instance = $1`, instance)
	requireFenceAnswer(t, "the raise to 1 once the row is gone", rig.Serve(rig.raiseBy(t, fenceTestProject, 1)), fenceTestProject, 1)
	rig.requireRaisesCounted(t, before, map[string]int64{"not_checked": 3, "raised": 1})
}

// TestNoEarlierBuildRegistersOnceAFenceStands holds the fence's trigger on server_processes
// (server_processes_legion_fence_activation, migration 20261208055908, which runs the function
// legion_fence_activation), which judges the row of a build that does not check the fence (it
// registered no fence protocol) as that build registers it (earlierBuildAdmit).
//
// With no fence, such a registration at REPEATABLE READ is refused LF001 whatever the fences, and
// at READ COMMITTED it is admitted. With FENCEA's fence at 1, a new process's registration is
// refused LF002, its message naming the fence, and so are the re-admission of the pruned instance
// and that of a lapsed row still in the registry through the same insert … on conflict do update;
// the lapsed row is left as it was. This build's registration beside the fence, which writes its
// row of server_process_fence_protocols first in its transaction, is admitted.
//
// Next, concurrent registration and raise in both orders, each from a fence of 0.
// The registration first: its transaction, open after its insert, holds the activation lock
// exclusively, so the raise to 1, which takes it shared, queues behind it, and once the
// registration commits it answers 503
// FENCE_NOT_CHECKED naming the process. The raise first: held at AfterRaiseGate, past the
// activation lock it holds shared until it commits, it makes the registration's trigger wait for
// that lock; released, the raise answers 200 at 1 and the registration is refused LF002. Never both
// commit: after each order no row of a build without the fence stands beside a fence above 0.
func TestNoEarlierBuildRegistersOnceAFenceStands(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	ctx := context.Background()
	before := rig.raiseCounts(t)

	repeatable, err := rig.Database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable read transaction: %v", err)
	}
	defer func() { _ = repeatable.Rollback(context.Background()) }()
	_, err = repeatable.Exec(ctx, earlierBuildAdmit, uuid.NewString())
	_ = repeatable.Rollback(ctx)
	if message := requireSQLState(t, "a registration with no fence protocol at REPEATABLE READ, with no fence", err, sqlstate.FenceActivationIsolation); !strings.Contains(message, "repeatable read") {
		t.Errorf("the refusal %q does not name the level, repeatable read", message)
	}
	pruned := uuid.NewString()
	if _, err := rig.Database.Pool.Exec(ctx, earlierBuildAdmit, pruned); err != nil {
		t.Fatalf("a registration with no fence protocol at READ COMMITTED, with no fence: %v, want it admitted", err)
	}
	apitest.SeedExec(t, rig.Database, "the earlier build's row pruned", `delete from server_processes where instance = $1`, pruned)

	requireFenceAnswer(t, "the raise to 1", rig.Serve(rig.raiseBy(t, fenceTestProject, 1)), fenceTestProject, 1)
	_, err = rig.Database.Pool.Exec(ctx, earlierBuildAdmit, uuid.NewString())
	if message := requireSQLState(t, "a new registration with no fence protocol beside a fence", err, sqlstate.FenceActivationBesideAFence); !strings.Contains(message, fenceTestProject+" at epoch 1") {
		t.Errorf("the refusal %q does not name the fence of %s at epoch 1", message, fenceTestProject)
	}
	_, err = rig.Database.Pool.Exec(ctx, earlierBuildAdmit, pruned)
	requireSQLState(t, "the re-admission of a pruned instance with no fence protocol beside a fence", err, sqlstate.FenceActivationBesideAFence)

	stood := rig.fence(t, fenceTestProject)
	lapsed := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "no fence, for the lapsed row's insert", `delete from legion_fences`)
	apitest.SeedExec(t, rig.Database, "a row of the earlier build", earlierBuildAdmit, lapsed)
	processestest.AgeHeartbeat(t, rig.Database, lapsed, processes.LiveWindow+time.Minute)
	apitest.SeedExec(t, rig.Database, "FENCEA's fence again beside it",
		`insert into legion_fences (project_key, epoch, raised_at, raised_by) values ($1, $2, $3, $4)`,
		fenceTestProject, stood.Epoch, *stood.RaisedAt, *stood.RaisedBy)
	var heartbeat time.Time
	if err := rig.Database.Pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, lapsed).Scan(&heartbeat); err != nil {
		t.Fatalf("read the lapsed row's heartbeat: %v", err)
	}
	_, err = rig.Database.Pool.Exec(ctx, earlierBuildAdmit, lapsed)
	requireSQLState(t, "the re-admission of a lapsed row with no fence protocol beside a fence", err, sqlstate.FenceActivationBesideAFence)
	var after time.Time
	if err := rig.Database.Pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, lapsed).Scan(&after); err != nil || !after.Equal(heartbeat) {
		t.Errorf("the refused re-admission left the lapsed row's heartbeat %v (%v), want it as it was, %v", after, err, heartbeat)
	}
	apitest.SeedExec(t, rig.Database, "the lapsed row pruned", `delete from server_processes where instance = $1`, lapsed)
	checking := uuid.NewString()
	thisBuild, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin this build's registration: %v", err)
	}
	if _, err := thisBuild.Exec(ctx, `insert into server_process_fence_protocols (instance, fence_protocol) values ($1, $2)`,
		checking, processes.FenceProtocol); err != nil {
		_ = thisBuild.Rollback(ctx)
		t.Fatalf("this build's fence registration beside a fence: %v", err)
	}
	if _, err := thisBuild.Exec(ctx, `
		insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake)
		values ($1, 'c1', 1, 1)`, checking); err != nil {
		_ = thisBuild.Rollback(ctx)
		t.Fatalf("this build's registration beside a fence: %v, want it admitted", err)
	}
	if err := thisBuild.Commit(ctx); err != nil {
		t.Fatalf("commit this build's registration: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "this build's row deregistered", `delete from server_processes where instance = $1`, checking)
	apitest.SeedExec(t, rig.Database, "this build's fence registration deregistered", `delete from server_process_fence_protocols where instance = $1`, checking)

	apitest.SeedExec(t, rig.Database, "a fence of 0", `delete from legion_fences`)
	raiseServer, raiseBackend := rig.oneConnectionServer(t)
	registration, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the registration: %v", err)
	}
	defer func() { _ = registration.Rollback(context.Background()) }()
	first := uuid.NewString()
	if _, err := registration.Exec(ctx, earlierBuildAdmit, first); err != nil {
		t.Fatalf("the registration with no fence protocol and no fence: %v, want it admitted", err)
	}
	raise := sentThrough(raiseServer, rig.raiseBy(t, fenceTestProject, 1))
	testwait.Until(t, "the raise to 1 to queue behind the registration's activation lock", func() (string, bool) {
		pid := raiseBackend.pid(t, rig.Database)
		select {
		case answer := <-raise:
			t.Fatalf("the raise to 1 answered %s before it queued behind the registration's activation lock (backend %d)",
				describeAnswer(answer), pid)
		default:
		}
		queued, err := storetest.QueuedBehind(ctx, registration, pid)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("backend %d", pid), queued
	})
	if err := registration.Commit(ctx); err != nil {
		t.Fatalf("commit the registration: %v", err)
	}
	message := requireFenceRefusal(t, "the raise behind the registration", testwait.Receive(t, "the raise", raise),
		http.StatusServiceUnavailable, contracts.FenceNotCheckedCode, "30")
	if !strings.Contains(message, first) {
		t.Errorf("the refusal %q does not name the registered process %s", message, first)
	}
	if fence := rig.fence(t, fenceTestProject); fence.Epoch != 0 {
		t.Fatalf("the raise behind the registration left the fence %s, want 0", describeFence(fence))
	}
	apitest.SeedExec(t, rig.Database, "the registered row deregistered", `delete from server_processes where instance = $1`, first)

	reached, release := rig.raise.arm(t)
	raise = rig.sent(rig.raiseBy(t, fenceTestProject, 1))
	testwait.Receive(t, "the raise to 1 to hold the gate", reached)
	conn, err := rig.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the registration's connection: %v", err)
	}
	registrationPID := conn.Conn().PgConn().PID()
	registered := make(chan error, 1)
	go func() {
		defer conn.Release()
		_, err := conn.Exec(ctx, earlierBuildAdmit, uuid.NewString())
		registered <- err
	}()
	awaitFenceLockWait(t, rig.Database, backendPID(registrationPID), legion.FenceActivationNamespace,
		"the registration behind the raise's activation lock", registered)
	release()
	requireFenceAnswer(t, "the raise ahead of the registration", testwait.Receive(t, "the raise", raise), fenceTestProject, 1)
	requireSQLState(t, "the registration behind the raise", testwait.Receive(t, "the registration", registered),
		sqlstate.FenceActivationBesideAFence)
	if rows := rig.earlierFenceBuilds(t); rows != 0 {
		t.Fatalf("%d rows that registered no fence protocol stand beside the fence at 1: both committed", rows)
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 2, "not_checked": 1})
}

// TestACheckingBuildReadmissionSurvivesConcurrentPrune: a process of this build
// (processes.Register) whose heartbeat is older than processes.PruneAge is re-admitted by its
// heartbeat (processes' renew, started by a tick of the registration's fake clock) while the
// registry's prune (processes.PruneForTest) runs against it, in both orders, each held at a barrier.
// Admission first: the admission is held once it has written its fence row and before it upserts
// its server_processes row (processes.Instance.AfterFenceRow), the prune then waits on the row lock
// the admission took first, and, released, the admission commits and the prune reads the heartbeat
// it stamped and prunes nothing. Prune first: the prune's transaction, held after it deleted the
// row and its fence row and before its commit, makes the admission wait on that row; once the prune
// commits, the admission writes the fence row and the row again. After each order neither failed (a
// deadlock, 40P01, among the failures), the process is live with its fence row at 1, no
// server_processes row is without one, and a raise to a higher epoch answers 200.
//
// Negative control: processes' admit without its row lock (its `select 1 … for update`): admission
// first, the prune deletes the row and its fence row while the admission is held, since the fence
// row's on conflict do nothing locks nothing, and the admission writes the server_processes row
// again with no fence row: the test fails naming that process.
func TestACheckingBuildReadmissionSurvivesConcurrentPrune(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	rig.beatPIDs = make(chan uint32, 1)
	ctx := context.Background()
	clk := clocktest.New(time.Now())
	admission := &fenceBarrier{}
	registration := rig.checkingRegistration(t, clk, admission)
	epoch := int64(0)
	survived := func(what string) {
		t.Helper()
		rig.requireCheckingProcess(t, registration.ID, what)
		if rows := rig.earlierFenceBuilds(t); rows != 0 {
			t.Fatalf("%s: %d server_processes rows have no fence row at %d, want none", what, rows, processes.FenceProtocol)
		}
		epoch++
		requireFenceAnswer(t, fmt.Sprintf("%s: the raise to %d", what, epoch),
			rig.Serve(rig.raiseBy(t, fenceTestProject, epoch)), fenceTestProject, epoch)
	}
	type pruneAnswer struct {
		pruned int64
		err    error
	}

	processestest.AgeHeartbeat(t, rig.Database, registration.ID, processes.PruneAge+time.Second)
	reached, release := admission.arm(t)
	at := fenceTick(t, clk, "admission first")
	beatPID := testwait.Receive(t, "admission first: the beat's backend process id", rig.beatPIDs)
	testwait.Receive(t, "admission first: the re-admission to write its fence row and wait at the barrier", reached)
	conn, err := rig.Database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("admission first: acquire the prune's connection: %v", err)
	}
	prunePID := conn.Conn().PgConn().PID()
	pruned := make(chan pruneAnswer, 1)
	go func() {
		defer conn.Release()
		count, err := processes.PruneForTest(ctx, conn)
		pruned <- pruneAnswer{count, err}
	}()
	var answer pruneAnswer
	waited := testwait.Until(t, "admission first: the prune to wait on the beat's backend or to answer", func() (bool, bool) {
		select {
		case answer = <-pruned:
			return false, true
		default:
		}
		var blocked bool
		if err := rig.Database.Pool.QueryRow(ctx, `select $2::integer = any(pg_blocking_pids($1))`,
			prunePID, beatPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if !waited {
		t.Errorf("admission first: the prune answered %d rows pruned, %v before it waited on process %s's beat (backend %d); want it queued on that beat before release",
			answer.pruned, answer.err, registration.ID, beatPID)
	}
	release()
	awaitBeatEnded(t, clk, at, registration, "admission first")
	if waited {
		answer = testwait.Receive(t, "admission first: the prune", pruned)
	}
	if answer.err != nil || answer.pruned != 0 {
		t.Errorf("admission first: the prune answered %d rows pruned, %v; want 0 and no error: the re-admission stamped the heartbeat before the prune read the row",
			answer.pruned, answer.err)
	}
	survived("admission first")

	processestest.AgeHeartbeat(t, rig.Database, registration.ID, processes.PruneAge+time.Second)
	pruning, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("prune first: begin the prune: %v", err)
	}
	defer func() { _ = pruning.Rollback(context.Background()) }()
	if count, err := processes.PruneForTest(ctx, pruning); err != nil || count != 1 {
		t.Fatalf("prune first: the held prune answered %d rows pruned, %v; want 1 and no error", count, err)
	}
	at = fenceTick(t, clk, "prune first")
	beatPID = testwait.Receive(t, "prune first: the beat's backend process id", rig.beatPIDs)
	answered := make(chan error, 1)
	go func() {
		answered <- testwait.InHelper("the prune-first beat", "the heartbeat to arm its next tick", func() bool {
			return beatEnded(clk, at)
		})
	}()
	if err, early := storetest.WaitForQueuedBehind(t, pruning, beatPID, answered); early {
		t.Fatalf("prune first: process %s's beat ended before it queued behind the held prune (backend %d, wait error %v)",
			registration.ID, beatPID, err)
	}
	if err := pruning.Commit(ctx); err != nil {
		t.Fatalf("prune first: commit the held prune: %v", err)
	}
	awaitBeatEnded(t, clk, at, registration, "prune first")
	if err := testwait.Receive(t, "prune first: the beat's end", answered); err != nil {
		t.Fatal(err)
	}
	survived("prune first")
}

// TestACheckingBuildRegistersAndReadmitsBesideAFence: with FENCEA's fence already above 0, a
// process of this build registers (processes.Register), and its heartbeat (processes' renew,
// started by a tick of the registration's fake clock) re-admits its row lapsed past
// processes.LiveWindow and its row the registry's prune (processes.PruneForTest) deleted with its fence
// row. After each the process is live with its fence row at 1, and a raise to the next epoch
// answers 200 while it serves.
//
// Negative control: processes' admit writing its fence row after its server_processes row: the
// fence's trigger refuses the registration beside the fence (SQLSTATE LF002), and the test fails at
// Register.
func TestACheckingBuildRegistersAndReadmitsBesideAFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	ctx := context.Background()
	requireFenceAnswer(t, "the raise to 1", rig.Serve(rig.raiseBy(t, fenceTestProject, 1)), fenceTestProject, 1)
	clk := clocktest.New(time.Now())
	registration := rig.checkingRegistration(t, clk, nil)
	epoch := int64(1)
	serves := func(what string) {
		t.Helper()
		rig.requireCheckingProcess(t, registration.ID, what)
		epoch++
		requireFenceAnswer(t, fmt.Sprintf("%s: the raise to %d", what, epoch),
			rig.Serve(rig.raiseBy(t, fenceTestProject, epoch)), fenceTestProject, epoch)
	}
	serves("the registration beside the fence at 1")

	processestest.AgeHeartbeat(t, rig.Database, registration.ID, processes.LiveWindow+time.Second)
	awaitBeatEnded(t, clk, fenceTick(t, clk, "the lapsed row"), registration, "the lapsed row")
	serves("the lapsed row re-admitted")

	processestest.AgeHeartbeat(t, rig.Database, registration.ID, processes.PruneAge+time.Second)
	if count, err := processes.PruneForTest(ctx, rig.Database.Pool); err != nil || count != 1 {
		t.Fatalf("the prune of the process's row answered %d rows pruned, %v; want 1 and no error", count, err)
	}
	var marked bool
	if err := rig.Database.Pool.QueryRow(ctx, `select exists (select from server_process_fence_protocols where instance = $1)`,
		registration.ID).Scan(&marked); err != nil || marked {
		t.Fatalf("after the prune, the process's fence row is there: %t (%v), want it gone with the row", marked, err)
	}
	awaitBeatEnded(t, clk, fenceTick(t, clk, "the pruned row"), registration, "the pruned row")
	serves("the pruned row re-admitted")
}

// TestARaiseOfOneProjectLeavesAnother tests independent projects and overlapping raises.
// First, while a raise of FENCEA's fence is held at AfterRaiseGate, holding FENCEA's gate
// exclusively and the activation lock shared, a raise of FENCEB's fence and a write of FENCEB's
// daemon at its new epoch both finish, and FENCEA's fence stays as it was until its own raise is
// released. Second, a raise of FENCEA's fence held at AfterRaiseGate, and a raise to a lower epoch
// above the fence queued behind it on the gate: released, the fence is the held raise's, with its
// raised_at and raised_by, and the queued raise answers that fence, counted unchanged.
func TestARaiseOfOneProjectLeavesAnother(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	var distinct bool
	if err := rig.Database.Pool.QueryRow(context.Background(), `select hashtext($1) <> hashtext($2)`,
		fenceTestProject, fenceOtherProject).Scan(&distinct); err != nil || !distinct {
		t.Fatalf("%s and %s share a gate (hashtext), which this test's premise rules out: %v", fenceTestProject, fenceOtherProject, err)
	}
	requireFenceAnswer(t, "FENCEA's raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	before := rig.raiseCounts(t)
	const otherEpoch = 1
	reached, release := rig.raise.arm(t)
	held := rig.sent(rig.raiseBy(t, fenceTestProject, 3))
	testwait.Receive(t, "FENCEA's raise to hold the gate", reached)
	requireFenceAnswer(t, "FENCEB's raise while FENCEA's is held",
		testwait.Receive(t, "FENCEB's raise", rig.sent(rig.raiseBy(t, fenceOtherProject, otherEpoch))), fenceOtherProject, otherEpoch)
	const session = "ses-of-fenceb"
	if response := testwait.Receive(t, "FENCEB's daemon's write", rig.sent(rig.publishRequest(t, fenceOtherProject, otherEpoch, session, ""))); response.Code != http.StatusOK {
		t.Fatalf("FENCEB's daemon's write at FENCEB/%d while FENCEA's raise is held: %d %s, want 200", otherEpoch, response.Code, response.Body.String())
	}
	if got := rig.tester(t, fenceOtherProject); got != session {
		t.Fatalf("FENCEB's daemon's write stored the tester %q, want %q", got, session)
	}
	requireSameFence(t, "FENCEA's fence while its raise is held", requestkit.AnswerLegionFenceForTest(rig.fence(t, fenceTestProject)), stood)
	release()
	requireFenceAnswer(t, "FENCEA's held raise", testwait.Receive(t, "FENCEA's raise", held), fenceTestProject, 3)
	if fence := rig.fence(t, fenceOtherProject); fence.Epoch != otherEpoch {
		t.Fatalf("FENCEB's fence is %s after FENCEA's raise, want its own raise's %d", describeFence(fence), otherEpoch)
	}

	lowServer, lowBackend := rig.oneConnectionServer(t)
	reached, release = rig.raise.arm(t)
	highRaise := rig.sent(rig.raiseBy(t, fenceTestProject, 5))
	testwait.Receive(t, "the raise to 5 to hold the gate", reached)
	lowRaise := sentThrough(lowServer, rig.raiseBy(t, fenceTestProject, 4))
	awaitFenceLockWait(t, rig.Database, lowBackend, legion.FenceGateNamespace, "the raise to 4 behind the held raise to 5", lowRaise)
	release()
	highAnswer := requireFenceAnswer(t, "the raise to 5", testwait.Receive(t, "the held raise", highRaise), fenceTestProject, 5)
	stood = rig.fence(t, fenceTestProject)
	requireSameFence(t, "the fence after the raise to 5", highAnswer, stood)
	lowAnswer := requireFenceAnswer(t, "the queued raise to 4", testwait.Receive(t, "the queued raise", lowRaise), fenceTestProject, 5)
	requireSameFence(t, "the queued raise to 4", lowAnswer, stood)
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 3, "unchanged": 1})
}

// TestTheFenceRead: GET /api/v2/projects/{key}/legion/fence answers epoch 0 with
// raised_at and raised_by null before any raise, and the raised fence after. A raise to 2 under a
// key, then a raise to 3: a repeat under that key answers the first call's answer, epoch 2, as a
// replay that counts nothing, and the GET answers 3. A read counts nothing of either counter.
//
// The read holds a private project to the callers that see it, by the request's one read of what
// its caller sees (the sight gate, SightPath, and GetLegionFence): its owner at a browser and a
// token of the owner that lists it read its fence; another person at a browser, a token of the
// owner that lists another project, and another project's daemon are each answered 404
// PROJECT_NOT_FOUND, with the body of a key no project holds, as a write's project check answers a
// private project's object as one that does not exist (project_scope.go) and the going POST answers
// a project-scoped credential for such a project (createGoingRequestFrom), and with the code each
// of those callers gets from another read of the project, GET /projects/{key}/artifacts.
func TestTheFenceRead(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	read := func(project, token string) *httptest.ResponseRecorder {
		t.Helper()
		path := "/api/v2/projects/" + project + "/legion/fence"
		if token == "" {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.BrokerTestPerson))
		}
		return rig.Serve(rig.caller.Presenting(t, http.MethodGet, path, token, nil))
	}
	before, checks := rig.raiseCounts(t), fenceCheckSamples(t, rig.registry)
	response := read(fenceTestProject, "")
	answer := requireFenceAnswer(t, "the read before any raise", response, fenceTestProject, 0)
	members := apitest.DecodeBody[map[string]any](t, response)
	for _, member := range []string{"raised_at", "raised_by"} {
		if value, held := members[member]; !held || value != nil {
			t.Errorf("the read before any raise answered %s, want %s null", response.Body.String(), member)
		}
	}
	requireSameFence(t, "the read before any raise", answer, legion.Fence{Project: fenceTestProject})
	const key = "the-raise-to-2"
	first := requireFenceAnswer(t, "the raise to 2 under a key",
		rig.Serve(rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, key)), fenceTestProject, 2)
	requireFenceAnswer(t, "the raise to 3", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	repeat := rig.Serve(rig.raiseRequest(t, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, key))
	again := requireFenceAnswer(t, "the repeat under the raise to 2's key", repeat, fenceTestProject, 2)
	if !apitest.Replayed(repeat) || !again.RaisedAt.Equal(*first.RaisedAt) || *again.RaisedBy != *first.RaisedBy {
		t.Errorf("the repeat under %s answered %s (replayed %v), want the first call's answer replayed", key, repeat.Body.String(), apitest.Replayed(repeat))
	}
	stood := rig.fence(t, fenceTestProject)
	requireSameFence(t, "the read after the raise to 3", requireFenceAnswer(t, "the read after the raise to 3",
		read(fenceTestProject, fenceDaemonTokenOf(fenceTestProject)), fenceTestProject, 3), stood)

	rig.createProject(t, fencePrivateProject)
	rig.makePrivate(t, fencePrivateProject)
	const listsIt, listsAnother = "a-token-of-the-owner-listing-the-private-project", "a-token-of-the-owner-listing-another"
	for token, project := range map[string]string{listsIt: fencePrivateProject, listsAnother: fenceOtherProject} {
		answer := apitest.LiveNamedToken(rig.caller.Jkt)
		answer.Projects = []string{project}
		rig.Broker.Says(token, answer)
	}
	missing := apitest.DecodeBody[apitest.RefusalAnswer](t, apitest.WantStatus(t, "the read of a project no row holds", read("NOPE", ""), http.StatusNotFound))
	if missing.Code != apicode.ProjectNotFound.Name() {
		t.Fatalf("the read of a project no row holds answered %+v, want 404 PROJECT_NOT_FOUND", missing)
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"its owner at a browser":          read(fencePrivateProject, ""),
		"a token of its owner listing it": read(fencePrivateProject, listsIt),
	} {
		requireFenceAnswer(t, name+" reading the private project's fence", response, fencePrivateProject, 0)
	}
	documents := "/api/v2/projects/" + fencePrivateProject + "/artifacts"
	for name, as := range map[string]func(path string) *httptest.ResponseRecorder{
		"another person at a browser": func(path string) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
		},
		"a token of its owner listing another project": func(path string) *httptest.ResponseRecorder {
			return rig.Serve(rig.caller.Presenting(t, http.MethodGet, path, listsAnother, nil))
		},
		"FENCEB's daemon": func(path string) *httptest.ResponseRecorder {
			return rig.Serve(rig.caller.Presenting(t, http.MethodGet, path, fenceDaemonTokenOf(fenceOtherProject), nil))
		},
	} {
		hidden := apitest.DecodeBody[apitest.RefusalAnswer](t, apitest.WantStatus(t, name+" reading the private project's fence",
			as("/api/v2/projects/"+fencePrivateProject+"/legion/fence"), http.StatusNotFound))
		if hidden != missing {
			t.Errorf("%s reading the private project's fence answered %+v, want the answer of a project no row holds, %+v", name, hidden, missing)
		}
		other := apitest.DecodeBody[apitest.RefusalAnswer](t, apitest.WantStatus(t, name+" reading the private project's documents", as(documents), http.StatusNotFound))
		if other.Code != hidden.Code {
			t.Errorf("%s reading the private project's fence answered %s, and its documents (GET %s) %s, want the code of the project's other reads",
				name, hidden.Code, documents, other.Code)
		}
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 2})
	if after := fenceCheckSamples(t, rig.registry); after != checks {
		t.Errorf("the reads and the raises moved %s:\nbefore %q\nafter  %q", requestkit.LegionFenceChecksMetricForTest, checks, after)
	}
}

func fenceCheckSamples(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	var samples strings.Builder
	for line := range strings.Lines(apitest.Scrape(t, registry)) {
		if strings.HasPrefix(line, requestkit.LegionFenceChecksMetricForTest+"{") {
			samples.WriteString(line)
		}
	}
	return samples.String()
}

func fenceSamples(t *testing.T, registry *metrics.Registry, metric string) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for line := range strings.Lines(apitest.Scrape(t, registry)) {
		rest, ok := strings.CutPrefix(line, metric+"{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(strings.TrimSpace(rest), "} ")
		count, err := strconv.ParseInt(value, 10, 64)
		if !ok || err != nil {
			t.Fatalf("read the sample %q of %s: %v", line, metric, err)
		}
		var values []string
		for label := range strings.SplitSeq(labels, ",") {
			_, quoted, _ := strings.Cut(label, "=")
			values = append(values, strings.Trim(quoted, `"`))
		}
		counts[strings.Join(values, "/")] = count
	}
	return counts
}

func (rig *fenceRig) daemonWrite(t *testing.T, method, path string, epoch int64, body any) *http.Request {
	t.Helper()
	return rig.daemonWriteOf(t, fenceTestProject, method, path, epoch, body)
}

func (rig *fenceRig) daemonWriteOf(t *testing.T, project, method, path string, epoch int64, body any) *http.Request {
	t.Helper()
	request := rig.caller.Presenting(t, method, path, fenceDaemonTokenOf(project), body)
	request.Header.Set(contracts.LegionEpochHeader, project+"/"+strconv.FormatInt(epoch, 10))
	return request
}

func (rig *fenceRig) checkCounts(t *testing.T) map[string]int64 {
	t.Helper()
	return fenceSamples(t, rig.registry, requestkit.LegionFenceChecksMetricForTest)
}

func (rig *fenceRig) requireChecksCounted(t *testing.T, what string, before, moved map[string]int64) {
	t.Helper()
	after := rig.checkCounts(t)
	series := maps.Clone(moved)
	for name := range after {
		series[name] += 0
	}
	for _, name := range slices.Sorted(maps.Keys(series)) {
		if got := after[name] - before[name]; got != moved[name] {
			t.Errorf("%s: %s %s moved by %d, want %d", what, requestkit.LegionFenceChecksMetricForTest, name, got, moved[name])
		}
	}
}

type fenceRouteWrite struct {
	route    string
	also     string
	before   func(t *testing.T)
	request  func(t *testing.T) *http.Request
	key      string
	file     []byte
	reads    bool
	admitted func(t *testing.T, response *httptest.ResponseRecorder)
}

// TestARaiseRefusesEachDaemonRouteBeforeItCommits: for each write that the table here lists, a
// write of FENCEA's daemon at FENCEA/2 that would store something passes the first check under
// fence 2 and is held there (AfterFenceCheck), before its first transaction asks for the gate;
// FENCEA's fence is raised to 3; released, the write answers 409 STALE_EPOCH and stores nothing of
// its own: every row DatabaseFingerprint reads, request_keys among them, is as it stood once the
// raise had answered.
// The other scenarios retain the per-role publication, reply in a comment's thread
// (reply_to) beside the primary's reply on an ask (ask_id), comment with a mention of a role, join
// an open outage and end it, its document settled first so that the end is one transaction, beside
// the primary's join that opens one, send an acceptance PATCH at either version, the by-session
// publication and a message POST at /api/v2 under keys that keep no row, write a new text of a
// document whose approval is asked, and upload a file, which leaves at most its object in the file
// store, which no row names. The marked status write at /api/v2 also runs under a key, with a fresh
// write_id and the issue's current sequence. The delivery rank's
// POST, which the daemon's client sends and which writes nothing, answers 200 once released and
// stores nothing, its read-only transaction counted nowhere. Each write that the daemon's
// documentedCalls lists in place (daemonClientWrites) has a row, and so has each address of a write
// under /api/internal that is for the daemon, other than the call that raises the fence. The row of a
// route with a second address is sent there first, where it is refused too and stores nothing
// (withSecondAddresses). Each other write moves the request
// counter's passed by one, and the transaction counter's stale_epoch by one for each of its
// transactions that wrote, refused at its step. The rows of a group share a server and a database
// and run in order, so a row can rest on what the one before it stored: a row with an admitted check
// sends the same request twice more at FENCEA/3, and the first of the two runs and leaves what the
// check reads, while the second stores nothing further.
func TestARaiseRefusesEachDaemonRouteBeforeItCommits(t *testing.T) {
	t.Parallel()
	groups := []struct {
		name string
		rows func(*testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite)
	}{
		{"issues", fenceIssueRows},
		{"tasks", fenceTaskRows},
		{"imports", fenceImportRows},
		{"launches", fenceLaunchRows},
		{"reports", fenceReportRows},
		{"closes and waits", fenceCloseAndWaitRows},
	}
	client := daemonClientWrites(t)
	type driven struct {
		served []core.ApiRouteForTest
		rows   []fenceRouteWrite
	}
	listed := make(chan driven, len(groups))
	testcleanup.Add(t, func() {
		close(listed)
		if len(listed) < len(groups) {
			return
		}
		var rows []fenceRouteWrite
		for group := range listed {
			rows = append(rows, group.rows...)
			for _, route := range group.served {
				name := route.Method + " " + route.Pattern
				raises := core.CallerKindFactsOfForTest(route.Caller.Kind).FenceRefuses != nil
				forDaemon := route.AtInternal() && slices.Contains(route.Internal.Programs, core.LegionDaemon)
				if name == daemonDirectReplies || forDaemon && route.Method != http.MethodGet && !raises {
					client[name] = true
				}
			}
		}
		for _, write := range rows {
			delete(client, write.route)
		}
		for _, route := range slices.Sorted(maps.Keys(client)) {
			t.Errorf("the daemon sends %s, and no row here sends it under a raised fence", route)
		}
	})
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) {
			t.Parallel()
			rig, memory, rows := group.rows(t)
			served, patterns := api.ServerRoutesForTest(rig.Served), http.NewServeMux()
			rows = withSecondAddresses(served, rows)
			for _, route := range served {
				patterns.Handle(route.Method+" "+route.Pattern, http.NotFoundHandler())
			}
			listed <- driven{served, rows}
			for _, write := range rows {
				name := write.route
				if write.also != "" {
					name += ", " + write.also
				}
				t.Run(name, func(t *testing.T) { rig.requireARaiseRefusesWrite(t, memory, patterns, name, write) })
			}
		})
	}
}

func withSecondAddresses(served []core.ApiRouteForTest, rows []fenceRouteWrite) []fenceRouteWrite {
	var all []fenceRouteWrite
	for _, write := range rows {
		for _, route := range served {
			method, pattern := route.KeyedAddress()
			if !route.AtSecondAddress() || method+" "+pattern != write.route {
				continue
			}
			all = append(all, atSecondAddress(route, pattern, write))
			write.before = nil
		}
		all = append(all, write)
	}
	return all
}

func atSecondAddress(route core.ApiRouteForTest, public string, write fenceRouteWrite) fenceRouteWrite {
	moved := write
	moved.route, moved.admitted = route.Method+" "+route.Pattern, nil
	if moved.key != "" {
		moved.key += "-at-the-internal-address"
	}
	moved.request = func(t *testing.T) *http.Request {
		t.Helper()
		request := write.request(t)
		sent, values := strings.Split(request.URL.EscapedPath(), "/"), map[string]string{}
		for at, segment := range strings.Split(public, "/") {
			values[segment] = sent[at]
		}
		target := strings.Split(route.Pattern, "/")
		for at, segment := range target {
			if strings.HasPrefix(segment, "{") {
				target[at] = values[segment]
			}
		}
		address, err := request.URL.Parse(strings.Join(target, "/"))
		if err != nil {
			t.Fatalf("the address of %s: %v", moved.route, err)
		}
		address.RawQuery = request.URL.RawQuery
		request.Method, request.URL, request.RequestURI = route.Method, address, address.RequestURI()
		return request
	}
	return moved
}

func newFenceRowsRig(t *testing.T, options testserver.TestServerOptions) (*fenceRig, *filestest.Memory) {
	t.Helper()
	memory := filestest.NewMemory()
	options.Settle, options.Files = time.Hour, memory
	rig := newFenceRigOn(t, options)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	return rig, memory
}

func fenceIssueRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	rig, memory := newFenceRowsRig(t, testserver.TestServerOptions{})
	issue := apitest.CreatedIssue(t, "file the issue the daemon writes", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "The work a deposed daemon writes", "spec": "# Spec\n\nThe work.\n", "force": true,
	}))
	daemon := apitest.DaemonSessionOf(fenceTestProject)
	issuePath, issuePathV2 := "/api/v1/issues/"+issue.Key, "/api/v2/issues/"+issue.Key
	write := func(method, path string, body any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, method, path, 2, body) }
	}
	publishSessionSet := write(http.MethodPut, "/api/v2/issues/"+issue.Key+"/role-holder-session-set", map[string]any{
		"holders": []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "tester", Session: "ses-a-deposed-tester"},
			{Role: "tester", Session: "ses-another-deposed-tester"},
		},
		"actor": daemon,
	})
	file := []byte("the bytes a deposed daemon uploads\n")
	var message, mention, direct, ask, root, closeWait string
	daemonTarget := "session:" + fenceTestDaemon
	outagePath := "/api/v2/projects/" + fenceTestProject + "/legion-outages"
	outageJoin := func(item, effect int) map[string]any {
		return map[string]any{
			"action": "join", "item": item, "effect": effect, "kind": "step", "subject": issue.Key + "/task", "episode": 1, "last_error": "launch refused",
		}
	}
	openOutage := func(t *testing.T) {
		t.Helper()
		request := rig.daemonWrite(t, http.MethodPost, outagePath, 2, outageJoin(2, 1))
		request.Header.Set(contracts.IdempotencyKeyHeader, "the-daemons-open-outage")
		answer := rig.Serve(request)
		if answer.Code >= http.StatusMultipleChoices {
			t.Fatalf("open an outage at fence 2: status=%d body=%s", answer.Code, answer.Body.String())
		}
		if err := rig.Deps.Docs.SettleIssueDocuments(t.Context(), apitest.DecodeBody[core.LegionOutageRecordForTest](t, answer).Issue); err != nil {
			t.Fatalf("settle the open outage's document: %v", err)
		}
	}
	closeWaitUpload := func(content string) map[string]any {
		return map[string]any{"name": "close-wait.md", "content": content, "actor": daemon}
	}
	askTheDaemon := func(t *testing.T) {
		message = apitest.CreateIssueMessage(t, rig.Handler, issue.Key, map[string]any{"body": "A question for the daemon's session."}, apitest.BrokerTestPerson).ID
		apitest.SeedExec(t, rig.Database, "the message's target, the daemon's session, and its attempt", `
			with mention as (
				insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, $2, 'steer', $3)
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, $2, 1, 'steer', $3, 'pending')`, message, daemonTarget, fenceTestDaemon)
	}
	mentionTheDaemon := func(t *testing.T) {
		mention = apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "A mention of the daemon's session."}, apitest.BrokerTestPerson).ID
		apitest.SeedExec(t, rig.Database, "the comment's mention of the daemon's session and its attempt", `
			with mention as (
				insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, $2, 'steer', $3)
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, $2, 1, 'steer', $3, 'pending')`, mention, daemonTarget, fenceTestDaemon)
	}
	writeToTheDaemon := func(t *testing.T) {
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			insert into comments (author, body, direct_session_id)
			values (jsonb_build_object('kind', 'user', 'id', $1::text), 'A direct post for the daemon.', $2) returning id::text`,
			apitest.BrokerTestPerson, fenceTestDaemon).Scan(&direct); err != nil {
			t.Fatalf("write a direct post to the daemon's session: %v", err)
		}
		apitest.SeedExec(t, rig.Database, "the direct post's mention of the daemon's session and its attempt", `
			with mention as (
				insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, $2, 'steer', $3)
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, $2, 1, 'steer', $3, 'pending')`, direct, daemonTarget, fenceTestDaemon)
	}
	claimIt := func(t *testing.T) {
		apitest.WantStatus(t, "the daemon's claim of the issue",
			rig.Serve(rig.daemonWrite(t, http.MethodPost, issuePath+"/claim", 2, map[string]any{"actor": daemon})), http.StatusOK)
	}
	askAQuestion := func(t *testing.T) {
		ask = apitest.CreateSessionAsk(t, rig.Handler, issue.Key, "Which branch does the work land on?")
	}
	openAThread := func(t *testing.T) {
		root = apitest.CreateThreadComment(t, rig.Handler, issue.Key, map[string]any{"body": "Who owns the rollback?"}, apitest.BrokerTestPerson).ID
	}
	return rig, memory, []fenceRouteWrite{
		{route: "PATCH /api/v1/issues/{key}", request: write(http.MethodPatch, issuePath, map[string]any{"status": "in_progress", "actor": daemon})},
		{route: "PATCH /api/v1/issues/{key}", also: "under an Idempotency-Key", key: "a-deposed-daemons-keyed-acceptance-status",
			request: func(t *testing.T) *http.Request {
				current := apitest.ReadMarkedIssueState(t, rig.Database, issue.Key)
				return rig.daemonWrite(t, http.MethodPatch, issuePath, 2, map[string]any{
					"status": "retro", "expected_sequence": current.LastSeq, "refuse_open_foreign_children": true, "actor": daemon,
				})
			}},
		{route: "PATCH /api/v2/issues/{key}", request: write(http.MethodPatch, issuePathV2,
			map[string]any{"status": "needs_review", "labels_add": []string{"deposed"}, "actor": daemon})},
		{route: "PATCH /api/v2/issues/{key}", also: "under an Idempotency-Key", key: "a-deposed-daemons-v2-status",
			request: func(t *testing.T) *http.Request {
				current := apitest.ReadMarkedIssueState(t, rig.Database, issue.Key)
				return rig.daemonWrite(t, http.MethodPatch, issuePathV2, 2, map[string]any{
					"status": "retro", "expected_sequence": current.LastSeq, "actor": daemon,
				})
			}},
		{route: "POST /api/v2/issues/{key}/status-writes", request: func(t *testing.T) *http.Request {
			current := apitest.ReadMarkedIssueState(t, rig.Database, issue.Key)
			writeID := uuid.NewString()
			request := rig.daemonWrite(t, http.MethodPost, apitest.MarkedStatusWritePath(issue.Key), 2, map[string]any{
				"status": "in_progress", "expected_sequence": current.LastSeq, "write_id": writeID, "actor": daemon,
			})
			request.Header.Set(contracts.IdempotencyKeyHeader, apitest.MarkedStatusWriteKey(writeID, current.LastSeq, 0))
			return request
		}},
		{route: "DELETE /api/v1/issues/{key}/claim", before: claimIt, request: write(http.MethodDelete, issuePath+"/claim", map[string]any{"actor": daemon})},
		{route: "DELETE /api/v2/issues/{key}/claim", before: claimIt, request: write(http.MethodDelete, issuePathV2+"/claim", map[string]any{"actor": daemon})},
		{route: "PUT /api/v1/projects/{key}/gated-steps", request: write(http.MethodPut, "/api/v1/projects/"+fenceTestProject+"/gated-steps",
			map[string]any{"steps": []string{"spec"}, "actor": daemon})},
		{route: "PATCH /api/v2/projects/{key}", also: "its gated steps", request: write(http.MethodPatch, "/api/v2/projects/"+fenceTestProject,
			map[string]any{"gated_steps": []string{"criteria"}, "actor": daemon})},
		{route: "PUT /api/v1/projects/{key}/controller", request: write(http.MethodPut, "/api/v1/projects/"+fenceTestProject+"/controller",
			map[string]any{"session": "ses-a-deposed-controller", "revision": 1, "actor": daemon})},
		{route: "PUT /api/v2/projects/{key}/controller", request: write(http.MethodPut, "/api/v2/projects/"+fenceTestProject+"/controller",
			map[string]any{"session": "ses-a-deposed-controller", "revision": 1, "actor": daemon})},
		{route: "PUT /api/v1/issues/{key}/design-gates", request: write(http.MethodPut, issuePath+"/design-gates",
			map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": issue.PrimaryArtifactID}}, "actor": daemon})},
		{route: "PUT /api/v2/issues/{key}/role-holder-session-set", request: publishSessionSet},
		{route: "POST /api/v2/issues/{key}/role-failures", request: write(http.MethodPost, issuePathV2+"/role-failures",
			map[string]any{"kind": "process_lost", "role": "implementer", "cause": "died", "launch": 1, "at": "2026-12-01T10:00:00Z", "actor": daemon})},
		{route: "PUT /api/v2/issues/{key}/role-holder-set", request: write(http.MethodPut, "/api/v2/issues/"+issue.Key+"/role-holder-set",
			map[string]any{"holders": []issues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-a-deposed-tester"}}, "actor": daemon})},
		{route: "PUT /api/v1/issues/{key}/steps/{id}", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString(), apitest.ImplementerStart(daemon))},
		{route: "PUT /api/v1/issues/{key}/steps/{id}/rating", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString()+"/rating",
			apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"rating": 3, "rating_reason": "The plan fit the work."}))},
		{route: "PUT /api/v1/issues/{key}/steps/{id}/experiment", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString()+"/experiment",
			apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "b"}))},
		{route: "PUT /api/v1/issues/{key}/steps/{id}/commit-set", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString()+"/commit-set",
			apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadX, "end_commit": apitest.HeadY, "fix_check": "k-ci"}))},
		{route: "PUT /api/v1/issues/{key}/plans/{id}", request: write(http.MethodPut, issuePath+"/plans/"+uuid.NewString(), apitest.DefaultPlanBody(daemon, 1))},
		{route: "PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", request: write(http.MethodPut,
			issuePath+"/attestations/1/a/c/1", apitest.AttestationBody(daemon, uuid.NewString(), "pass"))},
		{route: "PUT /api/v2/issues/{key}/steps/{id}", request: write(http.MethodPut, issuePathV2+"/steps/"+uuid.NewString(), apitest.ImplementerStart(daemon))},
		{route: "PUT /api/v2/issues/{key}/steps/{id}/rating", request: write(http.MethodPut, issuePathV2+"/steps/"+uuid.NewString()+"/rating",
			apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"rating": 3, "rating_reason": "The plan fit the work."}))},
		{route: "PUT /api/v2/issues/{key}/steps/{id}/experiment", request: write(http.MethodPut, issuePathV2+"/steps/"+uuid.NewString()+"/experiment",
			apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "b"}))},
		{route: "PUT /api/v2/issues/{key}/steps/{id}/commit-set", request: write(http.MethodPut, issuePathV2+"/steps/"+uuid.NewString()+"/commit-set",
			apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadX, "end_commit": apitest.HeadY, "fix_check": "k-ci"}))},
		{route: "PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", request: write(http.MethodPut,
			issuePathV2+"/attestations/1/a/c/1", apitest.AttestationBody(daemon, uuid.NewString(), "pass"))},
		{route: "PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
			request: write(http.MethodPut, issuePathV2+"/pull-request-attestations/1/a/c/1/acme/widgets/7", apitest.AttestationBody(daemon, uuid.NewString(), "pass"))},
		{route: "POST /api/v1/issues/{key}/artifacts", request: write(http.MethodPost, issuePath+"/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes\n\nWritten by a deposed daemon.\n", "actor": daemon})},
		{route: "POST /api/v2/issues/{key}/artifacts", request: write(http.MethodPost, issuePathV2+"/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes\n\nWritten by a deposed daemon.\n", "actor": daemon})},
		{route: "POST /api/v1/messages/{id}/reply", before: askTheDaemon, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, "/api/v1/messages/"+message+"/reply", 2,
				map[string]any{"actor": daemon, "attempt": 1, "body": "The answer of a deposed daemon."})
		}},
		{route: "POST /api/v2/messages/{id}/replies", before: askTheDaemon, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, "/api/v2/messages/"+message+"/replies", 2,
				map[string]any{"actor": daemon, "attempt": 1, "body": "The answer of a deposed daemon."})
		}},
		{route: "POST /api/v1/comments/{id}/reply", before: mentionTheDaemon, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, "/api/v1/comments/"+mention+"/reply", 2,
				map[string]any{"actor": daemon, "target": daemonTarget, "attempt": 1, "body": "The answer of a deposed daemon."})
		}},
		{route: "POST /api/v2/comments/{id}/replies", before: mentionTheDaemon, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, "/api/v2/comments/"+mention+"/replies", 2,
				map[string]any{"actor": daemon, "target": daemonTarget, "attempt": 1, "body": "The answer of a deposed daemon."})
		}},
		{route: daemonDirectReplies, before: writeToTheDaemon, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, "/api/v2/comments/"+direct+"/direct-replies", 2,
				map[string]any{"actor": daemon, "attempt": 1, "body": "The answer of a deposed daemon."})
		}},
		{route: "POST /api/v1/issues/{key}/comments", before: askAQuestion, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, issuePath+"/comments", 2,
				map[string]any{"actor": daemon, "body": "A reply of a deposed daemon on the ask.", "ask_id": ask})
		}},
		{route: "POST /api/v1/issues/{key}/comments", also: "a reply in a comment's thread", before: openAThread, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, issuePath+"/comments", 2,
				map[string]any{"actor": daemon, "body": "A reply of a deposed daemon in the thread.", "reply_to": root})
		}},
		{route: "POST /api/v2/issues/{key}/comments", before: askAQuestion, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, issuePathV2+"/comments", 2,
				map[string]any{"actor": daemon, "body": "A reply of a deposed daemon on the ask.", "ask_id": ask})
		}},
		{route: "POST /api/v2/issues/{key}/comments", also: "a reply in a comment's thread", before: openAThread, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, issuePathV2+"/comments", 2,
				map[string]any{"actor": daemon, "body": "A reply of a deposed daemon in the thread.", "reply_to": root})
		}},
		{route: "POST /api/v2/issues/{key}/notice-comments", key: "a-deposed-daemons-notice",
			request: write(http.MethodPost, "/api/v2/issues/"+issue.Key+"/notice-comments", map[string]any{
				"body": "A notice of a deposed daemon.\n\n<!-- legion-outbox:41 -->", "actor": daemon,
			})},
		{route: "POST /api/v1/issues/{key}/comments", also: "a comment that mentions a role", key: "a-deposed-daemons-comment",
			request: write(http.MethodPost, issuePath+"/comments",
				map[string]any{"actor": daemon, "body": "[@Reviewer](dispatch://role/reviewer), a deposed daemon posts this."})},
		{route: "POST /api/v2/issues/{key}/comments", also: "a comment that mentions a role, under an Idempotency-Key", key: "a-deposed-daemons-v2-comment",
			request: write(http.MethodPost, issuePathV2+"/comments",
				map[string]any{"actor": daemon, "body": "[@Reviewer](dispatch://role/reviewer), a deposed daemon posts this."})},
		{route: "POST /api/v1/projects/{key}/delivery-rank", reads: true, request: write(http.MethodPost, "/api/v1/projects/"+fenceTestProject+"/delivery-rank",
			map[string]any{"returned": []string{}, "starting": []string{issue.Key}})},
		{route: "POST /api/v2/projects/{key}/delivery-rank", reads: true, request: write(http.MethodPost, "/api/v2/projects/"+fenceTestProject+"/delivery-rank",
			map[string]any{"returned": []string{}, "starting": []string{issue.Key}})},
		{route: "POST /api/v2/projects/{key}/legion-outages", key: "a-deposed-daemons-outage-join",
			request: write(http.MethodPost, outagePath, outageJoin(1, 1))},
		{route: "POST /api/v2/projects/{key}/legion-outages", also: "a join of an open outage", key: "a-deposed-daemons-second-outage-join",
			before: openOutage, request: write(http.MethodPost, outagePath, outageJoin(2, 2))},
		{route: "POST /api/v2/projects/{key}/legion-outages", also: "an outage's end", key: "a-deposed-daemons-outage-end",
			before: openOutage, request: write(http.MethodPost, outagePath, map[string]any{"action": "end", "item": 2, "effect": 3})},
		{route: "POST /api/v2/issues/{key}/handoffs", key: "a-deposed-daemons-handoff",
			request: write(http.MethodPost, "/api/v2/issues/"+issue.Key+"/handoffs", map[string]any{
				"phase": "implement", "body": `{"head":"abc"}`, "step_session": "ses-a-deposed-implementer",
			})},
		{route: "POST /api/v2/issues/{key}/messages", also: "under an Idempotency-Key", key: "a-deposed-daemons-keyed-message",
			request: write(http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{"body": "A keyed notice of a deposed daemon."})},
		{route: "PUT /api/v2/issues/{key}/role-holder-session-set", also: "under an Idempotency-Key", key: "a-deposed-daemons-keyed-role-holder-set",
			request: publishSessionSet},
		{route: "POST /api/v2/issues/{key}/artifacts", also: "a new text of a document whose approval is asked", before: func(t *testing.T) {
			apitest.WantStatus(t, "the daemon's first text of close-wait.md", rig.Serve(rig.daemonWrite(t, http.MethodPost, issuePathV2+"/artifacts", 2,
				closeWaitUpload("# Close wait\n\nTwo checks are open.\n\nOne child is open.\n"))), http.StatusCreated)
			closeWait = apitest.ArtifactIDNamed(t, rig.Handler, issuePath+"/artifacts", "close-wait.md")
			apitest.RequestApproval(t, rig.Handler, closeWait)
		}, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, issuePathV2+"/artifacts", 2, apitest.WithFields(closeWaitUpload("# Close wait\n\nOne check is open.\n"),
				map[string]any{"precondition": apitest.UploadBase(t, rig.Handler, closeWait), "delete_count": 0}))
		}},
		{route: "POST /api/v1/issues/{key}/artifacts", also: "a file", file: file, request: func(t *testing.T) *http.Request {
			request := rig.caller.PresentingUpload(t, issuePath+"/artifacts", fenceDaemonTokenOf(fenceTestProject), "notes.bin", "application/octet-stream", file)
			request.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/2")
			return request
		}},
	}
}

func (rig *fenceRig) requireARaiseRefusesWrite(t *testing.T, memory *filestest.Memory, patterns *http.ServeMux, name string, write fenceRouteWrite) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "FENCEA's fence back at 2", `update legion_fences set epoch = 2 where project_key = $1`, fenceTestProject)
	if write.before != nil {
		write.before(t)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	checks, objects := rig.checkCounts(t), memory.Len()
	reached, release := rig.check.arm(t)
	request := write.request(t)
	if _, sent := patterns.Handler(request); sent != write.route {
		t.Errorf("the row of %s sends %s %s, a request of the route %q", name, request.Method, request.URL.Path, sent)
	}
	if write.key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, write.key)
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read the body of %s: %v", name, err)
	}
	sameWrite := func(epoch int64) *http.Request {
		t.Helper()
		same := request.Clone(t.Context())
		same.Body = io.NopCloser(bytes.NewReader(body))
		signed := rig.caller.Caller.Signed(t, same.Method, apitest.TestServerURL+same.URL.RequestURI(), fenceDaemonTokenOf(fenceTestProject))
		same.Header.Set("Authorization", signed.Header.Get("Authorization"))
		same.Header.Set("DPoP", signed.Header.Get("DPoP"))
		same.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/"+strconv.FormatInt(epoch, 10))
		return same
	}
	answered := rig.sent(sameWrite(2))
	testwait.UntilBeforeAnswer(t, "the write passed the first check", name, answered, func() (bool, bool) {
		select {
		case <-reached:
			return true, true
		default:
			return false, false
		}
	})
	requireFenceAnswer(t, name+": the raise to 3 at /api/internal while the write is held",
		rig.Serve(rig.raiseAt(t, "/api/internal/projects/"+fenceTestProject+"/fence", fenceDaemonTokenOf(fenceTestProject), 3, "")), fenceTestProject, 3)
	before := apitest.DatabaseFingerprint(t, rig.Database)
	release()
	held := testwait.Receive(t, name+": the held write", answered)
	if write.reads {
		apitest.WantStatus(t, name+": the held computation once the fence stands at 3", held, http.StatusOK)
		if write.admitted != nil {
			write.admitted(t, held)
		}
	} else if held.Code != http.StatusConflict || apitest.DecodeBody[apitest.RefusalAnswer](t, held).Code != contracts.StaleEpochCode {
		t.Errorf("%s: the held write once the fence stands at 3 answered %d %s, want 409 %s", name, held.Code, held.Body.String(), contracts.StaleEpochCode)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	after := apitest.DatabaseFingerprint(t, rig.Database)
	apitest.AssertUnchanged(t, name, before, after)
	switch stored := memory.Len() - objects; {
	case write.file == nil && stored != 0:
		t.Errorf("%s: the file store holds %d objects more, want none", name, stored)
	case write.file != nil && stored > 1:
		t.Errorf("%s: the file store holds %d objects more, want at most the upload's", name, stored)
	case write.file != nil:
		sha := files.SHA256(write.file)
		if named := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where sha256 = $1`, sha); named != 0 {
			t.Errorf("%s: %d versions name the refused upload's object, want none", name, named)
		}
	}
	const refusals = "transaction/stale_epoch"
	moved := map[string]int64{"request/passed": 1}
	if !write.reads {
		moved[refusals] = 1
	}
	rig.requireChecksCounted(t, name, checks, moved)
	if write.admitted == nil || t.Failed() {
		return
	}

	send := func(what string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, name+": "+what, rig.Serve(sameWrite(3)), http.StatusOK)
	}
	first := send("the new leader's same write")
	if apitest.Replayed(first) {
		t.Errorf("%s: the new leader's write was answered from the refused one's key: %s", name, first.Body.String())
	}
	write.admitted(t, first)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	stored := apitest.DatabaseFingerprint(t, rig.Database)
	repeat := send("the new leader's repeat")
	if write.key != "" && (!apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String()) {
		t.Errorf("%s: the repeat under the key answered %s (replayed %v), want the first answer replayed, %s", name, repeat.Body.String(), apitest.Replayed(repeat), first.Body.String())
	}
	write.admitted(t, repeat)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	repeated := apitest.DatabaseFingerprint(t, rig.Database)
	for _, state := range []map[string]string{after, stored, repeated} {
		delete(state, "dpop_proofs")
	}
	if write.reads {
		apitest.AssertUnchanged(t, name+", from the new leader", after, stored)
	}
	apitest.AssertUnchanged(t, name+", repeated by the new leader", stored, repeated)
}

// TestAWriteQueuedBehindARaiseReadsTheRaisedFence: a raise of FENCEA's fence
// from 2 to 3, held at AfterRaiseGate once it holds the gate exclusively and before it commits; an
// epoch-2 write of FENCEA's daemon passes the first check, which reads the fence at 2, and its
// transaction's step queues on the gate. Released, the raise commits 3, and the write's step,
// whose read of the fence is a statement of its own after the gate was granted, reads 3: the write
// answers 409 STALE_EPOCH and stores nothing of its own. A step that took the gate and read the
// fence in one statement would read the snapshot it took before its wait, the fence at 2, and store
// the write.
func TestAWriteQueuedBehindARaiseReadsTheRaisedFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	checks := rig.checkCounts(t)
	writeServer, writeBackend := rig.oneConnectionServer(t)
	reached, release := rig.raise.arm(t)
	raise := rig.sent(rig.raiseBy(t, fenceTestProject, 3))
	testwait.Receive(t, "the raise to 3 to hold the gate", reached)
	write := sentThrough(writeServer, rig.publishRequest(t, fenceTestProject, 2, "ses-queued-behind-the-raise", ""))
	awaitFenceLockWait(t, rig.Database, writeBackend, legion.FenceGateNamespace, "the epoch-2 write's step behind the raise's gate", write)
	release()
	requireFenceAnswer(t, "the raise to 3", testwait.Receive(t, "the raise to 3", raise), fenceTestProject, 3)
	requireFenceRefusal(t, "the epoch-2 write queued behind the raise", testwait.Receive(t, "the queued write", write),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused write stored the tester %q, want none", got)
	}
	rig.requireChecksCounted(t, "the queued write", checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
}

func TestTheRefusalAboveTheFenceNamesTheRaiseThatAdmitsTheWrite(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	publish := func() *httptest.ResponseRecorder {
		return rig.Serve(rig.publishRequest(t, fenceTestProject, 1, "ses-above-the-fence", ""))
	}
	message := requireFenceRefusal(t, "the write above the fence", publish(), http.StatusConflict, contracts.EpochNotRaisedCode, "")
	_, named, _ := strings.Cut(message, "(PUT ")
	path, _, found := strings.Cut(named, ")")
	if !found {
		t.Fatalf("the refusal %q names no PUT that raises the fence", message)
	}
	raise := rig.caller.Presenting(t, http.MethodPut, path, fenceDaemonTokenOf(fenceTestProject), map[string]any{"epoch": 1})
	requireFenceAnswer(t, "the raise at the path that the refusal names, "+path, rig.Serve(raise), fenceTestProject, 1)
	apitest.WantStatus(t, "the write once the fence is raised to its epoch", publish(), http.StatusOK)
}

// TestTheFirstRaiseCutsAnUnfencedWrite: a write of FENCEA's daemon that names no epoch while the
// fence stands at 0 passes the first check unfenced and is held there (AfterFenceCheck). The
// project's first raise, to 1, is taken; released, the write's transaction, whose step runs at
// epoch 0, is refused at that step: the write answers 409 STALE_EPOCH and stores nothing of its own.
func TestTheFirstRaiseCutsAnUnfencedWrite(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	checks := rig.checkCounts(t)
	request := rig.publishRequest(t, fenceTestProject, 0, "ses-unfenced-before-the-first-raise", "")
	request.Header.Del(contracts.LegionEpochHeader)
	reached, release := rig.check.arm(t)
	write := rig.sent(request)
	testwait.Receive(t, "the unfenced write to pass the first check", reached)
	requireFenceAnswer(t, "the project's first raise, to 1", rig.Serve(rig.raiseBy(t, fenceTestProject, 1)), fenceTestProject, 1)
	release()
	requireFenceRefusal(t, "the unfenced write once the fence stands at 1", testwait.Receive(t, "the held write", write),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused unfenced write stored the tester %q, want none", got)
	}
	rig.requireChecksCounted(t, "the unfenced write", checks, map[string]int64{"request/unfenced": 1, "transaction/stale_epoch": 1})
}

// TestAStepsRefusalIsLoggedWithTheProjectTheEpochAndTheFence: an epoch-2 write of FENCEA's daemon
// passes the first check at fence 2 and is held there (AfterFenceCheck); FENCEA's fence is raised
// to 3, and released, the write's transaction is refused at its step. That refusal writes one line
// of LegionFenceRefusedMessage naming the route, the project, epoch 2, fence 3, STALE_EPOCH and
// check="transaction", which the first check's refusal does not add to its own line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAStepsRefusalIsLoggedWithTheProjectTheEpochAndTheFence(t *testing.T) {
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	reached, release := rig.check.arm(t)
	write := rig.sent(rig.publishRequest(t, fenceTestProject, 2, "ses-refused-at-its-step", ""))
	testwait.Receive(t, "the epoch-2 write to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the write is held", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the epoch-2 write once the fence stands at 3", testwait.Receive(t, "the held write", write),
		http.StatusConflict, contracts.StaleEpochCode, "")
	var refusals []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == requestkit.LegionFenceRefusedMessageForTest {
			refusals = append(refusals, line)
		}
	}
	want := map[string]any{
		"route": "PUT /api/v2/issues/{key}/role-holder-set", "project": fenceTestProject, "epoch": float64(2), "named": true,
		"fence": float64(3), "code": contracts.StaleEpochCode, "check": requestkit.FenceCheckTransactionForTest,
	}
	if len(refusals) != 1 || refusals[0]["level"] != "INFO" {
		t.Fatalf("the step's refusal logged %v, want one INFO line holding %v", refusals, want)
	}
	for field, value := range want {
		if refusals[0][field] != value {
			t.Errorf("the step's refusal line holds %s=%v, want %v (the line: %v)", field, refusals[0][field], value, refusals[0])
		}
	}
}

// TestAWriteWhoseBrokerTokenDidNotResolveCountsNoCheck: a write that carries Legion-Epoch on a
// broker-issued token the broker holds no live answer for is not known to be a daemon's or another
// caller's, so the fence's first check counts nothing of it, and the layer that resolves its
// caller refuses it 401. A person's write that carries the header, known to be no daemon's, is
// counted ignored and stored.
func TestAWriteWhoseBrokerTokenDidNotResolveCountsNoCheck(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	path := "/api/v1/issues/" + rig.issues[fenceTestProject]
	body := map[string]any{"status": "in_progress"}

	checks := rig.checkCounts(t)
	unresolved := rig.caller.Presenting(t, http.MethodPatch, path, "a-token-the-broker-holds-no-live-answer-for", body)
	unresolved.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/1")
	if response := rig.Serve(unresolved); response.Code != http.StatusUnauthorized {
		t.Fatalf("the write whose broker token did not resolve answered %d %s, want 401", response.Code, response.Body.String())
	}
	rig.requireChecksCounted(t, "the write whose broker token did not resolve", checks, map[string]int64{})

	checks = rig.checkCounts(t)
	person := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, path, body, "", ""), apitest.BrokerTestPerson)
	person.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/1")
	apitest.WantStatus(t, "the person's write that carries the header", rig.Serve(person), http.StatusOK)
	rig.requireChecksCounted(t, "the person's write that carries the header", checks, map[string]int64{"request/ignored": 1})
}

// TestARaiseBetweenTwoTransactionsKeepsTheFirst: a close of an issue whose
// spec owes a settlement (an ask block; the settle delay is an hour, so only the close settles it),
// sent by FENCEA's daemon at FENCEA/2, settles the spec in a transaction of its own
// (SettleIssueBeforeClose), which passes its step and commits: the block's ask opened, and a live
// edit made before the close, which no version holds yet, saved at a new version of the spec (its
// pending settlement's row gone). The close is held there (AfterCloseSettlement), before its own
// transaction opens. FENCEA's fence is raised to 3; released, the close's transaction is refused at
// its step: the close answers 409 STALE_EPOCH, the issue stays open, what the settlement
// committed stays, the new version with the edit included, and every row DatabaseFingerprint reads
// is as it stood once the raise had answered.
func TestARaiseBetweenTwoTransactionsKeepsTheFirst(t *testing.T) {
	t.Parallel()
	rig := newFenceRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	issue := apitest.CreatedIssue(t, "file an issue whose spec owes a settlement", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "An issue a deposed daemon closes", "spec": apitest.CloseDecision, "force": true,
	}))
	spec := issue.PrimaryArtifactID
	versionsOf := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where artifact_id = $1`, spec)
	}
	versions := versionsOf()
	asksOf := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from asks where issue_key = $1`, issue.Key)
	}
	owed := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from doc_settlements_pending where artifact_id = $1`, spec)
	}
	const edited = "A line only the settlement saves."
	if err := apitest.InsertLiveBlocks(rig.Database, rig.Deps.Docs, spec, edited+"\n", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
		t.Fatalf("edit the spec live: %v", err)
	}
	savedEdit := func() bool {
		t.Helper()
		var markdown string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1`, spec).Scan(&markdown); err != nil {
			t.Fatalf("read the spec's newest version: %v", err)
		}
		return strings.Contains(markdown, edited)
	}
	asks := asksOf()
	if rows, at := owed(), versionsOf(); rows != 1 || at != versions || savedEdit() {
		t.Fatalf("before the close the spec owes %d settlements at %d versions (edit saved: %t), want one owed at %d versions with the edit unsaved", rows, at, savedEdit(), versions)
	}
	reached := make(chan struct{})
	released, release := apitest.HeldUntilReleased(t)
	var held atomic.Bool
	rig.Served.Hooks.AfterCloseSettlement = func(_ context.Context, key string) {
		if key == issue.Key && held.CompareAndSwap(false, true) {
			close(reached)
			<-released
		}
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	checks := rig.checkCounts(t)
	closed := rig.sent(rig.daemonWrite(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, 2, map[string]any{
		"status": "done", "actor": apitest.DaemonSessionOf(fenceTestProject),
	}))
	testwait.Receive(t, "the close to settle the spec", reached)
	settledAsks := asksOf()
	if settledAsks != asks+1 || owed() != 0 || versionsOf() != versions+1 || !savedEdit() {
		t.Fatalf("the close's settlement left the issue with %d asks and the spec owing %d settlements at %d versions (edit saved: %t), want %d asks, none owed, %d versions, the newest holding the edit",
			settledAsks, owed(), versionsOf(), savedEdit(), asks+1, versions+1)
	}
	requireFenceAnswer(t, "the raise to 3 between the settlement and the close", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	before := apitest.DatabaseFingerprint(t, rig.Database)
	release()
	requireFenceRefusal(t, "the close once the fence stands at 3", testwait.Receive(t, "the close", closed), http.StatusConflict, contracts.StaleEpochCode, "")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	apitest.AssertUnchanged(t, "the close, after its settlement", before, apitest.DatabaseFingerprint(t, rig.Database))
	var status string
	var closedAt *time.Time
	if err := rig.Database.Pool.QueryRow(context.Background(), `select status, closed_at from issues where key = $1`, issue.Key).Scan(&status, &closedAt); err != nil {
		t.Fatalf("read %s: %v", issue.Key, err)
	}
	if status == "done" || closedAt != nil {
		t.Errorf("the refused close left %s %s, closed at %v, want it open", issue.Key, status, closedAt)
	}
	if afterAsks, afterOwed, after := asksOf(), owed(), versionsOf(); afterAsks != settledAsks || afterOwed != 0 || after != versions+1 || !savedEdit() {
		t.Errorf("after the refused close the issue holds %d asks and the spec owes %d settlements at %d versions (edit saved: %t), want the settlement's %d asks, none owed, %d versions, the newest holding the edit",
			afterAsks, afterOwed, after, savedEdit(), settledAsks, versions+1)
	}
	rig.requireChecksCounted(t, "the close", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 1})
}

// TestEveryBookkeepingTransactionOfADaemonWriteIsFenced: each bookkeeping transaction below, which
// a daemon write opens aside from the request (store.AsideFromRequest) or whose record holds no
// write, still runs the fence's step, and one that wrote is refused under a raise with the fence's
// STALE_EPOCH and stores nothing.
//
//   - writeNearCopyCheckApart's, insertRelatedChecks' and persistSuggestions', the records of the
//     near-copy gate, of the related-item check and of the items the check offered, that an issue
//     create writes once its own transaction has committed, POST /api/v1/issues by FENCEA's daemon:
//     the create's transaction held at AfterFenceGate makes a raise from 3 to 4 wait on the gate,
//     which it takes the moment the create commits, so each record's transaction, which asks for
//     the gate after, reads 4 and is refused at its step: the issue is created with the related
//     items it offered, and no near_copy_checks, related_checks or write_suggestions row records
//     its checks. Then a create whose near-copy record's first attempt, and the persistSuggestions
//     transaction that runs before the related-check record on the same bounded context, cannot
//     pass the gate, which a raise from 4 to 5 holds (AfterRaiseGate), before the server's fake
//     clock moves to their bound; the related-check record's first attempt then begins on that
//     expired context and fails before any statement. Each of the two records is retried in the
//     background (RetryRecord; persistSuggestions logs its failure and is not retried); released,
//     the raise commits 5, and each retry, which takes the create's fence step over, reads 5 and is
//     refused: no row of either commits after the raise returned.
//
// A control of each at the fence's own epoch, with no raise, stores the near-copy check, the
// related check and a row for each item the check offered, so each refusal is the fence's.
func TestEveryBookkeepingTransactionOfADaemonWriteIsFenced(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newFenceRigOn(t, testserver.TestServerOptions{Clock: fake, Settle: time.Hour})
	requireFenceAnswer(t, "the raise to 3", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	daemon := apitest.DaemonSessionOf(fenceTestProject)

	create := func(t *testing.T, title string, epoch int64) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, "/api/v1/issues", epoch, map[string]any{
			"project": fenceTestProject, "title": title, "force": true, "actor": daemon,
		})
	}
	recorded := func(key string) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from related_checks where source_issue_key = $1`, key)
	}
	gated := func(key string) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from near_copy_checks where issue_key = $1`, key)
	}
	suggested := func(key string) int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from write_suggestions where source_issue_key = $1`, key)
	}
	offered := func(t *testing.T, what string, answer *httptest.ResponseRecorder) int64 {
		t.Helper()
		suggestions := testserver.CreatedSuggestions(t, answer)
		if len(suggestions.Related) == 0 {
			t.Fatalf("%s answered %s, want related issues it offers, so there is a record of them to store or refuse", what, answer.Body.String())
		}
		return int64(len(suggestions.Related) + len(suggestions.OtherProjects))
	}
	apitest.CreatedIssue(t, "the create the next ones are offered", rig.Serve(create(t, "A create whose check offers it to the next", 3)))
	testserver.AwaitBackgroundWrites(t, rig.Served)
	checks := rig.checkCounts(t)
	answered := rig.Serve(create(t, "A create whose check is recorded", 3))
	control := apitest.CreatedIssue(t, "the daemon's create at the fence", answered)
	if rows, want := suggested(control.Key), offered(t, "the daemon's create at the fence", answered); rows != want {
		t.Fatalf("the daemon's create at the fence left %d write_suggestions rows of %s, want the %d it offered", rows, control.Key, want)
	}
	if rows := recorded(control.Key); rows != 1 {
		t.Fatalf("the daemon's create at the fence left %d related_checks rows of %s, want its check's one", rows, control.Key)
	}
	if rows := gated(control.Key); rows != 1 {
		t.Fatalf("the daemon's create at the fence left %d near_copy_checks rows of %s, want the gate's one", rows, control.Key)
	}
	rig.requireChecksCounted(t, "the daemon's create at the fence", checks, map[string]int64{"request/passed": 1, "transaction/passed": 4})
	testserver.AwaitBackgroundWrites(t, rig.Served)
	checks = rig.checkCounts(t)
	raiseServer, raiseBackend := rig.oneConnectionServer(t)
	reached, release := rig.step.arm(t)
	created := rig.sent(create(t, "A create whose check a raise overtakes", 3))
	testwait.Receive(t, "the create's transaction to hold the gate", reached)
	raise := sentThrough(raiseServer, rig.raiseBy(t, fenceTestProject, 4))
	awaitFenceLockWait(t, rig.Database, raiseBackend, legion.FenceGateNamespace, "the raise to 4 while the create's transaction holds the gate", raise)
	release()
	answered = testwait.Receive(t, "the create", created)
	offered(t, "the create a raise overtakes", answered)
	overtaken := apitest.CreatedIssue(t, "the create a raise overtakes", answered)
	requireFenceAnswer(t, "the raise to 4", testwait.Receive(t, "the raise to 4", raise), fenceTestProject, 4)
	if rows := recorded(overtaken.Key); rows != 0 {
		t.Errorf("the record of %s's check committed %d related_checks rows after the raise to 4 returned, want none", overtaken.Key, rows)
	}
	if rows := suggested(overtaken.Key); rows != 0 {
		t.Errorf("the record of what %s's create offered committed %d write_suggestions rows after the raise to 4 returned, want none", overtaken.Key, rows)
	}
	if rows := gated(overtaken.Key); rows != 0 {
		t.Errorf("the near-copy gate's record of %s committed %d near_copy_checks rows after the raise to 4 returned, want none", overtaken.Key, rows)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	rig.requireChecksCounted(t, "the create a raise overtakes", checks,
		map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 3})

	checks = rig.checkCounts(t)
	raiseServer, raiseBackend = rig.oneConnectionServer(t)
	reached, release = rig.step.arm(t)
	created = rig.sent(create(t, "A create whose records are retried behind a raise", 4))
	testwait.Receive(t, "the create's transaction to hold the gate", reached)
	raiseHolds, commitRaise := rig.raise.arm(t)
	raise = sentThrough(raiseServer, rig.raiseBy(t, fenceTestProject, 5))
	awaitFenceLockWait(t, rig.Database, raiseBackend, legion.FenceGateNamespace, "the raise to 5 while the create's transaction holds the gate", raise)
	release()
	testwait.Receive(t, "the raise to 5 to hold the gate", raiseHolds)
	nearCopyEnd := fake.Now().Add(graphkit.NearCopyRecordTimeoutForTest)
	fake.AwaitArmedAt(t, "the bound of the near-copy record's first attempt", nearCopyEnd)
	fake.Set(nearCopyEnd)
	relatedEnd := nearCopyEnd.Add(searchkit.RelatedRecordTimeoutForTest)
	fake.AwaitArmedAt(t, "the bound of the related-check record's first attempt", relatedEnd)
	fake.Set(relatedEnd)
	answered = testwait.Receive(t, "the create", created)
	offered(t, "the create whose records are retried", answered)
	retried := apitest.CreatedIssue(t, "the create whose records are retried", answered)
	commitRaise()
	requireFenceAnswer(t, "the raise to 5", testwait.Receive(t, "the raise to 5", raise), fenceTestProject, 5)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	if rows := recorded(retried.Key); rows != 0 {
		t.Errorf("the retried record of %s's check committed %d related_checks rows after the raise to 5 returned, want none", retried.Key, rows)
	}
	if rows := gated(retried.Key); rows != 0 {
		t.Errorf("the near-copy gate's retried record of %s committed %d near_copy_checks rows after the raise to 5 returned, want none", retried.Key, rows)
	}
	if rows := suggested(retried.Key); rows != 0 {
		t.Errorf("the record of what %s's create offered committed %d write_suggestions rows after the raise to 5 returned, want none", retried.Key, rows)
	}
	rig.requireChecksCounted(t, "the create whose records are retried", checks,
		map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 2})
}

// TestARefusedConditionalEditStoresNothingAndGivesItsTurnBack: FENCEA's daemon edits a document
// with a precondition at FENCEA/2 (POST /api/v1/artifacts/{id}/edits). Held after the first check,
// the fence is raised from 2 to 3, so the edit's one transaction, which has its turn at the
// document, is refused at its step: the edit answers 409 STALE_EPOCH and the document is as it
// was. An edit of the same document at 3 is then stored, which waits for ever behind a refused
// edit that kept its turn.
func TestARefusedConditionalEditStoresNothingAndGivesItsTurnBack(t *testing.T) {
	t.Parallel()
	rig := newFenceRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.issues[fenceTestProject], "notes.md", "before\n").Artifact.ID
	edit := func(epoch int64, with string) *http.Request {
		return rig.daemonWrite(t, http.MethodPost, "/api/v2/artifacts/"+notes+"/edits", epoch, map[string]any{
			"ops":          []map[string]string{{"op": "replace", "find": "before", "with": with}},
			"precondition": map[string]string{"document": apitest.ReadDocumentPrecondition(t, rig.Handler, notes).Token},
			"actor":        apitest.DaemonSessionOf(fenceTestProject),
		})
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	checks := rig.checkCounts(t)
	reached, release := rig.check.arm(t)
	edited := rig.sent(edit(2, "refused"))
	testwait.Receive(t, "the conditional edit to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the edit is held", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the conditional edit once the fence stands at 3", testwait.Receive(t, "the conditional edit", edited),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if text := apitest.ReadDocumentPrecondition(t, rig.Handler, notes).Markdown; text != "before\n" {
		t.Errorf("the refused edit left the document %q, want %q as before it", text, "before\n")
	}
	rig.requireChecksCounted(t, "the refused conditional edit", checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
	checks = rig.checkCounts(t)
	stored := testwait.Receive(t, "the edit at the fence, behind the refused one", rig.sent(edit(3, "after")))
	apitest.WantStatus(t, "the daemon's conditional edit at the fence", stored, http.StatusOK)
	rig.requireChecksCounted(t, "the daemon's conditional edit at the fence", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1})
	if text := apitest.ReadDocumentPrecondition(t, rig.Handler, notes).Markdown; text != "after\n" {
		t.Errorf("after the edit at the fence the document is %q, want %q", text, "after\n")
	}
}

// TestAStaleEpochAtCommitIsAnsweredOnce: a keyed daemon write whose commit the fence refuses
// answers 409 STALE_EPOCH once and runs its handler once. FENCEA's daemon publishes its role
// holders at FENCEA/2 under an Idempotency-Key (PUT /api/v2/issues/{key}/role-holder-set, whose
// handler writes in one transaction); held after the first check, before the keyed layer claims
// the key, the fence is raised from 2 to 3, so the write's transaction is refused at its step
// before its COMMIT. The refusal is the handler's answer, and nothing runs the handler again for
// it: the write answers 409 STALE_EPOCH, its key's row is gone, nothing of the write is stored, and
// the fence counts one transaction refused, which each further run of the handler would count
// again.
func TestAStaleEpochAtCommitIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	const key, session = "a-keyed-daemon-write-refused-at-its-commit", "ses-refused-at-its-commit"
	checks := rig.checkCounts(t)
	reached, release := rig.check.arm(t)
	written := rig.sent(rig.publishRequest(t, fenceTestProject, 2, session, key))
	testwait.Receive(t, "the keyed write to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the keyed write is held", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	release()
	refused := testwait.Receive(t, "the keyed write", written)
	requireFenceRefusal(t, "the keyed write once the fence stands at 3", refused, http.StatusConflict, contracts.StaleEpochCode, "")
	if got := refused.Header().Get("Content-Type"); got != apirefusal.ProblemContentType {
		t.Errorf("the refused keyed write answered Content-Type %q, want %q", got, apirefusal.ProblemContentType)
	}
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused keyed write stored the tester %q, want none", got)
	}
	if rows := rig.keyRows(t, key); rows != 0 {
		t.Errorf("the refused write left %d rows of its key, want none", rows)
	}
	rig.requireChecksCounted(t, "the keyed write refused at its commit", checks,
		map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
}

// TestAStaleEpochAtCommitIsAnsweredOnceThoughAnInstallMeetsTheWait: a daemon's message
// (POST /api/v2/issues/{key}/messages, whose handler runs again when a block schema is installed
// before its write is stored) waits at its commit behind a raise from 2 to 3 that holds the gate, and
// a schema is installed during that wait. Once the raise commits, the write answers 409 STALE_EPOCH
// from the one run of its handler: the fence counts one transaction refused, no message is stored and
// the key keeps no row. A message stored before under another key has recorded the session's use, so
// the transaction that waits is the message's own.
//
//nolint:paralleltest // it installs a process-wide block schema.
func TestAStaleEpochAtCommitIsAnsweredOnceThoughAnInstallMeetsTheWait(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	message := func(key string) *http.Request {
		request := rig.daemonWrite(t, http.MethodPost, "/api/v2/issues/"+rig.issues[fenceTestProject]+"/messages", 2,
			map[string]any{"body": "A notice of the daemon."})
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return request
	}
	apitest.WantStatus(t, "the message before the raise", rig.Serve(message("a-message-before-the-raise")), http.StatusCreated)
	stored := func() int64 { return apitest.CountRows(t, rig.Database, `select count(*) from comments`) }
	messages, checks := stored(), rig.checkCounts(t)
	var runs atomic.Int64
	*api.ServerDecodedWriteSteppedForTest(rig.Served) = func() { runs.Add(1) }

	const key = "a-message-behind-the-raise"
	reached, release := rig.raise.arm(t)
	raise := rig.sent(rig.raiseBy(t, fenceTestProject, 3))
	testwait.Receive(t, "the raise to 3 to hold the gate", reached)
	written := rig.sent(message(key))
	borrowedWaitForGate(t, rig.Database.Pool, "the message", written, 0)
	if err := pmdoc.Install(apitest.SchemaWithAttribute(t, "check", "surface", apitest.HideFromMarkdown)); err != nil {
		t.Fatalf("install a schema while the message waits at the gate: %v", err)
	}
	release()
	requireFenceAnswer(t, "the raise to 3", testwait.Receive(t, "the raise to 3", raise), fenceTestProject, 3)
	requireFenceRefusal(t, "the message behind the raise", testwait.Receive(t, "the message", written),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if got := runs.Load(); got != 1 {
		t.Errorf("the message's handler ran %d times, want once", got)
	}
	if got := stored(); got != messages {
		t.Errorf("the refused message left %d messages, want %d", got, messages)
	}
	if rows := rig.keyRows(t, key); rows != 0 {
		t.Errorf("the refused message left %d rows of its key, want none", rows)
	}
	rig.requireChecksCounted(t, "the message behind the raise", checks,
		map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
}

// TestARefusalAtCommitLeavesTheKeyToTheNewLeader: an Idempotency-Key keeps no 409 STALE_EPOCH that a
// daemon write gets at its commit, since the refusal holds for that write's epoch alone and the next
// leader sends an outbox row's write again under the same key.
//
//   - Where no part of the write had marked its key, the key keeps no row, the new leader's repeat runs
//     and is stored, and a second repeat is answered the first one's answer: a write below a raised fence,
//     and one that names no epoch and that the first raise overtakes. The controls repeat it under
//     another key, and after a refusal by the first check.
//   - A status change that had committed a step before the raise keeps that step under its key, and the
//     repeat runs only the steps it owes.
//   - A write that had marked its key on a route that does not resume keeps the mark, so the repeat
//     answers 409 KEY_COMMITTED and runs nothing.
func TestARefusalAtCommitLeavesTheKeyToTheNewLeader(t *testing.T) {
	t.Parallel()
	const key, session = "outbox-row-1", "ses-of-the-outbox-row"
	for _, row := range []struct {
		name          string
		stood, raised int64
		atCommit      bool
		again         string
	}{
		{name: "refused at its commit", stood: 2, raised: 3, atCommit: true, again: key},
		{name: "naming no epoch and overtaken by the first raise", raised: 1, atCommit: true, again: key},
		{name: "control: refused at its commit and repeated under another key", stood: 2, raised: 3, atCommit: true, again: "outbox-row-2"},
		{name: "control: refused by the first check", stood: 2, raised: 3, again: key},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newFenceRig(t)
			old := rig.publishRequest(t, fenceTestProject, row.stood, session, key)
			if row.stood == 0 {
				old.Header.Del(contracts.LegionEpochHeader)
			} else {
				requireFenceAnswer(t, "the old leader's raise", rig.Serve(rig.raiseBy(t, fenceTestProject, row.stood)), fenceTestProject, row.stood)
			}
			raise := func() {
				t.Helper()
				requireFenceAnswer(t, "the new leader's raise", rig.Serve(rig.raiseBy(t, fenceTestProject, row.raised)), fenceTestProject, row.raised)
			}
			var refused *httptest.ResponseRecorder
			if row.atCommit {
				reached, release := rig.check.arm(t)
				written := rig.sent(old)
				testwait.Receive(t, "the old leader's write to pass the first check", reached)
				raise()
				release()
				refused = testwait.Receive(t, "the old leader's write", written)
			} else {
				raise()
				refused = rig.Serve(old)
			}
			requireFenceRefusal(t, "the old leader's write", refused, http.StatusConflict, contracts.StaleEpochCode, "")
			if rows := rig.keyRows(t, key); rows != 0 {
				t.Errorf("the refused write left %d rows of its key, want none", rows)
			}
			repeat := apitest.WantStatus(t, "the new leader's repeat", rig.Serve(rig.publishRequest(t, fenceTestProject, row.raised, session, row.again)), http.StatusOK)
			if apitest.Replayed(repeat) || rig.tester(t, fenceTestProject) != session {
				t.Errorf("the new leader's repeat (replayed %v) left the tester %q, want it run and %q stored", apitest.Replayed(repeat), rig.tester(t, fenceTestProject), session)
			}
			second := apitest.WantStatus(t, "a second repeat", rig.Serve(rig.publishRequest(t, fenceTestProject, row.raised, session, row.again)), http.StatusOK)
			if !apitest.Replayed(second) || second.Body.String() != repeat.Body.String() {
				t.Errorf("a second repeat answered %s (replayed %v), want the first repeat's answer replayed, %s", second.Body.String(), apitest.Replayed(second), repeat.Body.String())
			}
		})
	}

	for _, row := range []struct {
		name       string
		raiseAfter int
	}{
		{"a status change that had committed a step", 1},
		{"a status change that had committed every step and not its closing comment", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newFenceRig(t)
			requireFenceAnswer(t, "the old leader's raise", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
			parent := rig.issues[fenceTestProject]
			child := apitest.CreatedIssue(t, "file a child of "+parent, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": fenceTestProject, "title": "The part of the work that closes first", "parent": parent, "force": true,
			})).Key
			var steps []int
			rig.Served.Hooks.StatusChangeAfterStep = func(_ context.Context, step int) {
				steps = append(steps, step)
				if len(steps) == row.raiseAfter {
					requireFenceAnswer(t, "the new leader's raise after a step", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
				}
			}
			change := func(epoch int64) *httptest.ResponseRecorder {
				request := rig.daemonWrite(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change", epoch, map[string]any{
					"status": "done", "include_children": true, "actor": apitest.DaemonSessionOf(fenceTestProject),
				})
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(request)
			}
			requireClosingComments := func(when string, want int64) {
				t.Helper()
				stored := apitest.CountRows(t, rig.Database, `select count(*) from comments where issue_key = $1`, parent)
				if logged := int64(apitest.IssueEventCount(t, rig.Database, parent, "comment.created")); stored != want || logged != want {
					t.Errorf("%s, %s holds %d comments and %d events of one, want %d of each", when, parent, stored, logged, want)
				}
			}
			refused := change(2)
			if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != contracts.StaleEpochCode {
				t.Errorf("the change that the raise overtakes after step %d answered %d %s %s, want 409 %s", row.raiseAfter, refused.Code, code, text, contracts.StaleEpochCode)
			}
			requireClosingComments("after the refused change", 0)
			order := []string{child, parent}
			apitest.RequireEachClosedOnce(t, rig.Database, order[:row.raiseAfter]...)
			for _, open := range order[row.raiseAfter:] {
				if closed := apitest.IssueEventCount(t, rig.Database, open, "issue.closed"); closed != 0 {
					t.Fatalf("the refused step closed %s, want it open", open)
				}
			}
			if rows := rig.keyRows(t, key); rows != 1 {
				t.Fatalf("the refused change left %d rows of its key, want the one that holds its committed steps", rows)
			}
			repeat := apitest.WantStatus(t, "the new leader's repeat", change(3), http.StatusOK)
			if apitest.Replayed(repeat) {
				t.Error("the repeat that ran what the change owed is marked replayed")
			}
			if got, want := testserver.ChangedOf(t, repeat), []string{child + " done under " + parent, parent + " done under "}; !slices.Equal(got, want) {
				t.Errorf("the repeat names %q as changed, want %q: each step once, whoever committed it", got, want)
			}
			apitest.RequireEachClosedOnce(t, rig.Database, order...)
			requireClosingComments("after the new leader's repeat", 1)
			if len(steps) != 2 {
				t.Errorf("the change and its repeat committed %d steps, want the child's once and %s's once", len(steps), parent)
			}
			if second := apitest.WantStatus(t, "a second repeat", change(3), http.StatusOK); !apitest.Replayed(second) {
				t.Error("a second repeat ran again, want the first repeat's answer replayed")
			}
			requireClosingComments("after a second repeat", 1)
		})
	}

	t.Run("a write that had marked its key on a route that does not resume", func(t *testing.T) {
		t.Parallel()
		var rig *testserver.KeyedRig
		rig = testserver.NewWritingRig(t, func(_ int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
			fenced := store.WithFenceStep(r.Context(), legion.TransactionStep(fenceTestProject, 0, func(string, *legion.StaleEpochError) {}, legion.StepHooks{}))
			if err := write(fenced, nil); err != nil {
				t.Errorf("the write's first transaction: %v", err)
			}
			if _, err := legion.RaiseFence(context.Background(), rig.Database.Pool, fenceTestProject, 1, fenceTestDaemon, legion.RaiseHooks{}); err != nil {
				t.Errorf("raise the fence between the write's two transactions: %v", err)
			}
			rig.Server.WriteHandlerError(w, r, write(fenced, nil))
		})
		apitest.SeedExec(t, rig.Database, "the fence's project", `insert into projects (key, name, default_assignee) values ($1, 'Fence', 'alice')`, fenceTestProject)
		requireFenceRefusal(t, "the write whose second transaction the fence refuses", rig.Send(t, "a", nil, "alice", key), http.StatusConflict, contracts.StaleEpochCode, "")
		if !apitest.CommittedAt(t, rig.Database, key) {
			t.Fatal("the write's first transaction committed, and its key is not marked committed")
		}
		repeat := rig.Send(t, "a", nil, "alice", key)
		if code, text := testserver.RefusalOf(t, repeat); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
			t.Errorf("the repeat answered %d %s %s, want 409 %s", repeat.Code, code, text, contracts.IdempotencyKeyCommitted)
		}
		if runs, writes := rig.Runs.Load(), rig.Writes(t); runs != 1 || len(writes) != 1 {
			t.Errorf("the handler ran %d times and stored %v, want one run and its first transaction's row", runs, writes)
		}
	})
}

// TestAKeyedDaemonWriteKeepsItsCommitMark: with FENCEA's fence at 2, a keyed
// write of FENCEA's daemon at FENCEA/2 at /api/v2 is stored, and its key is marked committed in its
// own transaction (MarkRequestKeyCommitted, the commit mark the transaction takes after the fence's
// step) with its answer kept; a repeat under the key is answered that answer, a replay, and runs no
// transaction.
func TestAKeyedDaemonWriteKeepsItsCommitMark(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	const key, session = "a-keyed-daemon-write-at-the-fence", "ses-keyed-at-the-fence"
	checks := rig.checkCounts(t)
	first := apitest.WantStatus(t, "the keyed write at the fence", rig.Serve(rig.publishRequest(t, fenceTestProject, 2, session, key)), http.StatusOK)
	if got := rig.tester(t, fenceTestProject); got != session {
		t.Fatalf("the keyed write stored the tester %q, want %q", got, session)
	}
	var status *int
	var committed bool
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select status, committed_at is not null from request_keys where idempotency_key = $1`, key).Scan(&status, &committed); err != nil {
		t.Fatalf("read the key's row: %v", err)
	}
	if !committed || status == nil || *status != http.StatusOK {
		t.Errorf("the key's row reads committed %v and status %v, want it marked committed with its 200 kept", committed, status)
	}
	repeat := apitest.WantStatus(t, "the repeat under the key", rig.Serve(rig.publishRequest(t, fenceTestProject, 2, session, key)), http.StatusOK)
	if !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Errorf("the repeat under %s answered %s (replayed %v), want the first answer replayed, %s", key, repeat.Body.String(), apitest.Replayed(repeat), first.Body.String())
	}
	rig.requireChecksCounted(t, "the keyed write and its repeat", checks, map[string]int64{"request/passed": 2, "transaction/passed": 1})
}

// TestTheFenceStepRefusesAnotherIsolationLevel: on a server pool each of whose connections starts
// its transactions at REPEATABLE READ (default_transaction_isolation, set on each connection the
// pool hands out once the rig has filed its issues, since an issue's create runs triggers that take
// only READ COMMITTED), with FENCEA's fence at 2 and every write at FENCEA/2:
//
//   - a write whose transaction names no level and writes (PUT /api/v2/issues/{key}/role-holder-set)
//     is refused at its step: 500, counted isolation, and nothing of it stored;
//   - a write whose transaction names no level and only reads (the release of a claim the issue
//     does not hold, which commits a transaction that changed nothing) commits as it would with no
//     fence, its transaction counted nowhere;
//   - a write whose transaction names READ COMMITTED (a status PATCH, WriteIssue, and a state PUT)
//     is stored and counted passed, so the step judges the transaction's own level, not the
//     database's.
func TestTheFenceStepRefusesAnotherIsolationLevel(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var atRepeatable atomic.Bool
	repeatable := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
			if !atRepeatable.Load() {
				return true, nil
			}
			if _, err := conn.PgConn().Exec(ctx, `set default_transaction_isolation = 'repeatable read'`).ReadAll(); err != nil {
				return false, err
			}
			return true, nil
		}
	})
	rig := newFenceRigOn(t, testserver.TestServerOptions{Store: repeatable})
	atRepeatable.Store(true)
	var level string
	if err := repeatable.Pool.QueryRow(context.Background(), `show transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("a connection of the server's pool starts at %q (%v), want repeatable read", level, err)
	}
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	issue := rig.issues[fenceTestProject]
	checks := rig.checkCounts(t)

	requireFenceRefusal(t, "the role holders written at REPEATABLE READ",
		rig.Serve(rig.publishRequest(t, fenceTestProject, 2, "ses-written-at-repeatable-read", "")), http.StatusInternalServerError, apicode.InternalError.Name(), "")
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused write stored the tester %q, want none", got)
	}
	rig.requireChecksCounted(t, "the write at REPEATABLE READ", checks, map[string]int64{"request/passed": 1, "transaction/isolation": 1})

	checks = rig.checkCounts(t)
	apitest.WantStatus(t, "the release of a claim the issue does not hold, at REPEATABLE READ",
		rig.Serve(rig.daemonWrite(t, http.MethodDelete, "/api/v1/issues/"+issue+"/claim", 2, map[string]any{"actor": apitest.DaemonSessionOf(fenceTestProject)})), http.StatusOK)
	rig.requireChecksCounted(t, "the read-only transaction at REPEATABLE READ", checks, map[string]int64{"request/passed": 1})

	checks = rig.checkCounts(t)
	apitest.WantStatus(t, "the status PATCH at READ COMMITTED",
		rig.Serve(rig.daemonWrite(t, http.MethodPatch, "/api/v1/issues/"+issue, 2, map[string]any{"status": "in_progress", "actor": apitest.DaemonSessionOf(fenceTestProject)})), http.StatusOK)
	requireStatus := func(what, want string) {
		t.Helper()
		var status string
		if err := rig.Database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, issue).Scan(&status); err != nil || status != want {
			t.Errorf("%s at READ COMMITTED left %s %q (%v), want %s", what, issue, status, err, want)
		}
	}
	requireStatus("the PATCH", "in_progress")
	rig.requireChecksCounted(t, "the write at READ COMMITTED", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1})

	checks = rig.checkCounts(t)
	apitest.WantStatus(t, "the state PUT at READ COMMITTED",
		rig.Serve(rig.daemonWrite(t, http.MethodPut, apitest.IssueStatePath(issue), 2, map[string]any{"state": "todo", "actor": apitest.DaemonSessionOf(fenceTestProject)})), http.StatusOK)
	requireStatus("the state PUT", "todo")
	rig.requireChecksCounted(t, "the state PUT at READ COMMITTED", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1})
}

func TestARefusedDocumentWriteLeavesItsRoom(t *testing.T) {
	t.Parallel()
	rig := newRefusedWriteRig(t)
	issue := rig.issues[fenceTestProject]
	issuePath := "/api/v1/issues/" + issue
	notes := apitest.UploadDocument(t, rig.Handler, issuePath, "notes.md", "Written before the refusal.\n").Artifact.ID
	upload := func(t *testing.T, epoch int64, content string) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, issuePath+"/artifacts", epoch, map[string]any{
			"name": "notes.md", "content": content, "actor": apitest.DaemonSessionOf(fenceTestProject),
			"precondition": apitest.UploadBase(t, rig.Handler, notes),
		})
	}

	peer := apitest.ConnectBrowserPeer(t, rig.documents, notes)
	seeded := rig.history(t, notes, issue)
	peer.AppendParagraph(t, "Typed before the refusal.")
	before := rig.awaitStored(t, notes, issue, seeded, "the browser's paragraph")
	rig.requireNoRoomFailed(t, "once the browser typed before the refusal")
	text := rig.liveText(t, notes)
	if !strings.Contains(text, "Typed before the refusal.") {
		t.Fatalf("the live document reads %q, want the browser's paragraph in it", text)
	}
	peer.Barrier(t)
	browserText := apitest.RenderDocument(t, peer.Doc)

	deposed := upload(t, 2, "Uploaded by a deposed daemon.\n")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	checks := rig.checkCounts(t)
	reached, release := rig.check.arm(t)
	refused := rig.sent(deposed)
	testwait.Receive(t, "the upload to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the upload is held", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the upload once the fence stands at 3", testwait.Receive(t, "the held upload", refused),
		http.StatusConflict, contracts.StaleEpochCode, "")
	rig.requireNoRoomFailed(t, "once the upload was refused at its step")
	if got := rig.liveText(t, notes); got != text {
		t.Errorf("the refused upload left the live document %q, want %q as before it", got, text)
	}
	if got := rig.history(t, notes, issue); got != before {
		t.Errorf("the refused upload left the stored history %+v, want %+v as before it", got, before)
	}
	peer.Barrier(t)
	if got := apitest.RenderDocument(t, peer.Doc); got != browserText {
		t.Errorf("the refused upload left the browser's document %q, want %q as before it", got, browserText)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
	rig.requireChecksCounted(t, "the refused upload", checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})

	peer.AppendParagraph(t, "Typed after the refusal.")
	rig.awaitStored(t, notes, issue, before, "the paragraph typed after the refusal")
	rig.requireNoRoomFailed(t, "once the browser typed after the refusal")

	const uploaded = "Uploaded at the raised fence."
	apitest.WantStatus(t, "the upload at FENCEA/3", rig.Serve(upload(t, 3, uploaded+"\n")), http.StatusCreated)
	apitest.WaitForLiveText(t, rig.documents, notes, uploaded)
	peer.Barrier(t)
	if got := apitest.RenderDocument(t, peer.Doc); !strings.Contains(got, uploaded) {
		t.Errorf("the browser's document reads %q after the upload at FENCEA/3, want %q in it", got, uploaded)
	}
	rig.requireNoRoomFailed(t, "once the upload at FENCEA/3 was applied")
}

type refusedWriteRig struct {
	*fenceRig
	documents *docs.Service
	logs      *storetest.LockedLog
	watched   atomic.Pointer[string]
	atVersion chan struct{}
	resume    func()
}

type roomHistory struct{ updates, head, owed, versions, asks int64 }

func newRefusedWriteRig(t *testing.T) *refusedWriteRig {
	t.Helper()
	rig := &refusedWriteRig{logs: &storetest.LockedLog{}, atVersion: make(chan struct{}, 1)}
	resume := make(chan struct{})
	rig.resume = sync.OnceFunc(func() { close(resume) })
	rig.fenceRig = newFenceRigOn(t, testserver.TestServerOptions{
		Settle: time.Hour, DocumentSocket: true, DocumentLogger: slog.New(slog.NewTextHandler(rig.logs, nil)),
		DocumentTestHooks: true,
		AfterSettleVersionWrite: func(room string) error {
			if watched := rig.watched.Load(); watched != nil && *watched == room && rig.watched.CompareAndSwap(watched, nil) {
				rig.atVersion <- struct{}{}
				<-resume
			}
			return nil
		},
	})
	t.Cleanup(rig.resume)
	documents, ok := rig.Deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the rig's document service is %T, which holds no rooms to read", rig.Deps.Docs)
	}
	rig.documents = documents
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)
	return rig
}

func (rig *refusedWriteRig) history(t *testing.T, artifactID, issue string) roomHistory {
	t.Helper()
	var history roomHistory
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(max(version), 0),
			(select count(*) from doc_settlements_pending where artifact_id = $1),
			(select count(*) from artifact_versions where artifact_id = $1),
			(select count(*) from asks where issue_key = $2)
		from doc_updates where artifact_id = $1`, artifactID, issue).Scan(&history.updates, &history.head, &history.owed, &history.versions, &history.asks); err != nil {
		t.Fatalf("read the stored history of %s: %v", artifactID, err)
	}
	return history
}

func (rig *refusedWriteRig) liveText(t *testing.T, artifactID string) string {
	t.Helper()
	text, err := rig.documents.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the live document %s: %v", artifactID, err)
	}
	return text
}

func (rig *refusedWriteRig) failedRooms() string {
	return rig.logs.Lines("dispatch: a document room failed")
}

func (rig *refusedWriteRig) requireNoRoomFailed(t *testing.T, when string) {
	t.Helper()
	if failed := rig.failedRooms(); failed != "" {
		t.Fatalf("%s, a document room failed:\n%s", when, failed)
	}
}

func (rig *refusedWriteRig) closeAt(t *testing.T, issue string, epoch int64) *http.Request {
	t.Helper()
	return rig.daemonWrite(t, http.MethodPatch, "/api/v1/issues/"+issue, epoch, map[string]any{
		"status": "done", "actor": apitest.DaemonSessionOf(fenceTestProject),
	})
}

func (rig *refusedWriteRig) awaitStored(t *testing.T, artifactID, issue string, after roomHistory, what string) roomHistory {
	t.Helper()
	return testwait.Until(t, "the room to store "+what+" and owe its settlement, or to fail (the stored history last read)", func() (roomHistory, bool) {
		history := rig.history(t, artifactID, issue)
		return history, history.head > after.head && history.owed == 1 || rig.failedRooms() != ""
	})
}

func (rig *refusedWriteRig) refuseClose(t *testing.T, issue, artifactID string) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	rig.watched.Store(&artifactID)
	closed := rig.sent(rig.closeAt(t, issue, 2))
	testwait.Receive(t, "the close's settlement to queue its version", rig.atVersion)
	requireFenceAnswer(t, "the raise to 3 while the close's settlement is held", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
	rig.resume()
	requireFenceRefusal(t, "the close once the fence stands at 3", testwait.Receive(t, "the close", closed), http.StatusConflict, contracts.StaleEpochCode, "")
	var status string
	var closedAt *time.Time
	if err := rig.Database.Pool.QueryRow(context.Background(), `select status, closed_at from issues where key = $1`, issue).Scan(&status, &closedAt); err != nil {
		t.Fatalf("read %s: %v", issue, err)
	}
	if status == "done" || closedAt != nil {
		t.Errorf("the refused close left %s %s, closed at %v, want it open", issue, status, closedAt)
	}
	testserver.AwaitBackgroundWrites(t, rig.Served)
}

func (rig *refusedWriteRig) requireRoomReloaded(t *testing.T, artifactID, before string) {
	t.Helper()
	if rig.failedRooms() == "" {
		t.Fatalf("the refused settlement failed no room, want its room failed; the document service logged:\n%s", rig.logs.Lines("dispatch: "))
	}
	stored := apitest.LoadStoredDocument(t, rig.Database, artifactID)
	if repairs := pmdoc.BlockIDRepairCount(documentTree(t, stored)); repairs == 0 {
		t.Error("after the refused settlement the stored document carries the settlement's stamp, want none of it stored")
	}
	storedText := apitest.RenderDocument(t, stored)
	reloaded := testwait.Until(t, "the failed room to reload the stored document (the live text last read)", func() (string, bool) {
		live, err := rig.documents.Text(context.Background(), artifactID)
		return live, err == nil && live == storedText
	})
	if reloaded != before {
		t.Errorf("the reloaded room reads %q, want %q as before the refused settlement", reloaded, before)
	}
}

func TestAReasonedCloseUnderAnInvocationIsRefusedWhole(t *testing.T) {
	t.Parallel()
	const digest = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	for _, held := range []string{"before its commit", "before the claim of its step"} {
		t.Run(held, func(t *testing.T) {
			t.Parallel()
			rig := newRefusedWriteRig(t)
			issue := rig.issues[fenceTestProject]
			notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "notes.md", "Written before the close.\n").Artifact.ID
			peer := apitest.ConnectBrowserPeer(t, rig.documents, notes)
			seeded := rig.history(t, notes, issue)
			typeParagraph(t, peer, "Typed before the close.", true)
			rig.awaitStored(t, notes, issue, seeded, "the browser's paragraph")
			testserver.AwaitBackgroundWrites(t, rig.Served)
			text := rig.liveText(t, notes)
			closeAt := func(epoch int64) *http.Request {
				request := rig.daemonWrite(t, http.MethodPut, apitest.IssueStatePath(issue), epoch, map[string]any{
					"state": "done", "reason": "The work is folded into another issue.",
				})
				request.Header.Set("Dispatch-Invocation-Id", "a-deposed-daemons-close")
				request.Header.Set("Dispatch-Invocation-Digest", digest)
				request.Header.Set(contracts.IdempotencyKeyHeader, "close")
				return request
			}

			reached, release := rig.check.arm(t)
			before := storedApartFromFences(t, rig.fenceRig)
			if held == "before its commit" {
				release()
				reached, release = rig.atVersion, rig.resume
				var typed sync.Once
				rig.Served.Hooks.AfterCloseSettlement = func(context.Context, string) {
					typed.Do(func() {
						settled := rig.history(t, notes, issue)
						typeParagraph(t, peer, "Typed once the close had settled the document.", true)
						rig.awaitStored(t, notes, issue, settled, "the browser's later paragraph")
						testserver.AwaitBackgroundWrites(t, rig.Served)
						text, before = rig.liveText(t, notes), storedApartFromFences(t, rig.fenceRig)
						rig.watched.Store(&notes)
					})
				}
			}
			closed := rig.sent(closeAt(2))
			testwait.Receive(t, "the close to be held "+held, reached)
			requireFenceAnswer(t, "the raise to 3 while the close is held", rig.Serve(rig.raiseBy(t, fenceTestProject, 3)), fenceTestProject, 3)
			release()
			requireFenceRefusal(t, "the close once the fence stands at 3", testwait.Receive(t, "the close", closed), http.StatusConflict, contracts.StaleEpochCode, "")
			testserver.AwaitBackgroundWrites(t, rig.Served)
			after := storedApartFromFences(t, rig.fenceRig)
			if held == "before its commit" {
				if bound := apitest.CountRows(t, rig.Database, `select count(*) from request_invocations where invocation_id = 'a-deposed-daemons-close' and digest = $1`, digest); bound != 1 {
					t.Errorf("the claim that committed before the raise left %d rows that bind the invocation to its digest, want 1", bound)
				}
				if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_invocations`); rows != 1 {
					t.Errorf("the refused close left %d invocations, want the one its claim bound before the raise", rows)
				}
				delete(before, "request_invocations")
				delete(after, "request_invocations")
			}
			apitest.AssertUnchanged(t, "the refused close", before, after)
			rig.requireNoRoomFailed(t, "once the close was refused")
			if live := rig.liveText(t, notes); live != text {
				t.Errorf("the refused close left the live document %q, want %q", live, text)
			}

			stored := apitest.WantStatus(t, "the new leader's same close", rig.Serve(closeAt(3)), http.StatusOK)
			if apitest.Replayed(stored) {
				t.Errorf("the new leader's close was answered from the refused one's key: %s", stored.Body)
			}
			if done := apitest.CountRows(t, rig.Database, `select count(*) from issues where key = $1 and status = 'done' and closed_at is not null`, issue); done != 1 {
				t.Errorf("the new leader's close left %s open: %s", issue, stored.Body)
			}
		})
	}
}

func typeParagraph(t *testing.T, peer *apitest.SyncedPeer, text string, withID bool, also ...func(tree *pmdoc.Node) error) {
	t.Helper()
	typed, err := pmdoc.Parse(text)
	if err != nil {
		t.Fatalf("parse the browser's paragraph: %v", err)
	}
	if withID {
		pmdoc.EnsureBlockIDs(typed)
	} else {
		pmdoc.Walk(typed, func(node *pmdoc.Node) bool {
			node.Attrs.BlockID = pmdoc.Attr[string]{}
			return true
		})
	}
	peer.Edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, typed.Children...)
		for _, change := range also {
			if err := change(tree); err != nil {
				return err
			}
		}
		return nil
	})
}

func documentTree(t *testing.T, document *crdt.Doc) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read a document tree: %v", err)
	}
	return tree
}

// TestARefusedCloseSettlementLeavesOrReloadsItsRoom: a close of FENCEA's issue by FENCEA's daemon at
// FENCEA/2 first settles the issue's documents in a transaction of its own
// (SettleIssueBeforeClose). The issue's document has a live room with a browser connected
// (ConnectBrowserPeer), whose typed paragraph the room has stored and no settlement has versioned.
// Held once the settlement has queued its version, the fence is raised from 2 to 3; released, the
// settlement's commit is refused at its step, and so is the close's own transaction: the close
// answers 409 STALE_EPOCH, the issue stays open, and the store holds nothing of the settlement.
// Where the paragraph has its block id, the settlement wrote nothing into the room, so no room
// failed (the document service logs each failure), the room's text and the browser's are as they
// were, and a paragraph the browser types next is stored. Where it has none, the settlement had
// written an id into the room (applyStamp's suppressed update), which nothing stored holds, so the
// room fails and reloads the stored document. In both a close at FENCEA/3 settles the document with
// what was typed and leaves no block without an id.
func TestARefusedCloseSettlementLeavesOrReloadsItsRoom(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		stamps bool
	}{
		{name: "the settlement wrote nothing into the room"},
		{name: "the settlement gave a paragraph its id", stamps: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRefusedWriteRig(t)
			issue := rig.issues[fenceTestProject]
			notes := apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "notes.md", "Written before the close.\n").Artifact.ID
			peer := apitest.ConnectBrowserPeer(t, rig.documents, notes)
			seeded := rig.history(t, notes, issue)
			typeParagraph(t, peer, "Typed before the close.", !row.stamps)
			before := rig.awaitStored(t, notes, issue, seeded, "the browser's paragraph")
			rig.requireNoRoomFailed(t, "once the browser typed before the close")
			peer.Barrier(t)
			if repairs := pmdoc.BlockIDRepairCount(documentTree(t, peer.Doc)); (repairs > 0) != row.stamps {
				t.Fatalf("the browser's document needs %d block ids, want some only where the settlement is to give them", repairs)
			}
			text := rig.liveText(t, notes)
			browserText := apitest.RenderDocument(t, peer.Doc)
			if !strings.Contains(text, "Typed before the close.") || browserText != text {
				t.Fatalf("the live document reads %q and the browser's %q, want both to hold the browser's paragraph", text, browserText)
			}

			rig.refuseClose(t, issue, notes)
			if got := rig.history(t, notes, issue); got != before {
				t.Errorf("after the refused settlement the stored history is %+v, want %+v as before it", got, before)
			}
			want := []string{"Typed before the close."}
			if row.stamps {
				rig.requireRoomReloaded(t, notes, text)
			} else {
				rig.requireNoRoomFailed(t, "once the close's settlement was refused at its step")
				if got := rig.liveText(t, notes); got != text {
					t.Errorf("the refused settlement left the live document %q, want %q as before it", got, text)
				}
				peer.Barrier(t)
				if got := apitest.RenderDocument(t, peer.Doc); got != browserText {
					t.Errorf("the refused settlement left the browser's document %q, want %q as before it", got, browserText)
				}
				want = append(want, "Typed after the refused close.")
				typeParagraph(t, peer, want[1], false)
				rig.awaitStored(t, notes, issue, before, "the paragraph typed after the refused close")
				rig.requireNoRoomFailed(t, "once the browser typed after the refused close")
			}

			apitest.WantStatus(t, "the close at FENCEA/3", rig.Serve(rig.closeAt(t, issue, 3)), http.StatusOK)
			markdown := apitest.NewestVersionMarkdown(t, rig.Database, notes)
			for _, typed := range want {
				if !strings.Contains(markdown, typed) {
					t.Errorf("the close at FENCEA/3 left the newest version of the document %q, want %q in it", markdown, typed)
				}
			}
			if repairs := pmdoc.BlockIDRepairCount(documentTree(t, apitest.LoadStoredDocument(t, rig.Database, notes))); repairs != 0 {
				t.Errorf("after the close at FENCEA/3 the stored document needs %d block ids, want each typed block stamped", repairs)
			}
		})
	}
}

// TestARefusedCloseSettlementThatReconciledAnAskBlockFailsItsRoom: as in
// TestARefusedCloseSettlementLeavesOrReloadsItsRoom, a close by FENCEA's daemon at FENCEA/2 settles its
// issue's document, held once the settlement has queued its version, and a raise to 3 refuses that
// settlement at its step. Here the document is the issue's spec, with two ask blocks no settlement
// has read (the settle delay is an hour, so only the close settles it): close-decision, whose ask
// the settlement opens in its transaction, and later-decision, which the browser made unreadable
// (an option without a label) as it typed a paragraph without a block id. Before its commit the
// settlement writes two repairs into the room: the paragraph's stamp, and later-decision marked
// invalid. A refused settlement that wrote into its room fails that room, which reloads the stored
// document (docs' Service.commitSettlement): the close answers 409 STALE_EPOCH, the issue
// stays open, a room failed, and the store holds nothing of the settlement, neither its stamp, its
// reconciled block, its version nor its ask, and nothing of the close; the reloaded room reads as
// the stored document, as it did before the close. A close at FENCEA/3 settles the spec with the
// paragraph, opens close-decision's ask, and closes the issue.
func TestARefusedCloseSettlementThatReconciledAnAskBlockFailsItsRoom(t *testing.T) {
	t.Parallel()
	rig := newRefusedWriteRig(t)
	const laterDecision = "\n:::ask{#later-decision urgency=\"med\" multiple=\"false\"}\nShip it later?\n\n- Yes: Soon.\n- No: Never.\n:::\n"
	issue := apitest.CreatedIssue(t, "file an issue whose spec holds two ask blocks", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "An issue whose close opens an ask", "spec": apitest.CloseDecision + laterDecision, "force": true,
	}))
	spec := issue.PrimaryArtifactID
	peer := apitest.ConnectBrowserPeer(t, rig.documents, spec)
	unreadable := func(tree *pmdoc.Node) error {
		for _, block := range tree.Children {
			if block.ID() != "later-decision" {
				continue
			}
			if len(block.Children) < 2 || len(block.Children[1].Children) == 0 || len(block.Children[1].Children[0].Children) == 0 {
				return fmt.Errorf("ask block later-decision holds no first option: %+v", block)
			}
			block.Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": Soon."}}
			return nil
		}
		return errors.New("the spec holds no ask block later-decision")
	}
	seeded := rig.history(t, spec, issue.Key)
	typeParagraph(t, peer, "Typed before the close.", false, unreadable)
	before := rig.awaitStored(t, spec, issue.Key, seeded, "the browser's edit")
	rig.requireNoRoomFailed(t, "once the browser typed before the close")
	peer.Barrier(t)
	if repairs := pmdoc.BlockIDRepairCount(documentTree(t, peer.Doc)); repairs == 0 {
		t.Fatal("the browser's paragraph carries a block id, so the settlement stamps nothing into the room")
	}
	text := rig.liveText(t, spec)
	if !strings.Contains(text, "Typed before the close.") || text != apitest.RenderDocument(t, apitest.LoadStoredDocument(t, rig.Database, spec)) {
		t.Fatalf("the live document reads %q, want the browser's paragraph in it and the stored document's text", text)
	}

	rig.refuseClose(t, issue.Key, spec)
	if got := rig.history(t, spec, issue.Key); got != before {
		t.Errorf("after the refused settlement the stored history is %+v, want %+v as before it: no stamp, reconciled block, version or ask", got, before)
	}
	rig.requireRoomReloaded(t, spec, text)

	apitest.WantStatus(t, "the close at FENCEA/3", rig.Serve(rig.closeAt(t, issue.Key, 3)), http.StatusOK)
	if got := rig.history(t, spec, issue.Key); got.asks != before.asks+1 || got.versions+got.owed != before.versions+2 {
		t.Errorf("the close at FENCEA/3 left the stored history %+v, want close-decision's ask opened, one more version than %+v, and one settlement owed or stored as a version too", got, before)
	}
	if markdown := apitest.NewestVersionMarkdown(t, rig.Database, spec); !strings.Contains(markdown, "Typed before the close.") {
		t.Errorf("the close at FENCEA/3 left the newest version of the spec %q, want the typed paragraph in it", markdown)
	}
}

// TestARefusedCloseSettlementThatRepairedADecisionOrACheckFailsItsRoom: as in
// TestARefusedCloseSettlementThatReconciledAnAskBlockFailsItsRoom, for the two other kinds of block
// a settlement repairs. The browser gives decision d1 a value that only the server sets, or check c1
// a ci_check that proves nothing (ci-ok). The settlement takes it out again, in the room too. The
// raise that refuses the settlement leaves the stored document as the browser left it, and the
// close at FENCEA/3 stores the repair.
func TestARefusedCloseSettlementThatRepairedADecisionOrACheckFailsItsRoom(t *testing.T) {
	t.Parallel()
	server := pmdoc.ServerAttributes("decision")
	if len(server) == 0 {
		t.Fatal("a decision block holds no attribute that only the server sets")
	}
	const spec = "Context\n\n:::decision{#d1 replaced=\"false\"}\nWe ship on Friday.\n:::\n\n" +
		":::check{#c1 negative_control=\"A build whose server does not build.\"}\nThe server builds at the head.\n:::\n"
	for _, row := range []struct{ block, attribute, value string }{
		{"d1", server[0], "typed by the browser"},
		{"c1", "ci_check", "ci-ok"},
	} {
		t.Run(row.block, func(t *testing.T) {
			t.Parallel()
			rig := newRefusedWriteRig(t)
			issue := apitest.CreatedIssue(t, "file an issue whose spec holds a decision and a check", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": fenceTestProject, "title": "An issue whose close repairs a block", "spec": spec, "force": true,
			}))
			document := issue.PrimaryArtifactID
			held := func(tree *pmdoc.Node) (any, error) {
				for _, block := range tree.Children {
					if block.ID() == row.block {
						return block.Attrs.Block[row.attribute], nil
					}
				}
				return nil, fmt.Errorf("the spec holds no block %s", row.block)
			}
			requireHeld := func(when string, want bool) {
				t.Helper()
				value, err := held(documentTree(t, apitest.LoadStoredDocument(t, rig.Database, document)))
				if err != nil {
					t.Fatal(err)
				}
				if (value == row.value) != want {
					t.Fatalf("%s the stored block %s holds %s %v, want the browser's %q there: %t", when, row.block, row.attribute, value, row.value, want)
				}
			}
			peer := apitest.ConnectBrowserPeer(t, rig.documents, document)
			seeded := rig.history(t, document, issue.Key)
			typeParagraph(t, peer, "Typed before the close.", false, func(tree *pmdoc.Node) error {
				for _, block := range tree.Children {
					if block.ID() == row.block {
						block.Attrs.Block[row.attribute] = row.value
						return nil
					}
				}
				return fmt.Errorf("the browser's spec holds no block %s", row.block)
			})
			before := rig.awaitStored(t, document, issue.Key, seeded, "the browser's edit")
			rig.requireNoRoomFailed(t, "once the browser typed before the close")
			requireHeld("before the close", true)
			text := rig.liveText(t, document)

			rig.refuseClose(t, issue.Key, document)
			if got := rig.history(t, document, issue.Key); got != before {
				t.Errorf("after the refused settlement the stored history is %+v, want %+v as before it", got, before)
			}
			requireHeld("after the refused close", true)
			rig.requireRoomReloaded(t, document, text)

			apitest.WantStatus(t, "the close at FENCEA/3", rig.Serve(rig.closeAt(t, issue.Key, 3)), http.StatusOK)
			requireHeld("after the close at FENCEA/3", false)
			if markdown := apitest.NewestVersionMarkdown(t, rig.Database, document); !strings.Contains(markdown, "Typed before the close.") {
				t.Errorf("the close at FENCEA/3 left the newest version %q, want the typed paragraph in it", markdown)
			}
		})
	}
}

// TestAControllerPublicationWaitsForAnAdmittedWritesOwnerLock holds the daemon's publication of its
// project's controller, which upserts the project_controllers row that the controller rule's recheck
// (recheckAdmittedController) reads FOR SHARE after the fence's gate, behind a settings write the
// rule admitted that holds the gate while a raise waits for it. Both take the project's owner lock
// before the gate, so the publication waits there holding no row, and no wait closes a cycle
// through project_controllers: the write answers 200, the raise 200 at 2, and the publication, whose
// step reads 2, 409 STALE_EPOCH.
func TestAControllerPublicationWaitsForAnAdmittedWritesOwnerLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newFenceRig(t)
	const project = fenceTestProject
	daemonWrite := func(method, path string, epoch int64, body any) *http.Request {
		request := rig.caller.Presenting(t, method, path, fenceDaemonTokenOf(project), body)
		request.Header.Set(contracts.LegionEpochHeader, project+"/"+strconv.FormatInt(epoch, 10))
		return request
	}
	publication := func(epoch, revision int64) *http.Request {
		return daemonWrite(http.MethodPut, apitest.ControllerAPIPath(project), epoch, map[string]any{"session": fenceTestDaemon, "revision": revision})
	}
	requirePublished := func(what string, want int64) {
		t.Helper()
		var stored int64
		if err := rig.Database.Pool.QueryRow(ctx, `select publication_revision from project_controllers where project_key = $1`, project).Scan(&stored); err != nil {
			t.Fatalf("%s: read %s's controller publication: %v", what, project, err)
		}
		if stored != want {
			t.Fatalf("%s: %s's controller publication stands at revision %d, want %d", what, project, stored, want)
		}
	}
	awaitAdvisoryWait := func(what string, waiter fenceBackend, namespace int32, key string, answered <-chan *httptest.ResponseRecorder) {
		t.Helper()
		testwait.Until(t, what+" to wait for the lock", func() (bool, bool) {
			pid := waiter.pid(t, rig.Database)
			select {
			case answer := <-answered:
				t.Fatalf("%s answered %s and never waited for the lock (backend %d)", what, describeAnswer(answer), pid)
			default:
			}
			var waits bool
			if err := rig.Database.Pool.QueryRow(ctx, `
				select exists (select from pg_locks l
					where l.pid = $1 and not l.granted and l.locktype = 'advisory' and l.objsubid = 2
						and l.database = (select oid from pg_database where datname = current_database())
						and l.classid = ($2::bigint & 4294967295)::oid and l.objid = (hashtext($3)::bigint & 4294967295)::oid)`,
				int64(pid), int64(namespace), key).Scan(&waits); err != nil {
				t.Fatal(err)
			}
			return waits, waits
		})
	}
	requireFenceAnswer(t, "the raise to 1", rig.Serve(rig.raiseBy(t, project, 1)), project, 1)
	apitest.RequireTaken(t, "the daemon's publication of itself as the controller at FENCEA/1", rig.Serve(publication(1, 1)), http.StatusOK)

	reached, release := rig.step.arm(t)
	setting := rig.sent(daemonWrite(http.MethodPatch, "/api/v2/projects/"+project, 1, map[string]any{"proven_sessions": true}))
	testwait.Receive(t, "the admitted setting's transaction to hold the gate", reached)
	raiseServer, raiseBackend := rig.oneConnectionServer(t)
	raise := sentThrough(raiseServer, rig.raiseBy(t, project, 2))
	awaitFenceLockWait(t, rig.Database, raiseBackend, legion.FenceGateNamespace, "the raise to 2 while the admitted setting holds the gate", raise)
	publishServer, publishBackend := rig.oneConnectionServer(t)
	published := sentThrough(publishServer, publication(1, 2))
	awaitAdvisoryWait("the publication at FENCEA/1 behind the admitted setting's owner lock", publishBackend,
		store.OwnerLockNamespace, store.ProjectOwner(project).LockKey(), published)
	release()
	apitest.RequireTaken(t, "the admitted setting at FENCEA/1", testwait.Receive(t, "the admitted setting", setting), http.StatusOK)
	requireFenceAnswer(t, "the raise to 2", testwait.Receive(t, "the raise to 2", raise), project, 2)
	requireFenceRefusal(t, "the publication at FENCEA/1 after the raise to 2", testwait.Receive(t, "the publication at FENCEA/1", published),
		http.StatusConflict, contracts.StaleEpochCode, "")
	requirePublished("after the refused publication", 1)
}

// A refused epoch holds for the write that named it, so no key keeps the refusal, in the plain form
// or as an RFC 9457 problem. The keyed write reads a problem's code before it splits the problem to
// store it, and reads an answer whole only once it passed the kept size.
func TestAFenceRefusalFreesItsKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, contentType, message string
		form                       apirefusal.Form
	}{
		{"plain, past the kept size", "application/json", strings.Repeat("x", core.KeyedAnswerKeptForTest), apirefusal.V2},
		{"a problem within the kept size", apirefusal.ProblemContentType, "the write names epoch 1 and the fence stands at 2", apirefusal.V2Problem},
		{"a problem past the kept size", apirefusal.ProblemContentType, strings.Repeat("x", core.KeyedAnswerKeptForTest), apirefusal.V2Problem},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewKeyedRig(t, func(_ int32, w http.ResponseWriter, r *http.Request) {
				apirefusal.Write(w, r, row.form, apicode.StaleEpoch, row.message)
			})
			for run := int32(1); run <= 2; run++ {
				answer := rig.Send(t, "a", nil, "alice", "fence-refusal")
				if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusConflict || code != contracts.StaleEpochCode ||
					answer.Header().Get("Content-Type") != row.contentType || apitest.Replayed(answer) || rig.Runs.Load() != run {
					t.Fatalf("send %d: status=%d %s code=%s replayed=%v after %d runs, want a 409 %s under %s from a run of its own",
						run, answer.Code, answer.Header().Get("Content-Type"), code, apitest.Replayed(answer), rig.Runs.Load(), contracts.StaleEpochCode, row.contentType)
				}
				if rows := rig.Rows(t); rows != 0 {
					t.Fatalf("send %d left %d rows of its key, want none", run, rows)
				}
			}
		})
	}
}

// A refusal of the Legion fence that failed a document room is the room's 503 to a request that
// meets the room, unless it names the request's own project and epoch, which the fence stands above
// too: that request answers 409 STALE_EPOCH, as its own refused commit does.
func TestARoomTheFenceFailedIsItsFailureButAtTheRequestsOwnEpoch(t *testing.T) {
	t.Parallel()
	refused := &store.BeforeCommitError{Err: &legion.StaleEpochError{Project: "FENCEA", Epoch: 1, Fence: 2}}
	failedRoom := fmt.Errorf("%w: %w", docs.ErrServiceUnavailable, refused)
	stale, unavailable := apicode.StaleEpoch.V1Name(), apicode.DocServiceUnavailable.V1Name()
	for _, test := range []struct {
		name   string
		ctx    context.Context
		err    error
		status int
		code   string
	}{
		{"the request's own refused commit", apilegion.WithFencedWrite(context.Background(), "FENCEA", 1), refused, http.StatusConflict, stale},
		{"a room failed at the request's own epoch", apilegion.WithFencedWrite(context.Background(), "FENCEA", 1), failedRoom, http.StatusConflict, stale},
		{"a room failed below the request's epoch", apilegion.WithFencedWrite(context.Background(), "FENCEA", 2), failedRoom, http.StatusServiceUnavailable, unavailable},
		{"a room failed by another project's write", apilegion.WithFencedWrite(context.Background(), "FENCEB", 1), failedRoom, http.StatusServiceUnavailable, unavailable},
		{"a room failed, met by no daemon write", context.Background(), failedRoom, http.StatusServiceUnavailable, unavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequestWithContext(test.ctx, http.MethodPatch, "/api/v1/issues/FENCEA-1", nil)
			(&core.Server{}).WriteHandlerError(recorder, request, test.err)
			if recorder.Code != test.status || !strings.Contains(recorder.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("status=%d body=%s, want %d %s", recorder.Code, recorder.Body.String(), test.status, test.code)
			}
		})
	}
}
