package receiver

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiverconfig"
	"github.com/cybermonklabs/legion/packages/envoy/internal/serviceboot"
)

var defaultListen = ":" + strconv.Itoa(receiverconfig.Port)

const defaultMetricsListen = ":9090"

func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: "ENVOY_GITHUB_WEBHOOK_SECRET", Type: "secret", Default: "none", RuleText: "nonblank; the _FILE form wins", Required: "unless its _FILE form is set", Description: "GitHub's webhook secret", File: true},
		{Name: "ENVOY_GITHUB_WEBHOOK_SECRET_FILE", Type: "file", Default: "unset", RuleText: "readable file holding a nonblank secret", Description: "a file holding GitHub's webhook secret"},
		{Name: "ENVOY_SLACK_SIGNING_SECRET", Type: "secret", Default: "none", RuleText: "nonblank; the _FILE form wins", Required: "unless its _FILE form is set", Description: "Slack's signing secret", File: true},
		{Name: "ENVOY_SLACK_SIGNING_SECRET_FILE", Type: "file", Default: "unset", RuleText: "readable file holding a nonblank secret", Description: "a file holding Slack's signing secret"},
		{Name: "ENVOY_INTAKE_QUEUE_CI", Type: "queue address", Default: "none", RuleText: "Pub/Sub topic or HTTPS SQS queue URL", Required: "always", Description: "the CI events queue"},
		{Name: "ENVOY_INTAKE_QUEUE_OTHER", Type: "queue address", Default: "none", RuleText: "Pub/Sub topic or HTTPS SQS queue URL", Required: "always", Description: "the queue for other events"},
		{Name: "ENVOY_INTAKE_LISTEN", Type: "listen address", Default: defaultListen, RuleText: "host:port; decimal port 1 to 65535", Description: "the public HTTP listen address"},
		{Name: "ENVOY_INTAKE_METRICS_LISTEN", Type: "listen address", Default: defaultMetricsListen, RuleText: "host:port; decimal port 1 to 65535", Description: "the metrics and health HTTP listen address"},
		{Name: "ENVOY_INTAKE_BODY_BUDGET", Type: "bytes", Default: strconv.FormatInt(bodybudget.DefaultBodyBudget, 10), RuleText: "positive decimal integer", Description: "the total bound on buffered request bodies"},
	}
}

type Values struct {
	GitHubSecret  string
	SlackSecret   string
	QueueCI       string
	QueueOther    string
	Listen        string
	MetricsListen string
	BodyBudget    int64
}

func RefusesSetting(name string) bool {
	for _, row := range Settings() {
		if name == row.Name {
			return false
		}
	}
	switch name {
	case "PORT", "K_SERVICE", "K_CONFIGURATION", "K_REVISION", "CLOUD_RUN_TIMEOUT_SECONDS":
		return false
	case "PUBSUB_EMULATOR_HOST", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_EXECUTION_ENV",
		"ECS_AGENT_URI", "ECS_CONTAINER_METADATA_URI", "ECS_CONTAINER_METADATA_URI_V4",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI", "AWS_CONTAINER_CREDENTIALS_FULL_URI",
		"AWS_CONTAINER_AUTHORIZATION_TOKEN", "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE",
		"AWS_ENDPOINT_URL_SQS", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN":
		return false
	case "HOME", "PATH", "TMPDIR", "USER", "LOGNAME", "SHELL", "PWD", "OLDPWD", "HOSTNAME", "LANG", "LANGUAGE", "TZ", "TERM", "SHLVL", "_",
		"APPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "NO_PROXY", "no_proxy", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy",
		"SSL_CERT_DIR", "SSL_CERT_FILE", "GCE_METADATA_HOST", "GOMAXPROCS", "GOGC", "GOMEMLIMIT", "GODEBUG", "GOEXPERIMENT", "GOTRACEBACK":
		return false
	}
	if strings.HasPrefix(name, "LC_") || strings.HasPrefix(name, "KUBERNETES_") {
		return false
	}
	if strings.HasSuffix(name, "_SERVICE_HOST") || strings.HasSuffix(name, "_SERVICE_PORT") || strings.Contains(name, "_PORT_") {
		return false
	}
	return true
}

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
	v := Values{Listen: defaultListen, MetricsListen: defaultMetricsListen, BodyBudget: bodybudget.DefaultBodyBudget}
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
	v.QueueCI, v.QueueOther = values["ENVOY_INTAKE_QUEUE_CI"], values["ENVOY_INTAKE_QUEUE_OTHER"]
	for _, address := range []struct{ name, value string }{
		{"ENVOY_INTAKE_QUEUE_CI", v.QueueCI},
		{"ENVOY_INTAKE_QUEUE_OTHER", v.QueueOther},
	} {
		if address.value == "" {
			return Values{}, fmt.Errorf("%s is required", address.name)
		}
		if err := queue.ValidateAddress(address.value); err != nil {
			return Values{}, fmt.Errorf("invalid %s: want a Pub/Sub topic or HTTPS SQS queue URL", address.name)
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
	return v, nil
}
