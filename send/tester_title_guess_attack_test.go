package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The architect's finding 1 at #12513's 5f53e7fb: while the listener cannot read the list of private
// projects, the session list must give a token without PRIV one answer to a title guess, whether or
// not the guess matches a PRIV session's title. A 503 for a match against 200 [] for a miss tells the
// caller the title exists. Three sessions under PRIV: a stopped record named by ids (the unresponsive
// list's records, new in this pull request), a registration that stopped cleanly and is listed from
// the gone set, and a standing entry (main's own order). Controls, with the list readable: the token
// naming PRIV finds the title by the right guess and not by the wrong one (the route and the filter
// reach the session), and the token without PRIV gets the same answer for both guesses.
func TestTesterAttackATitleGuessGetsOneAnswerWhileThePrivateListIsUnreadable(t *testing.T) {
	t.Parallel()
	const right, wrong = "tester-secret-title", "no-such-title-zzz"
	for _, kind := range []string{"stopped_record_named_by_ids", "stopped_registration_from_the_gone_set", "standing_entry"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			var offset atomic.Int64
			rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
			token := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the guesser's registration")
			const privReader = "ses_tester_priv_reader"
			readerToken := rig.personToken(privReader, "INFRA", "PRIV")
			rig.makePrivate(t, "PRIV")
			target := "ses_tester_title_guess_" + strings.ReplaceAll(kind, "_", "")
			title := "a " + right + " of " + target
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 11*time.Millisecond)
			path := func(guess string) string {
				q := url.Values{"title": {guess}}
				switch kind {
				case "stopped_record_named_by_ids":
					q.Set("include", "unresponsive")
					q.Set("ids", target)
				case "stopped_registration_from_the_gone_set":
					q.Set("include", "unresponsive")
				}
				return "/v1/sessions?" + q.Encode()
			}
			switch kind {
			case "stopped_record_named_by_ids":
				record := testerPrivateRecord(target, "named:PRIV:owner@example.com", []string{"PRIV"}, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli())
				record.Title = title
				putSnapshotRecord(t, rig, record)
			default:
				registered := rig.namedToken(target, "PRIV")
				subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":%q,"topics":["notifications.team.tester-guess"],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, title)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
				if kind == "stopped_registration_from_the_gone_set" {
					rig.harness.sessionClock.Advance(3*time.Second + 7*time.Millisecond)
					stop := rig.call(t, http.MethodDelete, registered, "/v1/sessions/"+target, "")
					t.Logf("the clean stop answered %d %s", stop.Code, stop.Body.String())
					testwait.Eventually(t, "the entry of "+target+" to go", func() bool {
						entry, _ := rig.deps.sessions.Lookup(target)
						return entry.UpdatedAt == 0
					})
				}
			}
			found := rig.call(t, http.MethodGet, readerToken, path(right), "")
			missed := rig.call(t, http.MethodGet, readerToken, path(wrong), "")
			t.Logf("control, token naming PRIV, list readable: right %d %s; wrong %d %s", found.Code, found.Body.String(), missed.Code, missed.Body.String())
			if found.Code != http.StatusOK || !strings.Contains(found.Body.String(), title) || strings.Contains(missed.Body.String(), target) {
				t.Fatalf("control: the token naming PRIV did not find %s by its title alone (right %d %s; wrong %d %s)", target, found.Code, found.Body.String(), missed.Code, missed.Body.String())
			}
			readableRight := rig.call(t, http.MethodGet, token, path(right), "")
			readableWrong := rig.call(t, http.MethodGet, token, path(wrong), "")
			t.Logf("control, token without PRIV, list readable: right %d %s; wrong %d %s", readableRight.Code, readableRight.Body.String(), readableWrong.Code, readableWrong.Body.String())
			if readableRight.Code != readableWrong.Code || readableRight.Body.String() != readableWrong.Body.String() {
				t.Errorf("control: with the list readable the token without PRIV got right %d %s against wrong %d %s", readableRight.Code, readableRight.Body.String(), readableWrong.Code, readableWrong.Body.String())
			}
			offset.Store(int64(privateProjectsStale + time.Minute))
			blindRight := rig.call(t, http.MethodGet, token, path(right), "")
			blindWrong := rig.call(t, http.MethodGet, token, path(wrong), "")
			t.Logf("list unreadable, token without PRIV: right %d %s; wrong %d %s", blindRight.Code, blindRight.Body.String(), blindWrong.Code, blindWrong.Body.String())
			if blindRight.Code != blindWrong.Code {
				t.Errorf("while the list is unreadable a title guess answers %d when it matches %s and %d when it does not: the status tells the title exists", blindRight.Code, target, blindWrong.Code)
			}
			if strings.Contains(blindRight.Body.String(), title) {
				t.Errorf("while the list is unreadable the token without PRIV reads %s's title: %s", target, blindRight.Body.String())
			}
		})
	}
}
