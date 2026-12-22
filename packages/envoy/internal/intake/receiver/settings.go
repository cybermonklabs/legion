package receiver

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	defaultListen        = ":8080"
	defaultMetricsListen = ":9090"
)

// Settings is the complete list ReadSettings reads. No dependency receives the process's
// unrestricted environment lookup: the NATS dial gets only the credential rows (Values.Lookup).
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: "ENVOY_GITHUB_WEBHOOK_SECRET", Type: "secret", Default: "none", RuleText: "nonblank; the _FILE form wins", Required: "unless its _FILE form is set", Description: "GitHub's webhook secret", File: true},
		{Name: "ENVOY_GITHUB_WEBHOOK_SECRET_FILE", Type: "file", Default: "unset", RuleText: "readable file holding a nonblank secret", Description: "a file holding GitHub's webhook secret"},
		{Name: "ENVOY_SLACK_SIGNING_SECRET", Type: "secret", Default: "none", RuleText: "nonblank; the _FILE form wins", Required: "unless its _FILE form is set", Description: "Slack's signing secret", File: true},
		{Name: "ENVOY_SLACK_SIGNING_SECRET_FILE", Type: "file", Default: "unset", RuleText: "readable file holding a nonblank secret", Description: "a file holding Slack's signing secret"},
		{Name: "NATS_URLS", Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs", Required: "always", Description: "the provisioned NATS servers"},
		{Name: "NATS_NKEY_SEED", Type: "secret", Default: "unset", RuleText: "a user nkey seed; its file wins; no service credential beside it", Description: "the receiver's NATS user seed", File: true},
		{Name: "NATS_NKEY_SEED_FILE", Type: "file", Default: "unset", RuleText: "readable file holding a user nkey seed", Description: "a file holding the receiver's NATS user seed"},
		{Name: "NATS_SERVICE_TOKEN_FILE", Type: "file", Default: "unset", RuleText: "readable nonblank token; no other NATS credential beside it", Description: "the receiver's NATS service token file"},
		{Name: "NATS_SERVICE_GOOGLE_AUDIENCE", Type: "string", Default: "unset", RuleText: "nonblank audience; no other NATS credential beside it", Description: "the audience of the receiver's Google service token"},
		{Name: "ENVOY_INTAKE_LISTEN", Type: "listen address", Default: defaultListen, RuleText: "host:port; decimal port 1 to 65535", Description: "the public HTTP listen address"},
		{Name: "ENVOY_INTAKE_METRICS_LISTEN", Type: "listen address", Default: defaultMetricsListen, RuleText: "host:port; decimal port 1 to 65535", Description: "the metrics and health HTTP listen address"},
		{Name: "ENVOY_INTAKE_BODY_BUDGET", Type: "bytes", Default: strconv.FormatInt(bodybudget.DefaultBodyBudget, 10), RuleText: "positive decimal integer", Description: "the total bound on buffered request bodies"},
	}
}

// Values is the validated configuration. environment contains only names in Settings.
type Values struct {
	GitHubSecret  string
	SlackSecret   string
	NATSURLs      []string
	Listen        string
	MetricsListen string
	BodyBudget    int64
	environment   map[string]string
}

// natsCredential is the settings table's NATS credential rows, the only rows Lookup gives the dial.
var natsCredential = []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE"}

// Lookup is the NATS dial's environment: the credential rows that are set, and no other setting,
// so neither webhook secret reaches the NATS client.
func (v Values) Lookup(name string) (string, bool) {
	if !slices.Contains(natsCredential, name) {
		return "", false
	}
	value, ok := v.environment[name]
	return value, ok
}

// RefusesSetting refuses every non-platform setting outside the closed list. This
// includes future programs' settings, without maintaining another prefix inventory.
func RefusesSetting(name string) bool {
	for _, row := range Settings() {
		if name == row.Name {
			return false
		}
	}
	// Cloud Run metadata is not part of the receiver settings or the NATS lookup.
	switch name {
	case "PORT", "K_SERVICE", "K_CONFIGURATION", "K_REVISION":
		return false
	case "HOME", "PATH", "TMPDIR", "USER", "LOGNAME", "SHELL", "PWD", "OLDPWD", "HOSTNAME", "LANG", "LANGUAGE", "TZ", "TERM", "SHLVL", "_",
		"APPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "NO_PROXY", "no_proxy", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy",
		"SSL_CERT_DIR", "SSL_CERT_FILE", "GCE_METADATA_HOST", "GOMAXPROCS", "GOGC", "GOMEMLIMIT", "GODEBUG", "GOEXPERIMENT", "GOTRACEBACK":
		return false
	}
	if strings.HasPrefix(name, "LC_") || strings.HasPrefix(name, "KUBERNETES_") {
		return false
	}
	// Container runtimes also inject service-discovery variables for unrelated
	// Services. They are platform input, not settings a program reads.
	if strings.HasSuffix(name, "_SERVICE_HOST") || strings.HasSuffix(name, "_SERVICE_PORT") || strings.Contains(name, "_PORT_") {
		return false
	}
	return true
}

// ReadSettings reads names only through Settings, refuses unowned settings before
// any file access or network dial, and reports errors without a secret's value.
func ReadSettings(environ []string) (Values, error) {
	supplied := make(map[string]string, len(environ))
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if RefusesSetting(name) {
			return Values{}, fmt.Errorf("receiver refuses setting %s", name)
		}
		supplied[name] = value
	}
	table := Settings()
	values := make(map[string]string, len(table))
	for _, row := range table {
		if value, set := supplied[row.Name]; set {
			values[row.Name] = value
		}
	}
	v := Values{Listen: defaultListen, MetricsListen: defaultMetricsListen, BodyBudget: bodybudget.DefaultBodyBudget, environment: values}
	secret := func(name string) (string, error) {
		value := values[name]
		if file, set := values[name+"_FILE"]; set {
			if file == "" {
				return "", fmt.Errorf("%s_FILE is empty", name)
			}
			contents, err := os.ReadFile(file)
			if err != nil {
				return "", fmt.Errorf("%s_FILE cannot be read: %w", name, redact.File(err))
			}
			value = string(contents)
			if strings.TrimSpace(value) == "" {
				return "", fmt.Errorf("%s_FILE holds an empty secret", name)
			}
		}
		if strings.TrimSpace(value) == "" {
			return "", fmt.Errorf("%s is required and must not be blank", name)
		}
		return strings.TrimSpace(value), nil
	}
	var err error
	if v.GitHubSecret, err = secret("ENVOY_GITHUB_WEBHOOK_SECRET"); err != nil {
		return Values{}, err
	}
	if v.SlackSecret, err = secret("ENVOY_SLACK_SIGNING_SECRET"); err != nil {
		return Values{}, err
	}
	raw := values["NATS_URLS"]
	if strings.TrimSpace(raw) == "" {
		return Values{}, fmt.Errorf("NATS_URLS is required")
	}
	var position int
	var reason string
	if v.NATSURLs, position, reason = natsurl.Check(strings.Split(raw, ",")); reason != "" {
		return Values{}, fmt.Errorf("NATS_URLS entry %d: %s", position, reason)
	}
	if len(v.NATSURLs) == 0 {
		return Values{}, fmt.Errorf("NATS_URLS must name at least one server")
	}
	for i, server := range v.NATSURLs {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, parseErr := url.Parse(server)
		if parseErr != nil || parsed.Hostname() == "" {
			return Values{}, fmt.Errorf("NATS_URLS entry %d is not a server URL", i+1)
		}
		switch parsed.Scheme {
		case "nats", "tls", "ws", "wss":
		default:
			return Values{}, fmt.Errorf("NATS_URLS entry %d has no NATS scheme", i+1)
		}
		if port := parsed.Port(); port != "" {
			if _, err := serviceboot.ParsePort("NATS_URLS", port); err != nil {
				return Values{}, fmt.Errorf("NATS_URLS entry %d has an invalid port", i+1)
			}
		}
	}
	var platformPort uint16
	if value, set := supplied["PORT"]; set {
		platformPort, err = serviceboot.ParsePort("PORT", value)
		if err != nil {
			return Values{}, fmt.Errorf("invalid PORT: want a decimal port from 1 to 65535")
		}
		v.Listen = ":" + strconv.Itoa(int(platformPort))
	}
	if value, set := values["ENVOY_INTAKE_LISTEN"]; set {
		v.Listen = value
	}
	_, publicPort, err := net.SplitHostPort(v.Listen)
	if err != nil {
		return Values{}, fmt.Errorf("invalid ENVOY_INTAKE_LISTEN: want host:port")
	}
	port, err := serviceboot.ParsePort("ENVOY_INTAKE_LISTEN", publicPort)
	if err != nil {
		return Values{}, err
	}
	if platformPort != 0 && port != platformPort {
		return Values{}, fmt.Errorf("ENVOY_INTAKE_LISTEN port must match PORT")
	}
	if value, set := values["ENVOY_INTAKE_METRICS_LISTEN"]; set {
		v.MetricsListen = value
	}
	_, metricsPort, err := net.SplitHostPort(v.MetricsListen)
	if err != nil {
		return Values{}, fmt.Errorf("invalid ENVOY_INTAKE_METRICS_LISTEN: want host:port")
	}
	if _, err := serviceboot.ParsePort("ENVOY_INTAKE_METRICS_LISTEN", metricsPort); err != nil {
		return Values{}, err
	}
	if raw, set := values["ENVOY_INTAKE_BODY_BUDGET"]; set {
		if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return Values{}, fmt.Errorf("invalid ENVOY_INTAKE_BODY_BUDGET: want positive decimal bytes")
		}
		v.BodyBudget, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || v.BodyBudget <= 0 {
			return Values{}, fmt.Errorf("invalid ENVOY_INTAKE_BODY_BUDGET: want positive decimal bytes")
		}
	}
	var credential string
	for _, name := range []string{"NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE", "NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED"} {
		value, set := values[name]
		if !set {
			continue
		}
		if credential != "" && !(credential == "NATS_NKEY_SEED_FILE" && name == "NATS_NKEY_SEED") {
			return Values{}, fmt.Errorf("%s and %s are both set; use one NATS credential", credential, name)
		}
		if credential == "NATS_NKEY_SEED_FILE" && name == "NATS_NKEY_SEED" {
			continue
		}
		credential = name
		if strings.TrimSpace(value) == "" {
			return Values{}, fmt.Errorf("%s is empty", name)
		}
		switch name {
		case "NATS_SERVICE_TOKEN_FILE":
			if _, err := natscred.ServiceFile(value, name).Read(); err != nil {
				return Values{}, err
			}
		case "NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED":
			seed := []byte(strings.TrimSpace(value))
			if name == "NATS_NKEY_SEED_FILE" {
				contents, err := os.ReadFile(value)
				if err != nil {
					return Values{}, fmt.Errorf("%s cannot be read: %w", name, redact.File(err))
				}
				seed = []byte(strings.TrimSpace(string(contents)))
			}
			key, err := nkeys.FromSeed(seed)
			clear(seed)
			if err != nil {
				return Values{}, fmt.Errorf("%s holds no valid user nkey seed", name)
			}
			public, err := key.PublicKey()
			key.Wipe()
			if err != nil || !nkeys.IsValidPublicUserKey(public) {
				return Values{}, fmt.Errorf("%s holds no valid user nkey seed", name)
			}
		}
	}
	return v, nil
}
