package siterecord_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/siterecord"
)

// legacyContext and jetStream are handles no hook may change: each is only compared.
type legacyContext struct{ nats.JetStreamContext }

type jetStream struct{ jetstream.JetStream }

// TestTheDefaultHooksReturnTheirHandle: a build without the storeaudit tag, production's, hands
// back each handle as it was given and records nothing, even with ENVOY_STOREAUDIT_SITES set. It
// fails under the tag, whose hooks wrap the handles and write the file.
func TestTheDefaultHooksReturnTheirHandle(t *testing.T) {
	// Not parallel: t.Setenv names the file the recorder would write.
	sites := filepath.Join(t.TempDir(), "sites.jsonl")
	t.Setenv("ENVOY_STOREAUDIT_SITES", sites)
	legacy := &legacyContext{}
	require.Same(t, legacy, siterecord.JetStream(legacy))
	streams := &jetStream{}
	require.Same(t, streams, siterecord.JetStreamNew(streams))
	siterecord.Raw("$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS")
	release := siterecord.Spawn().Adopt()
	release()
	_, err := os.Stat(sites)
	require.ErrorIs(t, err, fs.ErrNotExist, "the default hooks wrote %s", sites)
}
