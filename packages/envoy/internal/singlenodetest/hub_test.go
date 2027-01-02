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

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/testnats"
)

const composeDir = "../../deploy/compose"

type hubService struct {
	command []string
	mounts  map[string]string
}

var composeDefault = regexp.MustCompile(`\$\{[A-Z_]+:-([^}]*)\}`)

func readHubService(t *testing.T) hubService {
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
	hub := hubService{mounts: map[string]string{}}
	for _, arg := range file.Services.NATS.Command {
		hub.command = append(hub.command, composeDefault.ReplaceAllString(arg, "$1"))
	}
	for _, volume := range file.Services.NATS.Volumes {
		if volume.Kind == yaml.ScalarNode {
			name, target, _ := strings.Cut(volume.Value, ":")
			hub.mounts[target] = name
			continue
		}
		var mount struct{ Type, Source, Target string }
		require.NoError(t, volume.Decode(&mount))
		require.Equal(t, "bind", mount.Type)
		hub.mounts[mount.Target] = filepath.Join(composeDir, mount.Source)
	}
	return hub
}

func (h hubService) start(t *testing.T, store string) (server *natsserver.Server, conn *nats.Conn, stop func()) {
	t.Helper()
	args := make([]string, 0, len(h.command))
	for _, arg := range h.command {
		name, value, _ := strings.Cut(arg, "=")
		switch name {
		case "--config":
			source, mounted := h.mounts[value]
			require.True(t, mounted, "no mount of the service puts a file at %s", value)
			value = source
		case "--store_dir":
			require.Equal(t, "nats-data", h.mounts[value], "the setup's messages are on the volume nats-data")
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
	require.Equal(t, "127.0.0.1", opts.Host, "only this machine reaches the setup's server, which takes connections without a credential")
	require.Contains(t, []string{"", opts.Host}, opts.HTTPHost, "only this machine reaches the server's monitoring port")
	opts.NoSigs = true
	server, stop = testnats.StartOptions(t, opts)
	return server, testnats.Connect(t, server.ClientURL()), stop
}

//nolint:paralleltest // natsserver.ConfigureOptions writes nats-server's package-level FlagSnapshot.
func TestTheHubWritesEachMessageToDiskAndKeepsAnEarlierSetupsMessages(t *testing.T) {
	store := t.TempDir()
	hub := readHubService(t)
	earlier := hubService{
		command: []string{"--name=envoy-nats", "--addr=127.0.0.1", "--port=4222", "--http_port=8222", "--jetstream", "--store_dir=/data"},
		mounts:  map[string]string{"/data": "nats-data"},
	}

	server, conn, stop := earlier.start(t, store)
	require.False(t, server.JetStreamConfig().SyncAlways, "the earlier setup's server already syncs each write, so this test shows nothing")
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	_, err = js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "WAITING", Subjects: []string{"waiting.>"}})
	require.NoError(t, err)
	_, err = js.Publish(t.Context(), "waiting.one", []byte("before the move"))
	require.NoError(t, err)
	conn.Close()
	stop()

	server, conn, _ = hub.start(t, store)
	require.True(t, server.JetStreamConfig().SyncAlways, "the setup's server answers a write before it is on disk")
	js, err = jetstream.New(conn)
	require.NoError(t, err)
	stream, err := js.Stream(t.Context(), "WAITING")
	require.NoError(t, err, "the setup's server lost the stream of the earlier setup")
	kept, err := stream.GetLastMsgForSubject(t.Context(), "waiting.one")
	require.NoError(t, err, "the setup's server lost a message of the earlier setup")
	require.Equal(t, "before the move", string(kept.Data))
}
