//go:build testhooks

package access_test

import (
	"net/http"
	"slices"
	"strings"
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

func TestABroadcastGivesTheTitleOfAnExcludedAgentOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	const steered = "an-agent-that-takes-a-steer"
	const refusal = "no selected session can receive this message: "
	excluded := []string{apitest.SightHiddenSession, reasonOpenAgent}
	paths := []string{"/api/v1/broadcasts", "/api/v2/broadcasts"}
	check := func(what string, sent, refused broadcastAnswer, told bool) {
		t.Helper()
		title, name := reasonTitle, reasonTitle
		if !told {
			title, name = "", apitest.SightHiddenSession
		}
		if sent.status != http.StatusCreated || len(sent.titles) != len(excluded) ||
			sent.titles[apitest.SightHiddenSession] != title || sent.titles[reasonOpenAgent] != reasonOpenTitle {
			t.Errorf("%s: %+v, want both excluded agents and the hidden one's title %q", what, sent, title)
		}
		want := refusal + name + " does not advertise steer; " + reasonOpenTitle + " does not advertise steer"
		if refused.status != http.StatusBadRequest || refused.sentence != want {
			t.Errorf("%s, to nobody: %+v, want %q", what, refused, want)
		}
	}
	type sentBroadcast struct {
		what, path, sent, refused string
		reader                    reasonReader
	}
	var first []sentBroadcast
	fault := &lateFault{FailingStatement: apitest.FailingStatement{Marker: access.RosterSessionsSQL}}
	w := newReasonWorld(t, fault, func(w *reasonWorld) {
		w.listener.set(func(l *reasonListener) { l.steers, l.titles[steered] = steered, "a helper" })
		for _, path := range paths {
			for _, reader := range []reasonReader{w.member, w.outsider} {
				broadcast := sentBroadcast{what: path + " by " + reader.name, path: path, sent: uuid.NewString(), refused: uuid.NewString(), reader: reader}
				check(broadcast.what+" while nothing is private", w.broadcasts(t, reader, path, broadcast.sent, append(slices.Clone(excluded), steered)...),
					w.broadcasts(t, reader, path, broadcast.refused, excluded...), true)
				first = append(first, broadcast)
			}
			check(path+" by a restricted member while nothing is private", w.broadcasts(t, w.restricted, path, "", append(slices.Clone(excluded), steered)...),
				w.broadcasts(t, w.restricted, path, "", excluded...), false)
		}
	})
	for _, broadcast := range first {
		check(broadcast.what, w.broadcasts(t, broadcast.reader, broadcast.path, "", append(slices.Clone(excluded), steered)...),
			w.broadcasts(t, broadcast.reader, broadcast.path, "", excluded...), broadcast.reader.told)
		again := w.broadcasts(t, broadcast.reader, broadcast.path, broadcast.sent, append(slices.Clone(excluded), steered)...)
		want := ""
		if broadcast.reader.told {
			want = reasonTitle
		}
		if again.status != http.StatusCreated || !again.replayed || again.titles[apitest.SightHiddenSession] != want || again.titles[reasonOpenAgent] != reasonOpenTitle {
			t.Errorf("%s, sent again: %+v, want its replay with the hidden agent's title %q", broadcast.what, again, want)
		}
		refused := w.broadcasts(t, broadcast.reader, broadcast.path, broadcast.refused, excluded...)
		if refused.status != http.StatusBadRequest || !refused.replayed || refused.sentence != core.KeptRefusalTextForTest ||
			strings.HasPrefix(broadcast.path, "/api/v2/") && refused.detail != refused.sentence {
			t.Errorf("%s to nobody, sent again: %+v, want its replay without the sentence about the agents", broadcast.what, refused)
		}
	}
	fault.begun.Store(true)
	for _, path := range paths {
		sent := w.broadcasts(t, w.member, path, "", append(slices.Clone(excluded), steered)...)
		if sent.status != http.StatusCreated || len(sent.titles) != len(excluded) || sent.titles[apitest.SightHiddenSession] != "" {
			t.Errorf("%s while the agents that its caller sees cannot be read: %+v, want it sent and no title of the hidden agent", path, sent)
		}
	}
	if fault.Failed.Load() == 0 {
		t.Error("no read of the agents that the caller sees failed")
	}
}
