package service

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsurl"
)

// The settings of fan-out's table (Settings), which ReadSettings alone reads.
const (
	// NATSURLsSetting is the NATS servers fan-out's storage user connects to.
	NATSURLsSetting = "ENVOY_FANOUT_NATS_URLS"
	// CredentialsFileSetting names the file holding fan-out's storage identity's user nkey seed.
	CredentialsFileSetting = "ENVOY_FANOUT_CREDENTIALS_FILE"
	// HTTPPortSetting is the port of /healthz, /readyz and /metrics.
	HTTPPortSetting = "ENVOY_FANOUT_HTTP_PORT"
	// HolderSetting is the replica's name, the pod's, the holder of its records.
	HolderSetting = "ENVOY_FANOUT_HOLDER"
	// MarksSetting is whether fan-out keeps the session marks.
	MarksSetting = "ENVOY_FANOUT_MARKS"
	// MarksOnObjectSetting names the stack's marks-on object (marksobject.ParseSetting).
	MarksOnObjectSetting = "ENVOY_MARKS_ON_OBJECT"
	// OwnerLanesSetting is the owner tokens whose marks fan-out takes, each owner with a lane of its
	// own (scan.MarksLoopConfig.OwnerLanes).
	OwnerLanesSetting = "ENVOY_FANOUT_OWNER_LANES"
	// SourceCheckSetting is whether each owner's core checks the publisher each envelope names
	// against the contracts' lane table before it copies a source (scan.Config.SourceCheck).
	SourceCheckSetting = "ENVOY_FANOUT_SOURCE_CHECK"
	// PartitionsSetting is the partition count.
	PartitionsSetting = "ENVOY_FANOUT_PARTITIONS"
	// BatchSetting is each partition's most decided sources above its committed checkpoint at once
	// (scan.Config.Batch).
	BatchSetting = "ENVOY_FANOUT_BATCH"
	// ContextCapSetting is the most contexts one session holds at once, which each copy's
	// Envoy-Session-Contexts keeps.
	ContextCapSetting = "ENVOY_FANOUT_CONTEXT_CAP"
	// ProjectsSetting is the projects partition 0's authority writer reads.
	ProjectsSetting = "ENVOY_FANOUT_PROJECTS"
	// CipherURLSetting is Cipher's base URL, and CipherTokenFileSetting names the file of the
	// projected token fan-out presents to it.
	CipherURLSetting       = "ENVOY_FANOUT_CIPHER_URL"
	CipherTokenFileSetting = "ENVOY_FANOUT_CIPHER_TOKEN_FILE"
	// DispatchURLSetting is Dispatch's base URL, and DispatchTokenFileSetting names the file of the
	// projected token fan-out presents to it.
	DispatchURLSetting       = "ENVOY_FANOUT_DISPATCH_URL"
	DispatchTokenFileSetting = "ENVOY_FANOUT_DISPATCH_TOKEN_FILE"
	// AgentInputAfterSetting is the agent-input cut, <source stream id>:<sequence>.
	AgentInputAfterSetting = "ENVOY_FANOUT_AGENT_INPUT_AFTER"
	// DrainLimitSetting is how long a stop may take.
	DrainLimitSetting = "ENVOY_FANOUT_DRAIN_LIMIT"
)

// The values of MarksSetting and SourceCheckSetting.
const (
	off = "off"
	on  = "on"
)

// The defaults and bounds of the table's rows.
const (
	defaultHTTPPort   = 8090
	defaultDrainLimit = 30 * time.Second
	minDrainLimit     = time.Second
	// minContextCap is catch-up's lower bound on its context cap, which fan-out's keeps, since it
	// copies only to contexts catch-up admitted: at least two contexts at once. The upper bound is
	// catch-up's too, listenerwire.CatchupSlotsMax, the slots of a session's context records.
	minContextCap = 2
)

// Settings is fan-out's settings table: every setting the program reads, each with its type,
// default, rule and when it is required. ReadSettings reads these names and no other.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: NATSURLsSetting, Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs", Required: "always", Description: "the NATS servers fan-out's storage user connects to"},
		{Name: CredentialsFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a user nkey seed", Required: "always", Description: "fan-out's storage identity"},
		{Name: HTTPPortSetting, Type: "port", Default: strconv.Itoa(defaultHTTPPort), RuleText: "1 to 65535", Description: "the port of /healthz, /readyz and /metrics"},
		{Name: HolderSetting, Type: "string", Default: "none", RuleText: "nonempty, no white space", Required: "always", Description: "the replica's name, its pod's, the holder of its owner records"},
		{Name: MarksSetting, Type: "word", Default: off, RuleText: off + " or " + on, Description: "whether each owner applies a new mark; the mark work goes on either way once wake-key reads"},
		{Name: MarksOnObjectSetting, Type: "object", Default: "unset, a failed read", RuleText: marksobject.SettingNone + " or gs://<bucket>/<name>; empty or unset is a failed read, under which no mark applies", Description: "the stack's marks-on object, which fan-out reads before it takes envoy_fanout's mark-family keys as its own"},
		{Name: OwnerLanesSetting, Type: "list", Default: "empty, every mark refused off", RuleText: fmt.Sprintf("comma-separated owner tokens, each 1 to %d bytes of [a-z0-9-]", native.MarkOwnerMaxBytes), Description: "the owners whose marks fan-out applies, each on an account of its own that imports its notifications.envoy.mark.owner.<owner>.* subjects"},
		{Name: SourceCheckSetting, Type: "word", Default: off, RuleText: off + " or " + on, Description: "whether each owner's core withholds a source whose envelope names a publisher the contracts' lane table refuses on its subject"},
		{Name: PartitionsSetting, Type: "integer", Default: "none", RuleText: fmt.Sprintf("whole number from 1 to %d", listenerwire.FanoutMaxPartitions), Required: "always", Description: "the partition count"},
		{Name: BatchSetting, Type: "integer", Default: "none", RuleText: "whole number, at least 1", Required: "always", Description: "the most decided sources each partition holds above its committed checkpoint at once"},
		{Name: ContextCapSetting, Type: "integer", Default: "none", RuleText: fmt.Sprintf("whole number from %d to %d", minContextCap, listenerwire.CatchupSlotsMax), Required: "always", Description: "the most contexts one session holds at once"},
		{Name: ProjectsSetting, Type: "list", Default: "none", RuleText: fmt.Sprintf("nonempty comma-separated project keys, each once, at most %d", listenerwire.FanoutWakeProjectsMax), Required: "always", Description: "the projects partition 0's authority writer reads"},
		{Name: CipherURLSetting, Type: "URL", Default: "none", RuleText: "http or https URL with a host", Required: "always", Description: "Cipher's base URL, which the authority writer reads"},
		{Name: CipherTokenFileSetting, Type: "file", Default: "none", RuleText: "readable file", Required: "always", Description: "the projected token the authority writer presents to Cipher"},
		{Name: DispatchURLSetting, Type: "URL", Default: "none", RuleText: "http or https URL with a host", Required: "always", Description: "Dispatch's base URL, whose membership answer the authority writer reads each project's visibility from"},
		{Name: DispatchTokenFileSetting, Type: "file", Default: "none", RuleText: "readable file", Required: "always", Description: "the projected token the authority writer presents to Dispatch"},
		{Name: AgentInputAfterSetting, Type: "position", Default: "unset, no agent-input source is routed", RuleText: "<source stream id>:<sequence>", Description: "the agent-input cut, above which the daemon's agent-input family is routed"},
		{Name: DrainLimitSetting, Type: "duration", Default: defaultDrainLimit.String(), RuleText: fmt.Sprintf("Go duration such as 30s, at least %s", minDrainLimit), Description: "how long a stop may take"},
	}
}

// Values are fan-out's settings as ReadSettings took them, each field its row's value.
type Values struct {
	NATSURLs          []string
	CredentialsFile   string
	HTTPPort          uint16
	Holder            string
	SourceCheck       bool
	Partitions        uint32
	Batch             int
	ContextCap        int
	Projects          []string
	CipherURL         string
	CipherTokenFile   string
	DispatchURL       string
	DispatchTokenFile string
	// AgentInputAfter is the agent-input cut; nil routes no agent-input source.
	AgentInputAfter *protocol.Position
	DrainLimit      time.Duration
	Marks           bool
	// MarksOnObject is the marks-on object's setting as written, "" for a failed read
	// (marksobject.New).
	MarksOnObject string
	// OwnerLanes are the owner tokens whose marks fan-out applies, none for every mark refused off.
	OwnerLanes []string
}

// ReadSettings takes fan-out's settings from environ, the process environment as os.Environ writes
// it, reading the names Settings lists and no other: a later entry of a name wins over an earlier
// one. A value that does not meet its row's rule, and a required row left unset, is an error naming
// the setting, never a fall back to a default. No error carries a credential or a file's path.
func ReadSettings(environ []string) (Values, error) {
	listed := map[string]bool{}
	for _, row := range Settings() {
		listed[row.Name] = true
	}
	set := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if ok && listed[name] {
			set[name] = value
		}
	}
	required := func(name, what string) (string, error) {
		raw, ok := set[name]
		if !ok || strings.TrimSpace(raw) == "" {
			return "", fmt.Errorf("%s is required: %s", name, what)
		}
		return raw, nil
	}
	v := Values{HTTPPort: defaultHTTPPort, DrainLimit: defaultDrainLimit}
	var err error
	if v.NATSURLs, err = readNATSURLs(set); err != nil {
		return Values{}, err
	}
	if v.CredentialsFile, err = required(CredentialsFileSetting, "name the file holding fan-out's user nkey seed"); err != nil {
		return Values{}, err
	}
	if err := checkSeedFile(v.CredentialsFile); err != nil {
		return Values{}, err
	}
	if raw, ok := set[HTTPPortSetting]; ok {
		if v.HTTPPort, err = serviceboot.ParsePort(HTTPPortSetting, raw); err != nil {
			return Values{}, err
		}
	}
	if v.Holder, err = required(HolderSetting, "the replica's name"); err != nil {
		return Values{}, err
	}
	if strings.ContainsFunc(v.Holder, unicode.IsSpace) {
		return Values{}, fmt.Errorf("invalid %s %q: want a name with no white space", HolderSetting, v.Holder)
	}
	if raw, ok := set[MarksSetting]; ok {
		switch raw {
		case on:
			v.Marks = true
		case off:
		default:
			return Values{}, fmt.Errorf("invalid %s %q: want %s or %s", MarksSetting, raw, off, on)
		}
	}
	if v.MarksOnObject = set[MarksOnObjectSetting]; v.MarksOnObject != "" {
		if _, err := marksobject.ParseSetting(v.MarksOnObject); err != nil {
			return Values{}, fmt.Errorf("invalid %s %q: want %s or gs://<bucket>/<name>", MarksOnObjectSetting, v.MarksOnObject, marksobject.SettingNone)
		}
	}
	if v.OwnerLanes, err = readOwnerLanes(set[OwnerLanesSetting]); err != nil {
		return Values{}, err
	}
	if raw, ok := set[SourceCheckSetting]; ok {
		switch raw {
		case on:
			v.SourceCheck = true
		case off:
		default:
			return Values{}, fmt.Errorf("invalid %s %q: want %s or %s", SourceCheckSetting, raw, off, on)
		}
	}
	raw, err := required(PartitionsSetting, fmt.Sprintf("the partition count, from 1 to %d", listenerwire.FanoutMaxPartitions))
	if err != nil {
		return Values{}, err
	}
	partitions, err := readWhole(raw)
	if err != nil || partitions < 1 || partitions > listenerwire.FanoutMaxPartitions {
		return Values{}, fmt.Errorf("invalid %s %q: want a whole number from 1 to %d", PartitionsSetting, raw, listenerwire.FanoutMaxPartitions)
	}
	v.Partitions = uint32(partitions)
	if raw, err = required(BatchSetting, "the most decided sources each partition holds above its committed checkpoint, at least 1"); err != nil {
		return Values{}, err
	}
	if v.Batch, err = readWhole(raw); err != nil || v.Batch < 1 {
		return Values{}, fmt.Errorf("invalid %s %q: want a whole number of at least 1", BatchSetting, raw)
	}
	if raw, err = required(ContextCapSetting, fmt.Sprintf("the context cap, from %d to %d", minContextCap, listenerwire.CatchupSlotsMax)); err != nil {
		return Values{}, err
	}
	if v.ContextCap, err = readWhole(raw); err != nil || v.ContextCap < minContextCap || v.ContextCap > listenerwire.CatchupSlotsMax {
		return Values{}, fmt.Errorf("invalid %s %q: want a whole number from %d to %d", ContextCapSetting, raw, minContextCap, listenerwire.CatchupSlotsMax)
	}
	if v.Projects, err = readProjects(set); err != nil {
		return Values{}, err
	}
	if v.CipherURL, v.CipherTokenFile, err = readService(set, CipherURLSetting, CipherTokenFileSetting, "Cipher"); err != nil {
		return Values{}, err
	}
	if v.DispatchURL, v.DispatchTokenFile, err = readService(set, DispatchURLSetting, DispatchTokenFileSetting, "Dispatch"); err != nil {
		return Values{}, err
	}
	if raw, ok := set[AgentInputAfterSetting]; ok {
		if v.AgentInputAfter, err = readPosition(raw); err != nil {
			return Values{}, err
		}
	}
	if raw, ok := set[DrainLimitSetting]; ok {
		if v.DrainLimit, err = serviceboot.ParseDuration(DrainLimitSetting, raw, minDrainLimit); err != nil {
			return Values{}, err
		}
	}
	return v, nil
}

// ReadSeed is the user nkey seed v's credentials file holds, which signs for each of fan-out's
// NATS connections.
func ReadSeed(v Values) (string, error) {
	contents, err := os.ReadFile(v.CredentialsFile)
	if err != nil {
		return "", fmt.Errorf("%s names a file that cannot be read", CredentialsFileSetting)
	}
	seed := strings.TrimSpace(string(contents))
	clear(contents)
	return seed, nil
}

// readService reads from set a service's base URL under urlSetting, required and an http or https
// URL with a host, and the file of the projected token fan-out presents to it under tokenSetting,
// required and a file that can be read. A refusal names the setting, never its value.
func readService(set map[string]string, urlSetting, tokenSetting, service string) (baseURL, tokenFile string, err error) {
	if baseURL = set[urlSetting]; strings.TrimSpace(baseURL) == "" {
		return "", "", fmt.Errorf("%s is required: %s's base URL", urlSetting, service)
	}
	if parsed, err := url.Parse(baseURL); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", "", fmt.Errorf("invalid %s: want an http or https URL with a host", urlSetting)
	}
	if tokenFile = set[tokenSetting]; strings.TrimSpace(tokenFile) == "" {
		return "", "", fmt.Errorf("%s is required: name the file of the projected token fan-out presents to %s", tokenSetting, service)
	}
	if _, err := os.Stat(tokenFile); err != nil {
		return "", "", fmt.Errorf("%s names a file that cannot be read", tokenSetting)
	}
	return baseURL, tokenFile, nil
}

// readNATSURLs reads NATSURLsSetting from set: required, and each server URL one nats.go reads as
// written (natsurl.Check) with a NATS scheme, a host and, where it names one, a port from 1 to
// 65535 (serviceboot.ParsePort). A refusal names a URL by its position alone, since a URL can carry
// a credential.
func readNATSURLs(set map[string]string) ([]string, error) {
	raw := set[NATSURLsSetting]
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("%s is required: the NATS servers, comma-separated", NATSURLsSetting)
	}
	urls, position, reason := natsurl.Check(strings.Split(raw, ","))
	if reason != "" {
		return nil, fmt.Errorf("%s entry %d: %s", NATSURLsSetting, position, reason)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("%s must name at least one server", NATSURLsSetting)
	}
	for i, server := range urls {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("%s entry %d is not a server URL", NATSURLsSetting, i+1)
		}
		switch parsed.Scheme {
		case "nats", "tls", "ws", "wss":
		default:
			return nil, fmt.Errorf("%s entry %d has no NATS scheme (nats, tls, ws or wss)", NATSURLsSetting, i+1)
		}
		if port := parsed.Port(); port != "" {
			if _, err := serviceboot.ParsePort(NATSURLsSetting, port); err != nil {
				return nil, fmt.Errorf("%s entry %d has a port outside 1 to 65535", NATSURLsSetting, i+1)
			}
		}
	}
	return urls, nil
}

// checkSeedFile refuses path unless it names a readable file holding a user nkey seed. A file that
// cannot be read is named by the setting alone, never by its path, which can be where a person
// pasted the seed itself.
func checkSeedFile(path string) error {
	contents, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%s names a file that cannot be read", CredentialsFileSetting)
	}
	defer clear(contents)
	key, err := nkeys.FromSeed(bytes.TrimSpace(contents))
	if err != nil {
		return fmt.Errorf("%s names a file that holds no nkey seed", CredentialsFileSetting)
	}
	defer key.Wipe()
	if public, err := key.PublicKey(); err != nil || !nkeys.IsValidPublicUserKey(public) {
		return fmt.Errorf("%s names a file whose nkey seed is not a user's", CredentialsFileSetting)
	}
	return nil
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// readProjects reads ProjectsSetting from set: each a project key, refused or taken as the authority
// writer refuses or takes its list (store.CheckAuthorityProjects), and at most
// listenerwire.FanoutWakeProjectsMax of them, the owed projects one session's wake key holds, so a
// longer list waits until the wake key's storage row is sized for it.
func readProjects(set map[string]string) ([]string, error) {
	raw := set[ProjectsSetting]
	var projects []string
	if strings.TrimSpace(raw) != "" {
		for i, project := range strings.Split(raw, ",") {
			project = strings.TrimSpace(project)
			if !projectKey.MatchString(project) {
				return nil, fmt.Errorf("invalid %s entry %d %q: want a project key", ProjectsSetting, i+1, project)
			}
			projects = append(projects, project)
		}
	}
	if err := store.CheckAuthorityProjects(projects); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", ProjectsSetting, err)
	}
	if len(projects) > listenerwire.FanoutWakeProjectsMax {
		return nil, fmt.Errorf("invalid %s: it names %d projects, above the %d one session's wake key holds; the wake key's row of envoy_fanout's storage must grow first",
			ProjectsSetting, len(projects), listenerwire.FanoutWakeProjectsMax)
	}
	return projects, nil
}

var ownerToken = regexp.MustCompile(fmt.Sprintf(`^[a-z0-9-]{1,%d}$`, native.MarkOwnerMaxBytes))

// readOwnerLanes reads raw, the value of OwnerLanesSetting: none where it is empty, and otherwise
// each comma-separated entry an owner token, the mark subject's <owner>.
func readOwnerLanes(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	owners := strings.Split(raw, ",")
	for i, owner := range owners {
		if !ownerToken.MatchString(owner) {
			return nil, fmt.Errorf("invalid %s entry %d %q: want 1 to %d bytes of [a-z0-9-]", OwnerLanesSetting, i+1, owner, native.MarkOwnerMaxBytes)
		}
	}
	return owners, nil
}

// readPosition reads raw, the value of AgentInputAfterSetting, as <source stream id>:<sequence>.
func readPosition(raw string) (*protocol.Position, error) {
	stream, seq, ok := strings.Cut(raw, ":")
	n, valid := native.ParseSequence(seq)
	if !ok || !native.ValidStreamID(stream) || !valid {
		return nil, fmt.Errorf("invalid %s %q: want <source stream id>:<sequence>", AgentInputAfterSetting, raw)
	}
	return &protocol.Position{StreamID: stream, Seq: n}, nil
}

// errNotWhole is readWhole's refusal of text that is not decimal digits alone.
var errNotWhole = errors.New("not a whole number")

// readWhole reads raw as decimal digits alone, with no sign, space or other character.
func readWhole(raw string) (int, error) {
	if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, errNotWhole
	}
	return strconv.Atoi(raw)
}
