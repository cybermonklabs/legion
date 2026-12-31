//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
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

func TestARefusedClaimsSentenceGivesTheHoldersTitleOnlyToWhoMaySeeIt(t *testing.T) {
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
		if count := judged(w, w.outsider); count != 0 {
			t.Errorf("a refused claim reads which agents its caller sees %d times while nothing is private, want none", count)
		}
	})
	w.refusedClaims(t, http.StatusConflict, "ISSUE_CLAIMED", func(what string, told bool, full, sentence string) {
		want := full
		if !told {
			want = strings.Replace(full, " ("+reasonTitle+")", "", 1)
		}
		if !strings.HasPrefix(full, titled) || sentence != want {
			t.Errorf("%s: %q, want %q", what, sentence, want)
		}
	})
	if count := judged(w, w.outsider); count != 1 {
		t.Errorf("a refused claim reads which agents its caller sees %d times, want once", count)
	}
}

func TestAContendedClaimsSentenceGivesTheHoldersTitleOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newReasonWorld(t, nil, func(w *reasonWorld) { w.heldBy(t, apitest.SightHiddenSession) })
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
