// Package config loads envoy.json, the configuration file the Dispatch and Envoy clients and the
// Dispatch server share. The user file, ${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json, is
// shallow-merged with the checkout's file, <cwd>/.envoy/envoy.json, the checkout's dispatch keys
// winning. A checkout's file may hold no envoy section: a cloned repository does not choose the
// NATS servers a process connects to.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// DispatchConfig is what the server reads of the `dispatch` sub-object in envoy.json: its URL.
// parseDispatch checks every key the section allows (enabled, serverUrl, token); `enabled` and
// `token` are a session's, which the clients resolve (packages/envoy-client), and the server reads
// neither.
type DispatchConfig struct {
	ServerURL string
}

// EnvoySection is what the server reads of the `envoy` sub-object in envoy.json: its NATS URLs,
// whatever `enabled` says, since `enabled` switches a session's Envoy and not the server's.
// parseEnvoy checks every key the section allows (enabled, url, natsUrls, token, natsSeed), and
// keeps natsUrls alone.
type EnvoySection struct {
	NatsURLs []string
}

// EnvoyConfig is what the server reads of envoy.json. Other top-level keys are allowed and not
// read.
type EnvoyConfig struct {
	Dispatch *DispatchConfig
	Envoy    EnvoySection
	Warnings []Warning
}

// Warning is a file Load found and did not read. Message names it as the server logs it, Path the
// file, and Fix the move that puts it where it is read.
type Warning struct {
	Message string
	Path    string
	Fix     string
}

// WarnOpenCodeCheckout is the Message of a checkout's .opencode/envoy.json.
const WarnOpenCodeCheckout = "dispatch: a checkout's .opencode/envoy.json is not read"

// LoadOptions controls where Load looks for config files.
type LoadOptions struct {
	CWD      string
	HomeDir  string
	DeviceOf func(directory string) (uint64, bool)
}

var dispatchKnownKeys = map[string]struct{}{
	"enabled":   {},
	"serverUrl": {},
	"token":     {},
}

var envoyKnownKeys = map[string]struct{}{
	"enabled":  {},
	"url":      {},
	"natsUrls": {},
	"token":    {},
	"natsSeed": {},
	"natsAuth": {},
	"inbound":  {},
}

// InvalidConfigError reports an envoy.json file that failed validation — an
// unrecognized key or a malformed value. Load returns it directly instead of
// silently skipping the file: bad config is a loud failure, not a warning.
type InvalidConfigError struct {
	Path   string
	Issues []string
}

func (e *InvalidConfigError) Error() string {
	return fmt.Sprintf("invalid config %s: %s", e.Path, strings.Join(e.Issues, "; "))
}

// Load reads the user and checkout files and applies the DISPATCH_SERVER_URL and NATS_URLS
// overrides from environment, which answers as os.LookupEnv does: a variable that is set overrides
// the files, and one set but empty is refused. environment also names XDG_CONFIG_HOME, the
// directory holding the user file's legion directory: unset or empty, it is ~/.config, and a value
// that is not an absolute path is refused. The XDG Base Directory spec says to ignore such a value;
// os.UserConfigDir refuses it, and so does Load, rather than read a file found from wherever the
// process started or fall back silently. envoy-dispatch hands Load its settings table's lookup; any
// other caller names the environment it means. A missing file is not an error, except that while
// the user file is ~/.config/legion/envoy.json (XDG_CONFIG_HOME unset, empty or ~/.config) and
// none is there, a user file still at its OpenCode-era path beside it,
// ~/.config/opencode/envoy.json, is refused, naming both, whatever the environment overrides. A
// checkout's OpenCode-era .opencode/envoy.json is never read either: while the checkout has no
// .envoy/envoy.json, it is a Warning naming the rename. A file that exists but fails validation (an
// unrecognized key, a malformed value, a top-level natsUrls, an envoy section in the checkout's
// file) stops the load and returns an *InvalidConfigError naming the file and the key.
func Load(environment func(string) (string, bool), opts LoadOptions) (*EnvoyConfig, error) {
	cwd := opts.CWD
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("get cwd: %w", err)
		}
	}
	home := opts.HomeDir
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("get home: %w", err)
		}
	}
	configHome, _ := environment("XDG_CONFIG_HOME")
	switch {
	case configHome == "":
		configHome = filepath.Join(home, ".config")
	case !filepath.IsAbs(configHome):
		return nil, fmt.Errorf("XDG_CONFIG_HOME is %q, which is not an absolute path", configHome)
	}

	deviceOf := opts.DeviceOf
	if deviceOf == nil {
		deviceOf = statDevice
	}
	merged := &EnvoyConfig{}
	userPath := filepath.Join(configHome, "legion", "envoy.json")
	userCfg, err := readConfigFile(userPath, userKind, userPath)
	if err != nil {
		return nil, err
	}
	switch {
	case userCfg != nil:
		merged = userCfg
	case userPath == filepath.Join(home, ".config", "legion", "envoy.json"):
		if err := refuseOpenCodeUserFile(filepath.Join(home, ".config", "opencode", "envoy.json"), userPath, deviceOf); err != nil {
			return nil, err
		}
	}
	checkoutPath := filepath.Join(cwd, ".envoy", "envoy.json")
	checkoutCfg, err := readConfigFile(checkoutPath, checkoutKind, userPath)
	if err != nil {
		return nil, err
	}
	if checkoutCfg != nil {
		merged = mergeConfig(merged, checkoutCfg)
	} else if oldCheckout := filepath.Join(cwd, ".opencode", "envoy.json"); exists(oldCheckout) {
		merged.Warnings = append(merged.Warnings, Warning{
			Message: WarnOpenCodeCheckout,
			Path:    oldCheckout,
			Fix:     moveFix(oldCheckout, checkoutPath, deviceOf),
		})
	}
	if err := applyEnvironmentOverrides(merged, environment); err != nil {
		return nil, err
	}
	return merged, nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func statDevice(directory string) (uint64, bool) {
	info, err := os.Stat(directory)
	if err != nil {
		return 0, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(stat.Dev), true //nolint:unconvert // Dev is int32 on darwin
}

func moveFix(oldPath, newPath string, deviceOf func(string) (uint64, bool)) string {
	oldDevice, oldKnown := deviceOf(filepath.Dir(oldPath))
	ancestor := filepath.Dir(newPath)
	newDevice, newKnown := deviceOf(ancestor)
	for !newKnown && filepath.Dir(ancestor) != ancestor {
		ancestor = filepath.Dir(ancestor)
		newDevice, newKnown = deviceOf(ancestor)
	}
	if oldKnown && newKnown && oldDevice != newDevice {
		return oldPath + " is not read, and is on another filesystem than " + newPath + " (a mount): create " + newPath + ", and move " + oldPath + " on the machine that owns it"
	}
	return oldPath + " is not read: mkdir -p " + filepath.Dir(newPath) + " && mv " + oldPath + " " + newPath
}

func refuseOpenCodeUserFile(oldPath, userPath string, deviceOf func(string) (uint64, bool)) error {
	_, err := os.Stat(oldPath)
	switch {
	case err == nil:
		return errors.New(moveFix(oldPath, userPath, deviceOf))
	case errors.Is(err, fs.ErrNotExist):
		return nil
	default:
		return fmt.Errorf("check for the unread %s: %w", oldPath, err)
	}
}

func applyEnvironmentOverrides(cfg *EnvoyConfig, lookup func(string) (string, bool)) error {
	if raw, set := lookup("DISPATCH_SERVER_URL"); set {
		serverURL, err := dispatchServerURL(raw)
		if err != nil {
			return errors.New("DISPATCH_SERVER_URL is not an absolute http(s) URL without a path, a user name, a query or a fragment")
		}
		if cfg.Dispatch == nil {
			cfg.Dispatch = &DispatchConfig{}
		}
		cfg.Dispatch.ServerURL = serverURL
	}
	if raw, set := lookup("NATS_URLS"); set {
		natsURLs, err := natsURLs(raw)
		if err != nil {
			return fmt.Errorf("NATS_URLS %w (expected a comma-separated list of NATS URLs)", err)
		}
		cfg.Envoy.NatsURLs = natsURLs
	}
	return nil
}

func dispatchServerURL(raw string) (string, error) {
	serverURL := strings.TrimSpace(raw)
	parsed, err := url.Parse(serverURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Hostname() == "" || parsed.Path != "" || parsed.RawQuery != "" ||
		parsed.Fragment != "" || parsed.User != nil {
		return "", errors.New("invalid dispatch server URL")
	}
	return serverURL, nil
}

func natsURLs(raw string) ([]string, error) {
	values := strings.Split(raw, ",")
	for i, value := range values {
		values[i] = strings.TrimSpace(value)
		if values[i] == "" {
			return nil, fmt.Errorf("entry %d of %d is empty", i+1, len(values))
		}
	}
	return values, nil
}

type fileKind int

const (
	userKind fileKind = iota
	checkoutKind
)

func readConfigFile(path string, kind fileKind, userPath string) (*EnvoyConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, nil
		}
		return nil, err
	}
	cfg, issues := parseAndValidate(data, kind, userPath)
	if len(issues) > 0 {
		return nil, &InvalidConfigError{Path: path, Issues: issues}
	}
	return cfg, nil
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func jsonError(data []byte, err error) string {
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return ": Expected object"
	}
	before := data[:max(0, min(int(syntax.Offset)-1, len(data)))]
	line := bytes.Count(before, []byte("\n")) + 1
	column := len(before) - bytes.LastIndexByte(before, '\n')
	return fmt.Sprintf(": invalid JSON at line %d, column %d", line, column)
}

func parseAndValidate(data []byte, kind fileKind, userPath string) (*EnvoyConfig, []string) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, []string{jsonError(data, err)}
	}
	if raw == nil {
		return nil, []string{": Expected object"}
	}
	cfg := &EnvoyConfig{}
	var issues []string

	if v, ok := raw["$schema"]; ok {
		var s string
		issues = append(issues, checkType("$schema", "string", v, &s)...)
	}
	if _, ok := raw["natsUrls"]; ok {
		if kind == checkoutKind {
			issues = append(issues, "natsUrls: not read, and a checkout's envoy.json holds only a dispatch section")
		} else {
			issues = append(issues, "natsUrls: no longer read; write it as envoy.natsUrls")
		}
	}
	if v, ok := raw["dispatch"]; ok {
		d, dIssues := parseDispatch(v)
		issues = append(issues, dIssues...)
		cfg.Dispatch = d
	}
	if v, ok := raw["envoy"]; ok {
		if kind == checkoutKind {
			issues = append(issues, "envoy: not read from a checkout's envoy.json; put it in "+userPath)
		} else {
			e, eIssues := parseEnvoy(v)
			issues = append(issues, eIssues...)
			cfg.Envoy = e
		}
	}
	if len(issues) > 0 {
		return nil, issues
	}
	return cfg, nil
}

func unknownKeys(section string, m map[string]json.RawMessage, known map[string]struct{}) []string {
	var issues []string
	for k := range m {
		if _, ok := known[k]; !ok {
			issues = append(issues, fmt.Sprintf("%s.%s: Unrecognized key", section, k))
		}
	}
	return issues
}

func section(name string, raw json.RawMessage) (map[string]json.RawMessage, []string) {
	var m map[string]json.RawMessage
	if isNull(raw) || json.Unmarshal(raw, &m) != nil {
		return nil, []string{name + ": Expected object"}
	}
	return m, nil
}

func checkType(field, want string, raw json.RawMessage, into any) []string {
	if isNull(raw) || json.Unmarshal(raw, into) != nil {
		return []string{field + ": Expected " + want}
	}
	return nil
}

func parseURL(field string, raw json.RawMessage) (string, []string) {
	var s string
	if issues := checkType(field, "string", raw, &s); issues != nil {
		return "", issues
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", []string{field + ": must be an http or https URL"}
	}
	return s, nil
}

func parseDispatch(raw json.RawMessage) (*DispatchConfig, []string) {
	m, issues := section("dispatch", raw)
	if issues != nil {
		return nil, issues
	}
	out := &DispatchConfig{}
	issues = unknownKeys("dispatch", m, dispatchKnownKeys)
	if v, ok := m["enabled"]; ok {
		var enabled bool
		issues = append(issues, checkType("dispatch.enabled", "boolean", v, &enabled)...)
	}
	if v, ok := m["serverUrl"]; ok {
		serverURL, urlIssues := parseURL("dispatch.serverUrl", v)
		issues = append(issues, urlIssues...)
		out.ServerURL = serverURL
	}
	if v, ok := m["token"]; ok {
		var token string
		issues = append(issues, checkType("dispatch.token", "string", v, &token)...)
	}
	return out, issues
}

func parseEnvoy(raw json.RawMessage) (EnvoySection, []string) {
	m, issues := section("envoy", raw)
	if issues != nil {
		return EnvoySection{}, issues
	}
	var out EnvoySection
	issues = unknownKeys("envoy", m, envoyKnownKeys)
	if v, ok := m["enabled"]; ok {
		var enabled bool
		issues = append(issues, checkType("envoy.enabled", "boolean", v, &enabled)...)
	}
	if v, ok := m["url"]; ok {
		_, urlIssues := parseURL("envoy.url", v)
		issues = append(issues, urlIssues...)
	}
	if v, ok := m["natsUrls"]; ok {
		var natsURLs []string
		issues = append(issues, checkType("envoy.natsUrls", "string array", v, &natsURLs)...)
		for i, natsURL := range natsURLs {
			natsURLs[i] = strings.TrimSpace(natsURL)
			if natsURLs[i] == "" {
				issues = append(issues, fmt.Sprintf("envoy.natsUrls.%d: must not be empty", i))
			}
		}
		out.NatsURLs = natsURLs
	}
	for _, key := range []string{"token", "natsSeed", "natsAuth", "inbound"} {
		if v, ok := m[key]; ok {
			var s string
			issues = append(issues, checkType("envoy."+key, "string", v, &s)...)
		}
	}
	return out, issues
}

func mergeConfig(base, override *EnvoyConfig) *EnvoyConfig {
	out := *base
	if override.Dispatch != nil && override.Dispatch.ServerURL != "" {
		out.Dispatch = &DispatchConfig{ServerURL: override.Dispatch.ServerURL}
	}
	return &out
}
