package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/rolelease"
)

func under(rule natsversion.HubRule) func(context.Context, *nats.Conn) error {
	return func(ctx context.Context, conn *nats.Conn) error {
		return rule.Refusal(ctx, natsversion.ServiceRoleService, func(context.Context) (natsversion.HubBuild, error) {
			return natsversion.HubBuild{Version: conn.ConnectedServerVersion()}, nil
		})
	}
}

type link struct {
	url  atomic.Pointer[string]
	conn atomic.Pointer[nats.Conn]
}

func (l *link) dial(context.Context) (*nats.Conn, error) {
	conn, err := nats.Connect(*l.url.Load(), nats.NoReconnect())
	if err == nil {
		l.conn.Store(conn)
	}
	return conn, err
}

func (l *link) movesTo(url string) {
	l.url.Store(&url)
	if conn := l.conn.Load(); conn != nil {
		conn.Close()
	}
}

type hubRig struct {
	*testing.T
	stock, fixed  string
	calls, stores link
	world         *storetest.World
	shifts        *Shifts
	base          string
	asked, writes atomic.Int64
	open          atomic.Int64
}

func newHubRig(t *testing.T, hub func(context.Context, *nats.Conn) error) *hubRig {
	t.Helper()
	r := &hubRig{T: t, world: storetest.NewWorldOn(time.Now)}
	_, r.stock = testnats.StartAnnouncing(t, "2.15.4")
	_, r.fixed = testnats.StartAnnouncing(t, "2.15.5")
	r.world.Seen("ses_holder", "p1")
	r.shifts = &Shifts{
		Calls: r.calls.dial, Stores: r.stores.dial, Left: leaves(time.Hour),
		Hub: func(ctx context.Context, conn *nats.Conn) error {
			defer r.asked.Add(1)
			return hub(ctx, conn)
		},
		Open: func(context.Context, *nats.Conn, *nats.Conn, *rolestore.Seen, *roleservice.Signals, *slog.Logger) (roleservice.Stores, func(), error) {
			r.open.Add(1)
			return storetest.Around(r.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
				if call.Writes() {
					r.writes.Add(1)
				}
				return do()
			}), func() { r.open.Add(-1) }, nil
		},
	}
	return r
}

func (r *hubRig) starts() { r.base, _, _ = runShifts(r.T, r.shifts) }

func (r *hubRig) awaitNotReady(why string) {
	r.Helper()
	testwait.Until(r, "/readyz to answer 503 with "+why, func() (string, bool) {
		status, body := health(r, r.base, "/readyz")
		return body.Error, status == http.StatusServiceUnavailable && strings.Contains(body.Error, why)
	})
}

func (r *hubRig) claims() string {
	r.Helper()
	acme := named("ACME")
	connect := func(t testing.TB, options ...nats.Option) *nats.Conn {
		return testnats.Connect(t, *r.calls.url.Load(), options...)
	}
	return (&service{connect: connect, logs: &logtest.Buffer{}}).claim(r.T, "ses_holder", acme, &acme).Result
}

func (r *hubRig) sends(id string) string {
	r.Helper()
	acme := named("ACME")
	request := sendOf(r, id, acme, map[string]any{"topic": "notifications.role.ACME.reviewer"})
	request.Project, request.Projects = "ACME", acme.Projects
	return newSession(r.T, *r.calls.url.Load(), sender, acme).send(r, request).Outcome
}

func (r *hubRig) leavesWork(id string) {
	r.Helper()
	const age = 73 * time.Hour
	r.world.Pass(-age)
	defer r.world.Pass(age)
	topic := "notifications.role.ACME.tester"
	answer, err := r.world.Engine().Send(r.Context(), rolelease.Caller{Kind: rolelease.CallerSession, Session: sender, Projects: []string{"ACME"}},
		roleservice.SendRequest{Role: "tester", Project: "ACME", ID: id, Origin: topic, Mode: native.RoleDeliveryOrdinary, Envelope: envelope(r, id, map[string]any{"topic": topic})})
	require.NoError(r, err)
	require.Equal(r, native.RoleSendOutcomeStored, answer.Result)
}

func (r *hubRig) work() (messages, notices int) {
	r.Helper()
	return len(r.world.Mail.Stored()), len(r.world.Notices())
}

func (r *hubRig) awaitWorkDone(notices int) {
	r.Helper()
	testwait.Eventually(r, "the pass to end the old message and to tell its sender", func() bool {
		left, told := r.work()
		return left == 0 && told > notices
	})
}

func (r *hubRig) leavesALink() rolelease.Link {
	r.Helper()
	link := rolelease.Link{Session: "ses_new", Replaced: "ses_old", Principal: "person-1", At: time.Now().AddDate(0, 0, -31)}
	text, err := rolelease.EncodeLink(link)
	require.NoError(r, err)
	landed, err := r.world.Links.Write(r.Context(), link.Key(), text, 0)
	require.NoError(r, err)
	require.True(r, landed)
	return link
}

func (r *hubRig) awaitCleanUp(link rolelease.Link) {
	r.Helper()
	testwait.Eventually(r, "the first clean-up to delete the link that is over", func() bool {
		record, err := r.world.Links.Read(r.Context(), link.Key())
		return err == nil && !record.Found
	})
}

func (r *hubRig) staysIdle() {
	r.Helper()
	asked, writes := r.asked.Load(), r.writes.Load()
	testwait.Eventually(r, "the next tries", func() bool { return r.asked.Load() >= asked+2 })
	require.Equal(r, writes, r.writes.Load(), "a write to the stores")
	require.Zero(r, r.open.Load(), "open stores")
	left, _ := r.work()
	require.Equal(r, 1, left, "the old message")
}

var linkOf = map[string]func(*hubRig) *link{
	"the calls":  func(r *hubRig) *link { return &r.calls },
	"the stores": func(r *hubRig) *link { return &r.stores },
}

func TestNoRoleIsServedWhileTheRuleRefusesTheServerOfAConnection(t *testing.T) {
	t.Parallel()
	for name, pick := range linkOf {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newHubRig(t, under(natsversion.HubRule{Minimum: "2.15.5"}))
			moving := pick(r)
			r.calls.movesTo(r.fixed)
			r.stores.movesTo(r.fixed)
			moving.movesTo(r.stock)
			r.leavesWork("waits.new")
			link := r.leavesALink()
			r.starts()
			refusal := natsversion.ErrHubNotFixed.Error() + `: the hub runs nats-server "2.15.4"`
			r.awaitNotReady(refusal)
			subject, err := native.RoleSendSubject(native.RoleCallerSession, sender, sessionContext(t, sender, named("ACME")))
			require.NoError(t, err)
			_, err = testnats.Connect(t, *r.calls.url.Load()).RequestWithContext(testwait.Context(t), subject, nil)
			require.ErrorIs(t, err, nats.ErrNoResponders, "a new process takes no request")
			r.staysIdle()

			moving.movesTo(r.fixed)
			awaitReady(t, r.base, http.StatusOK)
			r.awaitWorkDone(0)
			r.awaitCleanUp(link)
			require.Equal(t, native.RoleClaimResultHeld, r.claims())

			moving.movesTo(r.stock)
			r.awaitNotReady(refusal)
			testwait.Eventually(t, "the end of the shift before", func() bool { return r.open.Load() == 0 })
			r.leavesWork("waits.later")
			require.Equal(t, native.RoleClaimResultUnavailable, r.claims())
			require.Equal(t, native.RoleSendOutcomeUnavailable, r.sends("publish.held"))
			r.staysIdle()
			r.awaitNotReady(refusal)

			_, told := r.work()
			moving.movesTo(r.fixed)
			awaitReady(t, r.base, http.StatusOK)
			r.awaitWorkDone(told)
			require.Equal(t, native.RoleClaimResultHeld, r.claims())
			require.Equal(t, native.RoleSendOutcomeDelivered, r.sends("publish.served"))
		})
	}
}

func TestABuildThatCannotBeReadIsNoPermission(t *testing.T) {
	t.Parallel()
	var read atomic.Bool
	r := newHubRig(t, func(ctx context.Context, _ *nats.Conn) error {
		return natsversion.HubRule{Minimum: "2.15.5"}.Refusal(ctx, natsversion.ServiceRoleService, func(context.Context) (natsversion.HubBuild, error) {
			if !read.Load() {
				return natsversion.HubBuild{}, errors.New("no INFO was kept")
			}
			return natsversion.HubBuild{Version: "2.15.5"}, nil
		})
	})
	r.calls.movesTo(r.fixed)
	r.stores.movesTo(r.fixed)
	r.leavesWork("waits.unread")
	r.starts()
	r.awaitNotReady(natsversion.ErrHubUnread.Error() + ": no INFO was kept")
	r.staysIdle()
	read.Store(true)
	awaitReady(t, r.base, http.StatusOK)
	r.awaitWorkDone(0)

	read.Store(false)
	r.calls.movesTo(r.fixed)
	r.awaitNotReady(natsversion.ErrHubUnread.Error() + ": no INFO was kept")
	testwait.Eventually(t, "the end of the shift before", func() bool { return r.open.Load() == 0 })
	require.Equal(t, native.RoleClaimResultUnavailable, r.claims())
	read.Store(true)
	awaitReady(t, r.base, http.StatusOK)
	require.Equal(t, native.RoleClaimResultHeld, r.claims())
}

func TestTheEmptyRuleHoldsNoShift(t *testing.T) {
	t.Parallel()
	r := newHubRig(t, under(natsversion.HubRule{}))
	r.calls.movesTo(r.stock)
	r.stores.movesTo(r.stock)
	r.leavesWork("waits.new")
	r.starts()
	awaitReady(t, r.base, http.StatusOK)
	r.awaitWorkDone(0)
	require.Equal(t, native.RoleClaimResultHeld, r.claims())
	require.Equal(t, native.RoleSendOutcomeDelivered, r.sends("publish.one"))
}
