package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const visibilityCipherGroup = "approvers@example.com"

const visibilityCauseWindow = 10 * time.Second

func TestCipherKeepsNoVisibleAnswerForDispatchVisibilityRefusals(t *testing.T) {
	for _, name := range []string{
		"first_raise_locked", "first_raise_stopped", "restored_state_held",
		"restored_read_only", "missing_state", "database_unavailable",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newVisibilityCipherFixture(t)
			release := f.installFault(t, name)
			defer release()
			switch name {
			case "restored_state_held":
				f.wantRepairEndedBy(t, pgerrcode.QueryCanceled)
			case "restored_read_only":
				f.wantRepairEndedBy(t, pgerrcode.ReadOnlySQLTransaction)
			}

			if name == "database_unavailable" {
				before := f.reads.count()
				f.wantListed(t, f.pending.RecordID, true)
				if f.reads.count() == before {
					t.Fatal("the kept-visible list made no membership request to Dispatch")
				}
				withoutKeeper := projectaccess.New(f.url, f.account, nil)
				_, err := withoutKeeper.Access(t.Context(), privateTestProject, contractOther)
				if err == nil || !projectaccess.Unanswered(err) {
					t.Fatalf("the same database outage without a keeper = %v; want an unanswered membership read", err)
				}
				return
			}

			before := f.reads.count()
			err := f.broker.requestMachine.RevokeByApprover(context.WithoutCancel(t.Context()), f.groupGrant, contractOther, record.HumanActor(contractOther))
			if !errors.Is(err, requests.ErrProjectAccessUnavailable) {
				t.Errorf("the group member's revoke = %v; want ErrProjectAccessUnavailable", err)
			}
			f.reads.wantRefused(t, before)
			if name == "restored_read_only" {
				for _, read := range f.reads.since(before) {
					for _, detail := range []string{"sqlstate", "25006", "read-only", "read only", "update", "project_visibility_states"} {
						if strings.Contains(strings.ToLower(read.message), detail) {
							t.Errorf("the readiness refusal exposed database detail %q in %q", detail, read.message)
						}
					}
				}
			}
			f.wantGrantRevoked(t, f.groupGrant, false)

			before = f.reads.count()
			f.wantListed(t, f.pending.RecordID, false)
			f.reads.wantRefused(t, before)
			f.wantListed(t, f.plain.RecordID, true)

			before = f.reads.count()
			response := f.browser.FromPage(t, "/approve", f.approval)
			if response.Status != http.StatusSeeOther {
				t.Errorf("the previously offered approval answered %d; want the approval page's redirect", response.Status)
			}
			f.reads.wantRefused(t, before)
			var state string
			if err := f.broker.brokerStore.Pool.QueryRow(t.Context(), `select state from requests where record_id=$1`, f.pending.RecordID).Scan(&state); err != nil || state != "pending" {
				t.Errorf("the refused approval left request state %q, %v; want pending", state, err)
			}
			if events := f.broker.decisionEvents(t, f.pending.RecordID); events != 0 {
				t.Errorf("the refused approval wrote %d decision events; want none", events)
			}

			before = f.reads.count()
			response = f.plainBrowser.FromPage(t, "/approve", f.plainApproval)
			if response.Status != http.StatusSeeOther {
				t.Errorf("the project-free approval answered %d; want the approval page's redirect", response.Status)
			}
			if events := f.broker.decisionEvents(t, f.plain.RecordID); events != 1 {
				t.Errorf("the untagged request naming no project wrote %d decision events; want one approval", events)
			}
			for _, direct := range []struct {
				grant, login string
			}{{f.namedGrant, contractOther}, {f.groupGrant, contractApprover}} {
				if err := f.broker.requestMachine.RevokeByApprover(t.Context(), direct.grant, direct.login, record.HumanActor(direct.login)); err != nil {
					t.Errorf("the grant's named approver/operator %s could not revoke %s: %v", direct.login, direct.grant, err)
				}
				f.wantGrantRevoked(t, direct.grant, true)
			}
			if got := f.reads.count() - before; got != 0 {
				t.Errorf("the project-free approval and named approver/operator revokes made %d membership requests; want none", got)
			}

			if name == "missing_state" {
				f.wantFaultLogged(t)
			}
			release()
			answer := testwait.Until(t, "Dispatch answers membership after the visibility fault is released", func() (projectaccess.Answer, bool) {
				before := f.reads.count()
				answer, err := f.client.Access(projectaccess.Fresh(t.Context()), privateTestProject, contractOther)
				if err == nil {
					return answer, true
				}
				reads := f.reads.since(before)
				if len(reads) != 0 {
					last := reads[len(reads)-1]
					if last.status == http.StatusServiceUnavailable && last.code == "VISIBILITY_NOT_READY" {
						return projectaccess.Answer{}, false
					}
				}
				t.Fatalf("membership once Dispatch can answer = %v, want an answer or a retryable visibility refusal", err)
				return projectaccess.Answer{}, true
			})
			if answer.Visible || answer.Visibility != "private" {
				t.Errorf("membership once Dispatch can answer = %+v; want the removed person hidden from the private project", answer)
			}
		})
	}
}

func TestDispatchVisibilityWaitLeavesCipherMembershipReadMargin(t *testing.T) {
	t.Parallel()
	f := newVisibilityCipherFixture(t)
	before := f.reads.count()
	routeDeadline := time.Now().Add(wire.RelayedDeadline)
	ctx, cancel := context.WithDeadline(context.WithoutCancel(t.Context()), routeDeadline)
	defer cancel()
	_ = f.broker.requestMachine.RevokeByApprover(projectaccess.Fresh(ctx), f.groupGrant, contractOther, record.HumanActor(contractOther))
	reads := f.reads.since(before)
	if len(reads) == 0 {
		t.Fatal("the group revoke made no membership request")
	}
	for _, read := range reads {
		if read.deadline.IsZero() {
			t.Fatal("the membership request carried no deadline")
		}
		readWindow := wire.RelayedDeadline - routeDeadline.Sub(read.deadline)
		if visibilityReadWait+400*time.Millisecond > readWindow {
			t.Errorf("Dispatch's visibility wait %s leaves less than 400ms of Cipher's actual membership-read window %s", visibilityReadWait, readWindow)
		}
	}
}

type visibilityCipherFixture struct {
	broker        *contractRig
	dispatch      judgeDispatchFixture
	served        *server
	database      *store.Store
	trace         *visibilityRepairTrace
	handler       http.Handler
	client        *projectaccess.Client
	logs          *logtest.Recorder
	account       ciphertoken.Account
	url           string
	reads         *visibilityCipherReads
	snapshot      projectRowsSnapshot
	pending       contractSession
	plain         contractSession
	groupGrant    string
	namedGrant    string
	browser       *ciphertest.Browser
	plainBrowser  *ciphertest.Browser
	approval      url.Values
	plainApproval url.Values
}

func newVisibilityCipherFixture(t *testing.T) *visibilityCipherFixture {
	t.Helper()
	f := &visibilityCipherFixture{
		dispatch: newJudgeDispatchFixture(t), broker: newContractRig(t),
		trace: &visibilityRepairTrace{}, logs: &logtest.Recorder{},
	}
	f.dispatch.rig.makePrivate(t)
	for _, person := range []string{contractOther, contractApprover} {
		seedMember(t, f.dispatch.rig.database, f.dispatch.rig.deps, person, "full", "")
	}
	requireTaken(t, "the owner lists the future removed member", f.dispatch.rig.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+privateTestProject+"/access/persons/"+url.PathEscape(contractOther), nil), http.StatusOK)
	traced := storetest.Traced(t, f.dispatch.rig.database.Pool, f.trace, nil)
	f.database = storetest.SingleConnection(t, &store.Store{Pool: traced})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: f.database, oidc: f.dispatch.issuer.verifier(t), logger: slog.New(f.logs),
		accessAccounts: []ServiceSubject{{Subject: serviceTokenSubject}}, deploymentVisibilityReadWait: true,
	})
	f.handler, f.served = handler, served
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	f.url = server.URL
	f.account = ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE",
		accountTokenFile(t, f.dispatch.issuer.mint(t, serviceTokenAudience)))
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	f.reads = &visibilityCipherReads{RoundTripper: transport}
	f.client = projectaccess.New(server.URL, f.account, &http.Client{Transport: f.reads})
	clientClock := clocktest.New(time.Now())
	f.client.UseClock(clientClock.Now)
	f.client.Keep(f.broker.brokerStore, slog.New(f.logs), nil)
	m := f.broker.requestMachine
	m.Log = slog.New(f.logs)
	m.Projects = f.client
	m.Clock = clocktest.WithNow(clock.Real(), f.broker.clock.Now)
	directory := groupstest.New()
	directory.Set(visibilityCipherGroup, contractOther, contractApprover)
	local := m.Secrets.(*memory.Store)
	local.Put(policytest.ListedSecret("DEEL_API_KEY", contractOther, policy.TierHuman, contractOther, "fixture-value"))
	local.Put(policytest.Secret("GROUP_KEY", record.GroupPrefix+visibilityCipherGroup, policy.TierHuman, "fixture-group-value"))
	local.Put(policytest.Secret("DIRECT_KEY", contractOther, policy.TierHuman, "fixture-direct-value"))
	loader := policytest.Loader(local)
	loader.Groups = directory
	m.Policy = policytest.Bound(t, loader, f.broker.brokerStore, f.broker.clock)
	m.Groups = directory
	m.Chain = requests.NewChainVerifier(f.broker.brokerStore, f.broker.BrokerURL, time.Minute, m.Policy)
	m.Chain.Groups = directory
	decision, err := m.Policy.Get().Evaluate("DEEL_API_KEY", policy.Requester{Operator: contractOther})
	if err != nil || decision.Outcome != policy.Approval || decision.Approver != contractOther || m.Policy.Get().Secrets["DEEL_API_KEY"].Project != "" {
		t.Fatalf("the removed person's untagged-secret policy = %+v, %v; want their allowed human approval", decision, err)
	}

	f.pending = f.ask(t, contractOther, "Review PRIV-1 before rotating this credential", "DEEL_API_KEY")
	f.plain = f.ask(t, contractOther, "Rotate this credential without an issue reference", "DEEL_API_KEY")
	group := f.ask(t, contractApprover, "Review PRIV-1 before ending this group grant", "GROUP_KEY")
	f.broker.approveOnBrokerPage(t, contractOther, group.RecordID)
	f.groupGrant = f.broker.grantOf(t, group, group.RequestID)
	var approver string
	if err := f.broker.brokerStore.Pool.QueryRow(t.Context(), `select approver from grants where id=$1`, f.groupGrant).Scan(&approver); err != nil || approver != record.GroupPrefix+visibilityCipherGroup {
		t.Fatalf("the group grant's approver = %q, %v; want its group, not the deciding person's login", approver, err)
	}
	named := f.ask(t, contractApprover, "Review PRIV-1 before ending this named grant", "DIRECT_KEY")
	f.broker.approveOnBrokerPage(t, contractOther, named.RecordID)
	f.namedGrant = f.broker.grantOf(t, named, named.RequestID)
	f.browser = ciphertest.NewBrowser(t, f.broker.BrokerURL, http.DefaultTransport, f.broker.issuer)
	f.browser.SignIn(t, f.pending.RecordID, ciphertest.Person(contractOther))
	form := ciphertest.DecisionForm(t, f.browser.Page(t, f.pending.RecordID).Body, f.pending.RecordID)
	if form == nil {
		t.Fatal("the allowed project member was offered no approval")
	}
	f.approval = ciphertest.Decision(form, "approve")
	f.plainBrowser = ciphertest.NewBrowser(t, f.broker.BrokerURL, http.DefaultTransport, f.broker.issuer)
	f.plainBrowser.SignIn(t, f.plain.RecordID, ciphertest.Person(contractOther))
	plainForm := ciphertest.DecisionForm(t, f.plainBrowser.Page(t, f.plain.RecordID).Body, f.plain.RecordID)
	if plainForm == nil {
		t.Fatal("the untagged project-free request was offered no approval")
	}
	f.plainApproval = ciphertest.Decision(plainForm, "approve")
	f.wantListed(t, f.pending.RecordID, true)
	f.wantListed(t, f.plain.RecordID, true)
	f.snapshot = snapshotProjectRows(t, f.dispatch.rig.database)
	accessWrite(t, f.dispatch.rig.database, "raise the served private revision above the snapshot", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: brokerTestPerson}
		if _, _, err := access.SetVisibility(t.Context(), tx, f.dispatch.rig.deps.Events, privateTestProject, model.ProjectPublic, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, f.dispatch.rig.deps.Events, privateTestProject, model.ProjectPrivate, by)
		return err
	})
	answer, err := f.client.Access(projectaccess.Fresh(t.Context()), privateTestProject, contractOther)
	if err != nil || !answer.Visible || !answer.Private() {
		t.Fatalf("prime visible membership through Dispatch = %+v, %v; want visible and private", answer, err)
	}
	kept, found, err := f.broker.brokerStore.KeptProjectStanding(t.Context(), contractOther, privateTestProject)
	if err != nil || !found || !kept.Visible || kept.Visibility != "private" {
		t.Fatalf("the persisted Cipher standing = %+v, found %t, %v; want visible and private", kept, found, err)
	}
	requireTaken(t, "the owner removes the person", f.dispatch.rig.asPerson(t, http.MethodDelete,
		"/api/v1/projects/"+privateTestProject+"/access/persons/"+url.PathEscape(contractOther), nil), http.StatusOK)
	actual, err := access.Answer(t.Context(), f.dispatch.rig.database.Pool, privateTestProject, contractOther)
	if err != nil || actual.Visible {
		t.Fatalf("membership after the owner's removal = %+v, %v; want hidden", actual, err)
	}
	clientClock.Advance(projectaccess.CacheTTL + time.Millisecond)
	if age := clientClock.Now().Sub(kept.AskedAt); age <= projectaccess.CacheTTL || age >= projectaccess.KeptAnswerTTL {
		t.Fatalf("the kept visible answer is %s old; want it past the cache and within the keeper's lifetime", age)
	}
	if kind, err := f.client.MemberKind(t.Context(), contractOther); err != nil || kind != projectaccess.MemberFull {
		t.Fatalf("the removed project member's current member kind = %q, %v; want full", kind, err)
	}
	return f
}

func (f *visibilityCipherFixture) ask(t *testing.T, operator, reason, secret string) contractSession {
	t.Helper()
	session := f.broker.newSession(t, operator)
	request := f.broker.request(t, session, reason, secret)
	if request.State != "pending" || request.RecordID == nil {
		t.Fatalf("request %s as %s = %+v; want pending", secret, operator, request)
	}
	session.RequestID, session.RecordID = request.RequestID, *request.RecordID
	return session
}

func (f *visibilityCipherFixture) wantListed(t *testing.T, id string, want bool) {
	t.Helper()
	rows := f.broker.pendingFor(t, contractOther)
	if got := slices.ContainsFunc(rows, func(row contractPending) bool { return row.RecordID == id }); got != want {
		t.Errorf("the removed person's pending list contains %s = %t; want %t (rows: %+v)", id, got, want, rows)
	}
}

func (f *visibilityCipherFixture) wantGrantRevoked(t *testing.T, id string, want bool) {
	t.Helper()
	var revoked bool
	if err := f.broker.brokerStore.Pool.QueryRow(t.Context(), `select revoked_at is not null from grants where id=$1`, id).Scan(&revoked); err != nil || revoked != want {
		t.Errorf("grant %s revoked = %t, %v; want %t", id, revoked, err, want)
	}
}

func (f *visibilityCipherFixture) installFault(t *testing.T, name string) func() {
	t.Helper()
	switch name {
	case "first_raise_locked":
		f.served.revisions = access.NewServedRevisions(visibilityReadWait)
		hold := lockstep.HoldOwner(t, f.dispatch.rig.database, &lockstep.Hold{Name: "the project's owner lock"}, store.ProjectOwner(privateTestProject))
		return sync.OnceFunc(hold.Release)
	case "first_raise_stopped":
		deployed, stopped := f.served.revisions, access.NewServedRevisions(visibilityReadWait)
		stopped.WaitRepairs()
		f.served.revisions = stopped
		return sync.OnceFunc(func() { f.served.revisions = deployed })
	case "restored_state_held", "restored_read_only":
		restoreProjectRows(t, f.dispatch.rig.database, f.snapshot)
		state := storetest.VisibilityStateOf(t, f.dispatch.rig.database, privateTestProject)
		if floor := f.served.revisions.Floor(privateTestProject); state.Revision >= floor {
			t.Fatalf("the restored revision %d is not below the actual served floor %d", state.Revision, floor)
		}
		if name == "restored_read_only" {
			if _, err := f.database.Pool.Exec(t.Context(), `set default_transaction_read_only = on`); err != nil {
				t.Fatal(err)
			}
			answer, err := access.Answer(t.Context(), f.database.Pool, privateTestProject, contractOther)
			if err != nil || answer.Visible || answer.VisibilityRevision != state.Revision {
				t.Fatalf("the genuine first read on the read-only database = %+v, %v; want the restored hidden answer", answer, err)
			}
			return sync.OnceFunc(func() {
				if _, err := f.database.Pool.Exec(t.Context(), `set default_transaction_read_only = off`); err != nil {
					t.Errorf("restore writable transactions: %v", err)
				}
			})
		}
		row := lockstep.HoldRow(t, f.dispatch.rig.database, &lockstep.Hold{Name: "the restored visibility state"},
			`select project_key from project_visibility_states where project_key=$1 for update`, privateTestProject)
		return sync.OnceFunc(row.Release)
	case "missing_state":
		state := storetest.VisibilityStateOf(t, f.dispatch.rig.database, privateTestProject)
		tag, err := f.dispatch.rig.database.Pool.Exec(t.Context(), `delete from project_visibility_states where project_key=$1`, privateTestProject)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove the project's state row: %d rows, %v", tag.RowsAffected(), err)
		}
		return sync.OnceFunc(func() {
			if _, err := f.dispatch.rig.database.Pool.Exec(t.Context(), `insert into project_visibility_states
				(project_key, closing, closing_since, visibility_revision) values ($1,$2,$3,$4)`,
				privateTestProject, state.Closing, state.ClosingSince, state.Revision); err != nil {
				t.Errorf("restore the project's state row: %v", err)
			}
		})
	case "database_unavailable":
		f.database.Pool.Close()
		return func() {}
	default:
		t.Fatalf("unknown visibility fault %q", name)
		return nil
	}
}

type visibilityCipherRead struct {
	status   int
	code     string
	message  string
	err      error
	deadline time.Time
}

type visibilityCipherReads struct {
	http.RoundTripper
	mu    sync.Mutex
	reads []*visibilityCipherRead
}

func (p *visibilityCipherReads) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/membership") {
		return p.RoundTripper.RoundTrip(r)
	}
	deadline, _ := r.Context().Deadline()
	read := &visibilityCipherRead{deadline: deadline}
	p.mu.Lock()
	p.reads = append(p.reads, read)
	p.mu.Unlock()
	response, err := p.RoundTripper.RoundTrip(r)
	var code string
	var message string
	var status int
	if response != nil {
		status = response.StatusCode
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(body))
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &refusal) == nil {
			code, message = refusal.Code, refusal.Error
		}
	}
	p.mu.Lock()
	*read = visibilityCipherRead{status: status, code: code, message: message, err: err, deadline: deadline}
	p.mu.Unlock()
	return response, err
}

func (p *visibilityCipherReads) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.reads)
}

func (p *visibilityCipherReads) since(before int) []visibilityCipherRead {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]visibilityCipherRead, 0, len(p.reads)-before)
	for _, read := range p.reads[before:] {
		out = append(out, *read)
	}
	return out
}

func (p *visibilityCipherReads) wantRefused(t *testing.T, before int) {
	t.Helper()
	reads := p.since(before)
	if len(reads) == 0 {
		t.Error("the operation made no real membership request to Dispatch")
	}
	for _, read := range reads {
		if read.err != nil || read.status != http.StatusServiceUnavailable || read.code != "VISIBILITY_NOT_READY" {
			t.Errorf("Dispatch's actual membership response = %d %q, %v; want 503 VISIBILITY_NOT_READY before Cipher's read ends", read.status, read.code, read.err)
		}
	}
}

func (f *visibilityCipherFixture) wantRepairEndedBy(t *testing.T, sqlState string) {
	t.Helper()
	account := f.dispatch.issuer.mint(t, serviceTokenAudience)
	deployed := f.served.revisions
	probed := access.NewServedRevisions(visibilityCauseWindow)
	probed.Served(privateTestProject, deployed.Floor(privateTestProject))
	f.served.revisions = probed
	response := agentRequest(t, f.handler, http.MethodGet,
		"/api/v1/projects/"+privateTestProject+"/membership?person="+url.QueryEscape(contractOther), nil, account)
	probed.WaitRepairs()
	f.served.revisions = deployed

	wantAccess(t, "a membership read with "+visibilityCauseWindow.String()+" to repair the restored project", response,
		http.StatusServiceUnavailable, apicode.VisibilityNotReady)
	if failed := f.trace.failures(); len(failed) != 1 || !store.ReadSQLState(failed[0]).Is(sqlState) {
		t.Errorf("the repair's updates failed with %v; want one, ended by PostgreSQL with SQLSTATE %s", failed, sqlState)
	}
}

type visibilityRepairTrace struct {
	mu     sync.Mutex
	failed []error
}

type tracedRepairKey struct{}

func (p *visibilityRepairTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "update project_visibility_states") {
		return context.WithValue(ctx, tracedRepairKey{}, true)
	}
	return ctx
}

func (p *visibilityRepairTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err == nil || ctx.Value(tracedRepairKey{}) == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failed = append(p.failed, data.Err)
}

func (p *visibilityRepairTrace) failures() []error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.failed)
}

func (f *visibilityCipherFixture) wantFaultLogged(t *testing.T) {
	t.Helper()
	for _, entry := range f.logs.Records() {
		if entry.Level != slog.LevelError {
			continue
		}
		project, cause := "", ""
		entry.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "project":
				project = attr.Value.String()
			case "error":
				cause = attr.Value.String()
			}
			return true
		})
		if project == privateTestProject && cause != "" {
			return
		}
	}
	t.Error("the visibility fault wrote no ERROR with its project and nonempty cause")
}
