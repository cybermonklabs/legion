//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type broadcastAnswer struct {
	status           int
	replayed         bool
	titles           map[string]string
	sentence, detail string
}

func (w *reasonWorld) broadcasts(t *testing.T, reader reasonReader, path, key string, sessions ...string) broadcastAnswer {
	t.Helper()
	response := w.send(t, reader, http.MethodPost, path, map[string]any{"body": "To each of you.", "delivery": "steer", "session_ids": sessions}, key)
	body := apitest.DecodeBody[struct {
		Excluded []core.BroadcastExclusion `json:"excluded"`
		Error    string                    `json:"error"`
		Detail   string                    `json:"detail"`
	}](t, response)
	answer := broadcastAnswer{status: response.Code, replayed: apitest.Replayed(response), titles: map[string]string{}, sentence: body.Error, detail: body.Detail}
	for _, item := range body.Excluded {
		answer.titles[item.SessionID] = item.Title
	}
	return answer
}

func TestARepeatedBroadcastGivesTheTitleOfAnExcludedAgentOnlyToWhoMaySeeItNow(t *testing.T) {
	t.Parallel()
	const steered = "an-agent-that-takes-a-steer"
	const refusal = "no selected session can receive this message: " + reasonTitle + " does not advertise steer; " + reasonOpenTitle + " does not advertise steer"
	excluded := []string{apitest.SightHiddenSession, reasonOpenAgent}
	reached := append(slices.Clone(excluded), steered)
	type sentBroadcast struct {
		what, path, sent, refused string
		reader                    reasonReader
	}
	var broadcasts []sentBroadcast
	check := func(w *reasonWorld, broadcast sentBroadcast, what string, replayed bool, title, open, sentence string) {
		t.Helper()
		sent := w.broadcasts(t, broadcast.reader, broadcast.path, broadcast.sent, reached...)
		if sent.status != http.StatusCreated || sent.replayed != replayed || len(sent.titles) != len(excluded) ||
			sent.titles[apitest.SightHiddenSession] != title || sent.titles[reasonOpenAgent] != open {
			t.Errorf("%s, %s: %+v, want the hidden agent's title %q and the other one's %q", broadcast.what, what, sent, title, open)
		}
		refused := w.broadcasts(t, broadcast.reader, broadcast.path, broadcast.refused, excluded...)
		if refused.status != http.StatusBadRequest || refused.replayed != replayed || refused.sentence != sentence ||
			refused.detail != "" && refused.detail != sentence {
			t.Errorf("%s to nobody, %s: %+v, want %q", broadcast.what, what, refused, sentence)
		}
	}
	fault := &lateFault{FailingStatement: apitest.FailingStatement{Marker: access.RosterSessionsSQL}}
	w := newReasonWorld(t, fault, func(w *reasonWorld) {
		w.listener.set(func(l *reasonListener) { l.steers, l.titles[steered] = steered, "a helper" })
		for _, path := range []string{"/api/v1/broadcasts", "/api/v2/broadcasts"} {
			for _, reader := range []reasonReader{w.member, w.outsider} {
				broadcast := sentBroadcast{what: path + " by " + reader.name, path: path, sent: uuid.NewString(), refused: uuid.NewString(), reader: reader}
				check(w, broadcast, "sent", false, reasonTitle, reasonOpenTitle, refusal)
				check(w, broadcast, "sent again while nothing is private", true, reasonTitle, reasonOpenTitle, refusal)
				broadcasts = append(broadcasts, broadcast)
			}
		}
	})
	for _, broadcast := range broadcasts {
		title := ""
		if broadcast.reader.told {
			title = reasonTitle
		}
		check(w, broadcast, "sent again", true, title, reasonOpenTitle, core.KeptRefusalTextForTest)
	}
	fault.begun.Store(true)
	for _, broadcast := range broadcasts {
		check(w, broadcast, "sent again while the agents that its caller sees cannot be read", true, "", "", core.KeptRefusalTextForTest)
	}
	if failed := int(fault.Failed.Load()); failed < len(broadcasts) {
		t.Errorf("%d reads of the agents that a caller sees failed, want one at least for each of the %d broadcasts", failed, len(broadcasts))
	}
}
