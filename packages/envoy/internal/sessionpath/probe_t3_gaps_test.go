package sessionpath_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/sessionpath"
)

func TestProbeGapAMoveThatOpensAfterTheRestoreToALowerNumberIsSeen(t *testing.T) {
	for _, session := range []string{"ses_new", "ses_b"} {
		t.Run(session, func(t *testing.T) {
			h := newHub(t)
			h.makeBucket("one")
			h.putRecord("ses_a")
			h.putRecord("ses_b", closed, kept)
			h.putRecord("ses_c")
			h.run()
			h.complete(true)
			h.makeBucket("one")
			h.putRecord(session)
			require.Contains(t, h.look(), session)
			h.fails(down)
			require.Equal(t, sessionpath.NotOld, h.Ask(h.ctx, session, nil).Side, "the move that opened after the restore")
		})
	}
}
