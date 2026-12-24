//go:build natslive

package markcheck

import (
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// catchupContextCap is the most contexts one session holds at once in the rig's catch-up, the cap
// fan-out's options name too (FanoutOptions).
const catchupContextCap = 8

// makeCatchupStores makes catch-up's stores beyond fan-out's, after fanouttest.Stores, each in the
// store account the rig's placement names, through internal/topology's applier, since catch-up
// creates no store and starts only once each exists: ENVOY_CATCHUP_REQUESTS with its envoy-catchup
// durable, envoy_sender_budget, and the catchup-retirements durable on ENVOY_NOTIFICATIONS.
func (r *Rig) makeCatchupStores(t *testing.T) {
	t.Helper()
	for _, row := range []topology.Store{topology.CatchupRequestsFixedSettings(2), topology.SenderBudgetFixedSettings()} {
		conn := r.Ops.AccountConn(joinedPlacement.Of(row.Name()))
		if _, err := reconcile.Apply(testnats.Context(t), conn, []topology.Store{row}); err != nil {
			t.Fatalf("make catch-up's %s through the applier: %v", row.Name(), err)
		}
	}
	js, err := r.Ops.Conn(bus.Stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream of %s: %v", bus.Stream, err)
	}
	durable := topology.CatchupRetirementsFixedSettings().Config
	if _, err := js.AddConsumer(bus.Stream, &durable, natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make catch-up's durable %s on %s: %v", durable.Durable, bus.Stream, err)
	}
}

// Catchup is one running replica of catch-up on the rig, markcheck/catchupmain as a process.
type Catchup struct {
	*cmdtest.Process
	port int
}

// StartCatchup runs a replica of catch-up as a process, built from source by this go test run
// (cmdtest.BuildCommand), dialling every member of the rig with the rig's catch-up token, once
// for each of its identities (Rig.CatchupTokenFile), and waits until its /readyz answers 200.
func (r *Rig) StartCatchup(t *testing.T) *Catchup {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-catchup-markcheck", Target: "./catchupmain"})
	var urls []string
	for _, s := range r.Servers {
		urls = append(urls, s.URL())
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port for catch-up's health: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	cmd := exec.Command(binary)
	cmd.Env = []string{
		catchup.NATSURLsSetting + "=" + strings.Join(urls, ","),
		catchup.IdentitySetting + "=" + testnats.CatchupIdentity,
		catchup.NATSTokenFileSetting + "=" + r.CatchupTokenFile(t),
		catchup.ContextCapSetting + "=" + strconv.Itoa(catchupContextCap),
		catchup.HealthPortSetting + "=" + strconv.Itoa(port),
	}
	c := &Catchup{Process: cmdtest.Start(t, "catch-up", cmd), port: port}
	testwait.Until(t, "catch-up's /readyz to answer 200", func() (string, bool) {
		select {
		case <-c.Exited:
			t.Fatalf("catch-up ended before it was ready, logging:\n%s", c.Output.String())
		default:
		}
		resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		_ = resp.Body.Close()
		return resp.Status, resp.StatusCode == http.StatusOK
	})
	return c
}
