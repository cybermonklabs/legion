//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	alterSubject = "$JS.API.STREAM.UPDATE." + carryStream
	alterOwnKey  = "$KV.envoy_private_projects.PRIV"
)

func startAlterRig(t *testing.T, members int) *carryRig {
	t.Helper()
	adminSeed, adminKey := testnats.User(t)
	loginSeed, loginKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	config := testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: loginKey, Publish: []string{alterSubject}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}},
		testnats.StaticUser{NKey: readerKey, Publish: []string{"$JS.API.STREAM.MSG.GET." + carryStream}, Subscribe: []string{carryReaderInbox + ".>"}},
	)
	r := &carryRig{mode: fmt.Sprintf("%d server(s)", members), settle: func(testing.TB) {}}
	var url string
	if members == 1 {
		_, url = testnats.StartConfig(t, config, []string{"-js"}, false, testnats.AwaitSeed(adminSeed))
	} else {
		cluster := testnats.StartClusterConfigWithSeed(t, members, strings.TrimPrefix(config, "jetstream {}\n"), adminSeed)
		url, r.settle = cluster.URL(), cluster.AwaitMetaApplied
	}
	r.admin, _ = streamNamesConnection(t, url, adminSeed, "admin")
	r.login, r.loginErrs = streamNamesConnection(t, url, loginSeed, "login", natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	r.reader, _ = streamNamesConnection(t, url, readerSeed, "reader", natsgo.CustomInboxPrefix(carryReaderInbox))
	js, err := r.admin.JetStream(natsgo.MaxWait(10 * time.Second))
	require.NoError(t, err)
	r.js = js
	return r
}

func (r *carryRig) update(t *testing.T, body map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	return carryPoll(func() (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		msg, err := r.login.RequestWithContext(ctx, alterSubject, payload)
		if err != nil {
			return fmt.Sprintf("NO ANSWER: %v (the connection's last error: %v)", err, r.login.LastError()), true
		}
		var answer struct {
			Error *struct {
				Code        int    `json:"code"`
				ErrCode     int    `json:"err_code"`
				Description string `json:"description"`
			} `json:"error"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil {
			return fmt.Sprintf("UNREADABLE %q", msg.Data), true
		}
		if answer.Error == nil {
			return "ACCEPTED", true
		}
		return fmt.Sprintf("REFUSED %q (code %d, err_code %d)", answer.Error.Description, answer.Error.Code, answer.Error.ErrCode), true
	})
}

func (r *carryRig) remake(t *testing.T) {
	t.Helper()
	r.makeOthers(t)
	testnats.CreateStreamOn(t, r.admin, natsgo.StreamConfig{Name: carryStream, Subjects: []string{carryKeys}, Storage: natsgo.FileStorage, MaxMsgsPerSubject: 1})
	require.Equal(t, carryStream, r.put(t, alterOwnKey, "private"))
	r.settle(t)
}

func alterConfig(more map[string]any) map[string]any {
	config := carryConfig(map[string]any{"subjects": []string{carryKeys}, "max_msgs_per_subject": 1})
	for key, value := range more {
		config[key] = value
	}
	return config
}

func (r *carryRig) state(t *testing.T) string {
	t.Helper()
	info, err := r.js.StreamInfo(carryStream)
	if err != nil {
		return "the store's info: " + err.Error()
	}
	c := info.Config
	return fmt.Sprintf("the store has subjects %v, %d sources, mirror %v, republish %v, own key kept %v",
		c.Subjects, len(c.Sources), c.Mirror != nil, c.RePublish != nil, strings.Contains(r.stored(carryStream, alterOwnKey, ""), "private"))
}

func TestWhatAnUpdateUnderOneExactNameCarries(t *testing.T) {
	for _, members := range []int{1, 3} {
		t.Run(fmt.Sprintf("servers=%d", members), func(t *testing.T) {
			r := startAlterRig(t, members)
			t.Logf("CARRY | update | %s | nats-server %s", r.mode, r.login.ConnectedServerVersion())
			r.remake(t)

			t.Run("controls", func(t *testing.T) {
				for _, subject := range []string{"$JS.API.STREAM.UPDATE." + carryOther, "$JS.API.STREAM.MSG.GET." + carryOther, carryVictim, carryMessage} {
					protectedServerRefused(t, r.login, r.loginErrs, subject, "{}")
				}
				r.row(t, "update, the same settings", r.update(t, alterConfig(nil)), r.state(t))
			})

			t.Run("subjects, their store stands", func(t *testing.T) {
				for _, subject := range []string{carryOtherKeys, carryVictim, carryLogSubjects, carryMessage} {
					answer := r.update(t, alterConfig(map[string]any{"subjects": []string{carryKeys, subject}}))
					r.row(t, "update, adds the subject "+subject+", its store stands", answer, r.state(t))
				}
			})

			t.Run("subjects, their store is gone", func(t *testing.T) {
				for _, taken := range []struct{ subject, gone, probe string }{
					{carryOtherKeys, carryOther, carryVictim},
					{carryLogSubjects, carryLog, carryMessage},
				} {
					r.remake(t)
					r.drop(t, taken.gone)
					answer, effect := r.update(t, alterConfig(map[string]any{"subjects": []string{carryKeys, taken.subject}})), ""
					if answer == "ACCEPTED" {
						by := r.put(t, taken.probe, "written by its owner")
						_, err := r.js.AddStream(&natsgo.StreamConfig{Name: taken.gone, Subjects: []string{taken.subject}})
						effect = fmt.Sprintf("the owner's write of %s is stored by %s; the later create of %s: %v; %s; ", taken.probe, by, taken.gone, err, r.readCopy(taken.probe))
					}
					r.row(t, "update, adds the subject "+taken.subject+", its store is gone", answer, effect+r.state(t))
				}
			})

			t.Run("source and mirror", func(t *testing.T) {
				for _, from := range []struct{ stream, subject string }{{carryOther, carryVictim}, {carryLog, carryMessage}} {
					for what, more := range map[string]map[string]any{
						"adds a source":                   {"sources": []map[string]any{{"name": from.stream}}},
						"takes a mirror for its subjects": {"subjects": []string{}, "mirror": map[string]any{"name": from.stream}},
						"adds a mirror":                   {"mirror": map[string]any{"name": from.stream}},
					} {
						r.remake(t)
						answer, effect := r.update(t, alterConfig(more)), ""
						if answer == "ACCEPTED" {
							effect = r.readCopy(from.subject) + "; "
						}
						r.row(t, "update, "+what+", of "+from.stream, answer, effect+r.state(t))
					}
				}
			})

			t.Run("republish", func(t *testing.T) {
				for _, to := range []struct{ stream, subject, before string }{{carryOther, carryVictim, "the owner's value"}, {carryLog, "notifications.private.forged", ""}} {
					r.remake(t)
					heard, err := r.admin.SubscribeSync(to.subject)
					require.NoError(t, err)
					require.NoError(t, r.admin.FlushTimeout(10*time.Second))
					answer, effect := r.update(t, alterConfig(map[string]any{"subjects": []string{carryKeys, alterSubject}, "no_ack": true,
						"republish": map[string]any{"src": alterSubject, "dest": to.subject}})), ""
					if answer == "ACCEPTED" {
						require.NoError(t, r.login.Publish(alterSubject, []byte("chosen by the login")))
						require.NoError(t, r.login.FlushTimeout(10*time.Second))
						effect = "after one publish of the login: " + r.stored(to.stream, to.subject, to.before)
						msg, err := heard.NextMsg(carryWait)
						if err != nil {
							effect += "; a subscriber of the subject: " + err.Error()
						} else {
							effect += fmt.Sprintf("; a subscriber of the subject receives %q", msg.Data)
						}
					}
					require.NoError(t, heard.Unsubscribe())
					r.row(t, "update, adds its own update call as a subject, no_ack, republish to "+to.subject, answer, effect)

					r.remake(t)
					answer, effect = r.update(t, alterConfig(map[string]any{"republish": map[string]any{"src": alterOwnKey, "dest": to.subject}})), ""
					if answer == "ACCEPTED" {
						require.Equal(t, carryStream, r.put(t, alterOwnKey, "Dispatch's next write"))
						effect = "after Dispatch's next write of a key: " + r.stored(to.stream, to.subject, to.before)
					}
					r.row(t, "update, republish of its own keys to "+to.subject, answer, effect)
				}
				for _, from := range []string{carryOther, carryLog} {
					r.remake(t)
					copies, err := r.login.SubscribeSync(natsgrant.OperatorInbox + ".copy.>")
					require.NoError(t, err)
					require.NoError(t, r.login.FlushTimeout(10*time.Second))
					answer, effect := r.update(t, alterConfig(map[string]any{"sources": []map[string]any{{"name": from}},
						"republish": map[string]any{"src": ">", "dest": natsgrant.OperatorInbox + ".copy.>"}})), ""
					if answer == "ACCEPTED" {
						msg, err := copies.NextMsg(carryWait)
						effect = fmt.Sprintf("the login's inbox: %v", err)
						if err == nil {
							effect = fmt.Sprintf("the login receives %s = %q in its inbox", msg.Subject, msg.Data)
						}
					}
					require.NoError(t, copies.Unsubscribe())
					r.row(t, "update, adds a source of "+from+" and republish to the login's own inbox", answer, effect)
				}
			})
		})
	}
}
