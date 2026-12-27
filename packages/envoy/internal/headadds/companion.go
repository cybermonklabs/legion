package main

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const companionMachine = "headadds-companion"

type companionBuild struct {
	binary string
}

func (b *companionBuild) build(t *testing.T, root string) {
	t.Helper()
	b.binary = filepath.Join(t.TempDir(), "companion-listener")
	build(t, filepath.Join(root, "packages/envoy"), "./cmd/listener", b.binary)
}

type companion struct {
	process   *process
	url       string
	holder    *listenertest.StandIn
	footprint []string
}

func (b *companionBuild) start(t *testing.T, r *run) {
	t.Helper()
	listenertest.Provision(t, r.uri, nil)
	bustest.ProvisionStream(t, []string{r.uri}, testnatsstream.Settings{})
	provisioned := r.state(t)
	held := cmdtest.HoldPort(t)
	url := "http://127.0.0.1:" + strconv.Itoa(held.Port)
	cmd := exec.Command(b.binary)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + companionMachine,
		"NATS_URLS=" + r.uri,
		"ENVOY_API_TOKEN=" + listenerToken,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	var p *process
	t.Cleanup(func() {
		if p != nil {
			t.Logf("%s: the companion listener, which was still running at the end of the program's traffic, ended with %s once the run stopped it; its own output, which the compared program's log and /metrics hold none of:\nstandard output:\n%s\nstandard error:\n%s",
				r.kind.label, p.cmd.ProcessState, p.stdout.String(), p.stderr.String())
		}
	})
	p = startProcess(t, "the companion listener", cmd)
	p.awaitHealthy(t, url+"/healthz", "healthy")
	conn := testnats.Connect(t, r.uri)
	t.Cleanup(conn.Close)
	holder := listenertest.StartStandIn(t, conn, listenerKeptHolder, listenertest.Done)
	subscribeSession(t, url, listenerKeptHolder)
	footprint := testwait.Until(t, "the companion listener's consumer of "+listenerKeptHolder, func() ([]string, bool) {
		p.running(t)
		made := without(r.state(t), provisioned)
		return made, slices.ContainsFunc(made, func(entry string) bool {
			return strings.HasPrefix(entry, "consumer ") && strings.Contains(entry, listenerKeptHolder)
		})
	})
	t.Logf("%s: the companion listener at %s answered /healthz 200 healthy and made %q before the before-state snapshot", r.kind.label, url, footprint)
	r.companion = &companion{process: p, url: url, holder: holder, footprint: footprint}
}

func (c *companion) drive(t *testing.T, r *run) {
	t.Helper()
	if missing := notIn(c.footprint, r.before); len(missing) > 0 {
		t.Fatalf("%s: the before-state snapshot does not hold %q, which the companion listener made, so the comparison would count them as the program's", r.kind.label, missing)
	}
	held, sent := r.state(t), len(r.proxy.Traffic().APIRequests)
	answer := sendToUnheldRole(t, c.url, c.holder)
	if made := without(r.state(t), held); len(made) > 0 {
		var meanwhile []string
		for _, request := range r.proxy.Traffic().APIRequests[sent:] {
			meanwhile = append(meanwhile, r.names.subject(request.Subject))
		}
		t.Fatalf("%s: the companion listener's kept send, the claim of its role and the delivery made %q, which the comparison cannot tell from the program's; the program sent %q meanwhile", r.kind.label, made, meanwhile)
	}
	t.Logf("%s: the companion listener answered the send to a role no session holds 202 %s and the claim of the role 200, delivered the kept message to the claimant, and made no consumer, bucket or stream doing so", r.kind.label, strings.TrimSpace(answer))
}

func (c *companion) finish(t *testing.T, r *run) {
	t.Helper()
	c.process.running(t)
	c.process.requireNoRelayPause(t, r.kind.label, map[string]*listenertest.StandIn{listenerKeptHolder: c.holder})
	t.Logf("%s: the companion listener ran through the program's run; its session's stand-in took %d frames and %d probes", r.kind.label, c.holder.Frames(), c.holder.Probes())
}
