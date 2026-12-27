package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestASessionPublishesPrefixedRepliesUnderItsOwnIDAlone(t *testing.T) {
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	reply := bus.PrefixedSessionReplySubject(prefix, "ses_a")
	require.Regexp(t, `^_INBOX_envoy\.dispatch\.host%2Eexample\.session\.ses_a\.[A-Z2-7]{26}$`, reply)
	own := []string{reply, "_INBOX.x.ses_a.token"}
	others := []string{prefix + ".session.ses_b.token", "_INBOX.x.ses_b.token"}
	never := []string{
		prefix + ".outbox.token",
		prefix + ".outbox.ses_a.token",
		prefix + ".other.ses_a.token",
		prefix + ".ses_a.token",
		prefix + ".token",
		prefix + ".session.ses_a",
		"_INBOX_envoy.listener.host%2Eexample.session.ses_a.token",
		"_INBOX_envoy.session.ses_a.token",
		"_INBOX_envoy._operator.ses_a.token",
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)

	for _, row := range []struct {
		name     string
		grant    natsgrant.Permissions
		admitted []string
	}{
		{"one session's own grant", session, own},
		{"the shared session grant", natsgrant.SessionPattern(), slices.Concat(own, others)},
		{"a host's grant", natsgrant.Host("host.example"), slices.Concat(own, others)},
	} {
		t.Run(row.name, func(t *testing.T) {
			seed, public := testnats.User(t)
			hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: row.grant.Publish, Deny: row.grant.PublishDeny},
				Subscribe: testnats.GrantRules{Allow: row.grant.Subscribe, Deny: row.grant.SubscribeDeny},
			}})
			dispatch := testnats.Connect(t, hub.AdminURL)
			received := make(chan *natsgo.Msg, 64)
			_, err := dispatch.ChanSubscribe(">", received)
			require.NoError(t, err)
			require.NoError(t, dispatch.Flush())
			refusals := make(chan error, 64)
			conn, err := testnats.ConnectSeed(t, hub.URL(), seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refusals <- err }))
			require.NoError(t, err)
			t.Cleanup(conn.Close)

			const last = "agentstream.ses_a.frames"
			subjects := slices.Concat(own, others, never)
			for _, subject := range append(slices.Clone(subjects), last) {
				require.NoError(t, conn.Publish(subject, nil))
			}
			require.NoError(t, conn.Flush())
			var admitted []string
			for {
				message := testwait.Receive(t, "the grant's own frames subject after every reply it admits", received)
				if message.Subject == last {
					break
				}
				admitted = append(admitted, message.Subject)
			}
			require.Equal(t, row.admitted, admitted, "the reply subjects the server let the client publish")
			for range len(subjects) - len(admitted) {
				refusal := testwait.Receive(t, "the server's refusal of each other publish", refusals)
				require.ErrorIs(t, refusal, natsgo.ErrPermissionViolation)
				_, quoted, _ := strings.Cut(refusal.Error(), `Publish to "`)
				subject, _, _ := strings.Cut(quoted, `"`)
				require.Contains(t, subjects, subject)
				require.NotContains(t, admitted, subject)
			}
		})
	}
}
