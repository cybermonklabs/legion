package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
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

// carriers are the plugins that carry the Legion CLI: the names that the planner's plan_plugin
// calls (dispatch-grant-backfill.yaml), release.yaml's release-carry steps and worker.Dockerfile's
// carry steps pass. No step carries a plugin outside them, so a list that names one would release
// nothing that carries its binary. TestCarriersAreTheCallers holds this set equal to each caller.
var carriers = []string{"claude-envoy", "codex-envoy", "pi-envoy"}

func parseTarget(raw string) (target, bool) {
	osName, arch, found := strings.Cut(raw, "/")
	return target{osName, arch}, found && safeName.MatchString(osName) && safeName.MatchString(arch)
}

func (a *application) checkListCommand() *cobra.Command {
	return a.command("check-list", "Check the release list as every command reads it", "legion-cli-release check-list: ", 0, func(context.Context, []string) error {
		_, err := a.loadList()
		return err
	})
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
	if err := decodeJSON(data, &raw); err != nil {
		return list, usage("%s: %v", listFile, err)
	}
	if err := checkPrintable(data); err != nil {
		return list, usage("%s: %v", listFile, err)
	}
	if err := checkFields(data, reflect.TypeOf(raw)); err != nil {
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
		if err := decodeJSON(raw.Binaries[name], &entry); err != nil || !entry.valid() {
			malformed = append(malformed, name)
			continue
		}
		if err := checkFields(raw.Binaries[name], reflect.TypeOf(entry)); err != nil {
			return list, usage("%s: %s: %v", listFile, name, err)
		}
		for _, plugin := range entry.Plugins {
			if !slices.Contains(carriers, *plugin) {
				return list, usage("%s: %s lists the plugin %q, which no release step carries; the carriers are %s", listFile, name, *plugin, strings.Join(carriers, ", "))
			}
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

// refuseUnlisted refuses an entry of the bin directory dir that the list does not name.
func (l releaseList) refuseUnlisted(dir, holder string) error {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		if _, listed := l.binaries[entry.Name()]; !listed {
			return fmt.Errorf("%s holds bin/%s, which %s does not list", holder, entry.Name(), listFile)
		}
	}
	return nil
}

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
	if err := decodeJSON(data, &value); err != nil {
		return value, fmt.Errorf("%s: %w", name, err)
	}
	return value, nil
}

// decodeJSON is json.Unmarshal that also refuses an object key that names a field only when
// case is ignored, and an object that holds one key twice: encoding/json takes "Image" for
// "image", and merges a repeated object into the one it already decoded, and the jq readers of
// the same JSON do neither (jq keeps the last value of a repeated key), so the two would act on
// different values.
func decodeJSON(data []byte, value any) error {
	if err := json.Unmarshal(data, value); err != nil {
		return err
	}
	if err := checkUniqueKeys(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return err
	}
	return checkKeyCase(data, reflect.TypeOf(value))
}

// checkUniqueKeys reads one JSON value from dec and refuses an object, at any depth, that holds
// one key twice.
func checkUniqueKeys(dec *json.Decoder) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if token == json.Delim('{') {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, _ := key.(string)
			if seen[name] {
				return fmt.Errorf("key %q appears twice in one object", name)
			}
			seen[name] = true
		}
		if err := checkUniqueKeys(dec); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func checkPrintable(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if text, ok := token.(string); ok && strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) {
			return fmt.Errorf("%+q holds a character outside printable ASCII", text)
		}
	}
}

func checkFields(data []byte, kind reflect.Type) error {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	var names []string
	for i := range kind.NumField() {
		if name, _, _ := strings.Cut(kind.Field(i).Tag.Get("json"), ","); name != "-" {
			names = append(names, name)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(names, key) {
			return fmt.Errorf("key %q is not one of %s", key, strings.Join(names, ", "))
		}
	}
	return nil
}

func checkKeyCase(data []byte, kind reflect.Type) error {
	for kind.Kind() == reflect.Pointer {
		kind = kind.Elem()
	}
	switch kind.Kind() {
	case reflect.Struct:
		var object map[string]json.RawMessage
		if json.Unmarshal(data, &object) != nil {
			return nil
		}
		for i := range kind.NumField() {
			field := kind.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if !field.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = field.Name
			}
			for key, value := range object {
				if key != name && strings.EqualFold(key, name) {
					return fmt.Errorf("key %q must be spelled %q", key, name)
				}
				if key == name {
					if err := checkKeyCase(value, field.Type); err != nil {
						return err
					}
				}
			}
		}
	case reflect.Map:
		var object map[string]json.RawMessage
		if json.Unmarshal(data, &object) != nil {
			return nil
		}
		for _, value := range object {
			if err := checkKeyCase(value, kind.Elem()); err != nil {
				return err
			}
		}
	case reflect.Slice:
		var items []json.RawMessage
		if kind.Elem().Kind() == reflect.Uint8 || json.Unmarshal(data, &items) != nil {
			return nil
		}
		for _, item := range items {
			if err := checkKeyCase(item, kind.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}
