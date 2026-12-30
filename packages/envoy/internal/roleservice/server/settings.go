package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	urlsSetting    = "NATS_URLS"
	remoteSetting  = "ENVOY_ALLOW_REMOTE_NATS"
	listenSetting  = "ENVOY_ROLE_LISTEN_ADDR"
	trustedSetting = "ENVOY_ROLE_TRUSTED_SCOPES"
	defaultListen  = ":9040"
)

// Settings is every setting that the role service reads.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: urlsSetting, Type: "URL list", Default: "none", Required: "always", RuleText: "comma-separated NATS server URLs with no credential in them", Description: "the NATS servers"},
		{Name: natscred.ServiceTokenFileEnvVar, Type: "file", Default: "unset", Required: "unless " + natscred.ServiceGoogleAudienceEnvVar + " is set", RuleText: "one of the two alone; the file may appear after the start", Description: "the file of the service's own identity token for NATS"},
		{Name: natscred.ServiceGoogleAudienceEnvVar, Type: "string", Default: "unset", Required: "unless " + natscred.ServiceTokenFileEnvVar + " is set", RuleText: "one of the two alone", Description: "the audience of the service's Google identity token for NATS"},
		{Name: remoteSetting, Type: "boolean", Default: "unset", RuleText: "1 allows a NATS server on another machine", Description: "whether the NATS servers may be remote"},
		{Name: listenSetting, Type: "listen address", Default: defaultListen, RuleText: "host:port; decimal port 1 to 65535", Description: "the HTTP address of the health, readiness and metrics routes"},
		{Name: bus.SenderMessagesPerMinuteEnvVar, Type: "integer", Default: "0", RuleText: fmt.Sprintf("0 to %d; 0 is no limit", bus.MaxSenderMessagesPerMinute), Description: "how many messages one session may send in a minute"},
		{Name: bus.SenderMessageBurstEnvVar, Type: "integer", Default: "the rate", RuleText: "at least 1, beside a rate alone", Description: "how many of them it may send at once"},
		{Name: trustedSetting, Type: "JSON array", Default: "[]", RuleText: "rows of kind, identity and scope; kind dispatch, daemon or operator; the identity is the one in the service's BROKER_NATS_SERVICES entry; one row for each identity", Description: "the scope of each service that sends as itself"},
	}
}

type serviceIdentity struct{ kind, identity string }

// TrustedScopes is the configured scope of each service that sends as itself.
type TrustedScopes map[serviceIdentity]native.CanonicalScope

func (s TrustedScopes) scopeOf(caller native.RoleServiceCaller) *native.CanonicalScope {
	scope, found := s[serviceIdentity{caller.Kind, caller.Identity}]
	if !found {
		return nil
	}
	return &scope
}

// Values is what the settings say.
type Values struct {
	NATSURLs    []string
	Listen      string
	Trusted     TrustedScopes
	Limit       senderbudget.Limit
	credential  natscred.TokenReader
	allowRemote string
}

func (v Values) lookup(name string) (string, bool) {
	return v.allowRemote, name == remoteSetting && v.allowRemote != ""
}

// ReadSettings reads the settings from environ, in the form of os.Environ.
func ReadSettings(environ []string) (Values, error) {
	set := map[string]string{}
	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		set[name] = value
	}
	values := Values{Listen: defaultListen, allowRemote: set[remoteSetting]}
	urls, position, reason := natsurl.Check(strings.Split(set[urlsSetting], ","))
	switch {
	case reason != "":
		return Values{}, fmt.Errorf("%s entry %d: %s", urlsSetting, position, reason)
	case len(urls) == 0:
		return Values{}, fmt.Errorf("%s is required", urlsSetting)
	case slices.ContainsFunc(urls, func(url string) bool { return strings.Contains(url, "@") }):
		return Values{}, fmt.Errorf("%s holds a credential: the service connects as its own identity alone", urlsSetting)
	}
	values.NATSURLs = urls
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

func readLimit(rate, burst string) (senderbudget.Limit, error) {
	var limit senderbudget.Limit
	for _, setting := range []struct {
		name, text string
		value      *int
	}{{bus.SenderMessagesPerMinuteEnvVar, rate, &limit.PerMinute}, {bus.SenderMessageBurstEnvVar, burst, &limit.Burst}} {
		text := strings.TrimSpace(setting.text)
		if text == "" {
			continue
		}
		value, err := strconv.Atoi(text)
		if err != nil {
			return senderbudget.Limit{}, fmt.Errorf("%s: want a whole number", setting.name)
		}
		*setting.value = value
	}
	if strings.TrimSpace(burst) == "" {
		limit.Burst = limit.PerMinute
	}
	if _, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil); err != nil {
		return senderbudget.Limit{}, fmt.Errorf("%s and %s: %w", bus.SenderMessagesPerMinuteEnvVar, bus.SenderMessageBurstEnvVar, err)
	}
	return limit, nil
}

func readTrustedScopes(table []byte) (TrustedScopes, error) {
	var rows []struct {
		Kind     string          `json:"kind"`
		Identity string          `json:"identity"`
		Scope    json.RawMessage `json:"scope"`
	}
	decoder := json.NewDecoder(bytes.NewReader(table))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil || rows == nil || decoder.More() {
		return nil, errors.New("want a JSON array of rows that hold kind, identity and scope alone")
	}
	scopes := make(TrustedScopes, len(rows))
	for i, row := range rows {
		if row.Kind == native.RoleCallerSession || row.Kind == native.RoleCallerListener {
			return nil, fmt.Errorf("row %d: a %s proves its own scope", i+1, row.Kind)
		}
		if _, err := native.RoleSendSubject(row.Kind, row.Identity, ""); err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		authority, err := native.DecodeRoleRequestAuthority(slices.Concat([]byte(`{"scope":`), row.Scope, []byte("}")))
		if err != nil {
			return nil, fmt.Errorf("row %d: %w", i+1, err)
		}
		key := serviceIdentity{row.Kind, row.Identity}
		if _, twice := scopes[key]; twice {
			return nil, fmt.Errorf("row %d names %s %s a second time", i+1, row.Kind, row.Identity)
		}
		scopes[key] = *authority.Scope
	}
	return scopes, nil
}
