package natsgrant_test

import (
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func reachesRetirementRecords(row string) bool {
	if natsserver.SubjectsCollide(row, "$KV.envoy_retirements.>") {
		return true
	}
	tokens := strings.Split(row, ".")
	for _, family := range []string{"API", "ACK", "FC"} {
		if len(tokens) < 2 {
			continue
		}
		if tokens[0] == ">" || (tokens[0] == "$JS" || tokens[0] == "*") && tokens[1] == ">" {
			return true
		}
		if tokens[0] != "$JS" && tokens[0] != "*" || tokens[1] != family && tokens[1] != "*" {
			continue
		}
		for _, token := range tokens[2:] {
			if token == ">" || token == "*" || token == "KV_envoy_retirements" {
				return true
			}
			if family != "API" || !jetStreamAPIWord.MatchString(token) {
				break
			}
		}
	}
	return false
}

func TestDispatchsGrantHoldsOnlyTheLegacyRelayRetirementDirectGet(t *testing.T) {
	t.Parallel()
	const direct = "$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.legacy-relay"
	require.Equal(t, direct, listenerwire.LegacyRelayRetirementDirectGetSubject())
	grant := natsgrant.Dispatch("example-dispatch")
	require.True(t, publishes(grant, direct))
	var reaching []string
	for _, entry := range append(append([]string{}, grant.Publish...), grant.Subscribe...) {
		row, _, _ := strings.Cut(entry, " ")
		if reachesRetirementRecords(row) {
			reaching = append(reaching, row)
		}
	}
	require.Equal(t, []string{direct}, reaching)
	for _, refused := range []string{
		"$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.other",
		"$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.legacy-relay.extra",
		"$JS.API.DIRECT.GET.KV_envoy_retirements",
		"$JS.API.STREAM.INFO.KV_envoy_retirements",
		"$JS.API.STREAM.MSG.GET.KV_envoy_retirements",
		"$JS.API.CONSUMER.CREATE.KV_envoy_retirements.reader",
		"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_retirements.reader",
		"$JS.API.STREAM.PURGE.KV_envoy_retirements",
		"$JS.API.STREAM.DELETE.KV_envoy_retirements",
		"$KV.envoy_retirements.legacy-relay",
	} {
		require.False(t, publishes(grant, refused), "Dispatch publishes %s", refused)
	}
	t.Run("controls detect other bucket access", func(t *testing.T) {
		for _, row := range []string{
			"$JS.API.DIRECT.GET.KV_envoy_retirements.>",
			"$JS.API.DIRECT.GET.KV_envoy_retirements.$KV.envoy_retirements.*",
			"$JS.API.STREAM.INFO.KV_envoy_retirements",
			"$JS.API.STREAM.UPDATE.KV_envoy_retirements",
			"$JS.API.STREAM.MSG.DELETE.KV_envoy_retirements",
			"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_retirements.reader",
			"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_retirements.reader",
			"$JS.API.>",
			"$KV.envoy_retirements.>",
			"$JS.ACK.KV_envoy_retirements.>",
			"$JS.FC.*.>",
		} {
			require.True(t, reachesRetirementRecords(row), "the census misses %s", row)
		}
		for _, row := range []string{
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.DIRECT.GET.KV_envoy_context_records.$KV.envoy_context_records.served",
			"$KV.envoy_webhook_redelivery.>",
			"notifications.>",
			"_INBOX.>",
		} {
			require.False(t, reachesRetirementRecords(row), "the census misclassifies %s", row)
		}
	})
}
