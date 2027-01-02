package config

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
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
		natsURLs, err := NATSURLs(raw)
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

// NATSURLs reads a NATS_URLS value: a comma-separated list of NATS URLs, each trimmed of spaces.
// An empty entry is an error.
func NATSURLs(raw string) ([]string, error) {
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

type envoyFile struct {
	Schema   member[string]
	NatsURLs bool
	Dispatch member[dispatchSection]
	Envoy    member[envoySection]
}

type dispatchSection struct {
	Enabled   member[bool]
	ServerURL member[string]
	Token     member[string]
	Unknown   nameSet
}

type envoySection struct {
	Enabled        member[bool]
	URL            member[string]
	NatsURLs       member[[]string]
	NativeNatsURLs member[[]string]
	Token          member[string]
	NatsSeed       member[string]
	NatsAuth       member[string]
	Inbound        member[string]
	Unknown        nameSet
}

type member[T any] struct {
	Set      bool
	Mistyped bool
	Value    T
}

func decodeFile(data []byte) (member[envoyFile], error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	file, err := decodeValue(dec, "{", readFile)
	if err != nil {
		return member[envoyFile]{}, placeError(dec, data, err)
	}
	if dec.PeekKind() != 0 {
		return member[envoyFile]{}, &jsontext.SyntacticError{ByteOffset: skipSpace(data, dec.InputOffset()), Err: errors.New("text after the JSON value")}
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return member[envoyFile]{}, err
	}
	return file, nil
}

func placeError(dec *jsontext.Decoder, data []byte, err error) error {
	var syntax *jsontext.SyntacticError
	if !errors.As(err, &syntax) {
		return err
	}
	kind, length := dec.StackIndex(dec.StackDepth())
	betweenMembers := kind == '{' && length%2 == 0
	at := skipSpace(data, dec.InputOffset())
	afterComma := length > 0 && (kind == '[' || betweenMembers) && at < int64(len(data)) && data[at] == ','
	if afterComma {
		at = skipSpace(data, at+1)
	}
	if at >= int64(len(data)) {
		return err
	}
	switch next := data[at]; {
	case betweenMembers && next != '"' && (afterComma || next != '}'),
		kind == '[' && afterComma && (next == ']' || next == '}'):
		return &jsontext.SyntacticError{ByteOffset: at, JSONPointer: syntax.JSONPointer, Err: errors.New("invalid character at the start of an object name or after a comma")}
	}
	return err
}

func skipSpace(data []byte, at int64) int64 {
	for at < int64(len(data)) && strings.IndexByte(" \t\r\n", data[at]) >= 0 {
		at++
	}
	return at
}

func decodeValue[T any](dec *jsontext.Decoder, kinds string, read func(*jsontext.Decoder) (T, error)) (member[T], error) {
	if strings.IndexByte(kinds, byte(dec.PeekKind())) < 0 {
		return member[T]{Set: true, Mistyped: true}, dec.SkipValue()
	}
	value, err := read(dec)
	return member[T]{Set: true, Value: value}, err
}

func decodeObject(dec *jsontext.Decoder, decodeMember func(name string) error) error {
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if err := decodeMember(name.String()); err != nil {
			return err
		}
	}
	_, err := dec.ReadToken()
	return err
}

func readFile(dec *jsontext.Decoder) (file envoyFile, err error) {
	err = decodeObject(dec, func(name string) (err error) {
		switch name {
		case "$schema":
			file.Schema, err = decodeValue(dec, `"`, readString)
		case "natsUrls":
			file.NatsURLs = true
			err = dec.SkipValue()
		case "dispatch":
			file.Dispatch, err = decodeValue(dec, "{", readDispatch)
		case "envoy":
			file.Envoy, err = decodeValue(dec, "{", readEnvoy)
		default:
			err = dec.SkipValue()
		}
		return err
	})
	return file, err
}

func readDispatch(dec *jsontext.Decoder) (section dispatchSection, err error) {
	err = decodeObject(dec, func(name string) (err error) {
		switch name {
		case "enabled":
			section.Enabled, err = decodeValue(dec, "tf", readBool)
		case "serverUrl":
			section.ServerURL, err = decodeValue(dec, `"`, readString)
		case "token":
			section.Token, err = decodeValue(dec, `"`, readString)
		default:
			section.Unknown.add(name)
			err = dec.SkipValue()
		}
		return err
	})
	return section, err
}

func readEnvoy(dec *jsontext.Decoder) (section envoySection, err error) {
	err = decodeObject(dec, func(name string) (err error) {
		switch name {
		case "enabled":
			section.Enabled, err = decodeValue(dec, "tf", readBool)
		case "url":
			section.URL, err = decodeValue(dec, `"`, readString)
		case "natsUrls":
			section.NatsURLs, err = decodeStrings(dec)
		case "nativeNatsUrls":
			section.NativeNatsURLs, err = decodeStrings(dec)
		case "token":
			section.Token, err = decodeValue(dec, `"`, readString)
		case "natsSeed":
			section.NatsSeed, err = decodeValue(dec, `"`, readString)
		case "natsAuth":
			section.NatsAuth, err = decodeValue(dec, `"`, readString)
		case "inbound":
			section.Inbound, err = decodeValue(dec, `"`, readString)
		default:
			section.Unknown.add(name)
			err = dec.SkipValue()
		}
		return err
	})
	return section, err
}

func decodeStrings(dec *jsontext.Decoder) (member[[]string], error) {
	list := member[[]string]{Set: true}
	if dec.PeekKind() != '[' {
		list.Mistyped = true
		return list, dec.SkipValue()
	}
	if _, err := dec.ReadToken(); err != nil {
		return list, err
	}
	list.Value = []string{}
	for dec.PeekKind() != ']' {
		var element string
		var err error
		switch dec.PeekKind() {
		case '"':
			element, err = readString(dec)
		case 'n':
			_, err = dec.ReadToken()
		default:
			list.Mistyped = true
			err = dec.SkipValue()
		}
		if err != nil {
			return list, err
		}
		list.Value = append(list.Value, element)
	}
	_, err := dec.ReadToken()
	return list, err
}

func readString(dec *jsontext.Decoder) (string, error) {
	token, err := dec.ReadToken()
	if err != nil {
		return "", err
	}
	return token.String(), nil
}

func readBool(dec *jsontext.Decoder) (bool, error) {
	token, err := dec.ReadToken()
	if err != nil {
		return false, err
	}
	return token.Bool(), nil
}

type nameSet struct {
	inOrder []string
	seen    map[string]bool
}

func (s *nameSet) add(name string) {
	if s.seen[name] {
		return
	}
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	s.seen[name] = true
	s.inOrder = append(s.inOrder, name)
}

func jsonError(data []byte, err error) string {
	at := int64(len(data))
	var syntax *jsontext.SyntacticError
	if errors.As(err, &syntax) {
		at = syntax.ByteOffset
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		at--
	}
	before := data[:max(0, min(int(at), len(data)))]
	line := bytes.Count(before, []byte("\n")) + 1
	column := len(before) - bytes.LastIndexByte(before, '\n')
	return fmt.Sprintf(": invalid JSON at line %d, column %d", line, column)
}

func parseAndValidate(data []byte, kind fileKind, userPath string) (*EnvoyConfig, []string) {
	decoded, err := decodeFile(data)
	if err != nil {
		return nil, []string{jsonError(data, err)}
	}
	if decoded.Mistyped {
		return nil, []string{": Expected object"}
	}
	file := decoded.Value
	cfg := &EnvoyConfig{}
	issues := mistyped("$schema", "string", file.Schema)
	if file.NatsURLs {
		if kind == checkoutKind {
			issues = append(issues, "natsUrls: not read, and a checkout's envoy.json holds only a dispatch section")
		} else {
			issues = append(issues, "natsUrls: no longer read; write it as envoy.natsUrls")
		}
	}
	if file.Dispatch.Set {
		d, dIssues := validateDispatch(file.Dispatch)
		issues = append(issues, dIssues...)
		cfg.Dispatch = d
	}
	if file.Envoy.Set {
		if kind == checkoutKind {
			issues = append(issues, "envoy: not read from a checkout's envoy.json; put it in "+userPath)
		} else {
			e, eIssues := validateEnvoy(file.Envoy)
			issues = append(issues, eIssues...)
			cfg.Envoy = e
		}
	}
	if len(issues) > 0 {
		return nil, issues
	}
	return cfg, nil
}

func mistyped[T any](field, want string, m member[T]) []string {
	if m.Mistyped {
		return []string{field + ": Expected " + want}
	}
	return nil
}

func unrecognized(section string, names []string) []string {
	issues := make([]string, 0, len(names))
	for _, name := range names {
		issues = append(issues, section+"."+name+": Unrecognized key")
	}
	return issues
}

func validateURL(field string, m member[string]) (string, []string) {
	if !m.Set {
		return "", nil
	}
	if issues := mistyped(field, "string", m); issues != nil {
		return "", issues
	}
	u, err := url.Parse(m.Value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", []string{field + ": must be an http or https URL"}
	}
	return m.Value, nil
}

func validateDispatch(m member[dispatchSection]) (*DispatchConfig, []string) {
	if m.Mistyped {
		return nil, []string{"dispatch: Expected object"}
	}
	section := m.Value
	issues := unrecognized("dispatch", section.Unknown.inOrder)
	issues = append(issues, mistyped("dispatch.enabled", "boolean", section.Enabled)...)
	serverURL, urlIssues := validateURL("dispatch.serverUrl", section.ServerURL)
	issues = append(issues, urlIssues...)
	issues = append(issues, mistyped("dispatch.token", "string", section.Token)...)
	return &DispatchConfig{ServerURL: serverURL}, issues
}

func validateServers(field string, m member[[]string]) ([]string, []string) {
	issues := mistyped(field, "string array", m)
	urls := m.Value
	for i, natsURL := range urls {
		urls[i] = strings.TrimSpace(natsURL)
		if urls[i] == "" {
			issues = append(issues, fmt.Sprintf("%s.%d: must not be empty", field, i))
		}
	}
	return urls, issues
}

func validateEnvoy(m member[envoySection]) (EnvoySection, []string) {
	if m.Mistyped {
		return EnvoySection{}, []string{"envoy: Expected object"}
	}
	section := m.Value
	issues := unrecognized("envoy", section.Unknown.inOrder)
	issues = append(issues, mistyped("envoy.enabled", "boolean", section.Enabled)...)
	_, urlIssues := validateURL("envoy.url", section.URL)
	issues = append(issues, urlIssues...)
	natsURLs, serverIssues := validateServers("envoy.natsUrls", section.NatsURLs)
	issues = append(issues, serverIssues...)
	_, nativeIssues := validateServers("envoy.nativeNatsUrls", section.NativeNatsURLs)
	issues = append(issues, nativeIssues...)
	issues = append(issues, mistyped("envoy.token", "string", section.Token)...)
	issues = append(issues, mistyped("envoy.natsSeed", "string", section.NatsSeed)...)
	issues = append(issues, mistyped("envoy.natsAuth", "string", section.NatsAuth)...)
	issues = append(issues, mistyped("envoy.inbound", "string", section.Inbound)...)
	return EnvoySection{NatsURLs: natsURLs}, issues
}

func mergeConfig(base, override *EnvoyConfig) *EnvoyConfig {
	out := *base
	if override.Dispatch != nil && override.Dispatch.ServerURL != "" {
		out.Dispatch = &DispatchConfig{ServerURL: override.Dispatch.ServerURL}
	}
	return &out
}
