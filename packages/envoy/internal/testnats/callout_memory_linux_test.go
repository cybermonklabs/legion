//go:build linux

package testnats_test

import (
	"path/filepath"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnkeys"
)

// A callout cluster keeps file-backed replicas under the memory filesystem and honours its file
// store limit, while admitting the same static user as the disk-backed fixture.
func TestCalloutClusterKeepsFileStoresInMemory(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	seed, public := testnkeys.User(t)
	cluster := testnats.LargeFileStoreLimit.StartClusterWithCalloutOnMemoryFilesystem(t, 3, keys, testnats.StaticUser{
		NKey: public, Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"},
	})
	for _, server := range cluster.Servers {
		rel, err := filepath.Rel("/dev/shm", server.StoreDir())
		require.NoError(t, err)
		require.NotEqual(t, "..", rel)
		require.NotContains(t, rel, "../")
		var stat unix.Statfs_t
		require.NoError(t, unix.Statfs(server.StoreDir(), &stat))
		require.Contains(t, []uint32{unix.TMPFS_MAGIC, unix.RAMFS_MAGIC}, uint32(stat.Type))
	}
	conn, err := testnats.ConnectSeed(t, cluster.Servers[0].URL(), seed)
	require.NoError(t, err)
	defer conn.Close()
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	testnats.CreateStreamOn(t, conn, natsgo.StreamConfig{
		Name: "MEMORY_FIXTURE", Storage: natsgo.FileStorage, Replicas: 3, MaxBytes: 1 << 39,
	})
	info := testnats.AwaitStreamCopies(t, js, "MEMORY_FIXTURE", 3)
	require.Equal(t, natsgo.FileStorage, info.Config.Storage)
	require.EqualValues(t, 1<<39, info.Config.MaxBytes)
}
