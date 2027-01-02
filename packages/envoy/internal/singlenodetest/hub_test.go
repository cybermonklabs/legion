// Package singlenodetest_test runs the parts of the one-machine setup as its Compose file starts them.
package singlenodetest_test

import (
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const composeDir = "../../deploy/compose"

type hubService struct {
	command []string
	binds   map[string]string
}

var composeDefault = regexp.MustCompile(`\$\{[A-Z_]+:-([^}]*)\}`)

func readHub(t *testing.T) hubService {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(composeDir, "single-node.compose.yml"))
	require.NoError(t, err)
	var file struct {
		Services struct {
			NATS struct {
				Command []string
				Volumes []yaml.Node
			} `yaml:"nats"`
		}
	}
	require.NoError(t, yaml.Unmarshal(data, &file))
	hub := hubService{binds: map[string]string{}}
	for _, arg := range file.Services.NATS.Command {
		hub.command = append(hub.command, composeDefault.ReplaceAllString(arg, "$1"))
	}
	for _, volume := range file.Services.NATS.Volumes {
		if volume.Kind != yaml.MappingNode {
			continue
		}
		var mount struct{ Type, Source, Target string }
		require.NoError(t, volume.Decode(&mount))
		if mount.Type == "bind" {
			hub.binds[mount.Target] = filepath.Join(composeDir, mount.Source)
		}
	}
	return hub
}

func (h hubService) start(t *testing.T, store string) (*natsserver.Server, *nats.Conn) {
	t.Helper()
	args := make([]string, 0, len(h.command))
	for _, arg := range h.command {
		name, value, _ := strings.Cut(arg, "=")
		switch name {
		case "--config":
			source, mounted := h.binds[value]
			require.True(t, mounted, "no bind of the service puts a file at %s", value)
			value = source
		case "--store_dir":
			require.Equal(t, "/data", value, "the volume of the setup's messages is at /data")
			value = store
		case "--port", "--http_port":
			value = "-1"
		}
		if value != "" {
			name += "=" + value
		}
		args = append(args, name)
	}
	flags := flag.NewFlagSet("nats-server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	opts, err := natsserver.ConfigureOptions(flags, args, nil, nil, nil)
	natsserver.FlagSnapshot = nil
	require.NoError(t, err)
	opts.NoSigs, opts.NoLog = true, true
	server, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	server.Start()
	t.Cleanup(func() {
		server.Shutdown()
		server.WaitForShutdown()
	})
	require.True(t, server.ReadyForConnections(20*time.Second), "nats-server takes no connection")
	conn, err := nats.Connect(server.ClientURL())
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return server, conn
}

//nolint:paralleltest // natsserver.ConfigureOptions writes nats-server's package-level FlagSnapshot.
func TestTheHubWritesEachMessageToDiskAndKeepsAnEarlierSetupsMessages(t *testing.T) {
	store := t.TempDir()
	hub := readHub(t)
	earlier := hubService{command: []string{"--name=envoy-nats", "--addr=127.0.0.1", "--port=4222", "--http_port=8222", "--jetstream", "--store_dir=/data"}}

	server, conn := earlier.start(t, store)
	require.False(t, server.JetStreamConfig().SyncAlways, "the earlier setup's server already syncs each write, so this test shows nothing")
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	_, err = js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "WAITING", Subjects: []string{"waiting.>"}})
	require.NoError(t, err)
	_, err = js.Publish(t.Context(), "waiting.one", []byte("before the move"))
	require.NoError(t, err)
	conn.Close()
	server.Shutdown()
	server.WaitForShutdown()

	server, conn = hub.start(t, store)
	require.True(t, server.JetStreamConfig().SyncAlways, "the setup's server answers a write before it is on disk")
	js, err = jetstream.New(conn)
	require.NoError(t, err)
	stream, err := js.Stream(t.Context(), "WAITING")
	require.NoError(t, err, "the setup's server lost the stream of the earlier setup")
	kept, err := stream.GetLastMsgForSubject(t.Context(), "waiting.one")
	require.NoError(t, err, "the setup's server lost a message of the earlier setup")
	require.Equal(t, "before the move", string(kept.Data))
}
