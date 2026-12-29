//go:build unix

package bodies_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/bodies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

func TestAPutIsTheWholeBodyWithNoMetadataAndAnAttemptOfAtMost22Bytes(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	testnats.CreateObjectStoreOn(t, conn, &natsgo.ObjectStoreConfig{Bucket: bus.IntakeBodiesBucket, Storage: natsgo.FileStorage, Replicas: 1})
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	store, err := bodies.Open(js, bus.IntakeBodiesBucket)
	require.NoError(t, err)
	prefix := "github." + strings.Repeat("a", 32) + "." + strings.Repeat("d", 64) + "."

	longest := prefix + strings.Repeat("x", 22)
	body := bytes.Repeat([]byte("0123456789abcdef"), 40<<10)
	require.NoError(t, store.Put(t.Context(), longest, body))
	record, err := js.GetLastMsg("OBJ_"+bus.IntakeBodiesBucket, "$O."+bus.IntakeBodiesBucket+".M."+base64.URLEncoding.EncodeToString([]byte(longest)))
	require.NoError(t, err)
	require.Less(t, len(record.Data), 1024, "the meta record of a name with the longest attempt id: %s", record.Data)
	var info natsgo.ObjectInfo
	require.NoError(t, json.Unmarshal(record.Data, &info))
	require.Empty(t, info.Description)
	require.Empty(t, info.Headers)
	require.Empty(t, info.Metadata)
	require.NotNil(t, info.Opts, "the meta record names no chunk size")
	require.Equal(t, uint32(128<<10), info.Opts.ChunkSize, "the put's chunk size")
	require.Equal(t, uint64(len(body)), info.Size)
	result, err := store.Objects().Get(longest)
	require.NoError(t, err)
	read, err := io.ReadAll(result)
	require.NoError(t, err)
	require.NoError(t, result.Close())
	require.True(t, bytes.Equal(body, read), "the object does not read back whole")

	for name, refused := range map[string]string{
		"an attempt id of 23 bytes": prefix + strings.Repeat("x", 23),
		"no attempt id":             strings.TrimSuffix(prefix, "."),
		"an empty attempt id":       prefix,
	} {
		require.ErrorIs(t, store.Put(t.Context(), refused, body), bodies.ErrName, name)
		_, err := store.Objects().GetInfo(refused)
		require.ErrorIs(t, err, natsgo.ErrObjectNotFound, "%s: the refused put stored an object", name)
	}
}
