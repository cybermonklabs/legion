package release

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type binary struct {
	Package  *string   `json:"package"`
	Stamp    *string   `json:"stamp"`
	Plugins  []*string `json:"plugins"`
	Image    *bool     `json:"image"`
	Floating *bool     `json:"floating"`
}

func (b binary) valid() bool {
	return b.Package != nil && b.Stamp != nil && b.Plugins != nil && !slices.Contains(b.Plugins, nil) && b.Image != nil && b.Floating != nil
}

type target struct{ OS, Arch string }

func (t target) String() string { return t.OS + "/" + t.Arch }
func (t target) cpu() string {
	if t.Arch == "amd64" {
		return "x64"
	}
	return t.Arch
}
func (t target) platform() string { return t.OS + "-" + t.cpu() }
func (t target) pkg() string      { return "legion-cli-" + t.platform() }
func (t target) archive() string  { return "legion-cli-" + t.OS + "-" + t.Arch + ".tar.gz" }
func (t target) npmArchive(version string) string {
	return "sjawhar-" + t.pkg() + "-" + version + ".tgz"
}

type releaseList struct {
	binaries    map[string]binary
	targets     map[string]target
	targetOrder []target
}

var safeName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)

func parseTarget(raw string) (target, bool) {
	osName, arch, found := strings.Cut(raw, "/")
	return target{osName, arch}, found && safeName.MatchString(osName) && safeName.MatchString(arch)
}

func (a *application) loadList() (releaseList, error) {
	var list releaseList
	data, err := os.ReadFile(filepath.Join(a.repo, listFile))
	if err != nil {
		return list, usage("%v", err)
	}
	var raw struct {
		Binaries   map[string]json.RawMessage `json:"binaries"`
		Targets    map[string]*string         `json:"-"`
		TargetJSON json.RawMessage            `json:"targets"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return list, usage("%s: %v", listFile, err)
	}
	if raw.Binaries == nil {
		return list, usage("%s: binaries must be an object", listFile)
	}
	list.binaries = make(map[string]binary, len(raw.Binaries))
	var malformed []string
	for _, name := range slices.Sorted(maps.Keys(raw.Binaries)) {
		if !safeName.MatchString(name) || name == filepath.Base(stampFile) {
			return list, usage("%s: invalid binary name %q", listFile, name)
		}
		var entry binary
		if err := json.Unmarshal(raw.Binaries[name], &entry); err != nil || !entry.valid() {
			malformed = append(malformed, name)
			continue
		}
		list.binaries[name] = entry
	}
	if len(malformed) > 0 {
		return list, usage("%s: %s needs a package, a stamp, a plugins list, and image and floating booleans", listFile, strings.Join(malformed, ", "))
	}
	if err := json.Unmarshal(raw.TargetJSON, &raw.Targets); err != nil || raw.Targets == nil {
		return list, usage("%s: targets must be an object", listFile)
	}
	list.targets = make(map[string]target, len(raw.Targets))
	dec := json.NewDecoder(bytes.NewReader(raw.TargetJSON))
	if _, err := dec.Token(); err != nil {
		return list, usage("%s: %v", listFile, err)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return list, usage("%s: %v", listFile, err)
		}
		name, _ := key.(string)
		platform, ok := parseTarget(name)
		if !ok || raw.Targets[name] == nil {
			return list, usage("%s: invalid target %q", listFile, name)
		}
		if _, exists := list.targets[name]; exists {
			return list, usage("%s: duplicate target %q", listFile, name)
		}
		list.targets[name] = platform
		list.targetOrder = append(list.targetOrder, platform)
		var runner string
		if err := dec.Decode(&runner); err != nil {
			return list, usage("%s: invalid runner for %s", listFile, name)
		}
	}
	return list, nil
}

func (l releaseList) names() []string { return slices.Sorted(maps.Keys(l.binaries)) }

func (l releaseList) pluginBinaries(plugin string) (names []string, held bool) {
	for _, name := range l.names() {
		entry := l.binaries[name]
		if slices.ContainsFunc(entry.Plugins, func(value *string) bool { return *value == plugin }) {
			names = append(names, name)
			held = held || !*entry.Floating
		}
	}
	return names, held
}

func (l releaseList) configuredTarget(name string) (target, error) {
	platform, ok := l.targets[name]
	if !ok {
		return target{}, usage("%s does not list target %s", listFile, name)
	}
	return platform, nil
}

func checkPathElement(name, value string) error {
	if value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\\x00\r\n") {
		return usage("invalid %s %q", name, value)
	}
	return nil
}

func readJSON[T any](name string) (T, error) {
	var value T
	data, err := os.ReadFile(name)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return value, fmt.Errorf("%s: %w", name, err)
	}
	return value, nil
}
