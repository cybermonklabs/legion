//go:build natslive

package outbox

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestAnOldServerGetsNoFastBatchOnA210Server(t *testing.T) {
	t.Parallel()
	binary := os.Getenv("TESTNATS_SERVER_2_10_29")
	if binary == "" {
		t.Fatal("TESTNATS_SERVER_2_10_29 must name the pinned NATS executable")
	}
	if !filepath.IsAbs(binary) {
		root := os.Getenv("TEST_SRCDIR")
		if root == "" {
			t.Fatal("a relative TESTNATS_SERVER_2_10_29 needs TEST_SRCDIR")
		}
		binary = filepath.Join(root, filepath.FromSlash(binary))
	}
	server := cmdtest.Start(t, "NATS 2.10.29", exec.Command(binary, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", t.TempDir()))
	server.WaitForOutput(t, "Server is ready")
	address := regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:\d+)`).FindStringSubmatch(server.Output.String())
	if address == nil {
		t.Fatalf("the pinned broker reported no loopback address:\n%s", server.Output.String())
	}
	url := "nats://" + address[1]
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	if version := conn.ConnectedServerVersion(); version != "2.10.29" {
		t.Fatalf("the pinned broker reports %q, want 2.10.29", version)
	}
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	message, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+bus.Stream, nil)
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(message.Data, &info); err != nil || info.Config == nil {
		t.Fatalf("read the old stream's served configuration: %s (%v)", message.Data, err)
	}
	if _, present := info.Config["allow_batched"]; present {
		t.Fatalf("the 2.10 stream unexpectedly reports allow_batched: %s", message.Data)
	}
	proxy := testnats.StartProxy(t, url)
	acknowledgements := clocktest.New(time.Now())
	laneOldServer(t, laneSceneOn(t, url, conn, proxy, bus.WithPublishAcknowledgementClock(acknowledgements)), acknowledgements)
}
