package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
)

func (c *controller) check(ctx context.Context) error {
	m := c.machine
	refuse := func(name string, err error) error { return fmt.Errorf("capability %s: %w", name, err) }
	if _, err := m.command(ctx, true, "true"); err != nil { return refuse("sudo -n", err) }
	if m.exists(stateDirectory + "/armed") { return refuse("already armed", errors.New("an audit session is armed")) }
	data, err := m.command(ctx, false, "stat", "-f", "-c", "%T", "/sys/fs/cgroup")
	if err != nil || strings.TrimSpace(string(data)) != "cgroup2fs" { return refuse("cgroup v2", errors.New("/sys/fs/cgroup is not cgroup2fs")) }
	if _, err := m.command(ctx, false, "systemd-run", "--version"); err != nil { return refuse("systemd", err) }
	data, err = m.read("/proc/1/cgroup")
	if err != nil { return refuse("container job", err) }
	if group, err := procGroup(data); err != nil || group != "/init.scope" { return refuse("container job", errors.New("PID 1 is not the host's systemd init.scope")) }
	if _, cancel, err := m.watch(c.config.Owner); err != nil { return refuse("pidfd", err) } else { cancel() }
	if err := c.checkDocker(ctx); err != nil { return err }
	for _, family := range []string{"iptables", "ip6tables"} {
		data, err := m.command(ctx, true, family, "-S", "DOCKER-USER")
		if err != nil || !strings.Contains(string(data), "-N DOCKER-USER") { return refuse("Docker iptables variant", fmt.Errorf("%s has no Docker DOCKER-USER chain", family)) }
	}
	for _, unit := range []string{sliceUnit, holderUnit} {
		data, err := m.command(ctx, false, "systemctl", "show", unit, "-p", "ActiveState")
		if err != nil { return refuse("systemd", err) }
		if strings.TrimSpace(string(data)) == "ActiveState=active" { return refuse("already armed", fmt.Errorf("%s is active", unit)) }
	}
	return nil
}

func (c *controller) docker(ctx context.Context, args ...string) ([]byte, error) {
	return c.machine.command(ctx, true, c.config.Docker, args...)
}

func (c *controller) checkDocker(ctx context.Context) error {
	data, err := c.docker(ctx, "info", "--format", "{{json .}}")
	if err != nil { return fmt.Errorf("capability Docker info: %w", err) }
	var info struct {
		SecurityOptions []string
		CgroupDriver, CgroupVersion string
		FirewallBackend struct{ Driver string }
		ClientInfo struct{ Context string }
	}
	if err := json.Unmarshal(data, &info); err != nil { return fmt.Errorf("capability Docker info: %w", err) }
	for _, option := range info.SecurityOptions { if strings.Contains(option, "rootless") { return errors.New("capability rootless Docker: rootful Docker required") } }
	if info.ClientInfo.Context != "default" { return errors.New("capability remote Docker: the default local context is required") }
	if info.CgroupVersion != "2" || info.CgroupDriver != "systemd" { return errors.New("capability cgroup v2: Docker must use the systemd cgroup v2 driver") }
	if strings.Contains(info.FirewallBackend.Driver, "nftables") { return errors.New("capability Docker nftables firewall: iptables backend required") }
	if data, err := c.machine.read("/etc/docker/daemon.json"); err == nil {
		var daemon map[string]json.RawMessage
		if err := json.Unmarshal(data, &daemon); err != nil { return fmt.Errorf("capability Docker configuration: %w", err) }
		if strings.Contains(string(daemon["firewall-backend"]), "nftables") { return errors.New("capability Docker nftables firewall: iptables backend required") }
		if string(daemon["iptables"]) == "false" || string(daemon["ip6tables"]) == "false" { return errors.New("capability Docker iptables variant: Docker does not write iptables rules") }
	} else if !errors.Is(err, os.ErrNotExist) { return err }
	for _, service := range []struct{ unit, name string }{{"docker", "dockerd system.slice"}, {"containerd", "containerd system.slice"}} {
		data, err := c.machine.command(ctx, false, "systemctl", "show", service.unit, "-p", "ControlGroup")
		if err != nil { return fmt.Errorf("capability %s: %w", service.name, err) }
		group, err := controlGroup(data)
		if err != nil || !strings.HasPrefix(group, "/system.slice/") || !strings.HasSuffix(group, ".service") || strings.Count(group, "/") != 2 { return fmt.Errorf("capability %s: daemon must run in system.slice/*.service", service.name) }
		if service.unit == "docker" { c.state.Snapshot.Daemon = group } else { c.state.Snapshot.Containerd = group }
	}
	return c.checkDockerObjects(ctx)
}

func (c *controller) checkDockerObjects(ctx context.Context) error {
	data, err := c.docker(ctx, "network", "ls", "--format", "{{json .}}")
	if err != nil { return err }
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" { continue }
		var network struct{ Driver, Name string }
		if err := json.Unmarshal([]byte(line), &network); err != nil { return err }
		if network.Driver == "macvlan" || network.Driver == "ipvlan" { return fmt.Errorf("capability macvlan/ipvlan: network %s bypasses the audited bridge", network.Name) }
	}
	data, err = c.docker(ctx, "ps", "-aq", "--no-trunc")
	if err != nil { return err }
	for _, id := range strings.Fields(string(data)) {
		data, err := c.docker(ctx, "inspect", "--format", "{{.HostConfig.CgroupParent}}", id)
		if err != nil { return err }
		parent := "/" + strings.Trim(strings.TrimSpace(string(data)), "/")
		if parent != "/" && parent != "/system.slice" && !strings.HasPrefix(parent, "/system.slice/") { return fmt.Errorf("capability container cgroup-parent: container %s escapes system.slice", id) }
	}
	return nil
}

func (c *controller) resolve(ctx context.Context, name string) ([]string, error) {
	var result []string
	for _, family := range []string{"ahostsv4", "ahostsv6"} {
		data, err := c.machine.command(ctx, false, "getent", family, name)
		if err != nil { return nil, fmt.Errorf("resolve %s %s: %w", family, name, err) }
		addresses, err := addressLines(data)
		if err != nil { return nil, err }
		for _, text := range addresses {
			addr := netip.MustParseAddr(text)
			if !addr.IsGlobalUnicast() || addr.IsPrivate() { return nil, fmt.Errorf("outside address %s of %s is not public", text, name) }
			result = append(result, text)
		}
	}
	slices.Sort(result)
	return slices.Compact(result), nil
}

func (c *controller) prepare(ctx context.Context) error {
	m := c.machine
	s := &c.state.Snapshot
	s.Baseline = make(map[string]map[string]string)
	s.Inodes = make(map[string]uint64)
	for _, family := range []string{"iptables", "ip6tables"} {
		data, err := m.command(ctx, true, family+"-save")
		if err != nil { return err }
		if err := m.write(stateDirectory+"/"+family+".baseline", data, 0o644); err != nil { return err }
		s.Baseline[family] = make(map[string]string)
		for _, chain := range []string{"OUTPUT", "DOCKER-USER", "FORWARD"} {
			data, err := m.command(ctx, true, family, "-S", chain)
			if err != nil { return err }
			s.Baseline[family][chain] = string(data)
		}
	}
	conf, err := m.read("/etc/resolv.conf")
	if err != nil { return err }
	status, err := m.command(ctx, false, "resolvectl", "status")
	if err != nil { return fmt.Errorf("capability resolvectl: %w", err) }
	if s.Resolvers, err = resolverAddresses(conf, status); err != nil { return err }
	if s.Destinations, err = c.resolve(ctx, c.config.Destination); err != nil { return err }
	v4 := slices.ContainsFunc(s.Destinations, func(a string) bool { return familyOf(a) == "iptables" })
	v6 := slices.ContainsFunc(s.Destinations, func(a string) bool { return familyOf(a) == "ip6tables" })
	if !v4 || !v6 {
		_ = c.log("coverage-unavailable", map[string]any{"host": c.config.Destination, "ipv4": v4, "ipv6": v6, "addresses": s.Destinations})
		return fmt.Errorf("capability outside IPv4/IPv6 reachability: %s resolves ipv4=%t ipv6=%t; choose a dual-stack --destination", c.config.Destination, v4, v6)
	}
	if c.config.Label == fixtureLabel {
		for _, name := range registryHosts {
			addresses, err := c.resolve(ctx, name)
			if err != nil { return err }
			s.Registry = append(s.Registry, addresses...)
		}
	}
	if _, err := m.command(ctx, true, "systemd-run", "--unit="+holderUnit, "--slice="+sliceUnit, "-p", "Delegate=yes", "--collect", "sleep", "infinity"); err != nil { return fmt.Errorf("capability systemd delegation: %w", err) }
	data, err := m.command(ctx, false, "systemctl", "show", sliceUnit, "-p", "ControlGroup")
	if err != nil { return err }
	if s.Slice, err = controlGroup(data); err != nil { return err }
	if s.Slice != "/legion.slice/legion-netaudit.slice" { return fmt.Errorf("unexpected audit slice %s", s.Slice) }
	data, err = m.command(ctx, false, "systemctl", "show", holderUnit, "-p", "ControlGroup", "-p", "MainPID", "-p", "Delegate", "-p", "Slice")
	if err != nil || !strings.Contains(string(data), "Delegate=yes") { return errors.New("capability systemd delegation: holder is not delegated") }
	holder, err := controlGroup(data)
	if err != nil || holder != s.Slice+"/"+holderUnit { return fmt.Errorf("holder outside the audit slice: %s", holder) }
	s.Holder = holder
	for _, group := range []string{s.Slice, s.Holder, s.Daemon, s.Containerd} {
		inode, err := m.inode("/sys/fs/cgroup" + group)
		if err != nil { return err }
		s.Inodes[group] = inode
	}
	if s.Ambient, err = m.ambientGroups(s.Daemon, s.Containerd); err != nil { return err }
	for _, group := range s.Ambient {
		inode, err := m.inode("/sys/fs/cgroup" + group)
		if err != nil { return err }
		s.Inodes[group] = inode
	}
	for _, family := range []string{"iptables", "ip6tables"} {
		if err := c.iptables(ctx, family, "-N", checkChain); err != nil { return fmt.Errorf("capability %s cgroup --path: %w", family, err) }
		appendErr := c.iptables(ctx, family, "-A", checkChain, "-m", "cgroup", "--path", strings.TrimPrefix(s.Slice, "/"), "-j", "RETURN")
		readback, readErr := m.command(ctx, true, family, "-S", checkChain)
		flushErr := c.iptables(context.WithoutCancel(ctx), family, "-F", checkChain)
		deleteErr := c.iptables(context.WithoutCancel(ctx), family, "-X", checkChain)
		got, parseErr := normalizedChain(readback, checkChain)
		want, _ := normalizeRule([]string{"-m", "cgroup", "--path", s.Slice, "-j", "RETURN"})
		if err := errors.Join(appendErr, readErr, flushErr, deleteErr, parseErr); err != nil || !slices.Equal(got, []string{want}) {
			return fmt.Errorf("capability %s cgroup --path: append/readback failed: %v", family, err)
		}
	}
	return c.log("prepared-host", s)
}

func (c *controller) verifyInodes() error {
	for group, expected := range c.state.Snapshot.Inodes {
		got, err := c.machine.inode("/sys/fs/cgroup" + group)
		if errors.Is(err, os.ErrNotExist) && slices.Contains(c.state.Snapshot.Ambient, group) { continue }
		if err != nil || got != expected { return fmt.Errorf("cgroup inode changed: %s: %d -> %d: %v", group, expected, got, err) }
	}
	return nil
}

func (c *controller) checkBaseline(ctx context.Context, chains ...string) error {
	for family, baseline := range c.state.Snapshot.Baseline {
		for _, chain := range chains {
			data, err := c.machine.command(ctx, true, family, "-S", chain)
			if err != nil { return err }
			if string(data) != baseline[chain] { return fmt.Errorf("%s %s differs from baseline", family, chain) }
		}
	}
	return nil
}

func (c *controller) openLog(pid int) error {
	path := c.machine.path(fmt.Sprintf("/proc/%d/fd/1", pid))
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil { return fmt.Errorf("capability fixture stdout regular readable log: %w", err) }
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return errors.New("capability fixture stdout regular readable log: fd 1 is not a regular file")
	}
	c.logFile = file
	c.state.Active.LogPath, c.state.Active.LogOffset = path, info.Size()
	return nil
}
