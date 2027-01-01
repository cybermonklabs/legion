package sessionpath_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestProbeTheAgeOfARecordThatSaysUnknown(t *testing.T) {
	h := newHub(t)
	h.makeBucket("one")
	h.run()
	require.True(t, h.Measure().Oldest.IsZero())
	raw, err := native.EncodeTransfer(native.Transfer{State: native.TransferUnknown, SessionID: "ses_unknown"})
	require.NoError(t, err)
	h.put("ses_unknown", raw)
	h.look()
	stream, err := h.js.Stream(h.ctx, bucket)
	require.NoError(t, err)
	stored, err := stream.GetLastMsgForSubject(h.ctx, keys+"ses_unknown")
	require.NoError(t, err)
	require.WithinDuration(t, stored.Time, h.Measure().Oldest, 0, "WRONG the age of a record that says unknown")
}
