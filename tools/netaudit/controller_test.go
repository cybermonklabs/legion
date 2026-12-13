package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWindowStateRows(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			h := newStandIn(t, arch)
			c := h.controller(t, "//.github/scripts:gh_read_test")
			if c.state.Armed || h.ownRules() { t.Fatal("idle owns resources") }
			must(t, c.arm(t.Context()))
			if c.state.Phase != "prepared" || !h.sliceActive { t.Fatal("not prepared") }
			must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}))
			if c.state.Phase != "running" || !h.ownRules() { t.Fatal("not running under rules") }
			if got := h.cgroup(4242); got != c.state.Active.Leaf { t.Fatalf("owner in %s", got) }
			must(t, c.ownerExited(t.Context(), 4242))
			if c.state.Active != nil || h.ownRules() { t.Fatal("quiesced window retained resources") }
			must(t, c.disarm(t.Context()))
			if c.state.Armed || h.sliceActive || h.ownRules() { t.Fatal("restoration leaked resources") }
			for _, phase := range []string{"before", "during", "after"} {
				if !slices.Contains(h.phases, phase) { t.Fatalf("no %s probe", phase) }
			}
		})
	}
}

func TestWindowRestoresOnCancellation(t *testing.T) {
	h := newStandIn(t, "amd64")
	c := h.controller(t, "//.github/scripts:gh_read_test")
	must(t, c.arm(t.Context()))
	must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.abort(ctx, context.Canceled); !errors.Is(err, context.Canceled) { t.Fatalf("cancel = %v", err) }
	if h.ownRules() || h.sliceActive || c.state.Armed { t.Fatal("cancellation leaked resources") }
}

func TestRegisteredAttachAndMissingEndFailClosed(t *testing.T) {
	for _, test := range []struct { name string; second request }{
		{"unknown", request{Command: "begin", Kind: "test", Label: "//unknown:target", PID: 4242}},
		{"overlap", request{Command: "begin", Kind: "test", Label: "//.github/scripts:gh_read_test", PID: 4243}},
		{"producer-runtime-overlap", request{Command: "begin", Kind: "action", Label: "//packages/envoy:smoke_image_archive", PID: 4243}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newStandIn(t, "amd64")
			c := h.controller(t, "//.github/scripts:gh_read_test")
			must(t, c.arm(t.Context()))
			if test.name != "unknown" { must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242})) }
			if c.handle(t.Context(), test.second) == nil { t.Fatal("invalid attach accepted") }
			if c.state.Armed || h.ownRules() || h.sliceActive { t.Fatal("invalid attach did not restore") }
		})
	}
	h := newStandIn(t, "amd64")
	c := h.controller(t, "//packages/envoy:smoke_image")
	must(t, c.arm(t.Context()))
	must(t, c.handle(t.Context(), request{Command: "begin", Kind: "action", Label: "//packages/envoy:smoke_image_archive", PID: 4242}))
	if c.ownerExited(t.Context(), 4242) == nil { t.Fatal("missing action end accepted") }
	if c.state.Armed || h.ownRules() { t.Fatal("missing end did not restore") }
}

func TestProducerGraphAndLiveActionRestoration(t *testing.T) {
	h := newStandIn(t, "amd64")
	c := h.controller(t, "//packages/envoy/infra/host:host_test")
	must(t, c.arm(t.Context()))
	for _, label := range c.config.Producers {
		must(t, c.handle(t.Context(), request{Command: "begin", Kind: "action", Label: label, PID: 4242}))
		if h.hasForwardRules() { t.Fatal("build changed forwarding") }
		must(t, c.handle(t.Context(), request{Command: "end", Label: label, PID: 4242}))
		if h.cgroup(4242) != "/system.slice/test.service" { t.Fatal("live action was not returned to its original cgroup") }
		if slices.Contains(h.killed, 4242) { t.Fatal("ending action was killed") }
	}
	must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}))
	must(t, c.ownerExited(t.Context(), 4242))
	must(t, c.disarm(t.Context()))
}

func TestTestCannotPrecedeProducers(t *testing.T) {
	h := newStandIn(t, "amd64")
	c := h.controller(t, "//packages/envoy:smoke_image")
	must(t, c.arm(t.Context()))
	if c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}) == nil { t.Fatal("test began before its producer") }
	if c.state.Armed { t.Fatal("ordering refusal left session armed") }
}

func TestResolverRejectPrecedesLocalAccept(t *testing.T) {
	h := newStandIn(t, "amd64")
	c := h.controller(t, "//.github/scripts:gh_read_test")
	must(t, c.arm(t.Context()))
	must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}))
	for _, protocol := range []string{"udp", "tcp"} {
		if h.packet("iptables", c.state.Active.Leaf, "127.0.0.53", protocol, "53") != "REJECT" { t.Fatalf("%s resolver traffic escaped through loopback", protocol) }
	}
	if h.packet("iptables", c.state.Active.Leaf, "127.82.3.4", "tcp", "4222") != "RETURN" { t.Fatal("local fixture blocked") }
	if h.packet("iptables", c.state.Active.Leaf, "198.51.100.24", "tcp", "443") != "REJECT" { t.Fatal("target outside OUTPUT escaped") }
	must(t, c.ownerExited(t.Context(), 4242))
	if h.ownRules() { t.Fatal("resolver rule survived restore") }
	must(t, c.disarm(t.Context()))
}

func TestFixtureAcquisitionIsSingleUseAndDaemonOnly(t *testing.T) {
	h := newStandIn(t, "amd64")
	c := h.controller(t, fixtureLabel)
	must(t, c.arm(t.Context()))
	must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}))
	open := request{Command: "acquire-open", Label: fixtureLabel, Reference: c.config.Fixture, PID: 4242}
	must(t, c.handle(t.Context(), open))
	if h.packet("iptables", c.state.Active.Leaf, "198.51.100.24", "tcp", "443") != "REJECT" { t.Fatal("acquisition opened target OUTPUT") }
	if h.packet("iptables", "/system.slice/docker.service", "198.51.100.24", "tcp", "443") != "RETURN" { t.Fatal("registry daemon connection blocked") }
	if h.packet("iptables", "/system.slice/docker.service", "203.0.113.8", "tcp", "443") != "REJECT" { t.Fatal("acquisition opened another destination") }
	must(t, c.handle(t.Context(), request{Command: "acquire-close", PID: 4242, Reference: c.config.Fixture, PullStatus: 37}))
	if h.packet("iptables", "/system.slice/docker.service", "198.51.100.24", "tcp", "443") != "REJECT" { t.Fatal("failed pull left daemon open") }
	if c.handle(t.Context(), open) == nil { t.Fatal("second acquisition accepted") }
	if c.state.Armed || h.ownRules() { t.Fatal("second acquisition did not fail closed") }
}

func TestFixtureAcquisitionRejectsOtherLabelAndReference(t *testing.T) {
	for _, tc := range []struct { label, ref string }{{"//.github/scripts:gh_read_test", "pin"}, {fixtureLabel, "ghcr.io/example/wrong@sha256:" + strings.Repeat("1", 64)}} {
		h := newStandIn(t, "amd64")
		c := h.controller(t, tc.label)
		must(t, c.arm(t.Context()))
		must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}))
		if c.handle(t.Context(), request{Command: "acquire-open", Label: tc.label, Reference: tc.ref, PID: 4242}) == nil { t.Fatal("unregistered acquisition accepted") }
		if c.state.Armed || h.ownRules() { t.Fatal("acquisition refusal did not restore") }
	}
}

func TestFixtureBoundaryAndCaseEvents(t *testing.T) {
	for _, reason := range []string{"missing", "case", "container"} {
		t.Run(reason, func(t *testing.T) {
			h := newStandIn(t, "amd64")
			c := h.controller(t, fixtureLabel)
			must(t, c.arm(t.Context()))
			must(t, c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: fixtureLabel, PID: 4242}))
			if reason == "missing" {
				if c.ownerExited(t.Context(), 4242) == nil { t.Fatal("missing acquisition accepted") }
			} else {
				must(t, c.handle(t.Context(), request{Command: "acquire-open", Label: fixtureLabel, Reference: c.config.Fixture, PID: 4242}))
				var err error
				if reason == "case" { err = c.caseEvent(t.Context(), "=== RUN   TestOtherCase") } else { err = c.dockerEvent(t.Context(), dockerEvent{Type: "container", Action: "start", ID: "owned-container"}) }
				if err == nil { t.Fatal("event inside acquisition accepted") }
			}
			if c.state.Armed || h.ownRules() { t.Fatal("fixture boundary failure leaked resources") }
		})
	}
}

func TestCapabilitiesRefuseByName(t *testing.T) {
	for _, capability := range []string{"sudo -n", "cgroup v2", "systemd", "iptables cgroup --path", "ip6tables cgroup --path", "Docker iptables variant", "rootless Docker", "remote Docker", "Docker nftables firewall", "dockerd system.slice", "container job", "macvlan/ipvlan", "container cgroup-parent"} {
		t.Run(capability, func(t *testing.T) {
			h := newStandIn(t, "amd64")
			h.refuse = capability
			c := h.controller(t, "//.github/scripts:gh_read_test")
			err := c.arm(t.Context())
			if err == nil || !strings.Contains(err.Error(), capability) { t.Fatalf("refusal = %v, want %s", err, capability) }
			if h.ownRules() || h.sliceActive || c.state.Armed { t.Fatal("capability refusal leaked resources") }
		})
	}
}

func TestReadbackFailureRestoresOwnRulesOnly(t *testing.T) {
	h := newStandIn(t, "arm64")
	c := h.controller(t, "//.github/scripts:gh_read_test")
	must(t, c.arm(t.Context()))
	h.fail = "readback"
	if c.handle(t.Context(), request{Command: "begin", Kind: "test", Label: c.config.Label, PID: 4242}) == nil { t.Fatal("failed rule readback accepted") }
	if h.ownRules() || h.sliceActive { t.Fatal("readback failure leaked resources") }
	if !slices.Contains(h.chains["iptables"]["DOCKER-USER"], "-j RETURN") { t.Fatal("restoration removed Docker's rule") }
}

func TestNativeParsers(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			resolvers, err := resolverAddresses(capture(t, "resolv-conf", arch), capture(t, "resolvectl-status", arch))
			must(t, err)
			if !slices.Contains(resolvers, "127.0.0.53") || !slices.Contains(resolvers, "168.63.129.16") { t.Fatalf("resolver set = %v", resolvers) }
			if path, err := controlGroup(capture(t, "slice-show", arch)); err != nil || path != "/legion.slice/legion-netaudit.slice" { t.Fatalf("slice = %q, %v", path, err) }
			for _, family := range []string{"iptables", "ip6tables"} {
				got, err := parseRules(capture(t, family+"-chain-rules", arch))
				must(t, err)
				if len(got) != 2 || !slices.Contains(got[1], "legion.slice/legion-netaudit.slice") { t.Fatalf("quoted cgroup path parsed as %v", got) }
			}
			ips, err := addressLines(capture(t, "ghcr-ipv6", arch))
			must(t, err)
			if slices.ContainsFunc(ips, func(s string) bool { return strings.Contains(s, ":") }) { t.Fatalf("mapped IPv4 claimed as IPv6: %v", ips) }
		})
	}
}

func TestShellCheckPinComesFromPreparedSource(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "tools/quality/internal/tools/shellcheck.go")
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	pin := "ghcr.io/example/fixture@sha256:" + strings.Repeat("a", 64)
	must(t, os.WriteFile(path, []byte("package tools\nconst ShellCheckImage = "+fmt.Sprintf("%q", pin)+"\n"), 0o644))
	got, err := fixtureReference(root)
	if err != nil || got != pin { t.Fatalf("source pin = %q, %v", got, err) }
	must(t, os.WriteFile(path, []byte("package tools\nvar ShellCheckImage = \"mutable\"\n"), 0o644))
	if _, err := fixtureReference(root); err == nil { t.Fatal("mutable pin accepted") }
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil { t.Fatal(err) }
}
