package natsgrant_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestTheReadServicesGrantsUseTheContractsNames(t *testing.T) {
	t.Parallel()
	require.Equal(t, native.CatchupPrefix+native.HeartbeatVerb+".session.*.*", natsgrant.CatchupHeartbeats)
	require.Contains(t, natsgrant.CatchupAnswer().Publish, native.SessionInboxPrefix+"*.*."+native.CatchupReplyToken+".>")
	require.Contains(t, natsgrant.CatchupAnswer().Publish, natsgrant.OperatorInbox+"."+native.CatchupReplyToken+".>")
	require.Contains(t, natsgrant.CatchupStore().Publish, "$JS.API.DIRECT.GET.KV_"+native.PresenceBucket+".$KV."+native.PresenceBucket+"."+native.ReadServiceKey)
}
