//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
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
	carryStream      = "KV_envoy_private_projects"
	carryCreate      = "$JS.API.STREAM.CREATE." + carryStream
	carryKeys        = "$KV.envoy_private_projects.>"
	carryOther       = "KV_envoy_sessions"
	carryOtherKeys   = "$KV.envoy_sessions.>"
	carryVictim      = "$KV.envoy_sessions.victim"
	carryLog         = "ENVOY_NOTIFICATIONS"
	carryLogSubjects = "notifications.>"
	carryMessage     = "notifications.private.one"
	carryReaderInbox = "_INBOX_carry_reader"
	carryWait        = 20 * time.Second
)

type carryRig struct {
	mode                 string
	admin, login, reader *natsgo.Conn
	js                   natsgo.JetStreamContext
	loginErrs            <-chan error
	settle               func(testing.TB)
}

func startCarryRig(t *testing.T, members int) *carryRig {
	t.Helper()
	adminSeed, adminKey := testnats.User(t)
	loginSeed, loginKey := testnats.User(t)
	readerSeed, readerKey := testnats.User(t)
	config := testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}},
		testnats.StaticUser{NKey: loginKey, Publish: []string{carryCreate}, Subscribe: []string{natsgrant.OperatorInbox + ".>"}},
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

func carryPoll(read func() (string, bool)) string {
	end := time.Now().Add(carryWait)
	for {
		seen, done := read()
		if done {
			return seen
		}
		if time.Now().After(end) {
			return fmt.Sprintf("not seen in %s, the last reading: %s", carryWait, seen)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (r *carryRig) create(t *testing.T, body map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	return carryPoll(func() (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		msg, err := r.login.RequestWithContext(ctx, carryCreate, payload)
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
		return fmt.Sprintf("REFUSED %q (code %d, err_code %d)", answer.Error.Description, answer.Error.Code, answer.Error.ErrCode),
			answer.Error.Description != "error creating store for stream"
	})
}

func (r *carryRig) row(t *testing.T, what, answer, effect string) {
	t.Helper()
	t.Logf("CARRY | %s | %s | %s | %s", r.mode, what, answer, effect)
}

func (r *carryRig) put(t *testing.T, subject, value string) string {
	t.Helper()
	return carryPoll(func() (string, bool) {
		ack, err := r.js.Publish(subject, []byte(value))
		if err != nil {
			return err.Error(), false
		}
		return ack.Stream, true
	})
}

func (r *carryRig) drop(t *testing.T, streams ...string) {
	t.Helper()
	for _, stream := range streams {
		gone := carryPoll(func() (string, bool) {
			err := r.js.DeleteStream(stream)
			return fmt.Sprint(err), errors.Is(err, natsgo.ErrStreamNotFound)
		})
		require.Contains(t, gone, "not found", "the delete of %s", stream)
	}
	r.settle(t)
}

func (r *carryRig) makeOthers(t *testing.T) {
	t.Helper()
	r.drop(t, carryStream, carryOther, carryLog)
	testnats.CreateStreamOn(t, r.admin, natsgo.StreamConfig{Name: carryOther, Subjects: []string{carryOtherKeys}, Storage: natsgo.FileStorage, MaxMsgsPerSubject: 1})
	testnats.CreateStreamOn(t, r.admin, natsgo.StreamConfig{Name: carryLog, Subjects: []string{carryLogSubjects}, Storage: natsgo.FileStorage})
	require.Equal(t, carryOther, r.put(t, carryVictim, "the owner's value"))
	require.Equal(t, carryLog, r.put(t, carryMessage, "a private message"))
}

func (r *carryRig) stored(stream, subject, unlike string) string {
	return carryPoll(func() (string, bool) {
		msg, err := r.js.GetLastMsg(stream, subject)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s holds %s = %q", stream, subject, msg.Data), string(msg.Data) != unlike
	})
}

func (r *carryRig) readCopy(subject string) string {
	return carryPoll(func() (string, bool) {
		msg, err := r.reader.Request("$JS.API.STREAM.MSG.GET."+carryStream, []byte(`{"last_by_subj":"`+subject+`"}`), 5*time.Second)
		if err != nil {
			return err.Error(), false
		}
		var answer struct {
			Message *struct {
				Subject string `json:"subject"`
				Data    []byte `json:"data"`
			} `json:"message"`
		}
		if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Message == nil {
			return string(msg.Data), false
		}
		return fmt.Sprintf("a login with STREAM.MSG.GET on this one name reads %s = %q", answer.Message.Subject, answer.Message.Data), true
	})
}

func carryConfig(more map[string]any) map[string]any {
	config := map[string]any{"name": carryStream, "storage": "file", "num_replicas": 1}
	for key, value := range more {
		config[key] = value
	}
	return config
}

func TestWhatACreateUnderOneExactNameCarries(t *testing.T) {
	for _, members := range []int{1, 3} {
		t.Run(fmt.Sprintf("servers=%d", members), func(t *testing.T) {
			r := startCarryRig(t, members)
			t.Logf("CARRY | %s | nats-server %s", r.mode, r.login.ConnectedServerVersion())
			r.makeOthers(t)

			t.Run("controls", func(t *testing.T) {
				for _, subject := range []string{"$JS.API.STREAM.CREATE.KV_other", "$JS.API.STREAM.MSG.GET." + carryOther, carryVictim, carryMessage} {
					protectedServerRefused(t, r.login, r.loginErrs, subject, "{}")
				}
			})

			t.Run("another name in the body", func(t *testing.T) {
				answer := r.create(t, map[string]any{"name": carryOther, "subjects": []string{carryKeys}, "storage": "file", "num_replicas": 1})
				r.row(t, "the body names "+carryOther, answer, "")
			})

			t.Run("subjects of a store that stands", func(t *testing.T) {
				for _, subject := range []string{carryOtherKeys, carryVictim, carryLogSubjects, carryMessage, "$KV.>"} {
					r.drop(t, carryStream)
					r.row(t, "subjects ["+subject+"], their store stands", r.create(t, carryConfig(map[string]any{"subjects": []string{subject}})), "")
				}
			})

			t.Run("source and mirror", func(t *testing.T) {
				for _, from := range []struct{ stream, subject string }{{carryOther, carryVictim}, {carryLog, carryMessage}} {
					for what, more := range map[string]map[string]any{
						"a source, no subjects":      {"sources": []map[string]any{{"name": from.stream}}},
						"a source beside its own":    {"subjects": []string{carryKeys}, "sources": []map[string]any{{"name": from.stream}}},
						"a mirror, no subjects":      {"mirror": map[string]any{"name": from.stream}},
						"a mirror beside its own":    {"subjects": []string{carryKeys}, "mirror": map[string]any{"name": from.stream}},
						"a source with a transform ": {"sources": []map[string]any{{"name": from.stream, "subject_transforms": []map[string]any{{"src": from.subject, "dest": "$KV.envoy_private_projects.copied"}}}}},
					} {
						r.drop(t, carryStream)
						answer, effect := r.create(t, carryConfig(more)), ""
						if answer == "ACCEPTED" {
							subject := from.subject
							if strings.Contains(what, "transform") {
								subject = "$KV.envoy_private_projects.copied"
							}
							effect = r.readCopy(subject)
						}
						r.row(t, strings.TrimSpace(what)+", of "+from.stream, answer, effect)
					}
				}
			})

			t.Run("republish", func(t *testing.T) {
				r.drop(t, carryStream)
				r.row(t, "subjects [its own create call] without no_ack",
					r.create(t, carryConfig(map[string]any{"subjects": []string{carryCreate}})), "")
				for _, to := range []struct{ stream, subject, before string }{{carryOther, carryVictim, "the owner's value"}, {carryLog, "notifications.private.forged", ""}} {
					r.drop(t, carryStream)
					answer, effect := r.create(t, carryConfig(map[string]any{"subjects": []string{carryCreate}, "no_ack": true,
						"republish": map[string]any{"src": carryCreate, "dest": to.subject}})), ""
					if answer == "ACCEPTED" {
						require.NoError(t, r.login.Publish(carryCreate, []byte("chosen by the login")))
						require.NoError(t, r.login.FlushTimeout(10*time.Second))
						effect = "after one publish of the login: " + r.stored(to.stream, to.subject, to.before)
					}
					r.row(t, "subjects [its own create call], no_ack, republish to "+to.subject, answer, effect)
				}
				for _, from := range []string{carryOther, carryLog} {
					r.drop(t, carryStream)
					copies, err := r.login.SubscribeSync(natsgrant.OperatorInbox + ".copy.>")
					require.NoError(t, err)
					require.NoError(t, r.login.FlushTimeout(10*time.Second))
					answer, effect := r.create(t, carryConfig(map[string]any{"sources": []map[string]any{{"name": from}},
						"republish": map[string]any{"src": ">", "dest": natsgrant.OperatorInbox + ".copy.>"}})), ""
					if answer == "ACCEPTED" {
						msg, err := copies.NextMsg(carryWait)
						effect = fmt.Sprintf("the login's inbox: %v", err)
						if err == nil {
							effect = fmt.Sprintf("the login receives %s = %q in its inbox", msg.Subject, msg.Data)
						}
					}
					require.NoError(t, copies.Unsubscribe())
					r.row(t, "a source of "+from+", republish to the login's own inbox", answer, effect)
				}
			})

			t.Run("a second create", func(t *testing.T) {
				r.drop(t, carryStream)
				first := carryConfig(map[string]any{"subjects": []string{carryKeys}, "max_msgs_per_subject": 1})
				require.Equal(t, "ACCEPTED", r.create(t, first))
				require.Equal(t, carryStream, r.put(t, "$KV.envoy_private_projects.PRIV", "private"))
				for what, more := range map[string]map[string]any{
					"the same settings":        {},
					"another description":      {"description": "changed"},
					"an age of one second":     {"max_age": int64(time.Second)},
					"a source":                 {"sources": []map[string]any{{"name": carryLog}}},
					"republish":                {"republish": map[string]any{"src": "$KV.envoy_private_projects.PRIV", "dest": "notifications.private.forged"}},
					"other subjects, one free": {"subjects": []string{carryKeys, "free.>"}},
				} {
					second := carryConfig(map[string]any{"subjects": []string{carryKeys}, "max_msgs_per_subject": 1})
					for key, value := range more {
						second[key] = value
					}
					answer := r.create(t, second)
					info, err := r.js.StreamInfo(carryStream)
					require.NoError(t, err)
					c := info.Config
					r.row(t, "a second create, "+what, answer, fmt.Sprintf("the store has description %q, age %s, subjects %v, %d sources, republish %v, %d message(s)",
						c.Description, c.MaxAge, c.Subjects, len(c.Sources), c.RePublish != nil, info.State.Msgs))
				}
			})

			t.Run("subjects of a store that is gone", func(t *testing.T) {
				for _, taken := range []struct {
					subject string
					gone    []string
					probe   string
					owner   natsgo.StreamConfig
				}{
					{carryOtherKeys, []string{carryOther}, carryVictim, natsgo.StreamConfig{Name: carryOther, Subjects: []string{carryOtherKeys}}},
					{carryLogSubjects, []string{carryLog}, carryMessage, natsgo.StreamConfig{Name: carryLog, Subjects: []string{carryLogSubjects}}},
					{"$KV.>", []string{carryOther, carryLog}, carryVictim, natsgo.StreamConfig{Name: carryOther, Subjects: []string{carryOtherKeys}}},
				} {
					r.makeOthers(t)
					r.drop(t, taken.gone...)
					answer, effect := r.create(t, carryConfig(map[string]any{"subjects": []string{taken.subject}})), ""
					if answer == "ACCEPTED" {
						by := r.put(t, taken.probe, "written by its owner")
						_, err := r.js.AddStream(&taken.owner)
						effect = fmt.Sprintf("the owner's write of %s is stored by %s; the later create of %s: %v; %s", taken.probe, by, taken.owner.Name, err, r.readCopy(taken.probe))
					}
					r.row(t, "subjects ["+taken.subject+"], their store is gone", answer, effect)
				}
			})
		})
	}
}
