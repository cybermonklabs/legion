//go:build natslive

package markcheck

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/natscred"
)

// Scratch only: a listener that presents a token of no listener entry is admitted as a plain
// CLIENTS entry, held to ClientsGrant, and never becomes healthy.
func TestMarksVScratchListenerWrongToken(t *testing.T) {
	r := StartRig(t, RigOptions{})
	if err := bustest.Provision(r.Ops.Conn("KV_"+bus.InterestBucket), 3); err != nil {
		t.Fatalf("make the listener's buckets: %v", err)
	}
	r.freezeNotificationsSettings(t)
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("not-a-listener-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := listenertest.Start(t, listenertest.Options{
		Binary: listenertest.Binary(t, listenertest.Build{}), NATSURL: r.Servers[0].URL(), MachineID: fanouttest.RigListener.MachineID,
		Token: listenerAPIToken, Env: []string{natscred.ServiceTokenFileEnvVar + "=" + file, bus.ReplicasEnvVar + "=3"}, Unprovisioned: true,
	})
	time.Sleep(20 * time.Second)
	response, err := http.Get(l.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	t.Logf("after 20 s /healthz answers %d %s", response.StatusCode, body)
	for line := range strings.Lines(l.Output.String()) {
		if strings.Contains(line, "ermission") || strings.Contains(line, "uthorization") {
			t.Logf("listener: %s", strings.TrimSpace(line))
		}
	}
	if strings.Contains(string(body), `"healthy"`) && response.StatusCode == http.StatusOK {
		t.Fatalf("a listener with a token of no entry became healthy")
	}
}
