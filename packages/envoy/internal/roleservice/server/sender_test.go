package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

var engineSends = []string{
	seriesOf("session", "ended", "expired"), seriesOf("session", "ended", "recipient_refused"),
	seriesOf("session", "unavailable", "stores_unavailable"), seriesOf("session", "unavailable", "stores_maybe_stored"),
	seriesOf("session", "unavailable", "listener_serves"),
}

func seriesOf(kind, outcome, reason string) string {
	return fmt.Sprintf("%s{caller_kind=%q,outcome=%q,reason=%q} ", SendsMetric, kind, outcome, reason)
}

func TestASendThatTheServiceServesIsCountedByItsOutcome(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn, session := testnats.Connect(t, url), newSession(t, url, sender, named("INFRA"))
	holder := rolelease.Caller{Kind: rolelease.CallerSession, Principal: "person-1", Session: "ses_holder", Projects: []string{"INFRA"}}
	world := storetest.NewWorld(time.Now())
	engine := world.Engine()
	send := func(id string) string {
		return registryText(func(sends *Sends) {
			logger := slog.New(slog.DiscardHandler)
			endpoint := &Endpoint{conn: conn, logger: logger, sends: sends, slots: make(chan struct{}, 1), sender: Own{
				Engine: func() *roleservice.Engine { return engine }, Next: NewPass(conn, logger, sends), Sends: sends, Logger: logger,
			}}
			endpoint.take(&lateRequest{subject: session.subject, reply: session.replies + ".a", data: encoded(t, sendOf(t, id, named("INFRA"), nil))})
			testwait.Eventually(t, "the send to end", func() bool { return len(endpoint.slots) == 0 })
		})
	}
	zeros := registryText(func(*Sends) {})
	counts := func(id, series string) {
		t.Helper()
		require.Equal(t, strings.Replace(zeros, series+"0\n", series+"1\n", 1), send(id))
	}
	counts("publish.expires", seriesOf("session", "stored", ""))
	world.Pass(rolelease.CopyAge)
	require.NoError(t, engine.Pass(t.Context()))
	counts("publish.expires", seriesOf("session", "ended", "expired"))
	world.Seen(holder.Session, "p")
	request := sendOf(t, "publish.refused", named("INFRA"), nil)
	claim := engine.Claim(t.Context(), holder, native.RoleClaimRequest{Role: request.Role, Project: request.Project, ClientInstanceID: "p", Mode: native.RoleClaimModeSoft})
	held := native.HeldRole{Role: request.Role, Project: request.Project, HolderEpoch: claim.HolderEpoch}
	counts("publish.refused", seriesOf("session", "delivered", ""))
	page := engine.Page(t.Context(), holder, native.RoleCatchupRequest{HeldRole: held})
	require.Len(t, page.Copies, 1)
	engine.Refuse(t.Context(), holder, native.RoleRefuseRequest{
		RoleReceiptRequest: native.RoleReceiptRequest{HeldRole: held, Copy: page.Copies[0].Copy, Seq: page.Copies[0].Seq},
		Reason:             native.DeadLetterReason{Kind: "unreadable"},
	}, nil)
	counts("publish.refused", seriesOf("session", "ended", "recipient_refused"))
	engine = world.EngineOn(storetest.Around(world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Outcomes.Write" {
			return errors.New("the store does not answer")
		}
		return do()
	}))
	require.NoError(t, conn.Flush())
	answers, err := session.conn.SubscribeSync(session.replies + ".>")
	require.NoError(t, err)
	require.NoError(t, session.conn.Flush())
	counts("publish.no-outcome", seriesOf("session", "unavailable", "stores_maybe_stored"))
	message, err := answers.NextMsgWithContext(testwait.Context(t))
	require.NoError(t, err)
	answer, err := native.DecodeRoleSendAnswer(message.Data)
	require.NoError(t, err)
	require.Equal(t, native.RoleSendAnswer{
		PublicationID: "publish.no-outcome", Outcome: native.RoleSendOutcomeUnavailable, Reason: native.RoleUnavailableMaybeStored, RetryAfterMS: native.RoleUnavailableRetryMS,
	}, answer)
	engine = world.Engine()
	counts("publish.no-outcome", seriesOf("session", "delivered", ""))
	var ended atomic.Bool
	stores := storetest.Around(world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Outcomes.Write" {
			defer ended.Store(true)
		}
		return do()
	})
	stores.Stands = func() bool { return !ended.Load() }
	engine = world.EngineOn(stores)
	counts("publish.ended", seriesOf("session", "unavailable", "stores_maybe_stored"))
	engine = world.Engine()
	counts("publish.ended", seriesOf("session", "delivered", ""))
	world.Serve(roleservice.Groups{StoreTime: world.Now()})
	engine = world.Engine()
	counts("publish.no-group", seriesOf("session", "unavailable", "stores_unavailable"))
}
