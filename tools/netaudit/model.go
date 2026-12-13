package main

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	stateDirectory = "/run/legion-netaudit"
	fixtureLabel = "//tools/quality/internal/tools:tools_test"
	sliceUnit = "legion-netaudit.slice"
	holderUnit = "legion-netaudit-holder.service"
)

//go:embed netaudit-targets.tsv
var targetTable string

type target struct {
	Mode string
	Producers []string
}

type configuration struct {
	Label string
	Producers []string
	Repo string
	Artifacts string
	Owner int
	UID int
	Destination string
	Port int
	Docker string
	Executable string
	Busybox string
	Fixture string
}

type request struct {
	Command string
	Kind string
	Label string
	PID int
	Reference string
	Phase string
	PullStatus int
	Identity string
}

type response struct {
	Error string
	State sessionState
	Config configuration
}

type window struct {
	Kind string
	Label string
	Mode string
	PID int
	Original string
	Leaf string
	Inode uint64
	LogPath string
	LogOffset int64
	LogPartial string
}

type ruleOperation struct {
	Family string
	Args []string
	Undo []string
}

type snapshot struct {
	Baseline map[string]map[string]string
	Saves map[string]string
	Slice string
	Daemon string
	Containerd string
	Ambient []string
	Inodes map[string]uint64
	Resolvers []string
	Destinations []string
	Local []string
	BridgeIPv6 bool
}

type sessionState struct {
	Armed bool
	Phase string
	Active *window
	Completed map[string]bool
	Latch bool
	AcquisitionClosed bool
	Operations []ruleOperation
	Snapshot snapshot
	Sequence int
	Failure string
	Config configuration
}

type record struct {
	At time.Time
	Event string
	Label string `json:",omitempty"`
	PID int `json:",omitempty"`
	Data any `json:",omitempty"`
}

func inventory() (map[string]target, error) {
	result := make(map[string]target)
	scan := bufio.NewScanner(strings.NewReader(targetTable))
	for scan.Scan() {
		fields := strings.Split(scan.Text(), "\t")
		if len(fields) != 3 || !strings.HasPrefix(fields[0], "//") { return nil, errors.New("invalid netaudit target table") }
		if _, exists := result[fields[0]]; exists { return nil, fmt.Errorf("duplicate target %s", fields[0]) }
		if fields[1] != "build" && fields[1] != "runtime" && fields[1] != "runtime+fixture" { return nil, fmt.Errorf("invalid window mode %s", fields[1]) }
		if (fields[1] == "runtime+fixture") != (fields[0] == fixtureLabel) { return nil, errors.New("fixture mode belongs only to tools_test") }
		row := target{Mode: fields[1]}
		if fields[2] != "-" { row.Producers = strings.Split(fields[2], ",") }
		result[fields[0]] = row
	}
	for label, row := range result {
		for _, producer := range row.Producers {
			p, ok := result[producer]
			if !ok || p.Mode != "build" || producer == label { return nil, fmt.Errorf("invalid producer %s of %s", producer, label) }
		}
	}
	return result, scan.Err()
}

func validateConfiguration(c configuration) (configuration, error) {
	rows, err := inventory()
	if err != nil { return c, err }
	row, ok := rows[c.Label]
	if !ok { return c, fmt.Errorf("unregistered label %q", c.Label) }
	want := slices.Clone(row.Producers)
	got := slices.Clone(c.Producers)
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(want, got) { return c, fmt.Errorf("producer set for %s must be %v, got %v", c.Label, want, got) }
	if c.Owner <= 1 || c.UID < 0 { return c, errors.New("invalid session owner or UID") }
	if c.Destination == "" { c.Destination = "ghcr.io" }
	if c.Port == 0 { c.Port = 443 }
	if c.Port < 1 || c.Port > 65535 || strings.ContainsAny(c.Destination, "/ \t\r\n") { return c, errors.New("invalid probe destination") }
	if !filepath.IsAbs(c.Repo) || !filepath.IsAbs(c.Artifacts) { return c, errors.New("repo and artifact directory must be absolute") }
	return c, nil
}

func fixtureReference(root string) (string, error) {
	path := filepath.Join(root, "tools/quality/internal/tools/shellcheck.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil { return "", fmt.Errorf("ShellCheckImage source: %w", err) }
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST { continue }
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, name := range value.Names {
				if name.Name != "ShellCheckImage" { continue }
				if i >= len(value.Values) { return "", errors.New("ShellCheckImage must have an explicit string constant") }
				literal, ok := value.Values[i].(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING { return "", errors.New("ShellCheckImage must be a pinned string literal") }
				ref, err := strconv.Unquote(literal.Value)
				if err != nil || !pinnedReference(ref) { return "", errors.New("ShellCheckImage is not digest pinned") }
				return ref, nil
			}
		}
	}
	return "", errors.New("ShellCheckImage constant not found")
}

func pinnedReference(ref string) bool {
	name, digest, ok := strings.Cut(ref, "@sha256:")
	if !ok || !strings.HasPrefix(name, "ghcr.io/") || len(digest) != 64 { return false }
	for _, r := range digest { if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') { return false } }
	return true
}

func busyboxReference(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, ".github/ci-images.yaml"))
	if err != nil { return "", err }
	var document struct { Images []struct { Upstream, Tag, Digest string } `yaml:"images"`; Registry string `yaml:"registry"` }
	if err := yaml.Unmarshal(data, &document); err != nil { return "", err }
	for _, image := range document.Images {
		if image.Upstream == "docker.io/library/busybox:1.37" {
			ref := strings.TrimSuffix(document.Registry, "/") + "@" + image.Digest
			if !pinnedReference(ref) { return "", errors.New("busybox mirror is not digest pinned") }
			return ref, nil
		}
	}
	return "", errors.New("pinned busybox mirror not found")
}

func controlGroup(data []byte) (string, error) {
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "ControlGroup="); ok && strings.HasPrefix(value, "/") && filepath.Clean(value) == value { return value, nil }
	}
	return "", errors.New("missing systemd ControlGroup")
}

func procGroup(data []byte) (string, error) {
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "0::"); ok && filepath.IsAbs(value) && filepath.Clean(value) == value { return value, nil }
	}
	return "", errors.New("cgroup v2 membership unavailable")
}

func resolverAddresses(conf, status []byte) ([]string, error) {
	var addresses []string
	add := func(fields []string) {
		for _, field := range fields {
			field = strings.Trim(field, "(),")
			addr, err := netip.ParseAddr(field)
			if err == nil { addresses = append(addresses, addr.Unmap().String()) }
		}
	}
	for _, line := range strings.Split(string(conf), "\n") {
		fields := strings.Fields(line)
		if len(fields) > 1 && fields[0] == "nameserver" { add(fields[1:2]) }
	}
	continuation := false
	for _, line := range strings.Split(string(status), "\n") {
		left, right, hasColon := strings.Cut(line, ":")
		key := strings.TrimSpace(left)
		if hasColon && (strings.Contains(key, "DNS Server") || strings.Contains(key, "Stub Listener")) { add(strings.Fields(right)); continuation = true; continue }
		if continuation && !hasColon { add(strings.Fields(line)) } else { continuation = false }
	}
	slices.Sort(addresses)
	addresses = slices.Compact(addresses)
	if len(addresses) == 0 { return nil, errors.New("no recorded resolver addresses") }
	return addresses, nil
}

func addressLines(data []byte) ([]string, error) {
	var addresses []string
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 { continue }
		addr, err := netip.ParseAddr(fields[0])
		if err != nil { return nil, fmt.Errorf("invalid resolved address %q", fields[0]) }
		addresses = append(addresses, addr.Unmap().String())
	}
	slices.Sort(addresses)
	return slices.Compact(addresses), nil
}

func parseRules(data []byte) ([][]string, error) {
	var rules [][]string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" { continue }
		var words []string
		for rest := strings.TrimSpace(line); rest != ""; {
			if rest[0] == '"' {
				end := 1
				for end < len(rest) && (rest[end] != '"' || rest[end-1] == '\\') { end++ }
				if end >= len(rest) { return nil, errors.New("unterminated iptables quote") }
				word, err := strconv.Unquote(rest[:end+1]); if err != nil { return nil, err }
				words = append(words, word); rest = strings.TrimSpace(rest[end+1:])
			} else {
				end := strings.IndexAny(rest, " \t"); if end < 0 { end = len(rest) }
				words = append(words, rest[:end]); rest = strings.TrimSpace(rest[end:])
			}
		}
		rules = append(rules, words)
	}
	return rules, nil
}

func canonicalRules(data []byte) (string, error) {
	rules, err := parseRules(data)
	if err != nil { return "", err }
	for i, words := range rules {
		if n := slices.Index(words, "--reject-with"); n >= 0 && n+1 < len(words) { rules[i] = append(words[:n], words[n+2:]...) }
	}
	out, err := json.Marshal(rules)
	return string(out), err
}

func sameRules(left, right []byte) bool {
	a, ae := canonicalRules(left)
	b, be := canonicalRules(right)
	return ae == nil && be == nil && bytes.Equal([]byte(a), []byte(b))
}
