// Package config loads envoy.json, the configuration file the Dispatch and Envoy clients and the
// Dispatch server share. The user file, ${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json, is
// shallow-merged with the checkout's file, <cwd>/.envoy/envoy.json, the checkout's dispatch keys
// winning. A checkout's file may hold no envoy section: a cloned repository does not choose the
// NATS servers a process connects to.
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
	"slices"
	"strings"
	"syscall"
)

// DispatchConfig is what the server reads of the `dispatch` section of envoy.json: its URL.
type DispatchConfig struct {
	ServerURL string
}

// EnvoySection is what the server reads of the `envoy` section of envoy.json: its NATS URLs,
// whatever `enabled` says, since `enabled` switches a session's Envoy and not the server's.
type EnvoySection struct {
	NatsURLs []string
}

// EnvoyConfig is what the server reads of envoy.json. Other top-level keys are allowed and not
// read.
type EnvoyConfig struct {
	Dispatch *DispatchConfig
	Envoy    EnvoySection
	// Warnings names each file Load found and did not read: a checkout's .opencode/envoy.json while
	// the checkout has no .envoy/envoy.json.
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
	CWD     string
	HomeDir string
	// DeviceOf answers the device a directory is on, false when it cannot be read; nil reads
	// stat's. Load compares devices so that no notice gives a mv across filesystems (moveFix).
	DeviceOf func(directory string) (uint64, bool)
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
		// The old file is the user's only beside its own directory: an XDG_CONFIG_HOME naming another
		// directory is not where it belongs.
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

// exists reports a file at path.
func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// statDevice is the device stat gives for directory, false when it cannot be read.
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

// moveFix is what to do with oldPath, which is not read, so that newPath holds it: the mv, unless
// the old file's directory and the nearest existing ancestor of the new file's directory are on
// different devices (as for a directory an agent box bind-mounts from its host). There a mv would
// move the host's file into the box's own filesystem, so it names the file to create and says to
// move the old one on the machine that owns it, with no command.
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

// refuseOpenCodeUserFile refuses a user file still at oldPath, which nothing reads, while none is
// at userPath, naming both and what to do (moveFix).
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

// applyEnvironmentOverrides applies DISPATCH_SERVER_URL and NATS_URLS. A refusal of either names
// the variable, and a NATS_URLS entry by its position, never the value: a URL's userinfo is where
// a person writes a credential, and these refusals reach Dispatch's log and natstail's stderr.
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

// natsURLs is raw split on its commas, each entry trimmed; an empty entry is refused by its
// position alone.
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

// fileKind says which envoy.json a read is for.
type fileKind int

const (
	// userKind is the user's own envoy.json, which may hold both sections.
	userKind fileKind = iota
	// checkoutKind is a checkout's .envoy/envoy.json, which may hold a dispatch section alone.
	checkoutKind
)

// readConfigFile reads one envoy.json, or nil when there is none: a missing file, or a path through
// a regular file (a repository with a file named .envoy). A checkout's file names userPath, the user
// file, where the envoy section it may not hold belongs.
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

// envoyFile is one envoy.json as decodeFile reads it: each member Dispatch knows, in its Go type.
// Every other top-level member is another program's, and is skipped unread.
type envoyFile struct {
	Schema member[string]
	// NatsURLs is whether the file holds a top-level natsUrls. The NATS URLs are envoy.natsUrls, so
	// it is refused whatever it holds, and its value is skipped unread.
	NatsURLs bool
	Dispatch member[dispatchSection]
	Envoy    member[envoySection]
}

// dispatchSection is the `dispatch` section. The server reads serverUrl alone: enabled and token
// are a session's, which the clients resolve (packages/envoy-client).
type dispatchSection struct {
	Enabled   member[bool]
	ServerURL member[string]
	Token     member[string]
	// Unknown names each member the section does not have, once, in the file's order.
	Unknown []string
}

// envoySection is the `envoy` section. The server reads natsUrls alone: the other members are a
// session's, which its own client reads (packages/envoy-client, envoySettings).
type envoySection struct {
	Enabled  member[bool]
	URL      member[string]
	NatsURLs member[[]string]
	Token    member[string]
	NatsSeed member[string]
	// NatsAuth names the credential a session's NATS connection presents.
	NatsAuth member[string]
	// Inbound names how a session takes its inbound messages: `nats`, or `listener`, the
	// listener's relay socket.
	Inbound member[string]
	// Unknown names each member the section does not have, once, in the file's order.
	Unknown []string
}

// member is one member of envoy.json that Dispatch knows: Set when the file holds it, and its
// Value. Mistyped is a value of another JSON type than Value's, null included, which every member
// refuses, as the clients' schema does; such a value is not read, except that a string array keeps
// each element of another type as "".
type member[T any] struct {
	Set      bool
	Mistyped bool
	Value    T
}

// decodeFile decodes data, one envoy.json, in one pass: it reads each member Dispatch knows once,
// into its field's type, and skips every other value unread. It reads the file as the clients'
// readFile and JSON.parse do: a name matches only in its own letters, an object that gives a name
// two times holds its last value, and a byte of a string that is not UTF-8 reads as U+FFFD. Its
// error is the file's JSON syntax: a *jsontext.SyntacticError, or io.EOF for a file with no value.
func decodeFile(data []byte) (member[envoyFile], error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	file, err := decodeValue(dec, "{", readFile)
	if err != nil {
		return member[envoyFile]{}, placeError(dec, data, err)
	}
	if dec.PeekKind() != 0 {
		// The decoder reads a stream of values; a file holds one.
		return member[envoyFile]{}, &jsontext.SyntacticError{ByteOffset: skipSpace(data, dec.InputOffset()), Err: errors.New("text after the JSON value")}
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return member[envoyFile]{}, err
	}
	return file, nil
}

// placeError places err, the decoder's refusal, where the TS validator places it
// (envoy-client/src/json-position.ts) in the two cases where the decoder does not: an object's name
// that is not a string, which the decoder reads whole before it refuses it, and the closer after a
// trailing comma, where the decoder refuses the comma. Each is placed at its own first byte.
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

// skipSpace is the offset of the first byte of data from at on that is not JSON whitespace.
func skipSpace(data []byte, at int64) int64 {
	for at < int64(len(data)) && strings.IndexByte(" \t\r\n", data[at]) >= 0 {
		at++
	}
	return at
}

// decodeValue reads the value at dec into a member: with read when the value's kind is one of
// kinds, and any other value, null included, is skipped and Mistyped.
func decodeValue[T any](dec *jsontext.Decoder, kinds string, read func(*jsontext.Decoder) (T, error)) (member[T], error) {
	if strings.IndexByte(kinds, byte(dec.PeekKind())) < 0 {
		return member[T]{Set: true, Mistyped: true}, dec.SkipValue()
	}
	value, err := read(dec)
	return member[T]{Set: true, Value: value}, err
}

// decodeObject reads the object at dec, giving each member's name to decodeMember, which reads or
// skips its value.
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
			section.Unknown = addName(section.Unknown, name)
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
		case "token":
			section.Token, err = decodeValue(dec, `"`, readString)
		case "natsSeed":
			section.NatsSeed, err = decodeValue(dec, `"`, readString)
		case "natsAuth":
			section.NatsAuth, err = decodeValue(dec, `"`, readString)
		case "inbound":
			section.Inbound, err = decodeValue(dec, `"`, readString)
		default:
			section.Unknown = addName(section.Unknown, name)
			err = dec.SkipValue()
		}
		return err
	})
	return section, err
}

// decodeStrings reads a string array into a member. An element that is null reads as "", which is
// refused as empty, and so does an element of another type, which makes the member Mistyped too.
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

// addName adds name to names unless names holds it.
func addName(names []string, name string) []string {
	if slices.Contains(names, name) {
		return names
	}
	return append(names, name)
}

// jsonError places err, the syntax error decodeFile met in data, by line and column: at the first
// byte of the text the decoder refused, or at the last byte of a file that ends too soon. It quotes
// none of data: the decoder's own message quotes the text it stopped at, which can be the start of
// an unquoted token or seed.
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

// parseAndValidate mirrors the TS validator (envoy-client/src/envoy-config.ts): an object at the
// top, type checks with null refused, unknown-key rejection under dispatch and envoy, http(s) URLs,
// non-empty NATS URLs, the refusal of the top-level natsUrls, which is envoy.natsUrls, and, for a
// checkout's file, the refusal of any envoy section, naming userPath, the user file it belongs in.
// It names every fault of the file.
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

// mistyped refuses m, field's member, when its value is null or of another type than want.
func mistyped[T any](field, want string, m member[T]) []string {
	if m.Mistyped {
		return []string{field + ": Expected " + want}
	}
	return nil
}

// unrecognized refuses each name of a section the section does not have.
func unrecognized(section string, names []string) []string {
	issues := make([]string, 0, len(names))
	for _, name := range names {
		issues = append(issues, section+"."+name+": Unrecognized key")
	}
	return issues
}

// validateURL reads a section's URL member, as the TS validator reads it: an absolute http or
// https URL with a host.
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
	issues := unrecognized("dispatch", section.Unknown)
	issues = append(issues, mistyped("dispatch.enabled", "boolean", section.Enabled)...)
	serverURL, urlIssues := validateURL("dispatch.serverUrl", section.ServerURL)
	issues = append(issues, urlIssues...)
	issues = append(issues, mistyped("dispatch.token", "string", section.Token)...)
	return &DispatchConfig{ServerURL: serverURL}, issues
}

func validateEnvoy(m member[envoySection]) (EnvoySection, []string) {
	if m.Mistyped {
		return EnvoySection{}, []string{"envoy: Expected object"}
	}
	section := m.Value
	issues := unrecognized("envoy", section.Unknown)
	issues = append(issues, mistyped("envoy.enabled", "boolean", section.Enabled)...)
	_, urlIssues := validateURL("envoy.url", section.URL)
	issues = append(issues, urlIssues...)
	issues = append(issues, mistyped("envoy.natsUrls", "string array", section.NatsURLs)...)
	natsURLs := section.NatsURLs.Value
	for i, natsURL := range natsURLs {
		natsURLs[i] = strings.TrimSpace(natsURL)
		if natsURLs[i] == "" {
			issues = append(issues, fmt.Sprintf("envoy.natsUrls.%d: must not be empty", i))
		}
	}
	issues = append(issues, mistyped("envoy.token", "string", section.Token)...)
	issues = append(issues, mistyped("envoy.natsSeed", "string", section.NatsSeed)...)
	issues = append(issues, mistyped("envoy.natsAuth", "string", section.NatsAuth)...)
	issues = append(issues, mistyped("envoy.inbound", "string", section.Inbound)...)
	return EnvoySection{NatsURLs: natsURLs}, issues
}

// mergeConfig overlays a checkout's file on the user file: its dispatch.serverUrl, when it names
// one. A checkout's file holds no envoy section (parseAndValidate), so the user file's stands.
func mergeConfig(base, override *EnvoyConfig) *EnvoyConfig {
	out := *base
	if override.Dispatch != nil && override.Dispatch.ServerURL != "" {
		out.Dispatch = &DispatchConfig{ServerURL: override.Dispatch.ServerURL}
	}
	return &out
}
