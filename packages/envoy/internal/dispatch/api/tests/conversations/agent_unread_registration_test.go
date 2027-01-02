//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/acpview"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type noRegistration struct{ err error }

func (n noRegistration) Session(context.Context, string) (envoy.Session, error) {
	return envoy.Session{}, n.err
}

func TestAnUnreadRegistrationDoesNotSayThatNobodyServesTheAgent(t *testing.T) {
	t.Parallel()
	const probe = "/api/v1/agents/" + apitest.InterruptTestSession + "/stream/history?before=" + contracts.AgentStreamHistoryProbe
	for name, row := range map[string]struct {
		read                         error
		waits                        time.Duration
		page, stop, history, support string
	}{
		"there is no registration": {
			envoy.ErrNotFound, 0,
			`{"v":1,"responding":false}`, "409 AGENT_NO_ANSWER", "409 AGENT_HISTORY_NO_ANSWER", "200 ",
		},
		"the registration cannot be read": {
			envoy.ErrUnavailable, access.AgentStreamReplayTimeoutForTest,
			`{"v":1,"responding":true}`, "503 STREAM_UNAVAILABLE", "503 STREAM_UNAVAILABLE", "503 STREAM_UNAVAILABLE",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := &twoSetsRig{fake: clocktest.New(time.Now())}
			views := acpview.New(acpview.OverRelay(nil, noRegistration{row.read}, rig.fake), agentstream.NewMemory(), rig.fake)
			testcleanup.Add(t, views.Close)
			rig.source = askedSource{Source: views, ended: make(chan error, 64)}
			rig.handler, _, _, rig.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: rig.source, Clock: rig.fake})

			for what, answer := range map[string]struct {
				got  *httptest.ResponseRecorder
				want string
			}{
				"the stop":                           {testserver.PostInterrupt(t, rig.handler, "turn"), row.stop},
				"the history":                        {historyRequest(t, rig.handler, probe), row.history},
				"the history to the probe of a page": {historyRequest(t, rig.handler, probe, "true"), row.support},
			} {
				code := apitest.DecodeBody[struct {
					Code string `json:"code"`
				}](t, answer.got).Code
				if got := fmt.Sprintf("%d %s", answer.got.Code, code); got != answer.want {
					t.Errorf("%s answers %s, want %s", what, got, answer.want)
				}
			}

			page := rig.openPage(t)
			err := testwait.Receive(t, "the page's first question to end", rig.source.ended)
			if nobody := errors.Is(row.read, envoy.ErrNotFound); errors.Is(err, agentstream.ErrNoResponder) != nobody {
				t.Errorf("the page's first question ends with %v, want it to say that nobody serves the agent: %t", err, nobody)
			}
			if row.waits > 0 {
				rig.pass(t, row.waits)
			}
			if got := agentFrameOf(t, page, access.AgentEventResponderForTest); got != row.page {
				t.Errorf("the page hears %s, want %s", got, row.page)
			}
		})
	}
}
