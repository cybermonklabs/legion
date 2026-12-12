//go:build unix

package delivery_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/stretchr/testify/require"
)

func TestEachPartOfAStoredDeliveryOverItsCapIsRefused(t *testing.T) {
	t.Parallel()
	base := intaketest.Delivery(delivery.GitHub, "sender", bytes.Repeat([]byte("x"), delivery.InlineLimit+1))
	base.Attempt = strings.Repeat("a", 22)
	base.Object = delivery.ObjectName(intaketest.Identity(t, base.Route, base.SenderID, base.Digest), base.Attempt)
	message, err := base.Message()
	require.NoError(t, err, "a literal 22-byte attempt must be accepted")
	require.LessOrEqual(t, len(message.Subject), 86)
	require.LessOrEqual(t, len(base.Object), 127)
	// An inline control proves the reader accepts the same literal boundary without an object store.
	inline := intaketest.Delivery(delivery.GitHub, "sender", []byte(`{}`))
	inline.Attempt = strings.Repeat("a", 22)
	control, err := inline.Message()
	require.NoError(t, err)
	_, err = delivery.Read(testnats.Context(t), control, nil)
	require.NoError(t, err)
	for _, row := range []struct{ part, value string }{
		{"token", strings.Repeat("a", 31)}, {"token", strings.Repeat("a", 33)}, {"token", strings.Repeat("A", 32)},
		{"digest", strings.Repeat("a", 63)}, {"digest", strings.Repeat("a", 65)}, {"digest", strings.Repeat("A", 64)},
		{"attempt", strings.Repeat("a", 23)},
	} {
		t.Run(row.part+"/"+row.value, func(t *testing.T) {
			d := base
			parts := strings.Split(d.Object, ".")
			switch row.part {
			case "token":
				parts[1] = row.value
			case "digest":
				d.Digest = row.value
				parts[2] = row.value
			case "attempt":
				d.Attempt = row.value
				parts[3] = row.value
			}
			d.Object = strings.Join(parts, ".")
			_, err := d.Message()
			require.ErrorContains(t, err, row.part, "writer must name the invalid part")
			msg, err := inline.Message()
			require.NoError(t, err)
			switch row.part {
			case "token":
				msg.Subject = bus.IntakeDeliverySubjects + ".github." + row.value + "." + inline.Attempt
			case "digest":
				msg.Header.Set("Envoy-Intake-Digest", row.value)
			case "attempt":
				msg.Subject = delivery.Subject(intaketest.Identity(t, inline.Route, inline.SenderID, inline.Digest), row.value)
			}
			_, err = delivery.Read(testnats.Context(t), msg, nil)
			require.ErrorIs(t, err, delivery.ErrUnreadable)
			require.ErrorContains(t, err, row.part, "reader must name the invalid part")
		})
	}
}
