package natsgrant_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestDispatchsUserReadsTransfersOnlyThroughTheLeader(t *testing.T) {
	t.Parallel()
	const info = "$JS.API.STREAM.INFO.KV_envoy_transfers"
	const get = "$JS.API.STREAM.MSG.GET.KV_envoy_transfers"
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(natsgrant.Dispatch("transfer-reader"))})
	admin := testnats.Connect(t, server.AdminURL)
	kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: "envoy_transfers"})
	_, err := kv.Put("session", []byte("held"))
	require.NoError(t, err)
	conn, refusals := streamNamesConnection(t, server.URL(), seed, "dispatch-transfer-reader")
	for _, row := range []struct {
		subject string
		data    []byte
	}{{info, []byte(`{"subjects_filter":"$KV.envoy_transfers.session"}`)}, {get, []byte(`{"last_by_subj":"$KV.envoy_transfers.session"}`)}} {
		msg := dispatchCIRequest(t, conn, refusals, row.subject, row.data)
		var answer struct {
			Error *nats.APIError `json:"error"`
			State struct {
				Messages uint64 `json:"messages"`
			} `json:"state"`
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer))
		require.Nil(t, answer.Error)
		if row.subject == info {
			require.Equal(t, uint64(1), answer.State.Messages)
		} else {
			require.Equal(t, "held", string(answer.Message.Data))
		}
	}
	for _, subject := range []string{
		"$KV.envoy_transfers.session", "$JS.API.DIRECT.GET.KV_envoy_transfers.$KV.envoy_transfers.session", "$JS.API.DIRECT.GET.KV_envoy_transfers",
		"$JS.API.STREAM.CREATE.KV_envoy_transfers", "$JS.API.STREAM.UPDATE.KV_envoy_transfers", "$JS.API.STREAM.DELETE.KV_envoy_transfers", "$JS.API.STREAM.PURGE.KV_envoy_transfers", "$JS.API.STREAM.MSG.DELETE.KV_envoy_transfers",
		"$JS.API.CONSUMER.CREATE.KV_envoy_transfers.reader", "$JS.API.CONSUMER.INFO.KV_envoy_transfers.reader", "$JS.API.CONSUMER.MSG.NEXT.KV_envoy_transfers.reader", "$JS.API.CONSUMER.DELETE.KV_envoy_transfers.reader",
	} {
		require.NoError(t, conn.Publish(subject, []byte("{}")))
		refusal := testwait.Receive(t, "the refusal of "+subject, refusals)
		require.True(t, errors.Is(refusal, nats.ErrPermissionViolation) && strings.Contains(refusal.Error(), `Publish to "`+subject+`"`), "%v", refusal)
	}
}
