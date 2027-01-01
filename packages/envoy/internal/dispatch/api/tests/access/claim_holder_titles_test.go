//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const claimedAsTitle = "the sealed draft"

var claimRefusals = []struct {
	name, method, path string
	release            bool
}{
	{"a claim", http.MethodPost, "/api/v1/issues/{key}/claim", false},
	{"a claim of version 2", http.MethodPut, "/api/v2/issues/{key}/claim", false},
	{"a release", http.MethodDelete, "/api/v1/issues/{key}/claim", true},
	{"a release of version 2", http.MethodDelete, "/api/v2/issues/{key}/claim", true},
}

func (w *reasonWorld) heldBy(t *testing.T, session string) {
	t.Helper()
	apitest.SeedExec(t, w.Rig.Database, "give the claim to "+session, `
		update issues set claimed_at = now(), claimed_by = jsonb_build_object(
			'kind', 'session', 'id', $2::text, 'origin', jsonb_build_object('session_title', $3::text))
		where key = $1`, w.Seen.Issue, session, claimedAsTitle)
}

func (w *reasonWorld) refusedClaims(t *testing.T, status int, code string, check func(what string, told bool, told409, sentence string)) {
	t.Helper()
	for _, write := range claimRefusals {
		for _, pair := range [][2]reasonReader{{w.member, w.outsider}, {w.inside, w.agent}} {
			if write.release && pair[0].caller == nil {
				continue
			}
			var full string
			for _, reader := range pair {
				what := write.name + " by " + reader.name
				response := w.send(t, reader, write.method, strings.Replace(write.path, "{key}", w.Seen.Issue, 1), map[string]any{}, "")
				refusal := apitest.DecodeBody[struct {
					Code   string `json:"code"`
					Error  string `json:"error"`
					Detail string `json:"detail"`
				}](t, response)
				if response.Code != status || refusal.Code != code {
					t.Fatalf("%s: %d %s, want %d %s", what, response.Code, response.Body, status, code)
				}
				if refusal.Detail != "" && refusal.Detail != refusal.Error {
					t.Errorf("%s: the detail %q differs from the error %q", what, refusal.Detail, refusal.Error)
				}
				if reader.told {
					full = refusal.Error
				}
				check(what, reader.told, full, refusal.Error)
			}
		}
	}
}

func TestARefusedClaimsSentenceTellsOfTheHolderOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	judged := func(w *reasonWorld, reader reasonReader) int {
		t.Helper()
		request := w.request(t, reader, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/claim", map[string]any{}, "")
		trace.Take()
		if refused := w.Rig.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))); refused.Code != http.StatusConflict {
			t.Fatalf("a claim by %s: %d %s, want 409", reader.name, refused.Code, refused.Body)
		}
		count := 0
		for _, statement := range trace.Take() {
			if statement.Sql == access.RosterSessionsSQL {
				count++
			}
		}
		return count
	}
	titled := "session " + apitest.SightHiddenSession + " (" + reasonTitle + ") claimed this issue at "
	w := newReasonWorld(t, trace, func(w *reasonWorld) {
		w.heldBy(t, apitest.SightHiddenSession)
		w.refusedClaims(t, http.StatusConflict, "ISSUE_CLAIMED", func(what string, _ bool, full, sentence string) {
			if !strings.HasPrefix(sentence, titled) || sentence != full {
				t.Errorf("%s while nothing is private: %q, want %q", what, sentence, full)
			}
		})
		restricted := w.send(t, w.restricted, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/claim", map[string]any{}, "")
		if restricted.Code != http.StatusConflict || strings.Contains(restricted.Body.String(), reasonTitle) {
			t.Errorf("a claim by a restricted member while nothing is private: %d %s, want 409 without the holder's title", restricted.Code, restricted.Body)
		}
		if count := judged(w, w.outsider); count != 0 {
			t.Errorf("a refused claim reads which agents its caller sees %d times while nothing is private, want none", count)
		}
	})
	silent := time.Now().Add(-contracts.IssueClaimUnresponsiveGrace / 2)
	for state, seen := range map[string]time.Time{envoy.StateLive: time.Now(), envoy.StateUnresponsive: silent} {
		w.listener.set(func(l *reasonListener) {
			l.states = map[string]reasonState{apitest.SightHiddenSession: {state: state, seen: seen}}
		})
		w.refusedClaims(t, http.StatusConflict, "ISSUE_CLAIMED", func(what string, told bool, full, sentence string) {
			want := full
			if !told {
				claimed, _, _ := strings.Cut(strings.Replace(full, " ("+reasonTitle+")", "", 1), " and is ")
				_, asks, _ := strings.Cut(full, "; ask that session ")
				want = claimed + " and still holds it; ask that session " + asks
			}
			if !strings.HasPrefix(full, titled) || sentence != want {
				t.Errorf("%s, whose holder is %s: %q, want %q", what, state, sentence, want)
			}
		})
	}
	daemon := contracts.LegionDaemonSessionPrefix + apitest.SightHidden
	w.heldBy(t, daemon)
	w.listener.set(func(l *reasonListener) {
		l.titles[daemon] = "the daemon"
		l.states = map[string]reasonState{daemon: {state: envoy.StateLive, seen: time.Now()}}
	})
	w.refusedClaims(t, http.StatusConflict, "ISSUE_CLAIMED", func(what string, told bool, _, sentence string) {
		if told != strings.HasPrefix(sentence, "session "+daemon) || !told && !strings.HasPrefix(sentence, "system dispatch claimed this issue at ") {
			t.Errorf("%s, whose holder is the daemon of a hidden project: %q", what, sentence)
		}
	})
	w.heldBy(t, apitest.SightHiddenSession)
	if count := judged(w, w.outsider); count != 2 {
		t.Errorf("a refused claim reads which agents its caller sees %d times, want once for its sentence and once for the claim it holds", count)
	}
}

func (w *reasonWorld) handsTheClaimOnAtEachLookup(t *testing.T) {
	t.Helper()
	var lookups atomic.Int32
	w.listener.set(func(l *reasonListener) {
		l.onLookup = func() {
			if _, err := w.Rig.Database.Pool.Exec(context.Background(), `
				update issues set claimed_at = now(), claimed_by = jsonb_set(claimed_by, '{id}', to_jsonb($2::text)) where key = $1`,
				w.Seen.Issue, []string{apitest.SightHiddenSession, reasonOtherAgent}[lookups.Add(1)%2]); err != nil {
				t.Errorf("hand the claim on: %v", err)
			}
		}
	})
}

func TestARepeatedClaimGivesTheTitleOfItsFirstRefusalOnlyToWhoMaySeeItNow(t *testing.T) {
	t.Parallel()
	type refusal struct {
		Code   string           `json:"code"`
		Error  string           `json:"error"`
		Detail string           `json:"detail"`
		Claim  model.IssueClaim `json:"claim"`
	}
	type sentClaim struct {
		what, method, path, key, first string
		reader                         reasonReader
	}
	var claims []sentClaim
	fault := &lateFault{FailingStatement: apitest.FailingStatement{Marker: access.RosterSessionsSQL}}
	w := newReasonWorld(t, fault, func(w *reasonWorld) {
		w.heldBy(t, apitest.SightHiddenSession)
		for code, title := range map[string]string{"ISSUE_CLAIMED": reasonTitle, "CLAIM_CONTENDED": claimedAsTitle} {
			w.listener.set(func(l *reasonListener) { l.onLookup = nil })
			if code == "CLAIM_CONTENDED" {
				w.handsTheClaimOnAtEachLookup(t)
			}
			for _, write := range claimRefusals {
				if write.release && strings.HasPrefix(write.path, "/api/v1/") {
					continue
				}
				for _, reader := range []reasonReader{w.member, w.outsider, w.inside, w.agent} {
					if write.release && reader.caller == nil {
						continue
					}
					claim := sentClaim{what: code + ", " + write.name + " by " + reader.name, method: write.method,
						path: strings.Replace(write.path, "{key}", w.Seen.Issue, 1), key: uuid.NewString(), reader: reader}
					response := w.send(t, reader, claim.method, claim.path, map[string]any{}, claim.key)
					claim.first = response.Body.String()
					if refused := apitest.DecodeBody[refusal](t, response); refused.Code != code || !strings.Contains(refused.Error, "("+title+")") {
						t.Fatalf("%s: %d %s, want %s with the title", claim.what, response.Code, claim.first, code)
					}
					claims = append(claims, claim)
				}
			}
		}
		w.listener.set(func(l *reasonListener) { l.onLookup = nil })
	})
	repeated := func(when string, told func(sentClaim) bool) {
		t.Helper()
		for _, claim := range claims {
			again := w.send(t, claim.reader, claim.method, claim.path, map[string]any{}, claim.key)
			body := again.Body.String()
			refused := apitest.DecodeBody[refusal](t, again)
			switch {
			case again.Code != http.StatusConflict || !apitest.Replayed(again):
				t.Errorf("%s, %s: %d %s, want its replay", claim.what, when, again.Code, body)
			case told(claim) && body != claim.first:
				t.Errorf("%s, %s: %s, want the first answer %s", claim.what, when, body, claim.first)
			case !told(claim) && (refused.Error != core.KeptRefusalTextForTest || strings.HasPrefix(claim.path, "/api/v2/") && refused.Detail != refused.Error || refused.Claim.Actor.ID == ""):
				t.Errorf("%s, %s: %s, want the holder and no sentence about it", claim.what, when, body)
			}
		}
	}
	repeated("sent again", func(claim sentClaim) bool { return claim.reader.told })
	fault.begun.Store(true)
	repeated("sent again while the agents that its caller sees cannot be read", func(sentClaim) bool { return false })
	if failed := int(fault.Failed.Load()); failed < len(claims) {
		t.Errorf("%d reads of the agents that a caller sees failed, want one at least for each of the %d claims", failed, len(claims))
	}
}

func TestAContendedClaimsSentenceGivesTheHoldersTitleOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newReasonWorld(t, nil, func(w *reasonWorld) { w.heldBy(t, apitest.SightHiddenSession) })
	w.handsTheClaimOnAtEachLookup(t)
	w.refusedClaims(t, http.StatusConflict, "CLAIM_CONTENDED", func(what string, told bool, _, sentence string) {
		holds := " holds the claim on " + w.Seen.Issue + " "
		if told && !strings.Contains(sentence, " ("+claimedAsTitle+")"+holds) ||
			!told && (!strings.Contains(sentence, holds) || strings.Contains(sentence, "(")) {
			t.Errorf("%s: %q, want the holder's title there: %t", what, sentence, told)
		}
	})
}

func TestTheSentenceOnAnUnreadHolderGivesItsTitleOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newReasonWorld(t, nil, func(w *reasonWorld) { w.heldBy(t, apitest.SightHiddenSession) })
	w.listener.set(func(l *reasonListener) { l.down = true })
	w.refusedClaims(t, http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE", func(what string, told bool, _, sentence string) {
		holder := "session " + apitest.SightHiddenSession
		if told {
			holder += " (" + claimedAsTitle + ")"
		}
		if want := "the Envoy listener did not say whether " + holder + " is still working"; sentence != want {
			t.Errorf("%s: %q, want %q", what, sentence, want)
		}
	})
}
