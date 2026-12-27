package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/pgdsn"
	"github.com/sjawhar/envoy/rolegeneration"
)

const (
	defaultListen = ":9040"

	projectAccessModeSetting = "ENVOY_ROLE_PROJECT_ACCESS_MODE"
	projectAccessNamedOnly   = "named-only"
)

// Settings lists the role service's runtime configuration.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: "ENVOY_ROLE_GENERATION_OBJECT", Type: "authority address", Default: "unset", Required: "before readiness", RuleText: "gs://bucket/object or password-free postgres:// database URL", Description: "the provisioned generation authority"},
		{Name: "ENVOY_ROLE_LISTEN_ADDR", Type: "listen address", Default: defaultListen, RuleText: "host:port, port 1 to 65535", Description: "health, readiness and metrics HTTP address"},
		{Name: projectAccessModeSetting, Type: "mode", Default: "unset", Required: "unless the project-access URL and token file are set", RuleText: projectAccessNamedOnly + " only; mutually exclusive with every other project-access setting", Description: "run without Dispatch: no public-project reads, and no reach beyond verified named scope"},
		{Name: "ENVOY_ROLE_PROJECT_ACCESS_URL", Type: "URL", Default: "unset", Required: "with project-access token file, unless the mode is " + projectAccessNamedOnly, RuleText: "absolute http(s) base URL without credentials, query or fragment", Description: "Dispatch authority for projects outside verified named scope"},
		{Name: "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", Type: "file", Default: "unset", Required: "with project-access URL, unless the mode is " + projectAccessNamedOnly, RuleText: "read at request time through the shared account-token reader", Description: "the role service's own Dispatch access-account token file"},
		{Name: "ENVOY_ROLE_PROJECT_ACCESS_SOCKET", Type: "Unix socket path", Default: "unset", Required: "only with project-access URL and token file", RuleText: "absolute path; mutually exclusive with project-access proxy", Description: "socket-only Dispatch classification transport retaining the configured origin"},
		{Name: "ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL", Type: "SOCKS proxy URL", Default: "unset", Required: "only with project-access URL and token file", RuleText: "socks5(h)://host:port without path, query or fragment; mutually exclusive with project-access socket", Description: "dedicated Dispatch classification proxy with remote DNS and no direct fallback"},
		{Name: "NATS_URLS", Type: "URL list", Default: "unset", Required: "always", RuleText: "comma-separated NATS URLs without credentials", Description: "the provisioned hub"},
		{Name: "NATS_SERVICE_TOKEN_FILE", Type: "file", Default: "unset", Required: "unless Google audience is set", RuleText: "one service credential source only", Description: "the role service's platform identity token file"},
		{Name: "NATS_SERVICE_GOOGLE_AUDIENCE", Type: "string", Default: "unset", Required: "unless token file is set", RuleText: "one service credential source only", Description: "the role service's Google identity audience"},
		{Name: "ENVOY_ALLOW_REMOTE_NATS", Type: "boolean", Default: "unset", RuleText: "1 permits the configured remote hub", Description: "the standard bus remote-hub authorization"},
		{Name: "ENVOY_ROLE_FIRST_USE_MOVES", Type: "boolean", Default: "false", RuleText: "false only", Description: "first lease activation remains disabled"},
		{Name: "ENVOY_ROLE_TRUSTED_SCOPES", Type: "JSON array", Default: "[]", RuleText: "unique exact kind and identity, with canonical scope", Description: "configured dispatch, daemon and operator authorities"},
		{Name: bus.SenderMessagesPerMinuteEnvVar, Type: "integer", Default: "unset", RuleText: "the shared sender-limit parser and burst rules", Description: "session sender messages per minute"},
		{Name: bus.SenderMessageBurstEnvVar, Type: "integer", Default: "unset", RuleText: "the shared sender-limit parser and burst rules", Description: "session sender burst"},
	}
}

type serviceIdentity struct{ kind, identity string }

// Values holds validated runtime settings; credentials remain in their source.
type Values struct {
	GenerationObject       string
	ProjectAccessMode      string
	ProjectAccessURL       string
	ProjectAccessTokenFile string
	ProjectAccessSocket    string
	ProjectAccessProxyURL  string
	Listen                 string
	NATSURLs               []string
	SenderLimit            senderbudget.Limit
	environment            map[string]string
	trusted                map[serviceIdentity]native.CanonicalScope
}

// Lookup supplies the bus's transport settings without exposing an alternate credential.
func (v Values) Lookup(name string) (string, bool) {
	value, ok := v.environment[name]
	return value, ok
}

func (v Values) credential() natscred.TokenReader {
	if path := v.environment["NATS_SERVICE_TOKEN_FILE"]; path != "" {
		return natscred.ServiceFile(path, "NATS_SERVICE_TOKEN_FILE")
	}
	return natscred.ServiceGoogle(v.environment["NATS_SERVICE_GOOGLE_AUDIENCE"], "NATS_SERVICE_GOOGLE_AUDIENCE")
}

func (v Values) trustedScope(caller native.RoleServiceCaller) *native.CanonicalScope {
	scope, found := v.trusted[serviceIdentity{caller.Kind, caller.Identity}]
	if !found {
		return nil
	}
	scope.Projects = slices.Clone(scope.Projects)
	return &scope
}

// ReadSettings refuses static credentials, setup controls and emulator inputs.
func ReadSettings(environ []string) (Values, error) {
	known := map[string]bool{}
	for _, row := range Settings() {
		known[row.Name] = true
	}
	values := Values{Listen: defaultListen, environment: map[string]string{}, trusted: map[serviceIdentity]native.CanonicalScope{}}
	for _, entry := range environ {
		name, value, found := strings.Cut(entry, "=")
		if !found {
			continue
		}
		if strings.Contains(name, "EMULATOR") || strings.HasPrefix(name, "ENVOY_") && !known[name] || strings.HasPrefix(name, "NATS_") && !known[name] {
			return Values{}, fmt.Errorf("role service refuses setting %s", name)
		}
		if known[name] || name == bus.SOCKS5ProxyEnvVar {
			values.environment[name] = value
		}
	}
	get := func(name string) string { return values.environment[name] }
	if raw, set := values.environment["ENVOY_ROLE_LISTEN_ADDR"]; set {
		values.Listen = raw
	}
	_, port, err := net.SplitHostPort(values.Listen)
	if err != nil {
		return Values{}, errors.New("ENVOY_ROLE_LISTEN_ADDR must be host:port")
	}
	if _, err := serviceboot.ParsePort("ENVOY_ROLE_LISTEN_ADDR", port); err != nil {
		return Values{}, err
	}
	if raw, set := values.environment["ENVOY_ROLE_FIRST_USE_MOVES"]; set && raw != "false" {
		return Values{}, errors.New("ENVOY_ROLE_FIRST_USE_MOVES must be false until first-lease prerequisites are deployed")
	}
	values.GenerationObject = get("ENVOY_ROLE_GENERATION_OBJECT")
	if values.GenerationObject != "" {
		address, err := url.Parse(values.GenerationObject)
		if err != nil || address.Host == "" || address.Fragment != "" || address.User != nil && address.Scheme == "gs" {
			return Values{}, errors.New("ENVOY_ROLE_GENERATION_OBJECT is not a generation authority address")
		}
		switch address.Scheme {
		case "gs":
			if _, _, err := rolegeneration.ParseURI(values.GenerationObject); err != nil || address.RawQuery != "" {
				return Values{}, errors.New("ENVOY_ROLE_GENERATION_OBJECT must name one gs:// object")
			}
		case "postgres", "postgresql":
			if err := pgdsn.Refusal("ENVOY_ROLE_GENERATION_OBJECT", values.GenerationObject); err != nil {
				return Values{}, err
			}
			if pgdsn.URLHasPassword(values.GenerationObject) {
				return Values{}, errors.New("ENVOY_ROLE_GENERATION_OBJECT must use a passfile or workload identity, not a password")
			}
		default:
			return Values{}, errors.New("ENVOY_ROLE_GENERATION_OBJECT must use gs:// or postgres://")
		}
	}
	values.ProjectAccessURL = strings.TrimRight(strings.TrimSpace(get("ENVOY_ROLE_PROJECT_ACCESS_URL")), "/")
	values.ProjectAccessTokenFile = strings.TrimSpace(get("ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE"))
	if mode, set := values.environment[projectAccessModeSetting]; set {
		if mode != projectAccessNamedOnly {
			return Values{}, fmt.Errorf("%s takes only %s; leave it unset to use Dispatch", projectAccessModeSetting, projectAccessNamedOnly)
		}
		for _, name := range []string{"ENVOY_ROLE_PROJECT_ACCESS_URL", "ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE", "ENVOY_ROLE_PROJECT_ACCESS_SOCKET", "ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL"} {
			if _, set := values.environment[name]; set {
				return Values{}, fmt.Errorf("%s=%s and %s are mutually exclusive", projectAccessModeSetting, projectAccessNamedOnly, name)
			}
		}
		values.ProjectAccessMode = mode
	} else if values.ProjectAccessURL == "" || values.ProjectAccessTokenFile == "" {
		return Values{}, fmt.Errorf("set both ENVOY_ROLE_PROJECT_ACCESS_URL and ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE, or %s=%s alone", projectAccessModeSetting, projectAccessNamedOnly)
	}
	if values.ProjectAccessURL != "" {
		address, err := url.Parse(values.ProjectAccessURL)
		if err != nil || address.Hostname() == "" || address.User != nil || address.RawQuery != "" || address.ForceQuery || address.Fragment != "" || !slices.Contains([]string{"http", "https"}, address.Scheme) {
			return Values{}, errors.New("ENVOY_ROLE_PROJECT_ACCESS_URL must be an absolute http(s) base URL without credentials, query or fragment")
		}
		if strings.HasSuffix(address.Host, ":") {
			return Values{}, errors.New("ENVOY_ROLE_PROJECT_ACCESS_URL must not have an empty port")
		}
		if port := address.Port(); port != "" {
			if _, err := serviceboot.ParsePort("ENVOY_ROLE_PROJECT_ACCESS_URL", port); err != nil {
				return Values{}, err
			}
		}
	}
	values.ProjectAccessSocket = strings.TrimSpace(get("ENVOY_ROLE_PROJECT_ACCESS_SOCKET"))
	values.ProjectAccessProxyURL = strings.TrimSpace(get("ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL"))
	_, socketSet := values.environment["ENVOY_ROLE_PROJECT_ACCESS_SOCKET"]
	_, proxySet := values.environment["ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL"]
	if socketSet && proxySet {
		return Values{}, errors.New("ENVOY_ROLE_PROJECT_ACCESS_SOCKET and ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL are mutually exclusive")
	}
	if socketSet && (!filepath.IsAbs(values.ProjectAccessSocket) || strings.ContainsRune(values.ProjectAccessSocket, 0)) {
		return Values{}, errors.New("ENVOY_ROLE_PROJECT_ACCESS_SOCKET must be an absolute Unix socket path")
	}
	if proxySet {
		proxy, err := url.Parse(values.ProjectAccessProxyURL)
		if err != nil || proxy == nil || !slices.Contains([]string{"socks5", "socks5h"}, proxy.Scheme) || proxy.User != nil || proxy.Path != "" || proxy.RawQuery != "" || proxy.ForceQuery || proxy.Fragment != "" || strings.Contains(values.ProjectAccessProxyURL, "#") {
			return Values{}, errors.New("ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL must be a socks5 or socks5h URL without credentials, path, query or fragment")
		}
		if err := natscred.CheckSOCKS5Proxy(proxy.Host); err != nil {
			return Values{}, errors.New("ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL must name a valid SOCKS proxy host and port")
		}
	}
	raw := get("NATS_URLS")
	if strings.TrimSpace(raw) == "" {
		return Values{}, errors.New("NATS_URLS is required")
	}
	urls, position, reason := natsurl.Check(strings.Split(raw, ","))
	if reason != "" {
		return Values{}, fmt.Errorf("NATS_URLS entry %d: %s", position, reason)
	}
	if len(urls) == 0 {
		return Values{}, errors.New("NATS_URLS must name a server")
	}
	for i, server := range urls {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.Hostname() == "" || parsed.User != nil || !slices.Contains([]string{"nats", "tls", "ws", "wss"}, parsed.Scheme) {
			return Values{}, fmt.Errorf("NATS_URLS entry %d must be a NATS URL without credentials", i+1)
		}
		if parsed.Port() != "" {
			if _, err := serviceboot.ParsePort("NATS_URLS", parsed.Port()); err != nil {
				return Values{}, err
			}
		}
	}
	values.NATSURLs = urls
	file, fileSet := values.environment["NATS_SERVICE_TOKEN_FILE"]
	audience, audienceSet := values.environment["NATS_SERVICE_GOOGLE_AUDIENCE"]
	if fileSet == audienceSet || fileSet && strings.TrimSpace(file) == "" || audienceSet && strings.TrimSpace(audience) == "" {
		return Values{}, errors.New("set exactly one nonblank NATS_SERVICE_TOKEN_FILE or NATS_SERVICE_GOOGLE_AUDIENCE")
	}
	perMinute, burst, err := bus.ParseSenderLimit(get)
	if err != nil {
		return Values{}, err
	}
	if err := senderbudget.CheckBurst(perMinute, burst); err != nil {
		return Values{}, err
	}
	values.SenderLimit = senderbudget.Limit{PerMinute: perMinute, Burst: burst}
	if table, set := values.environment["ENVOY_ROLE_TRUSTED_SCOPES"]; set {
		values.trusted, err = readTrustedScopes([]byte(table))
		if err != nil {
			return Values{}, fmt.Errorf("ENVOY_ROLE_TRUSTED_SCOPES: %w", err)
		}
	}
	return values, nil
}

func readTrustedScopes(raw []byte) (map[serviceIdentity]native.CanonicalScope, error) {
	if err := uniqueJSON(json.NewDecoder(bytes.NewReader(raw))); err != nil {
		return nil, err
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("want a JSON array")
	}
	result := make(map[serviceIdentity]native.CanonicalScope, len(rows))
	for _, rawRow := range rows {
		var row struct {
			Kind     string          `json:"kind"`
			Identity string          `json:"identity"`
			Scope    json.RawMessage `json:"scope"`
		}
		decoder := json.NewDecoder(bytes.NewReader(rawRow))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&row); err != nil {
			return nil, errors.New("each row must hold only kind, identity and scope")
		}
		if !slices.Contains([]string{"dispatch", "daemon", "operator"}, row.Kind) {
			return nil, errors.New("kind must be dispatch, daemon or operator")
		}
		if _, err := native.RoleServiceReplyPrefix(row.Kind, row.Identity, ""); err != nil {
			return nil, errors.New("identity must be one literal service identity")
		}
		authority, err := native.DecodeRoleRequestAuthority(append(append([]byte(`{"scope":`), row.Scope...), '}'))
		if err != nil || authority.Scope == nil {
			return nil, errors.New("scope is not a canonical authority scope")
		}
		key := serviceIdentity{row.Kind, row.Identity}
		if _, duplicate := result[key]; duplicate {
			return nil, errors.New("duplicate kind and identity")
		}
		result[key] = *authority.Scope
	}
	return result, nil
}

func uniqueJSON(decoder *json.Decoder) error {
	var value func() error
	value = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, container := token.(json.Delim)
		if !container {
			return nil
		}
		if delim == '{' {
			keys := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok || keys[name] {
					return errors.New("duplicate JSON field")
				}
				keys[name] = true
				if err := value(); err != nil {
					return err
				}
			}
		} else if delim == '[' {
			for decoder.More() {
				if err := value(); err != nil {
					return err
				}
			}
		} else {
			return errors.New("unexpected JSON delimiter")
		}
		_, err = decoder.Token()
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON value")
	}
	return nil
}
