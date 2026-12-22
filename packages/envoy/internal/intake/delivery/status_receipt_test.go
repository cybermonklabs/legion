//go:build unix

package delivery_test

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/stretchr/testify/require"
)

const (
	statusAppHeader = "X-GitHub-Hook-Installation-Target-ID"
	statusToken     = "stat67d2334f3a3944676e4feb0a5c60"
	oldStatusToken  = "3639fda84b0923cf9f4dfd57a9df0848"
)

func TestStatusReceiptIdentityVariants(t *testing.T) {
	t.Parallel()
	ctx := testnats.Context(t)
	// Frozen v1 receipt: the bytes of the sender, body, and headers do not come from Message.
	old := &nats.Msg{
		Subject: "envoy.intake.deliveries.github." + oldStatusToken + ".attempt",
		Header: nats.Header{
			"Nats-Msg-Id":                            {"github." + oldStatusToken},
			"Nats-Expected-Stream":                   {"ENVOY_INTAKE_DELIVERIES"},
			"Envoy-Intake-Hook":                      {"51"},
			"X-GitHub-Hook-Installation-Target-Type": {"integration"},
			"Envoy-Intake-Event":                     {"status"},
			"Envoy-Intake-Received":                  {"2026-01-01T00:00:00Z"},
			"Envoy-Intake-Digest":                    {"44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},
			"Envoy-Intake-Size":                      {"2"},
		},
		Data: []byte("11:status-guid{}"),
	}
	withApp := func() *nats.Msg {
		m := &nats.Msg{Subject: strings.Replace(old.Subject, oldStatusToken, statusToken, 1), Header: cloneHeaders(old.Header), Data: old.Data}
		m.Header.Set(nats.MsgIdHdr, "github."+statusToken)
		m.Header.Set(statusAppHeader, "123")
		return m
	}
	t.Run("old status", func(t *testing.T) {
		got, err := delivery.Read(ctx, old, nil)
		require.NoError(t, err)
		require.Equal(t, "status-guid", got.SenderID)
		require.Equal(t, []byte("{}"), got.Body)
		written, err := got.Message()
		require.NoError(t, err)
		require.Equal(t, old, written)
	})
	t.Run("other event and Slack bytes", func(t *testing.T) {
		push := &nats.Msg{Subject: old.Subject, Header: cloneHeaders(old.Header), Data: old.Data}
		push.Header.Set("Envoy-Intake-Event", "push")
		slack := &nats.Msg{
			Subject: "envoy.intake.deliveries.slack.body44136fa355b3678a1146ad16f7e8.attempt",
			Header: nats.Header{
				"Nats-Msg-Id":           {"slack.body44136fa355b3678a1146ad16f7e8"},
				"Nats-Expected-Stream":  {"ENVOY_INTAKE_DELIVERIES"},
				"Envoy-Intake-Received": {"2026-01-01T00:00:00Z"},
				"Envoy-Intake-Digest":   {"44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"},
				"Envoy-Intake-Size":     {"2"},
			},
			Data: []byte("0:{}"),
		}
		for _, m := range []*nats.Msg{push, slack} {
			got, err := delivery.Read(ctx, m, nil)
			require.NoError(t, err)
			written, err := got.Message()
			require.NoError(t, err)
			require.Equal(t, m, written)
		}
	})
	t.Run("App status", func(t *testing.T) {
		m := withApp()
		got, err := delivery.Read(ctx, m, nil)
		require.NoError(t, err)
		require.Equal(t, "status-guid", got.SenderID)
		require.Equal(t, []byte("{}"), got.Body)
		require.Equal(t, "123", got.TargetAppID)
		written, err := got.Message()
		require.NoError(t, err)
		require.Equal(t, m, written)
	})
	t.Run("token grammar", func(t *testing.T) {
		require.True(t, delivery.ValidToken(delivery.GitHub, statusToken))
		require.False(t, delivery.ValidToken(delivery.Slack, statusToken))
		require.False(t, delivery.ValidToken(delivery.GitHub, strings.ToUpper(statusToken)))
	})
	for _, row := range []struct {
		name string
		edit func(*nats.Msg)
	}{
		{"missing App", func(m *nats.Msg) { m.Header.Del(statusAppHeader) }},
		{"empty App", func(m *nats.Msg) { m.Header.Set(statusAppHeader, "") }},
		{"leading zero", func(m *nats.Msg) { m.Header.Set(statusAppHeader, "0123") }},
		{"wrong App", func(m *nats.Msg) { m.Header.Set(statusAppHeader, "456") }},
		{"duplicate App", func(m *nats.Msg) { m.Header.Add(statusAppHeader, "456") }},
		{"wrong event", func(m *nats.Msg) { m.Header.Set("Envoy-Intake-Event", "push") }},
		{"wrong target type", func(m *nats.Msg) { m.Header.Set("X-GitHub-Hook-Installation-Target-Type", "repository") }},
		{"wrong sender", func(m *nats.Msg) { m.Data = []byte("11:other-guid!{}") }},
		{"empty sender", func(m *nats.Msg) { m.Data = []byte("0:{}") }},
		{"wrong message ID", func(m *nats.Msg) { m.Header.Set(nats.MsgIdHdr, old.Header.Get(nats.MsgIdHdr)) }},
		{"wrong route", func(m *nats.Msg) {
			m.Subject = strings.Replace(m.Subject, ".github.", ".slack.", 1)
			m.Header.Set(nats.MsgIdHdr, "slack."+statusToken)
		}},
		{"ordinary token with App", func(m *nats.Msg) {
			m.Subject = old.Subject
			m.Header.Set(nats.MsgIdHdr, old.Header.Get(nats.MsgIdHdr))
		}},
		{"ordinary push with App", func(m *nats.Msg) {
			m.Subject = old.Subject
			m.Header.Set(nats.MsgIdHdr, old.Header.Get(nats.MsgIdHdr))
			m.Header.Set("Envoy-Intake-Event", "push")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			m := withApp()
			row.edit(m)
			_, err := delivery.Read(ctx, m, nil)
			require.ErrorIs(t, err, delivery.ErrUnreadable)
		})
	}
}

func cloneHeaders(src nats.Header) nats.Header {
	out := make(nats.Header, len(src))
	for key, values := range src {
		out[key] = append([]string(nil), values...)
	}
	return out
}
