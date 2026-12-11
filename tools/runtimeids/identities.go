package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

var corePrograms = []string{
	"awk", "basename", "cat", "cut", "date", "dd", "diff", "env", "getconf",
	"head", "iconv", "id", "kill", "ls", "mkfifo", "od", "base64", "paste",
	"pkill", "printenv", "ps", "realpath", "setsid", "sleep", "stat", "tail",
	"tee", "timeout", "touch", "tr", "true", "uniq", "wc",
}

// No eager probing: resolving Docker, running zsh or reading an installation is
// a consequence only of requesting the identity that owns that input.
func (m *measurement) measure(ctx context.Context, name string) (any, error) {
	switch name {
	case "USER":
		groups, err := os.Getgroups()
		if err != nil {
			return nil, err
		}
		return userRecord(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid(), groups), nil
	case "DOCKER_SERVER":
		docker, err := m.resolve(ctx, "docker")
		if err != nil {
			return nil, err
		}
		if docker == "" {
			return nil, fmt.Errorf("Docker is required to measure its server")
		}
		version, err := m.run(ctx, docker, "version", "--format", "{{json .}}")
		if err != nil {
			return nil, err
		}
		info, err := m.run(ctx, docker, "info", "--format", "{{json .}}")
		if err != nil {
			return nil, err
		}
		return dockerRecord(version, info)
	case "COREUTILS":
		programs := make(map[string]any, len(corePrograms))
		for _, name := range corePrograms {
			value, err := m.optionalProgram(ctx, name)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			programs[name] = value
		}
		return programs, nil
	case "CODEX":
		return m.optionalProgram(ctx, m.getenv("LEGION_TEST_CODEX"))
	case "TMUX":
		return m.optionalProgram(ctx, "tmux")
	case "ZSH":
		return m.zsh(ctx)
	case "CLAUDE_CODE":
		return m.claude(ctx)
	default:
		return nil, fmt.Errorf("unknown identity %q", name)
	}
}

func userRecord(uid, euid, gid, egid int, supplementary []int) map[string]any {
	groups := slices.Clone(supplementary)
	slices.Sort(groups)
	values := make([]any, len(groups))
	for i, group := range groups {
		values[i] = group
	}
	return map[string]any{"uid": uid, "euid": euid, "gid": gid, "egid": egid, "groups": values}
}

func (m *measurement) optionalProgram(ctx context.Context, name string) (any, error) {
	if name == "" {
		return "absent", nil
	}
	path, err := m.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return "absent", nil
	}
	return m.program(ctx, path)
}

func (m *measurement) zsh(ctx context.Context) (any, error) {
	path, err := m.resolve(ctx, "zsh")
	if err != nil {
		return nil, err
	}
	if path == "" {
		return "absent", nil
	}
	output, err := m.run(ctx, path, "--version")
	if err != nil {
		return nil, err
	}
	version, err := zshVersion(string(output))
	if err != nil {
		return nil, err
	}
	program, err := m.program(ctx, path)
	if err != nil {
		return nil, err
	}
	tree, err := m.tree(filepath.Join(m.zshShare, version))
	if err != nil {
		return nil, err
	}
	return map[string]any{"program": program, "version": version, "share": tree}, nil
}

func zshVersion(output string) (string, error) {
	fields := strings.Fields(output)
	if len(fields) < 2 || fields[0] != "zsh" {
		return "", fmt.Errorf("unrecognized zsh --version output")
	}
	version := fields[1]
	if version[0] < '0' || version[0] > '9' || strings.Contains(version, "..") {
		return "", fmt.Errorf("invalid zsh version")
	}
	for _, r := range version {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '.' || r == '-' || r == '_') {
			return "", fmt.Errorf("invalid zsh version")
		}
	}
	return version, nil
}

func (m *measurement) claude(ctx context.Context) (any, error) {
	name := m.getenv("LEGION_TEST_CLAUDE")
	if name == "" {
		return "absent", nil
	}
	if strings.ContainsRune(name, filepath.Separator) {
		if _, err := os.Stat(m.absolute(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	path, err := m.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return "absent", nil
	}
	// The installer selects <installation>/node_modules/.bin/claude.
	// Establish that boundary from the selected path before following its shim.
	bin := filepath.Dir(path)
	modules := filepath.Dir(bin)
	if filepath.Base(path) != "claude" || filepath.Base(bin) != ".bin" || filepath.Base(modules) != "node_modules" {
		return nil, fmt.Errorf("Claude installation boundary requires node_modules/.bin/claude")
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(modules))
	if err != nil {
		return nil, err
	}
	for _, broad := range []string{m.getenv("HOME"), m.getenv("TMPDIR"), os.TempDir()} {
		if broad == "" {
			continue
		}
		boundary, err := filepath.EvalSymlinks(m.absolute(broad))
		if err == nil && within(root, boundary) {
			return nil, fmt.Errorf("Claude installation boundary includes a home or temporary root")
		}
	}
	entry, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if !within(root, entry) {
		return nil, fmt.Errorf("Claude entry leaves its installation tree")
	}
	tree, err := m.tree(root)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(root, entry)
	if err != nil {
		return nil, err
	}
	return map[string]any{"entry": filepath.ToSlash(relative), "tree": tree}, nil
}

func decodeObject(data []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil {
		return nil, fmt.Errorf("expected a JSON object")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after JSON object")
	}
	return value, nil
}

func dockerRecord(versionJSON, infoJSON []byte) (any, error) {
	version, err := decodeObject(versionJSON)
	if err != nil {
		return nil, fmt.Errorf("Docker version: %w", err)
	}
	server, ok := version["Server"].(map[string]any)
	serverVersion, versionOK := server["Version"].(string)
	if !ok || !versionOK || serverVersion == "" {
		return nil, fmt.Errorf("Docker version has no server version object")
	}
	info, err := decodeObject(infoJSON)
	if err != nil {
		return nil, fmt.Errorf("Docker info: %w", err)
	}
	driver, ok := info["Driver"].(string)
	if !ok || driver == "" {
		return nil, fmt.Errorf("Docker info has no storage driver")
	}
	cgroup, ok := info["CgroupDriver"].(string)
	if !ok || cgroup == "" {
		return nil, fmt.Errorf("Docker info has no cgroup driver")
	}
	containerd := false
	if status := info["DriverStatus"]; status != nil {
		rows, ok := status.([]any)
		if !ok {
			return nil, fmt.Errorf("Docker info has invalid driver status")
		}
		for _, row := range rows {
			pair, ok := row.([]any)
			if !ok || len(pair) != 2 {
				return nil, fmt.Errorf("Docker info has invalid driver status row")
			}
			key, keyOK := pair[0].(string)
			value, valueOK := pair[1].(string)
			if !keyOK || !valueOK {
				return nil, fmt.Errorf("Docker info has non-string driver status")
			}
			if key == "driver-type" {
				containerd = value == "io.containerd.snapshotter.v1"
			}
		}
	}
	return map[string]any{
		"server": server, "storage_driver": driver, "cgroup_driver": cgroup,
		"containerd_image_store": containerd,
	}, nil
}
