package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

type testerRead struct{ method, path, body string }

func testerReads(target string) []testerRead {
	send := fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"are you there"}`, target, privIntruder)
	return []testerRead{
		{http.MethodGet, "/v1/sessions?include=unresponsive&ids=" + target, ""},
		{http.MethodGet, "/v1/registry/" + target + "?include=unresponsive", ""},
		{http.MethodGet, "/v1/registry/" + target + "?include=stopped", ""},
		{http.MethodGet, "/v1/registry/" + target, ""},
		{http.MethodPost, sendRoute, send},
	}
}

func testerDeleteEntry(t *testing.T, rig *privateRig, target string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Delete(target); err != nil {
		t.Fatalf("delete the entry of %s: %v", target, err)
	}
	testwait.Eventually(t, "the session copy to drop the entry of "+target, func() bool {
		entry, _ := rig.deps.sessions.Lookup(target)
		return entry.UpdatedAt == 0 && entry.MachineID == ""
	})
}

// The architect's case at #12513's 03d37dcb: a registration under PRIV changes its interests while the
// session's known-session record reads public, and then its entry is gone. A token without PRIV must
// read nothing of that registration (its title, capabilities, topics or times) on the unresponsive
// list, the registry's unresponsive, stopped and plain views, or a send's answer. Controls: the token
// naming PRIV reads the registration's title while its entry stands (the strings are findable), and
// the token without PRIV reads the public record's own title (the routes return the record). Under
// the rule decided for #12513 (an interest change writes no fields; only a full registration does),
// a PUB registration's interest change does not put its title on that record either, so the PUB
// case checks the record is shown and asserts nothing about the registration's title. The case with
// no record was dropped: an unrecorded scope hides the session from every reader, so it showed nothing.
func TestTesterAttackAnInterestChangeLeavesNothingOfAPrivateRegistrationToAReaderWithoutPRIV(t *testing.T) {
	t.Parallel()
	const kept, dropped = "notifications.team.tester-kept", "notifications.team.tester-dropped"
	for _, record := range []string{"public_record"} {
		for _, project := range []string{"PRIV", "PUB"} {
			name := record + "/registration_" + project
			if project == "PUB" {
				name += "_control"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				target := "ses_tester_interest_" + strings.ToLower(project) + "_" + strings.TrimSuffix(record, "_record")
				rig, token := newSnapshotRig(t, false)
				privToken := rig.personToken(privIntruder, "INFRA", "PRIV")
				startSessionStandIn(t, rig.url, target, answerDone)
				rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
				registered := rig.namedToken(target, project)
				title := "tester registration under " + project
				subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":%q,"capabilities":["tester-cap"],"topics":[%q,%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, title, kept, dropped)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
				public := publicSnapshot(target, rig.harness.sessionClock.Now().Add(-20*time.Minute).UnixMilli())
				if record == "public_record" {
					putSnapshotRecord(t, rig, public)
				} else {
					kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
					if err != nil {
						t.Fatal(err)
					}
					if err := kv.Delete(target); err != nil {
						t.Fatal(err)
					}
					testwait.Eventually(t, "the known-session copy to drop the record of "+target, func() bool {
						_, found := rig.deps.known.Get(target)
						return !found
					})
				}
				rig.harness.sessionClock.Advance(3*time.Second + 29*time.Millisecond)
				unsubscribe := fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, target, dropped)
				requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/unsubscribe", unsubscribe), http.StatusOK, "the interest change of "+target)
				live, _ := rig.deps.sessions.Lookup(target)
				changed, written := rig.deps.known.Get(target)
				t.Logf("%s: entry updated_at %d projects %v; known record written %t: title %q topics %v last_seen %d scope %v (recorded %t)",
					name, live.UpdatedAt, live.Projects, written, changed.Title, changed.Topics, changed.LastSeen, changed.ScopeProjects(), changed.ScopeRecorded())
				findable := rig.call(t, http.MethodGet, privToken, "/v1/registry/"+target, "")
				if !strings.Contains(findable.Body.String(), title) {
					t.Fatalf("control: the token naming PRIV does not read %q on the live entry: %d %s", title, findable.Code, findable.Body.String())
				}
				testerDeleteEntry(t, rig, target)
				secrets := []string{title, "tester-cap", kept, dropped, strconv.FormatInt(live.UpdatedAt, 10)}
				if written && changed.LastSeen != public.LastSeen {
					secrets = append(secrets, strconv.FormatInt(changed.LastSeen, 10))
				}
				shownRecord := false
				for _, read := range testerReads(target) {
					got := rig.call(t, read.method, token, read.path, read.body)
					body := got.Body.String()
					var leaked []string
					for _, secret := range secrets {
						if strings.Contains(body, secret) {
							leaked = append(leaked, secret)
						}
					}
					t.Logf("token_without_PRIV %s %s -> %d, shows %v: %s", read.method, read.path, got.Code, leaked, body)
					shownRecord = shownRecord || strings.Contains(body, public.Title)
					if project == "PRIV" && len(leaked) > 0 {
						t.Errorf("a token without PRIV reads %v of the registration under PRIV on %s %s: %d %s", leaked, read.method, read.path, got.Code, body)
					}
				}
				if !shownRecord {
					t.Errorf("control: no view showed the public record's title %q to the token without PRIV", public.Title)
				}
			})
		}
	}
}

// The reviewer's clean stop under a public record: a registration under PRIV stops cleanly while the
// session's record reads public. A token without PRIV must not read the stop's time or anything of the
// registration. The token naming PRIV is the control that the stop's time is findable.
func TestTesterAttackACleanStopUnderAPublicRecordShowsAReaderWithoutPRIVNothingOfIt(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.tester-stop"
	for _, namesPRIV := range []bool{false, true} {
		reader := "token_without_PRIV"
		if namesPRIV {
			reader = "control_token_names_PRIV"
		}
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			const target = "ses_tester_clean_stop_priv"
			rig, token := newSnapshotRig(t, namesPRIV)
			startSessionStandIn(t, rig.url, target, answerDone)
			rig.harness.sessionClock.Advance(7*time.Second + 13*time.Millisecond)
			registered := rig.namedToken(target, "PRIV")
			title := "tester stopping registration under PRIV"
			subscribe := fmt.Sprintf(`{"session_id":%q,"self_subscribed":true,"title":%q,"capabilities":["tester-cap"],"topics":[%q],"delivery":{"consumer":true,"epoch":"epoch-1"}}`, target, title, topic)
			requireStatus(t, rig.call(t, http.MethodPost, registered, "/v1/interests/subscribe", subscribe), http.StatusOK, "the registration of "+target)
			live, _ := rig.deps.sessions.Lookup(target)
			public := publicSnapshot(target, rig.harness.sessionClock.Now().Add(-20*time.Minute).UnixMilli())
			putSnapshotRecord(t, rig, public)
			rig.harness.sessionClock.Advance(5*time.Second + 31*time.Millisecond)
			stop := rig.call(t, http.MethodDelete, registered, "/v1/sessions/"+target, "")
			t.Logf("the clean stop answered %d %s", stop.Code, stop.Body.String())
			testwait.Eventually(t, "the entry of "+target+" to go", func() bool {
				entry, _ := rig.deps.sessions.Lookup(target)
				return entry.UpdatedAt == 0
			})
			after, found := rig.deps.known.Get(target)
			t.Logf("known record after the stop: found %t title %q last_seen %d (public %d) scope %v recorded %t", found, after.Title, after.LastSeen, public.LastSeen, after.ScopeProjects(), after.ScopeRecorded())
			secrets := []string{title, "tester-cap", topic, strconv.FormatInt(live.UpdatedAt, 10)}
			if found && after.LastSeen != public.LastSeen {
				secrets = append(secrets, strconv.FormatInt(after.LastSeen, 10))
			}
			shown := map[string]bool{}
			for _, read := range testerReads(target) {
				got := rig.call(t, read.method, token, read.path, read.body)
				body := got.Body.String()
				var leaked []string
				for _, secret := range secrets {
					if strings.Contains(body, secret) {
						leaked = append(leaked, secret)
						shown[secret] = true
					}
				}
				t.Logf("%s %s %s -> %d, shows %v: %s", reader, read.method, read.path, got.Code, leaked, body)
				if !namesPRIV && len(leaked) > 0 {
					t.Errorf("a token without PRIV reads %v of the stopped registration under PRIV on %s %s: %d %s", leaked, read.method, read.path, got.Code, body)
				}
			}
			if namesPRIV {
				t.Logf("control: the token naming PRIV read %v", shown)
			}
		})
	}
}

// The reviewer's flip case, as an assertion: a value with a machine id, projects [PRIV] and no
// registration time must answer a token without PRIV exactly as a registration under PRIV with a
// time does, on each route, under the same public record.
func TestTesterAttackAMachineEntryWithNoTimeAnswersLikeATimedPrivateEntry(t *testing.T) {
	t.Parallel()
	type answer struct {
		code   int
		listed bool
		public bool
	}
	read := func(t *testing.T, timed bool) map[string]answer {
		const target = "ses_tester_machine_compare"
		rig, token := newSnapshotRig(t, false)
		startSessionStandIn(t, rig.url, target, answerDone)
		putSnapshotRecord(t, rig, publicSnapshot(target, rig.harness.sessionClock.Now().Add(-10*time.Minute).UnixMilli()))
		raw := `{"port":0,"machine_id":"other-machine","dir":"","title":"tester private entry","capabilities":null,"self_subscribed":true,"projects":["PRIV"],"broker_token":true}`
		if timed {
			now := rig.harness.sessionClock.Now().UnixMilli()
			raw = fmt.Sprintf(`{"session_id":%q,"port":0,"machine_id":"other-machine","dir":"","title":"tester private entry","capabilities":null,"updated_at":%d,"self_subscribed":true,"projects":["PRIV"],"broker_token":true,"credential_at":%d}`, target, now, now)
		}
		kv, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(target, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, "the session copy to hold the entry", func() bool {
			got, _ := rig.deps.sessions.Lookup(target)
			return got.MachineID == "other-machine"
		})
		out := map[string]answer{}
		for _, r := range testerReads(target) {
			got := rig.call(t, r.method, token, r.path, r.body)
			body := got.Body.String()
			out[r.method+" "+r.path] = answer{got.Code, strings.Contains(body, `"`+target+`"`), strings.Contains(body, "public snapshot")}
			t.Logf("timed=%t %s %s -> %d: %s", timed, r.method, r.path, got.Code, body)
		}
		return out
	}
	timed, untimed := read(t, true), read(t, false)
	for route, want := range timed {
		if got := untimed[route]; got != want {
			t.Errorf("%s: the machine entry with no time answers a token without PRIV %+v; a timed entry under PRIV answers %+v", route, got, want)
		}
	}
}
