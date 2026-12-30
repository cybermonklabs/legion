//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type switchesStandIn struct {
	mu       sync.Mutex
	compared bool
	lost     int64
	missing  []string
	revision int64
	since    time.Duration
}

func (s *switchesStandIn) Compared() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.compared
}

func (s *switchesStandIn) Lost(_ string, revision int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lost == revision
}

func (s *switchesStandIn) lose(revision int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lost = revision
}

func (s *switchesStandIn) Missing(_ string, revision int64, since time.Duration) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision, s.since = revision, since
	return s.missing
}

func (s *switchesStandIn) say(compared bool, missing ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.compared, s.missing = compared, missing
}

func rowRulesHold(context.Context, pgx.Tx) (string, error) { return "", nil }

type clickFixture struct {
	testserver.AccessFixture
}

func (f clickFixture) listPerson(t *testing.T, project, person string) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "list "+person+" on "+project, func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, f.Deps.Events, project, "person", person, model.Actor{Kind: "user", ID: apitest.AccessOwner})
		return err
	})
}

func newClickFixture(t *testing.T, options testserver.TestServerOptions) clickFixture {
	t.Helper()
	options.PrivateSwitch = true
	if options.RowRules == nil {
		options.RowRules = rowRulesHold
	}
	return clickFixture{testserver.NewAccessFixture(t, options)}
}

func (f clickFixture) click(t *testing.T, version, key, visibility, login string) *httptest.ResponseRecorder {
	t.Helper()
	return f.Send(t, http.MethodPut, version+"/projects/"+key+"/access", map[string]any{"visibility": visibility}, login)
}

func (f clickFixture) listChannel(t *testing.T, key, channel string) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "list "+channel+" on "+key, func(tx pgx.Tx) error {
		_, _, err := access.SetSlackChannels(context.Background(), tx, f.Deps.Events, key, []string{channel},
			model.Actor{Kind: "user", ID: apitest.AccessOwner}, model.ServerViewer)
		return err
	})
}

type switchRows struct {
	visibility string
	events     int64
	switches   []string
}

func (f clickFixture) switchRows(t *testing.T, key string) switchRows {
	t.Helper()
	rows := switchRows{events: apitest.CountRows(t, f.Database, `select count(*) from events where project_key = $1`, key)}
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select visibility, array(select state from project_privacy_preparations where project_key = key order by revision)
		from projects where key = $1`, key).Scan(&rows.visibility, &rows.switches); err != nil {
		t.Fatal(err)
	}
	return rows
}

func (rows switchRows) same(other switchRows) bool {
	return rows.visibility == other.visibility && rows.events == other.events && slices.Equal(rows.switches, other.switches)
}

func TestARefusedClickSaysWhyAndWritesNothing(t *testing.T) {
	t.Parallel()
	const channel = "C0123456789"
	for _, refused := range []struct {
		name    string
		options testserver.TestServerOptions
		login   string
		code    apicode.Code
		says    string
	}{
		{name: "a person on the project's list who is not its owner", options: testserver.TestServerOptions{PrivateSwitch: true, RowRules: rowRulesHold},
			login: apitest.AccessFull, code: apicode.ProjectOwnerRequired, says: "only the project's owner"},
		{name: "the feature off", options: testserver.TestServerOptions{RowRules: rowRulesHold},
			login: apitest.AccessOwner, code: apicode.PrivateSwitchUnavailable, says: "not turned on"},
		{name: "no row rules", options: testserver.TestServerOptions{PrivateSwitch: true},
			login: apitest.AccessOwner, code: apicode.PrivateSwitchRowRules, says: "row rules are off"},
		{name: "a table without its rule", options: testserver.TestServerOptions{PrivateSwitch: true,
			RowRules: func(context.Context, pgx.Tx) (string, error) { return "the table messages has no row rule", nil }},
			login: apitest.AccessOwner, code: apicode.PrivateSwitchRowRules, says: "the table messages has no row rule"},
		{name: "a Slack channel of another private project", options: testserver.TestServerOptions{PrivateSwitch: true, RowRules: rowRulesHold},
			login: apitest.AccessOwner, code: apicode.PrivateSwitchSlackChannel, says: "Slack channel " + channel + " belongs to another private project"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			t.Parallel()
			f := clickFixture{testserver.NewAccessFixture(t, refused.options)}
			f.Project(t, "CLICKED")
			if refused.login == apitest.AccessFull {
				f.listPerson(t, "CLICKED", refused.login)
			}
			if refused.code == apicode.PrivateSwitchSlackChannel {
				f.Project(t, "HOLDER")
				f.listChannel(t, "HOLDER", channel)
				f.listChannel(t, "CLICKED", channel)
				f.MakePrivate(t, "HOLDER")
			}
			before := f.switchRows(t, "CLICKED")
			for _, version := range []string{"/api/v1", "/api/v2"} {
				response := f.click(t, version, "CLICKED", model.ProjectPrivate, refused.login)
				apitest.WantAccess(t, version+" the click", response, refused.code.Status(), refused.code)
				if said := apitest.GateRefusalOf(response).Error; !strings.Contains(said, refused.says) || strings.Contains(said, "HOLDER") {
					t.Errorf("%s refuses the click with %q, want %q and no other project's name", version, said, refused.says)
				}
			}
			if after := f.switchRows(t, "CLICKED"); !after.same(before) {
				t.Errorf("the refused clicks left %+v, want %+v", after, before)
			}
		})
	}
}

func TestTheNewestClickCountsAndARepeatedOneChangesNothing(t *testing.T) {
	t.Parallel()
	switches := &switchesStandIn{compared: true}
	f := newClickFixture(t, testserver.TestServerOptions{PrivateSwitches: switches})
	issue := f.Project(t, "CLICKED")
	reads := func(login string) int { return f.Send(t, http.MethodGet, "/api/v2/issues/"+issue, nil, login).Code }
	clicked := f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, apitest.AccessOwner)
	apitest.WantAccess(t, "the owner's click", clicked, http.StatusOK, apicode.Code{})
	first := apitest.DecodeBody[model.ProjectAccess](t, clicked)
	if first.Visibility != model.ProjectPrivate || first.Closing == nil || first.Closing.ClickedAt == nil || len(first.Closing.Missing) != 0 {
		t.Fatalf("the answer to the click = %+v (closing %+v), want private and closing, waiting for no name", first, first.Closing)
	}
	if outsider, owner := reads(apitest.AccessFull), reads(apitest.AccessOwner); outsider != http.StatusNotFound || owner != http.StatusOK {
		t.Errorf("after the click an outsider reads the issue %d and the owner %d, want 404 and 200", outsider, owner)
	}
	after := f.switchRows(t, "CLICKED")
	if !slices.Equal(after.switches, []string{"preparing"}) {
		t.Fatalf("the click left the switches %v, want one preparing", after.switches)
	}
	again := apitest.DecodeBody[model.ProjectAccess](t, f.click(t, "/api/v1", "CLICKED", model.ProjectPrivate, apitest.AccessAdmin))
	if again.Closing == nil || again.Closing.ClickedAt == nil || !again.Closing.ClickedAt.Equal(*first.Closing.ClickedAt) {
		t.Errorf("a second click answers closing %+v, want the first click's time %s", again.Closing, first.Closing.ClickedAt)
	}
	if now := f.switchRows(t, "CLICKED"); !now.same(after) {
		t.Errorf("a second click left %+v, want %+v", now, after)
	}
	opened := apitest.DecodeBody[model.ProjectAccess](t, f.click(t, "/api/v2", "CLICKED", model.ProjectPublic, apitest.AccessOwner))
	if opened.Visibility != model.ProjectPublic || opened.Closing != nil || reads(apitest.AccessFull) != http.StatusOK {
		t.Errorf("turning it off answers %+v (closing %+v), want public at once", opened, opened.Closing)
	}
	after = f.switchRows(t, "CLICKED")
	if !slices.Equal(after.switches, []string{"preparing", "cancelled"}) {
		t.Errorf("turning it off left the switches %v, want the click cancelled", after.switches)
	}
	apitest.WantAccess(t, "a second click on public", f.click(t, "/api/v2", "CLICKED", model.ProjectPublic, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	if now := f.switchRows(t, "CLICKED"); !now.same(after) {
		t.Errorf("a second click on public left %+v, want %+v", now, after)
	}
	apitest.WantAccess(t, "a new click on private", f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	var newest int64
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select max(revision) from project_privacy_preparations where project_key = 'CLICKED'`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	switches.mu.Lock()
	asked := switches.revision
	switches.mu.Unlock()
	if asked != newest {
		t.Errorf("what the new click waits for was asked of the switch %d, want its own, %d", asked, newest)
	}
}

func TestClosingStandsUntilTheSwitchHasEndedAndTheListIsCompared(t *testing.T) {
	t.Parallel()
	switches := &switchesStandIn{}
	f := clickFixture{testserver.NewAccessFixture(t, testserver.TestServerOptions{PrivateSwitches: switches})}
	f.Project(t, "GOING")
	f.listPerson(t, "GOING", apitest.AccessFull)
	f.listPerson(t, "GOING", apitest.AccessRestricted)
	answers := func(t *testing.T) map[string]*model.ProjectClosing {
		t.Helper()
		answered := map[string]*model.ProjectClosing{}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			path := version + "/projects/GOING/access"
			for name, response := range map[string]*httptest.ResponseRecorder{
				"the owner's read":          f.Send(t, http.MethodGet, path, nil, apitest.AccessOwner),
				"an administrator's read":   f.Send(t, http.MethodGet, path, nil, apitest.AccessAdmin),
				"the limited member's read": f.Send(t, http.MethodGet, path, nil, apitest.AccessRestricted),
				"a transfer to the owner":   f.Send(t, http.MethodPut, path, map[string]any{"owner": apitest.AccessOwner}, apitest.AccessOwner),
				"a person added":            f.Send(t, http.MethodPut, path+"/persons/"+apitest.AccessFull, nil, apitest.AccessOwner),
				"a person taken off":        f.Send(t, http.MethodDelete, path+"/persons/nobody@example.com", nil, apitest.AccessOwner),
			} {
				apitest.WantAccess(t, version+" "+name, response, http.StatusOK, apicode.Code{})
				answered[version+" "+name] = apitest.DecodeBody[model.ProjectAccess](t, response).Closing
			}
		}
		return answered
	}
	want := func(t *testing.T, clicked *time.Time, missing ...string) {
		t.Helper()
		for name, closing := range answers(t) {
			switch {
			case closing == nil:
				t.Errorf("%s has no closing, want one that waits for %v", name, missing)
			case !slices.Equal(closing.Missing, missing):
				t.Errorf("%s waits for %v, want %v", name, closing.Missing, missing)
			case (closing.ClickedAt == nil) != (clicked == nil) || clicked != nil && !closing.ClickedAt.Equal(*clicked):
				t.Errorf("%s was clicked at %v, want %v", name, closing.ClickedAt, clicked)
			}
		}
	}
	wantNone := func(t *testing.T) {
		t.Helper()
		for name, closing := range answers(t) {
			if closing != nil {
				t.Errorf("%s has closing %+v, want none", name, closing)
			}
		}
	}
	wantNone(t)

	f.MakePrivate(t, "GOING")
	apitest.SeedExec(t, f.Database, "age GOING's click", `update project_privacy_preparations set asked_at = asked_at - interval '29 minutes'`)
	var clicked time.Time
	var revision int64
	if err := f.Database.Pool.QueryRow(t.Context(), `
		select asked_at, revision from project_privacy_preparations where project_key = 'GOING'`).Scan(&clicked, &revision); err != nil {
		t.Fatal(err)
	}
	want(t, &clicked)
	switches.mu.Lock()
	since := switches.since
	switches.mu.Unlock()
	if since < 29*time.Minute || since > time.Hour {
		t.Errorf("what is missing was asked %s after the click, want at least 29 minutes by the database's time", since)
	}
	switches.say(true, "archive", "Dispatch's own check")
	want(t, &clicked, "archive", "Dispatch's own check")

	switches.say(false, "archive")
	testserver.SeedPrivacyPreparation(t, f.AccessFixture, "GOING", "committed", revision+1)
	want(t, &clicked, "Envoy")
	switches.say(true, "archive")
	wantNone(t)
	switches.lose(revision + 1)
	want(t, &clicked, "Envoy")
	switches.lose(revision)
	wantNone(t)

	apitest.SeedExec(t, f.Database, "lose GOING's switches", `delete from project_privacy_preparations`)
	switches.say(true)
	want(t, nil)
}

const restrictedClickWithin = 5 * time.Second

func TestAClickGoesOnWithoutTheRestrictionsLockWhileAnotherHoldsIt(t *testing.T) {
	t.Parallel()
	f := newClickFixture(t, testserver.TestServerOptions{})
	f.Project(t, "CLICKED")
	ctx := context.Background()
	holder, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, api.RestrictionLockForTest); err != nil {
		t.Fatal(err)
	}
	clicked := time.Now()
	apitest.WantAccess(t, "a click while another transaction holds the restriction's lock",
		f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, apitest.AccessOwner), http.StatusOK, apicode.Code{})
	if waited := time.Since(clicked); waited < api.RestrictionLockWaitForTest {
		t.Errorf("the click went on after %s, want it to wait %s for the restriction's lock", waited, api.RestrictionLockWaitForTest)
	} else if waited > restrictedClickWithin {
		t.Errorf("the click went on after %s, want it within %s although the lock is still held", waited, restrictedClickWithin)
	}
	if rows := f.switchRows(t, "CLICKED"); rows.visibility != model.ProjectPrivate {
		t.Errorf("the click without the lock left %+v, want the project private", rows)
	}
}

func TestOfTwoClicksThatShareASlackChannelOneIsRefused(t *testing.T) {
	t.Parallel()
	const channel = "C0123456789"
	f := newClickFixture(t, testserver.TestServerOptions{})
	keys := []string{"LEFT", "RIGHT"}
	for _, key := range keys {
		f.Project(t, key)
		f.listChannel(t, key, channel)
	}
	ctx := context.Background()
	holder, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, api.RestrictionLockForTest); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, len(keys))
	for _, key := range keys {
		go func() { answered <- f.click(t, "/api/v2", key, model.ProjectPrivate, apitest.AccessOwner) }()
	}
	var codes []int
	for range keys {
		answer := testwait.Receive(t, "a click's answer", answered)
		codes = append(codes, answer.Code)
		if answer.Code == http.StatusConflict {
			apitest.WantAccess(t, "the click that lost", answer, http.StatusConflict, apicode.PrivateSwitchSlackChannel)
		}
	}
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
		t.Errorf("two clicks that share a Slack channel answer %v, want one 200 and one 409", codes)
	}
	if private := apitest.CountRows(t, f.Database, `select count(*) from projects where visibility = 'private'`); private != 1 {
		t.Errorf("the two clicks left %d projects private, want one", private)
	}
}

func TestTheRestrictionsLockAndTheRowRulesComeBeforeTheProjectsLock(t *testing.T) {
	t.Parallel()
	judged := make(chan struct{}, 1)
	f := newClickFixture(t, testserver.TestServerOptions{
		RowRules: func(context.Context, pgx.Tx) (string, error) {
			judged <- struct{}{}
			return "", nil
		},
	})
	f.Project(t, "CLICKED")
	ctx := context.Background()
	holder, err := f.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner("CLICKED")); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- f.click(t, "/api/v2", "CLICKED", model.ProjectPrivate, apitest.AccessOwner) }()
	apitest.WaitForDatabaseLocks(t, holder, 1)
	select {
	case <-judged:
	default:
		t.Error("the click waits for the project's lock before judging the row rules")
	}
	var free bool
	if err := f.Database.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext('dispatch-privacy-answer'), 0)`).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if free {
		t.Error("the click waits for the project's lock without the restriction's lock")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	apitest.WantAccess(t, "the click once the project's lock is free",
		testwait.Receive(t, "the click's answer", answered), http.StatusOK, apicode.Code{})
}
