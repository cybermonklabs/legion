package processor

// Setting is one setting of the processor.
type Setting struct {
	Name        string
	Description string
}

// Settings is every setting the processor reads: its own ENVOY_INTAKE_* settings, its NATS
// address and credential, the listener's CI settings under the listener's names, and its Cipher
// enrolment.
func Settings() []Setting {
	return []Setting{
		{Name: "ENVOY_INTAKE_HOOK_LIST", Description: "the hook list file, the key hooks.json of the ConfigMap envoy-intake-processor-hooks"},
		{Name: "ENVOY_INTAKE_FAULT_REPOSITORIES", Description: "the repositories the fault point may be armed for"},
		{Name: "ENVOY_INTAKE_ADMIN_LISTEN", Description: "the loopback address of the admin port"},
		{Name: "ENVOY_INTAKE_METRICS_LISTEN", Description: "the address the metrics and health are served on"},
		{Name: "NATS_URLS", Description: "the NATS servers the processor reads and publishes on"},
		{Name: "NATS_NKEY_SEED", Description: "the processor's NATS user seed"},
		{Name: "NATS_NKEY_SEED_FILE", Description: "a file holding the processor's NATS user seed"},
		{Name: "NATS_SERVICE_TOKEN_FILE", Description: "the token the NATS auth callout answers with the processor's grant"},
		{Name: "NATS_SERVICE_GOOGLE_AUDIENCE", Description: "the audience of the Google identity token traded for that token"},
		{Name: "ENVOY_VERDICT_APP_ID", Description: "the verdict App, as the listener names it"},
		{Name: "ENVOY_GITHUB_MENTION_TRIGGER", Description: "the mention trigger, as the listener names it"},
		{Name: "ENVOY_GITHUB_REPOSITORY_RENAMES", Description: "the repository renames, as the listener names them"},
		{Name: "ENVOY_CI_VERIFY", Description: "whether a settlement waits for a read of the head, as the listener names it"},
		{Name: "AGENT_SECRETS_URL", Description: "the secrets broker the processor asks its grants of"},
		{Name: "AGENT_SECRETS_MACHINE_IDENTITY", Description: "the processor's identity at the broker"},
		{Name: "AGENT_SECRETS_MACHINE_TOKEN_FILE", Description: "the pod's service account token the identity is proven with"},
		{Name: "AGENT_SECRETS_MACHINE_AUDIENCE", Description: "that token's audience"},
	}
}

// Values are the processor's settings as its environment gives them.
type Values struct {
	HookList          string
	FaultRepositories []string
	AdminListen       string
	MetricsListen     string
	NATSURLs          []string
}

// ReadSettings reads the processor's settings from environ, as os.Environ writes it.
func ReadSettings(environ []string) (Values, error) { return Values{}, errNotBuilt }
