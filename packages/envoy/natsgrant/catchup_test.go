package natsgrant_test

import (
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natsgrant"
)

// The storage kind's grant publishes catch-up's confirmation record and its witness on their
// ENVOY_CONTROL subjects, each by its literal subject, and neither on the ENVOY_NOTIFICATIONS
// subjects it wrote before, nor any other subject of the control lane
// notifications.envoy.control.catchup.>, whose family row keeps the grant literal.
func TestTheCatchupStorageKindPublishesTheConfirmationRecordInEnvoyControl(t *testing.T) {
	t.Parallel()
	grant := natsgrant.CatchupStore()
	for _, subject := range []string{"notifications.envoy.control.catchup.visibility", "notifications.envoy.control.catchup.witness"} {
		require.True(t, publishes(grant, subject), "the storage kind's grant does not publish %s", subject)
		require.Contains(t, grant.Publish, subject, "the storage kind's grant reaches %s by no literal entry", subject)
	}
	for _, subject := range []string{
		"notifications.envoy.catchup.visibility",
		"notifications.envoy.catchup.witness",
		"notifications.envoy.control.catchup.other",
		"notifications.envoy.control.fanout.pass",
	} {
		require.False(t, publishes(grant, subject), "the storage kind's grant publishes %s", subject)
	}
}

// fanoutStream is the stream of fan-out's bucket envoy_fanout.
const fanoutStream = "KV_envoy_fanout"

// reachesFanout reports whether row, an allow entry of a grant, can match a subject of
// envoy_fanout, a * matching any one token and a > any tail: one of its keys, or a $JS. subject
// whose first token after $JS.<family> and the JetStream API's words (jetStreamAPIWord) that is
// not a * is the bucket's stream or a >. A row that names another stream there, as the second form
// of an acknowledgement does after its domain and account tokens, takes no subject of this bucket,
// whatever its tail holds.
func reachesFanout(row string) bool {
	if natsserver.SubjectsCollide(row, "$KV.envoy_fanout.>") {
		return true
	}
	tokens := strings.Split(row, ".")
	if len(tokens) < 3 || (tokens[0] != "$JS" && tokens[0] != "*") {
		return false
	}
	for _, token := range tokens[2:] {
		switch {
		case token == ">" || token == fanoutStream:
			return true
		case token == "*" || jetStreamAPIWord.MatchString(token):
		default:
			return false
		}
	}
	return false
}

// The storage kind's grant reads fan-out's bucket by one row, the literal direct get of its
// readiness key, and by nothing else: it publishes that subject, refuses a direct get of another
// key or of the stream, the stream's message get, whose key travels in its body and could read
// the wake-key, and a write of the key, and no other allow entry can match a subject of the
// bucket.
func TestTheCatchupStorageKindReadsOnlyTheReadinessKeyOfEnvoyFanout(t *testing.T) {
	t.Parallel()
	const readiness = "$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.readiness"
	grant := natsgrant.CatchupStore()
	require.True(t, publishes(grant, readiness), "the storage kind's grant does not publish %s", readiness)
	for _, refused := range []string{
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.wake-key",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.checkpoint.0",
		"$JS.API.DIRECT.GET.KV_envoy_fanout",
		"$JS.API.STREAM.MSG.GET.KV_envoy_fanout",
		"$JS.API.STREAM.INFO.KV_envoy_fanout",
		"$KV.envoy_fanout.readiness",
	} {
		require.False(t, publishes(grant, refused), "the storage kind's grant publishes %s", refused)
	}
	var reaching []string
	for _, entry := range append(append([]string{}, grant.Publish...), grant.Subscribe...) {
		row, _, _ := strings.Cut(entry, " ")
		if row != readiness && reachesFanout(row) {
			reaching = append(reaching, entry)
		}
	}
	require.Empty(t, reaching, "the storage kind's grant reaches envoy_fanout by rows other than %s", readiness)

	t.Run("control: each row that reaches the bucket another way", func(t *testing.T) {
		for _, row := range []string{
			"$JS.API.STREAM.MSG.GET.KV_envoy_fanout",
			"$JS.API.DIRECT.GET.KV_envoy_fanout.>",
			"$JS.API.DIRECT.GET.KV_envoy_fanout",
			"$JS.API.>",
			"$KV.envoy_fanout.*",
			"$JS.ACK.KV_envoy_fanout.>",
			"$JS.FC.*.>",
		} {
			require.True(t, reachesFanout(row), "the checker passes %s", row)
		}
		for _, row := range []string{
			"$JS.API.STREAM.MSG.GET.KV_envoy_fanout_liveness",
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$KV.envoy_context_records.>",
			"_INBOX.>",
		} {
			require.False(t, reachesFanout(row), "the checker refuses %s", row)
		}
	})
}
