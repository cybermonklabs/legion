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

type DispatchConfig struct {
	ServerURL string
}

type EnvoySection struct {
	NatsURLs []string
}

type EnvoyConfig struct {
	Dispatch *DispatchConfig
	Envoy    EnvoySection
	Warnings []Warning
}

type Warning struct {
	Message string
	Path    string
	Fix     string
	Command string
}

type UnreadFileError struct {
	Notice  string
	Command string
}

func (e *UnreadFileError) Error() string {
	if e.Command == "" {
		return e.Notice
	}
	return e.Notice + ": " + e.Command
}

const WarnOpenCodeCheckout = "dispatch: a checkout's .opencode/envoy.json is not read"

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

type InvalidConfigError struct {
	Path   string
	Issues []string
}

func (e *InvalidConfigError) Error() string {
	return fmt.Sprintf("invalid config %s: %s", e.Path, strings.Join(e.Issues, "; "))
}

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
		fix := moveFix(oldCheckout, checkoutPath, deviceOf)
		merged.Warnings = append(merged.Warnings, Warning{
			Message: WarnOpenCodeCheckout,
			Path:    oldCheckout,
			Fix:     fix.Error(),
			Command: fix.Command,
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

func moveFix(oldPath, newPath string, deviceOf func(string) (uint64, bool)) *UnreadFileError {
	oldDevice, oldKnown := deviceOf(filepath.Dir(oldPath))
	ancestor := filepath.Dir(newPath)
	newDevice, newKnown := deviceOf(ancestor)
	for !newKnown && filepath.Dir(ancestor) != ancestor {
		ancestor = filepath.Dir(ancestor)
		newDevice, newKnown = deviceOf(ancestor)
	}
	if oldKnown && newKnown && oldDevice != newDevice {
		return &UnreadFileError{Notice: oldPath + " is not read, and is on another filesystem than " + newPath + " (a mount): create " + newPath + ", and move " + oldPath + " on the machine that owns it"}
	}
	return &UnreadFileError{
		Notice:  oldPath + " is not read",
		Command: "mkdir -p " + ShellQuote(filepath.Dir(newPath)) + " && mv " + ShellQuote(oldPath) + " " + ShellQuote(newPath),
	}
}

func refuseOpenCodeUserFile(oldPath, userPath string, deviceOf func(string) (uint64, bool)) error {
	_, err := os.Stat(oldPath)
	switch {
	case err == nil:
		return moveFix(oldPath, userPath, deviceOf)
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
