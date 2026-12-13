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
	"regexp"
	"slices"
	"strconv"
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
		info, err := m.dockerInfo(ctx, docker)
		if err != nil {
			return nil, err
		}
		return dockerRecord(version, info)
	case "BUILDX":
		return m.dockerPlugin(ctx, "buildx")
	case "COMPOSE":
		return m.dockerPlugin(ctx, "compose")
	case "BUILDKIT":
		docker, err := m.resolve(ctx, "docker")
		if err != nil {
			return nil, err
		}
		if docker == "" {
			return nil, fmt.Errorf("Docker is required to measure BuildKit")
		}
		output, err := m.run(ctx, docker, "buildx", "inspect", "--bootstrap")
		if err != nil {
			return nil, err
		}
		return buildkitRecord(string(output))
	case "SKOPEO":
		return m.optionalProgram(ctx, "skopeo")
	case "GH":
		return m.optionalProgram(ctx, "gh")
	case "PYTHON":
		return m.language(ctx, "python3")
	case "LIBPQ":
		return m.libpq(ctx)
	case "PERL":
		return m.language(ctx, "perl")
	case "OPENSSL":
		return m.optionalProgram(ctx, "openssl")
	case "NAMESPACES":
		return m.namespaces(ctx)
	case "KERNEL":
		return m.kernel(ctx)
	case "BUSYBOX":
		return m.optionalProgram(ctx, "busybox")
	case "DISPATCH_WEB_DIST":
		// CI moves the dashboard artifact to this path of the checkout before
		// the browser suite serves it; the command runs from that checkout.
		return m.tree(m.absolute("packages/dispatch/web/dist"))
	case "LOCALE":
		return m.locale(ctx)
	case "PULUMI":
		return m.pulumi(ctx)
	case "PULUMI_DOCKER_PLUGIN":
		path := m.getenv("ENVOY_INFRA_DOCKER_PLUGIN")
		if path == "" {
			return "absent", nil
		}
		digest, err := m.digest(m.absolute(path))
		if err != nil {
			return nil, err
		}
		return map[string]any{"sha256": digest, "name": filepath.Base(path)}, nil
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
	program, err := m.program(ctx, entry)
	if err != nil {
		return nil, err
	}
	tree, err := m.tree(root)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(root, entry)
	if err != nil {
		return nil, err
	}
	return map[string]any{"entry": filepath.ToSlash(relative), "program": program, "tree": tree}, nil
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

func (m *measurement) dockerInfo(ctx context.Context, docker string) ([]byte, error) {
	if m.dockerInfoJSON == nil {
		output, err := m.run(ctx, docker, "info", "--format", "{{json .}}")
		if err != nil {
			return nil, err
		}
		m.dockerInfoJSON = output
	}
	return m.dockerInfoJSON, nil
}

func dockerPluginPath(infoJSON []byte, name string) (string, error) {
	info, err := decodeObject(infoJSON)
	if err != nil {
		return "", fmt.Errorf("Docker info: %w", err)
	}
	client, _ := info["ClientInfo"].(map[string]any)
	plugins, _ := client["Plugins"].([]any)
	for _, value := range plugins {
		plugin, _ := value.(map[string]any)
		if plugin["Name"] != name {
			continue
		}
		path, ok := plugin["Path"].(string)
		if !ok || !filepath.IsAbs(path) {
			return "", fmt.Errorf("Docker %s plugin has no absolute path", name)
		}
		return path, nil
	}
	return "", fmt.Errorf("Docker %s plugin is required", name)
}

var toolVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.+-]+)?$`)
var buildxCommit = regexp.MustCompile(`^[0-9a-fA-F]{7,64}$`)
var pinnedBuildkitImage = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-fA-F]{64}$`)

func dockerPluginVersion(name, output string) (map[string]any, error) {
	fields := strings.Fields(output)
	switch name {
	case "buildx":
		if len(fields) == 3 && fields[0] == "github.com/docker/buildx" && toolVersion.MatchString(fields[1]) && buildxCommit.MatchString(fields[2]) {
			return map[string]any{"name": fields[0], "version": fields[1], "commit": fields[2]}, nil
		}
	case "compose":
		if len(fields) == 4 && fields[0] == "Docker" && fields[1] == "Compose" && fields[2] == "version" && toolVersion.MatchString(fields[3]) {
			return map[string]any{"version": fields[3]}, nil
		}
	}
	return nil, fmt.Errorf("unrecognized docker %s version output", name)
}

func (m *measurement) dockerPlugin(ctx context.Context, name string) (any, error) {
	docker, err := m.resolve(ctx, "docker")
	if err != nil {
		return nil, err
	}
	if docker == "" {
		return nil, fmt.Errorf("Docker is required to measure %s", name)
	}
	info, err := m.dockerInfo(ctx, docker)
	if err != nil {
		return nil, err
	}
	path, err := dockerPluginPath(info, name)
	if err != nil {
		return nil, err
	}
	output, err := m.run(ctx, docker, name, "version")
	if err != nil {
		return nil, err
	}
	version, err := dockerPluginVersion(name, string(output))
	if err != nil {
		return nil, err
	}
	program, err := m.program(ctx, path)
	if err != nil {
		return nil, err
	}
	return map[string]any{"program": program, "version": version}, nil
}

func buildkitRecord(output string) (any, error) {
	var driver, version, image string
	for _, line := range strings.Split(output, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "Driver":
			if driver != "" && driver != value {
				return nil, fmt.Errorf("conflicting BuildKit drivers")
			}
			driver = value
		case "BuildKit version":
			if !toolVersion.MatchString(value) || version != "" && version != value {
				return nil, fmt.Errorf("invalid or conflicting BuildKit versions")
			}
			version = value
		case "Driver Options":
			for _, option := range strings.Fields(value) {
				candidate, ok := strings.CutPrefix(option, "image=")
				if !ok {
					continue
				}
				if strings.HasPrefix(candidate, `"`) {
					var err error
					candidate, err = strconv.Unquote(candidate)
					if err != nil {
						return nil, fmt.Errorf("invalid BuildKit image option")
					}
				}
				if !pinnedBuildkitImage.MatchString(candidate) || image != "" && image != candidate {
					return nil, fmt.Errorf("BuildKit image must be pinned by @sha256 with one digest")
				}
				image = candidate
			}
		}
	}
	if driver == "" || version == "" {
		return nil, fmt.Errorf("BuildKit inspect has no driver or BuildKit version")
	}
	record := map[string]any{"driver": driver, "buildkit_version": version}
	switch driver {
	case "docker-container":
		if image == "" {
			return nil, fmt.Errorf("BuildKit docker-container image must be pinned by @sha256")
		}
		record["image"] = image
	case "docker":
	default:
		return nil, fmt.Errorf("unsupported BuildKit driver")
	}
	return record, nil
}

func (m *measurement) locale(ctx context.Context) (any, error) {
	path, err := m.resolve(ctx, "locale")
	if err != nil {
		return nil, err
	}
	if path == "" {
		return "absent", nil
	}
	output, err := m.run(ctx, path, "-a")
	if err != nil {
		return nil, err
	}
	var lines []string
	if len(output) != 0 {
		lines = strings.Split(strings.TrimSuffix(string(output), "\n"), "\n")
	}
	locales := make([]any, len(lines))
	for i, line := range lines {
		locales[i] = line
	}
	var archive any = "absent"
	file, err := m.fileRecord(m.localeArchive)
	if err == nil {
		archive = file
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return map[string]any{"archive": archive, "locales": locales}, nil
}

func (m *measurement) pulumi(ctx context.Context) (any, error) {
	path, err := m.resolve(ctx, "pulumi")
	if err != nil {
		return nil, err
	}
	if path == "" {
		return "absent", nil
	}
	entry, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(entry)
	if filepath.Base(root) != "pulumi" {
		return nil, fmt.Errorf("Pulumi installation boundary requires a directory named pulumi")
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
