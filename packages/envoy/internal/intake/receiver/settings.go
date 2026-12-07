package receiver

// Setting is one setting of the receiver's closed list.
type Setting struct {
	Name        string
	Description string
}

// Settings is the receiver's closed list of settings (R1): the two webhook secrets, each with a
// _FILE form, its NATS address and credential, its listen addresses and its bound. It reads no
// other setting.
func Settings() []Setting {
	return []Setting{
		{Name: "ENVOY_GITHUB_WEBHOOK_SECRET", Description: "GitHub's webhook secret"},
		{Name: "ENVOY_GITHUB_WEBHOOK_SECRET_FILE", Description: "a file holding GitHub's webhook secret"},
		{Name: "ENVOY_SLACK_SIGNING_SECRET", Description: "Slack's signing secret"},
		{Name: "ENVOY_SLACK_SIGNING_SECRET_FILE", Description: "a file holding Slack's signing secret"},
		{Name: "NATS_URLS", Description: "the NATS servers the receiver stores to"},
		{Name: "NATS_NKEY_SEED", Description: "the receiver's NATS user seed"},
		{Name: "NATS_NKEY_SEED_FILE", Description: "a file holding the receiver's NATS user seed"},
		{Name: "NATS_SERVICE_TOKEN_FILE", Description: "the token the NATS auth callout answers with the receiver's grant"},
		{Name: "NATS_SERVICE_GOOGLE_AUDIENCE", Description: "the audience of the Google identity token traded for that token"},
		{Name: "ENVOY_INTAKE_LISTEN", Description: "the public address the routes are served on"},
		{Name: "ENVOY_INTAKE_METRICS_LISTEN", Description: "the address the metrics and health are served on"},
		{Name: "ENVOY_INTAKE_BODY_BUDGET", Description: "the bound of the bodies not yet stored in memory"},
	}
}

// Values are the receiver's settings as its environment gives them.
type Values struct {
	GitHubSecret  string
	SlackSecret   string
	NATSURLs      []string
	Listen        string
	MetricsListen string
	BodyBudget    int64
}

// RefusesSetting reports whether the receiver refuses to start while its environment holds name:
// a setting of another Envoy or Dispatch program, a GitHub credential or a private-name term list.
func RefusesSetting(name string) bool { return false }

// ReadSettings reads the receiver's settings from environ, as os.Environ writes it, and refuses,
// naming the setting, an environment that holds one RefusesSetting names.
func ReadSettings(environ []string) (Values, error) { return Values{}, errNotBuilt }
