//go:build unix

package delivery_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/stretchr/testify/require"
)

func TestDeliveryIdentityWriterAndReaderAgree(t *testing.T) {
	t.Parallel()
	body := []byte(`{"type":"app_rate_limited"}`)
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])
	bodyToken := "body" + digest[:28]
	for _, row := range []struct {
		name   string
		route  delivery.Route
		sender string
	}{
		{"github supplied", delivery.GitHub, "sender"},
		{"slack supplied", delivery.Slack, "sender"},
		{"slack body", delivery.Slack, ""},
		{"literal body token supplied", delivery.Slack, bodyToken},
	} {
		t.Run(row.name, func(t *testing.T) {
			identity, err := (delivery.Delivery{Route: row.route, SenderID: row.sender, Digest: digest}).Identity()
			require.NoError(t, err)
			require.Equal(t, row.route, identity.Route())
			want := bus.SenderToken(row.sender)
			if row.sender == "" {
				want = bodyToken
			}
			require.Equal(t, want, identity.Token())
			require.True(t, delivery.ValidToken(row.route, want))
			d := intaketest.Delivery(row.route, row.sender, body)
			msg, err := d.Message()
			require.NoError(t, err)
			require.Equal(t, bus.IntakeDeliverySubjects+"."+string(row.route)+"."+want+"."+d.Attempt, msg.Subject)
			require.Equal(t, string(row.route)+"."+want, msg.Header.Get(nats.MsgIdHdr))
			if row.sender == "" {
				require.Equal(t, append([]byte("0:"), body...), msg.Data)
			}
			got, err := delivery.Read(testnats.Context(t), msg, nil)
			require.NoError(t, err)
			requireSame(t, d, got)
		})
	}

	t.Run("object body identity and caps", func(t *testing.T) {
		r := newRig(t)
		d := intaketest.Delivery(delivery.Slack, "", bytes.Repeat([]byte("b"), delivery.InlineLimit+1))
		d.Attempt = strings.Repeat("a", 22)
		identity := intaketest.Identity(t, d)
		d.Object = delivery.ObjectName(identity, d.Attempt)
		msg := r.write(t, d)
		require.LessOrEqual(t, len(msg.Subject), 86)
		require.LessOrEqual(t, len(d.Object), 127)
		require.LessOrEqual(t, len("$O."+bus.IntakeBodiesBucket+".M."+base64.URLEncoding.EncodeToString([]byte(d.Object))), 197)
		require.LessOrEqual(t, len(delivery.MessageID(identity)), 39)
		require.Equal(t, []byte("0:"), msg.Data)
		got, err := delivery.Read(testnats.Context(t), msg, r.bodies)
		require.NoError(t, err)
		requireSame(t, d, got)
	})

	for _, row := range []struct {
		route delivery.Route
		token string
		valid bool
	}{
		{delivery.GitHub, strings.Repeat("a", 32), true},
		{delivery.Slack, strings.Repeat("a", 32), true},
		{delivery.Slack, bodyToken, true},
		{delivery.GitHub, bodyToken, false},
		{"gitlab", strings.Repeat("a", 32), false},
		{delivery.Slack, "body" + strings.Repeat("A", 28), false},
		{delivery.Slack, "Body" + strings.Repeat("a", 28), false},
		{delivery.Slack, "body" + strings.Repeat("a", 27), false},
		{delivery.Slack, "body" + strings.Repeat("a", 29), false},
		{delivery.Slack, strings.Repeat("A", 32), false},
		{delivery.Slack, strings.Repeat("a", 31), false},
		{delivery.Slack, strings.Repeat("a", 33), false},
	} {
		require.Equal(t, row.valid, delivery.ValidToken(row.route, row.token), "%s %q", row.route, row.token)
	}
	for _, badDigest := range []string{"a", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64)} {
		for _, route := range delivery.Routes() {
			_, err := (delivery.Delivery{Route: route, Digest: badDigest}).Identity()
			require.ErrorContains(t, err, "digest")
			d := intaketest.Delivery(route, "sender", body)
			d.SenderID, d.Digest = "", badDigest
			_, err = d.Message()
			require.ErrorContains(t, err, "digest")
		}
	}
	_, err := (delivery.Delivery{Route: delivery.GitHub, Digest: digest}).Identity()
	require.Error(t, err)
	_, err = (delivery.Delivery{Route: "gitlab", SenderID: "sender", Digest: digest}).Identity()
	require.Error(t, err)

	// The writer derives inline tokens, so conflicting token tuples can only be
	// supplied through an object name. Neither writer nor reader may accept them.
	for _, row := range []struct {
		name          string
		route         delivery.Route
		sender, token string
	}{
		{"github body token", delivery.GitHub, "sender", "body"},
		{"body token with sender", delivery.Slack, "sender", "body"},
		{"hex token without sender", delivery.Slack, "", strings.Repeat("a", 32)},
		{"wrong body suffix", delivery.Slack, "", "body" + strings.Repeat("0", 28)},
		{"uppercase suffix", delivery.Slack, "", "body" + strings.Repeat("A", 28)},
	} {
		t.Run("writer/"+row.name, func(t *testing.T) {
			d := intaketest.Delivery(row.route, row.sender, bytes.Repeat([]byte("x"), delivery.InlineLimit+1))
			token := row.token
			if token == "body" {
				token += d.Digest[:28]
			}
			d.Object = string(row.route) + "." + token + "." + d.Digest + "." + d.Attempt
			_, err := d.Message()
			require.Error(t, err)
		})
	}
	for _, row := range []struct {
		name   string
		change func(*nats.Msg)
	}{
		{"github body token", func(m *nats.Msg) {
			m.Subject = strings.Replace(m.Subject, ".slack.", ".github.", 1)
			m.Header.Set(nats.MsgIdHdr, "github."+bodyToken)
		}},
		{"body token with sender", func(m *nats.Msg) { m.Data = append([]byte("6:sender"), body...) }},
		{"hex token without sender", func(m *nats.Msg) {
			m.Subject = strings.Replace(m.Subject, bodyToken, strings.Repeat("a", 32), 1)
			m.Header.Set(nats.MsgIdHdr, "slack."+strings.Repeat("a", 32))
		}},
		{"wrong body suffix", func(m *nats.Msg) {
			m.Subject = strings.Replace(m.Subject, bodyToken, "body"+strings.Repeat("0", 28), 1)
			m.Header.Set(nats.MsgIdHdr, "slack.body"+strings.Repeat("0", 28))
		}},
		{"uppercase suffix", func(m *nats.Msg) {
			m.Subject = strings.Replace(m.Subject, bodyToken, "body"+strings.Repeat("A", 28), 1)
		}},
		{"short digest before slicing", func(m *nats.Msg) { m.Header.Set("Envoy-Intake-Digest", "a") }},
		{"63 byte digest", func(m *nats.Msg) { m.Header.Set("Envoy-Intake-Digest", strings.Repeat("a", 63)) }},
		{"65 byte digest", func(m *nats.Msg) { m.Header.Set("Envoy-Intake-Digest", strings.Repeat("a", 65)) }},
		{"uppercase digest", func(m *nats.Msg) { m.Header.Set("Envoy-Intake-Digest", strings.Repeat("A", 64)) }},
		{"invalid framing", func(m *nats.Msg) { m.Data = []byte("x:" + string(body)) }},
		{"negative framing", func(m *nats.Msg) { m.Data = []byte("-1:" + string(body)) }},
		{"truncated framing", func(m *nats.Msg) { m.Data = []byte("999:") }},
		{"changed raw body", func(m *nats.Msg) { m.Data[len(m.Data)-1] ^= 1 }},
	} {
		t.Run("reader/"+row.name, func(t *testing.T) {
			d := intaketest.Delivery(delivery.Slack, "", body)
			msg, err := d.Message()
			require.NoError(t, err)
			row.change(msg)
			_, err = delivery.Read(testnats.Context(t), msg, nil)
			require.ErrorIs(t, err, delivery.ErrUnreadable)
		})
	}
	for _, route := range delivery.Routes() {
		d := intaketest.Delivery(route, "sender", body)
		msg, err := d.Message()
		require.NoError(t, err)
		msg.Data = append([]byte("0:"), body...)
		_, err = delivery.Read(testnats.Context(t), msg, nil)
		require.ErrorIs(t, err, delivery.ErrUnreadable, "zero-length framing outside Slack body identity")
	}
}
