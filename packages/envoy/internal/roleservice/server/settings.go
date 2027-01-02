package server

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	urlsSetting       = "NATS_URLS"
	nativeURLsSetting = "NATIVE_NATS_URLS"
	remoteSetting     = "ENVOY_ALLOW_REMOTE_NATS"
	listenSetting     = "ENVOY_ROLE_LISTEN_ADDR"
	trustedSetting    = "ENVOY_ROLE_TRUSTED_SCOPES"
	defaultListen     = ":9040"
)

// Settings is every setting that the role service reads.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: urlsSetting, Type: "URL list", Default: "none", Required: "always", RuleText: "comma-separated NATS server URLs with no credential in them", Description: "the NATS servers"},
		{Name: nativeURLsSetting, Type: "URL list", Default: "unset", RuleText: "as " + urlsSetting + ", and none of its servers; unset or empty is one set of servers", Description: "the second of two sets of NATS servers"},
		{Name: natscred.ServiceTokenFileEnvVar, Type: "file", Default: "unset", Required: "unless " + natscred.ServiceGoogleAudienceEnvVar + " is set", RuleText: "one of the two alone; the file may appear after the start", Description: "the file of the service's own identity token for NATS"},
		{Name: natscred.ServiceGoogleAudienceEnvVar, Type: "string", Default: "unset", Required: "unless " + natscred.ServiceTokenFileEnvVar + " is set", RuleText: "one of the two alone", Description: "the audience of the service's Google identity token for NATS"},
		{Name: remoteSetting, Type: "boolean", Default: "unset", RuleText: "1 allows a NATS server on another machine", Description: "whether the NATS servers may be remote"},
		{Name: listenSetting, Type: "listen address", Default: defaultListen, RuleText: "host:port; decimal port 1 to 65535", Description: "the HTTP address of the health, readiness and metrics routes"},
		{Name: bus.SenderMessagesPerMinuteEnvVar, Type: "integer", Default: "0", RuleText: fmt.Sprintf("0 to %d; 0 is no limit", bus.MaxSenderMessagesPerMinute), Description: "how many messages one session may send in a minute"},
		{Name: bus.SenderMessageBurstEnvVar, Type: "integer", Default: "the rate", RuleText: "at least 1, beside a rate alone", Description: "how many of them it may send at once"},
		{Name: trustedSetting, Type: "JSON array", Default: "[]", RuleText: "rows of kind, identity and scope; kind daemon or operator; a daemon's identity is its project's token; one row for each identity; no on_behalf_of, which is <kind>:<identity>", Description: "the scope of each daemon and operator that sends as itself"},
	}
}

type serviceIdentity struct{ kind, identity string }

// TrustedScopes is the configured scope of each daemon and operator, which send as themselves.
type TrustedScopes map[serviceIdentity]native.CanonicalScope

func (s TrustedScopes) scopeOf(caller native.RoleServiceCaller) *native.CanonicalScope {
	if caller.Kind == native.RoleCallerDispatch {
		scope, err := native.RoleServiceDispatchScope(caller.Identity)
		if err != nil {
			return nil
		}
		return &scope
	}
	scope, found := s[serviceIdentity{caller.Kind, caller.Identity}]
	if !found {
		return nil
	}
	return &scope
}

// Values is what the settings say.
type Values struct {
	NATSURLs       []string
	NativeNATSURLs []string
	Listen         string
	Trusted        TrustedScopes
	Limit          ratelimit.Limit
	credential     natscred.TokenReader
}

// ReadSettings reads the settings from environ, in the form of os.Environ.
func ReadSettings(environ []string) (Values, error) {
	set := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		set[name] = value
	}
	values := Values{Listen: defaultListen}
	var err error
	if values.NATSURLs, err = readServers(urlsSetting, set); err != nil {
		return Values{}, err
	}
	if len(values.NATSURLs) == 0 {
		return Values{}, fmt.Errorf("%s is required", urlsSetting)
	}
	if values.NativeNATSURLs, err = readNativeServers(set, values.NATSURLs); err != nil {
		return Values{}, err
	}
	file, audience := strings.TrimSpace(set[natscred.ServiceTokenFileEnvVar]), strings.TrimSpace(set[natscred.ServiceGoogleAudienceEnvVar])
	switch {
	case (file == "") == (audience == ""):
		return Values{}, fmt.Errorf("set one of %s and %s", natscred.ServiceTokenFileEnvVar, natscred.ServiceGoogleAudienceEnvVar)
	case file != "":
		values.credential = natscred.ServiceFile(file, natscred.ServiceTokenFileEnvVar)
	default:
		values.credential = natscred.ServiceGoogle(audience, natscred.ServiceGoogleAudienceEnvVar)
	}
	if listen, ok := set[listenSetting]; ok {
		values.Listen = listen
	}
	_, port, err := net.SplitHostPort(values.Listen)
	if err != nil {
		return Values{}, fmt.Errorf("%s: want host:port", listenSetting)
	}
	if _, err := serviceboot.ParsePort(listenSetting, port); err != nil {
		return Values{}, err
	}
	if values.Limit, err = readLimit(set[bus.SenderMessagesPerMinuteEnvVar], set[bus.SenderMessageBurstEnvVar]); err != nil {
		return Values{}, err
	}
	if table, ok := set[trustedSetting]; ok {
		if values.Trusted, err = readTrustedScopes([]byte(table)); err != nil {
			return Values{}, fmt.Errorf("%s: %w", trustedSetting, err)
		}
	}
	return values, nil
}

func readServers(setting string, set map[string]string) ([]string, error) {
	urls, position, reason := natsurl.Check(strings.Split(set[setting], ","))
	switch {
	case reason != "":
		return nil, fmt.Errorf("%s entry %d: %s", setting, position, reason)
	case slices.ContainsFunc(urls, func(server string) bool { return strings.Contains(server, "@") }):
		return nil, fmt.Errorf("%s holds a credential: the service connects as its own identity alone", setting)
	}
	if remote := slices.IndexFunc(urls, func(server string) bool { return !natsurl.LocalNATSURL(server) }); remote >= 0 && set[remoteSetting] != "1" {
		return nil, fmt.Errorf("%s entry %d is on another machine, which wants %s=1", setting, remote+1, remoteSetting)
	}
	return urls, nil
}

func readNativeServers(set map[string]string, todays []string) ([]string, error) {
	if strings.TrimSpace(set[nativeURLsSetting]) == "" {
		return nil, nil
	}
	urls, err := readServers(nativeURLsSetting, set)
	if err != nil {
		return nil, err
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("%s is set and names no server: give the NATS URLs, comma separated, or leave it empty", nativeURLsSetting)
	}
	taken := map[string]bool{}
	for _, today := range natsurl.Named(todays) {
		taken[addressOf(today)] = true
	}
	for i, server := range natsurl.Named(urls) {
		if taken[addressOf(server)] {
			return nil, fmt.Errorf("%s entry %d is an address of %s too: name each server in the list of its own set alone", nativeURLsSetting, i+1, urlsSetting)
		}
	}
	return urls, nil
}

func addressOf(server string) string {
	parsed, err := url.Parse(server)
	if err != nil {
		return server
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "localhost" {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	return net.JoinHostPort(host, cmp.Or(parsed.Port(), map[string]string{"ws": "80", "wss": "443"}[parsed.Scheme], "4222"))
}

func readLimit(rate, burst string) (ratelimit.Limit, error) {
	perMinute, err := wholeNumber(bus.SenderMessagesPerMinuteEnvVar, rate, 0, 0, bus.MaxSenderMessagesPerMinute)
	if err != nil {
		return ratelimit.Limit{}, err
	}
	if perMinute == 0 {
		if strings.TrimSpace(burst) != "" {
			return ratelimit.Limit{}, fmt.Errorf("%s has no meaning without a rate in %s", bus.SenderMessageBurstEnvVar, bus.SenderMessagesPerMinuteEnvVar)
		}
		return ratelimit.Limit{}, nil
	}
	atOnce, err := wholeNumber(bus.SenderMessageBurstEnvVar, burst, perMinute, 1, math.MaxInt32)
	return ratelimit.Limit{Every: time.Minute / time.Duration(perMinute), Burst: atOnce}, err
}

func wholeNumber(name, text string, unset, least, most int) (int, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return unset, nil
	}
	value, err := strconv.Atoi(text)
	if err != nil || value < least || value > most {
		return 0, fmt.Errorf("%s: want a whole number from %d to %d", name, least, most)
	}
	return value, nil
}

type trustedRow struct {
	Kind     string `json:"kind"`
	Identity string `json:"identity"`
	Scope    struct {
		Scope             *string         `json:"scope"`
		ReadOnly          *bool           `json:"read_only"`
		ApproveOnly       *bool           `json:"approve_only"`
		Projects          *[]string       `json:"projects"`
		Owner             string          `json:"owner"`
		BindingGeneration *uint64         `json:"binding_generation"`
		OnBehalfOf        json.RawMessage `json:"on_behalf_of"`
	} `json:"scope"`
}

func (r trustedRow) canonicalScope() (native.CanonicalScope, error) {
	stated := r.Scope
	if stated.OnBehalfOf != nil {
		return native.CanonicalScope{}, errors.New("its scope states on_behalf_of, which the service makes from the row's kind and identity")
	}
	if stated.Scope == nil || stated.ReadOnly == nil || stated.ApproveOnly == nil || stated.Projects == nil || stated.BindingGeneration == nil {
		return native.CanonicalScope{}, errors.New("its scope wants scope, read_only, approve_only, projects and binding_generation")
	}
	scope := native.CanonicalScope{
		Scope: *stated.Scope, ReadOnly: *stated.ReadOnly, ApproveOnly: *stated.ApproveOnly, Projects: *stated.Projects,
		Owner: stated.Owner, BindingGeneration: *stated.BindingGeneration, OnBehalfOf: native.RoleServiceOnBehalfOf(r.Kind, r.Identity),
	}
	_, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &scope})
	return scope, err
}

func checkDaemon(identity string, scope native.CanonicalScope) error {
	if len(scope.Projects) != 1 {
		return errors.New("a daemon's scope names its one project")
	}
	if scope.Scope != native.RoleScopeNamed {
		return fmt.Errorf("a daemon's scope is %s, not %s", native.RoleScopeNamed, scope.Scope)
	}
	token, err := listenerwire.LegionProjectToken(scope.Projects[0])
	if err != nil {
		return err
	}
	if identity != token {
		return fmt.Errorf("the daemon of project %s is named %q, its project's token", scope.Projects[0], token)
	}
	return nil
}

func readTrustedScopes(table []byte) (TrustedScopes, error) {
	var rows []trustedRow
	decoder := json.NewDecoder(bytes.NewReader(table))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil || rows == nil || decoder.More() {
		return nil, errors.New("want a JSON array of rows that hold kind, identity and scope alone")
	}
	scopes := make(TrustedScopes, len(rows))
	for i, row := range rows {
		switch row.Kind {
		case native.RoleCallerSession, native.RoleCallerListener:
			return nil, fmt.Errorf("row %d: a %s proves its own scope", i+1, row.Kind)
		case native.RoleCallerDispatch:
			return nil, fmt.Errorf("row %d: take the row out: the auth service proves which dispatch sends, and each may send to every project", i+1)
		}
		if _, err := native.RoleSendSubject(row.Kind, row.Identity, ""); err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		scope, err := row.canonicalScope()
		if err == nil && row.Kind == native.RoleCallerDaemon {
			err = checkDaemon(row.Identity, scope)
		}
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		key := serviceIdentity{row.Kind, row.Identity}
		if _, twice := scopes[key]; twice {
			return nil, fmt.Errorf("row %d names %s %s a second time", i+1, row.Kind, row.Identity)
		}
		scopes[key] = scope
	}
	return scopes, nil
}
