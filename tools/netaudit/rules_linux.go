package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	outChain = "LEGION-NETAUDIT-OUT"
	fwdChain = "LEGION-NETAUDIT-FWD"
	checkChain = "LEGION-NETAUDIT-CHECK"
)

// registryHosts are the hosts a ghcr.io pull connects to: the registry answers manifests and
// redirects blob reads to its package CDN.
var registryHosts = []string{"ghcr.io", "pkg-containers.githubusercontent.com"}

func familyOf(addr string) string {
	if netip.MustParseAddr(addr).Is4() { return "iptables" }
	return "ip6tables"
}

func reject(family string) []string {
	if family == "iptables" { return []string{"-j", "REJECT", "--reject-with", "icmp-port-unreachable"} }
	return []string{"-j", "REJECT", "--reject-with", "icmp6-port-unreachable"}
}

func host(addr string) string {
	if netip.MustParseAddr(addr).Is4() { return addr + "/32" }
	return addr + "/128"
}

func (c *controller) chainRules(family, mode string, acquiring bool) map[string][][]string {
	s := c.state.Snapshot
	slice := strings.TrimPrefix(s.Slice, "/")
	cgroup := func(path string) []string { return []string{"-m", "cgroup", "--path", strings.TrimPrefix(path, "/")} }
	out := [][]string{}
	if mode == "build" {
		out = append(out, append(cgroup(slice), reject(family)...))
		return map[string][][]string{outChain: out}
	}
	for _, resolver := range s.Resolvers {
		if familyOf(resolver) != family { continue }
		for _, protocol := range []string{"udp", "tcp"} {
			rule := []string{"-d", host(resolver), "-p", protocol, "-m", protocol, "--dport", "53"}
			out = append(out, append(append(rule, cgroup(slice)...), reject(family)...))
		}
	}
	for _, iface := range []string{"lo", "docker0", "br+"} { out = append(out, []string{"-o", iface, "-j", "RETURN"}) }
	if acquiring {
		for _, daemon := range []string{s.Daemon, s.Containerd} {
			for _, addr := range s.Registry {
				if familyOf(addr) != family { continue }
				rule := []string{"-d", host(addr), "-p", "tcp", "-m", "tcp", "--dport", "443"}
				out = append(out, append(append(rule, cgroup(daemon)...), "-j", "RETURN"))
			}
		}
	}
	out = append(out, append(cgroup(slice), reject(family)...))
	for _, ambient := range s.Ambient { out = append(out, append(cgroup(ambient), "-j", "RETURN")) }
	out = append(out, append(cgroup("/system.slice"), reject(family)...))
	fwd := [][]string{{"-o", "docker0", "-j", "RETURN"}, {"-o", "br+", "-j", "RETURN"}, reject(family)}
	return map[string][][]string{outChain: out, fwdChain: fwd}
}

func normalizeRule(words []string) (string, error) {
	fields := map[string]string{}
	for i := 0; i < len(words); i++ {
		word := words[i]
		next := func() (string, error) {
			if i+1 >= len(words) { return "", fmt.Errorf("rule option %s has no value", word) }
			i++
			return words[i], nil
		}
		switch word {
		case "-m":
			value, err := next()
			if err != nil { return "", err }
			if value != "cgroup" && value != "tcp" && value != "udp" { return "", fmt.Errorf("unexpected match %s", value) }
		case "-d", "-p", "--dport", "-o", "--path", "-j", "--reject-with":
			value, err := next()
			if err != nil { return "", err }
			if word == "-d" {
				prefix, err := netip.ParsePrefix(value)
				if err != nil { addr, aerr := netip.ParseAddr(value); if aerr != nil { return "", err }; prefix = netip.PrefixFrom(addr, addr.BitLen()) }
				value = prefix.Masked().String()
			}
			if word == "--path" { value = "/" + strings.Trim(value, "/") }
			if _, exists := fields[word]; exists { return "", fmt.Errorf("duplicate rule option %s", word) }
			fields[word] = value
		default:
			return "", fmt.Errorf("unexpected rule word %q", word)
		}
	}
	data, err := json.Marshal(fields)
	return string(data), err
}

func normalizedChain(data []byte, chain string) ([]string, error) {
	rules, err := parseRules(data)
	if err != nil { return nil, err }
	var result []string
	for _, words := range rules {
		if len(words) >= 2 && (words[0] == "-N" || words[0] == "-P") && words[1] == chain { continue }
		if len(words) < 2 || words[0] != "-A" || words[1] != chain { return nil, fmt.Errorf("unexpected readback line %q", strings.Join(words, " ")) }
		rule, err := normalizeRule(words[2:])
		if err != nil { return nil, err }
		result = append(result, rule)
	}
	return result, nil
}

func (c *controller) iptables(ctx context.Context, family string, args ...string) error {
	_, err := c.machine.command(ctx, true, family, args...)
	return err
}

func (c *controller) restrict(ctx context.Context) error {
	w := c.state.Active
	for _, family := range []string{"iptables", "ip6tables"} {
		chains := c.chainRules(family, w.Mode, false)
		for _, chain := range []string{outChain, fwdChain} {
			rules, ok := chains[chain]
			if !ok { continue }
			if err := c.iptables(ctx, family, "-N", chain); err != nil { return err }
			for _, rule := range rules { if err := c.iptables(ctx, family, append([]string{"-A", chain}, rule...)...); err != nil { return err } }
		}
		if err := c.iptables(ctx, family, "-I", "OUTPUT", "1", "-j", outChain); err != nil { return err }
		if _, ok := chains[fwdChain]; ok { if err := c.iptables(ctx, family, "-I", "DOCKER-USER", "1", "-j", fwdChain); err != nil { return err } }
	}
	c.state.Phase = "restricted"
	if err := c.persist(); err != nil { return err }
	if err := c.readback(ctx); err != nil { return err }
	if err := c.probe(ctx, "during"); err != nil { return err }
	return c.log("restricted", w.Mode)
}

func (c *controller) readback(ctx context.Context) error {
	w := c.state.Active
	if w == nil { return errors.New("no active window to read back") }
	for _, family := range []string{"iptables", "ip6tables"} {
		chains := c.chainRules(family, w.Mode, c.state.Phase == "acquiring")
		for chain, rules := range chains {
			data, err := c.machine.command(ctx, true, family, "-S", chain)
			if err != nil { return err }
			got, err := normalizedChain(data, chain)
			if err != nil { return err }
			var want []string
			for _, rule := range rules { normalized, err := normalizeRule(rule); if err != nil { return err }; want = append(want, normalized) }
			if !slices.Equal(got, want) { return fmt.Errorf("%s %s readback differs from installed order", family, chain) }
		}
		baseline := c.state.Snapshot.Baseline[family]
		for _, parent := range []struct{ name, chain string }{{"OUTPUT", outChain}, {"DOCKER-USER", fwdChain}} {
			data, err := c.machine.command(ctx, true, family, "-S", parent.name)
			if err != nil { return err }
			expected := baseline[parent.name]
			if _, ok := chains[parent.chain]; ok { expected = insertJump(expected, parent.name, parent.chain) }
			if string(data) != expected { return fmt.Errorf("%s %s readback differs from baseline plus own jump", family, parent.name) }
		}
		data, err := c.machine.command(ctx, true, family, "-S", "FORWARD")
		if err != nil { return err }
		if string(data) != baseline["FORWARD"] { return fmt.Errorf("%s FORWARD changed", family) }
	}
	return nil
}

func insertJump(baseline, parent, chain string) string {
	lines := strings.SplitAfter(baseline, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "-A "+parent+" ") || line == "" {
			return strings.Join(slices.Insert(lines, i, "-A "+parent+" -j "+chain+"\n"), "")
		}
	}
	return baseline + "-A " + parent + " -j " + chain + "\n"
}

func (c *controller) restoreRules(ctx context.Context) error {
	var problems []error
	for _, family := range []string{"iptables", "ip6tables"} {
		for _, jump := range []struct{ parent, chain string }{{"OUTPUT", outChain}, {"DOCKER-USER", fwdChain}} {
			for range 8 {
				result, err := c.machine.run(ctx, []string{"sudo", "-n", family, "-C", jump.parent, "-j", jump.chain})
				if err != nil { problems = append(problems, err); break }
				if result.Status != 0 { break }
				problems = append(problems, c.iptables(ctx, family, "-D", jump.parent, "-j", jump.chain))
			}
		}
		for _, chain := range []string{outChain, fwdChain, checkChain} {
			result, err := c.machine.run(ctx, []string{"sudo", "-n", family, "-S", chain})
			if err != nil { problems = append(problems, err); continue }
			if result.Status != 0 { continue }
			problems = append(problems, c.iptables(ctx, family, "-F", chain), c.iptables(ctx, family, "-X", chain))
		}
	}
	if c.state.Snapshot.Baseline != nil { problems = append(problems, c.checkBaseline(ctx, "OUTPUT", "DOCKER-USER", "FORWARD")) }
	return errors.Join(problems...)
}

func (c *controller) acquireOpen(ctx context.Context, r request) error {
	w := c.state.Active
	if w == nil || c.state.Phase != "running" || w.Kind != "test" { return errors.New("acquire-open requires a running test window") }
	if w.Mode != "runtime+fixture" || w.Label != fixtureLabel || r.Label != fixtureLabel { return fmt.Errorf("label %s has no fixture acquisition", r.Label) }
	if r.Reference != c.config.Fixture { return fmt.Errorf("reference %s is not the registered fixture", r.Reference) }
	if c.state.Latch { return errors.New("fixture acquisition latch already consumed") }
	if actual, err := c.machine.membership(r.PID); err != nil || actual != w.Leaf { return errors.New("acquire-open caller is not in the attached test leaf") }
	c.state.Latch = true
	events, err := c.drainCases()
	if err != nil { return err }
	done, cancel, err := c.machine.watch(r.PID)
	if err != nil { return err }
	c.acquireDone, c.acquireCancel = done, cancel
	c.state.Opener = r.PID
	c.openAt = time.Now().UTC()
	c.state.Phase = "acquiring"
	family := map[string]bool{}
	for _, addr := range c.state.Snapshot.Registry { family[familyOf(addr)] = true }
	for name := range family {
		rules := c.chainRules(name, w.Mode, true)[outChain]
		restricted := c.chainRules(name, w.Mode, false)[outChain]
		for i, rule := range rules {
			if i < len(restricted) && slices.Equal(rule, restricted[i]) { continue }
			if err := c.iptables(ctx, name, append([]string{"-I", outChain, strconv.Itoa(i + 1)}, rule...)...); err != nil { return err }
		}
	}
	if err := c.persist(); err != nil { return err }
	if err := c.readback(ctx); err != nil { return err }
	return c.log("acquire-open", map[string]any{"reference": r.Reference, "pid": r.PID, "at": c.openAt, "active_case": c.activeCase, "case_events_before": events, "registry": c.state.Snapshot.Registry})
}

func (c *controller) acquireClose(ctx context.Context, r request) error {
	if c.state.Phase != "acquiring" || r.PID != c.state.Opener { return errors.New("acquire-close does not match the open acquisition") }
	if r.Reference != c.config.Fixture { return errors.New("acquire-close reference differs") }
	return c.closeAcquisition(ctx, r.PullStatus, "")
}

func (c *controller) closeAcquisition(ctx context.Context, status int, reason string) error {
	w := c.state.Active
	for _, family := range []string{"iptables", "ip6tables"} {
		rules := c.chainRules(family, w.Mode, true)[outChain]
		restricted := c.chainRules(family, w.Mode, false)[outChain]
		for _, rule := range rules {
			if slices.ContainsFunc(restricted, func(r []string) bool { return slices.Equal(r, rule) }) { continue }
			if err := c.iptables(ctx, family, append([]string{"-D", outChain}, rule...)...); err != nil { return err }
		}
	}
	if c.acquireCancel != nil { c.acquireCancel(); c.acquireCancel, c.acquireDone = nil, nil }
	c.state.Phase = "running"
	c.state.AcquisitionClosed = true
	if err := c.readback(ctx); err != nil { return err }
	closeAt := time.Now().UTC()
	events, err := c.drainCases()
	if err != nil { return err }
	containers, err := c.containerStarts(ctx, c.openAt, closeAt)
	if err != nil { return err }
	identity := "absent"
	if data, err := c.docker(ctx, "image", "inspect", "--format", "{{.Id}} {{json .RepoDigests}}", c.config.Fixture); err == nil { identity = strings.TrimSpace(string(data)) }
	if reason != "" { c.remember(fmt.Errorf("acquisition closed because %s", reason)) }
	if len(events) > 0 { c.remember(fmt.Errorf("case events inside fixture acquisition: %q", events)) }
	if len(containers) > 0 { c.remember(fmt.Errorf("containers started inside fixture acquisition: %q", containers)) }
	return c.log("acquire-close", map[string]any{"pull_status": status, "opened": c.openAt, "closed": closeAt, "case_events": events, "container_starts": containers, "identity": identity, "membership": c.leafMembers()})
}

func (c *controller) containerStarts(ctx context.Context, from, to time.Time) ([]string, error) {
	since := strconv.FormatFloat(float64(from.UnixNano())/1e9, 'f', 9, 64)
	until := strconv.FormatFloat(float64(to.UnixNano())/1e9+0.001, 'f', 9, 64)
	data, err := c.docker(ctx, "events", "--since", since, "--until", until, "--filter", "type=container", "--format", "{{json .}}")
	if err != nil { return nil, err }
	var started []string
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		var event struct { Action string; Actor struct { ID string } }
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil { return nil, err }
		if event.Action == "create" || event.Action == "start" { started = append(started, event.Actor.ID) }
	}
	return started, scanner.Err()
}

func (c *controller) drainCases() ([]string, error) {
	w := c.state.Active
	if w == nil || c.logFile == nil { return nil, errors.New("capability fixture stdout regular readable log: no test log") }
	if _, err := c.logFile.Seek(w.LogOffset, io.SeekStart); err != nil { return nil, err }
	data, err := io.ReadAll(c.logFile)
	if err != nil { return nil, err }
	w.LogOffset += int64(len(data))
	text := w.LogPartial + string(data)
	lines := strings.Split(text, "\n")
	w.LogPartial = lines[len(lines)-1]
	var events []string
	for _, line := range lines[:len(lines)-1] {
		trimmed := strings.TrimSpace(line)
		for _, prefix := range []string{"=== RUN", "=== PAUSE", "=== CONT", "=== NAME", "--- PASS", "--- FAIL", "--- SKIP"} {
			if !strings.HasPrefix(trimmed, prefix) { continue }
			events = append(events, trimmed)
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 && (prefix == "=== RUN" || prefix == "=== CONT" || prefix == "=== NAME") { c.activeCase = fields[2] }
		}
	}
	return events, nil
}
