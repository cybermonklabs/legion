package processor

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

// The defaults of the processor's two listen addresses: its admin port on the loopback address
// alone (R14), and its metrics and health on every address, as the receiver's.
const (
	defaultAdminListen   = "127.0.0.1:9091"
	defaultMetricsListen = ":9090"
)

// PodTokenFileSetting names the file of the processor's projected ServiceAccount token for the
// broker's pod audience (BROKER_K8S_OIDC_AUDIENCE), which it enrolls and renews its enrollment
// with. cipherclient.MachineTokenFileVar names the other token, for the broker's exchange
// audience (BROKER_EXCHANGE_K8S_AUDIENCE), which the processor trades for its Dispatch
// credential: the broker refuses one token for both
// (dispatch://INFRA-8421/comment/bed2f756-3306-4b29-84ff-e6cecba2d371).
const PodTokenFileSetting = "AGENT_SECRETS_POD_TOKEN_FILE"

// Settings is every setting the processor reads, its one table (R19): its own ENVOY_INTAKE_*
// settings, its NATS address and credential, the listener's CI settings under the listener's
// names, its identity at the broker's exchange, the Cipher profile entry of its read grants,
// Dispatch's address, the merge window's App and the pod token it enrolls with. ReadSettings
// reads the environment through these rows alone.
func Settings() []serviceboot.Setting {
	return []serviceboot.Setting{
		{Name: hooks.ListSetting, Type: "file", Default: "none", RuleText: `readable file holding one JSON object {"hooks": [...]} (internal/intake/hooks)`, Required: "always", Description: "the hook list file, the key hooks.json of the ConfigMap envoy-intake-processor-hooks"},
		{Name: "ENVOY_INTAKE_FAULT_REPOSITORIES", Type: "repository list", Default: "none", RuleText: "comma-separated <owner>/<name>; blank names none", Description: "the repositories the fault point may be armed for"},
		{Name: "ENVOY_INTAKE_ADMIN_LISTEN", Type: "listen address", Default: defaultAdminListen, RuleText: "loopback host:port (127.0.0.1, ::1 or localhost); decimal port 1 to 65535", Description: "the loopback address of the admin port"},
		{Name: "ENVOY_INTAKE_METRICS_LISTEN", Type: "listen address", Default: defaultMetricsListen, RuleText: "host:port; decimal port 1 to 65535", Description: "the address the metrics and health are served on"},
		{Name: "NATS_URLS", Type: "URL list", Default: "none", RuleText: "nonempty comma-separated NATS server URLs", Required: "always", Description: "the NATS servers the processor reads and publishes on"},
		{Name: bus.NkeySeedEnvVar, Type: "secret", Default: "unset", RuleText: "a user nkey seed; its file wins; no service credential beside it", Description: "the processor's NATS user seed", File: true},
		{Name: bus.NkeySeedEnvVar + "_FILE", Type: "file", Default: "unset", RuleText: "readable file holding a user nkey seed", Description: "a file holding the processor's NATS user seed"},
		{Name: bus.ServiceTokenFileEnvVar, Type: "file", Default: "unset", RuleText: "readable nonblank token; no other NATS credential beside it", Description: "the token the NATS auth callout answers with the processor's grant"},
		{Name: bus.ServiceGoogleAudienceEnvVar, Type: "string", Default: "unset", RuleText: "nonblank audience; no other NATS credential beside it", Description: "the audience of the Google identity token traded for that token"},
		{Name: "ENVOY_VERDICT_APP_ID", Type: "GitHub App id", Default: "none", RuleText: "a whole number above 0 with no leading zero", Required: "always", Description: "the verdict App, as the listener names it"},
		{Name: "ENVOY_GITHUB_MENTION_TRIGGER", Type: "string", Default: defaultMentionTrigger, RuleText: "any text, trimmed; blank is the default", Description: "the mention trigger, as the listener names it"},
		{Name: "ENVOY_GITHUB_REPOSITORY_RENAMES", Type: "rename list", Default: "none", RuleText: "comma-separated <former owner>/<name>=<current owner>/<name> (ghrename.Parse)", Description: "the repository renames, as the listener names them"},
		{Name: "ENVOY_CI_VERIFY", Type: "switch", Default: "off", RuleText: "on or off; unset is off", Description: "whether a settlement waits for a read of the head, as the listener names it"},
		{Name: cipherclient.BrokerURLVar, Type: "URL", Default: "none", RuleText: "absolute http or https URL with a host", Required: "always", Description: "the secrets broker the processor asks its grants of"},
		{Name: cipherclient.IdentityVar, Type: "identity kind", Default: "none", RuleText: "an identity cipherclient.MachineIdentity proves, with the rows it needs", Required: "always", Description: "the processor's identity at the broker's token exchange, which trades for its Dispatch credential"},
		{Name: cipherclient.MachineTokenFileVar, Type: "file", Default: "unset", RuleText: "nonblank path; the kubernetes identity needs it", Description: "the pod's projected service account token for the broker's exchange audience, which the kubernetes identity trades"},
		{Name: cipherclient.MachineAudienceVar, Type: "string", Default: "unset", RuleText: "nonblank audience; the metadata identity needs it", Description: "that token's audience"},
		{Name: "ENVOY_INTAKE_GITHUB_READ_PROFILE", Type: "profile entry", Default: "none", RuleText: "nonblank name of a Cipher profile entry", Required: "always", Description: "the Cipher profile entry the processor asks its GitHub read grants of"},
		{Name: "DISPATCH_URL", Type: "URL", Default: "none", RuleText: "absolute http or https URL with a host", Required: "always", Description: "the base URL of Dispatch, whose covered-repositories route the processor reads"},
		{Name: "ENVOY_MERGE_WINDOW_APP_ID", Type: "GitHub App id", Default: "none", RuleText: "trimmed; blank is none; else a whole number above 0 with no leading zero", Description: "the App that posts the merge window's merge-window check runs, as the listener names it"},
		{Name: PodTokenFileSetting, Type: "file", Default: "none", RuleText: "readable file holding a nonblank token, read again before each enrollment and each renewal", Required: "always", Description: "the pod's projected service account token for the broker's pod audience, which the processor enrolls and renews its enrollment with"},
	}
}

// Values are the processor's settings as ReadSettings read them. environment holds only the rows
// of Settings the environment set.
type Values struct {
	// Hooks is the hook list the file ENVOY_INTAKE_HOOK_LIST names holds.
	Hooks             hooks.List
	FaultRepositories []string
	AdminListen       string
	MetricsListen     string
	NATSURLs          []string
	// VerdictAppID, MentionTrigger, Renames and Verify are the listener's settings under its names.
	VerdictAppID   string
	MentionTrigger string
	Renames        ghrename.Renames
	Verify         bool
	// GitHubReadProfile is the Cipher profile entry of the processor's GitHub read grants.
	GitHubReadProfile string
	// DispatchURL is Dispatch's base URL, its covered-repositories route's.
	DispatchURL string
	// MergeWindowApp is the merge window's App, empty where it names none (cistore.WithMergeWindowApp).
	MergeWindowApp string
	// PodTokenFile is the file PodTokenFileSetting names, which held a token when ReadSettings
	// read it. The kubelet rewrites it in place, so the processor reads it again before each
	// enrollment and each renewal (PodToken).
	PodTokenFile string
	environment  map[string]string
}

// Lookup answers the rows of Settings the environment set, as os.LookupEnv does, to the NATS
// client (bus.WithEnvironment) and the Cipher client: no dependency reads the process's whole
// environment. The program authorizes its operator's NATS_URLS through
// bus.WithRemoteNATSAuthorization, as the receiver does, and takes no environment opt-in.
func (v Values) Lookup(name string) (string, bool) {
	value, ok := v.environment[name]
	return value, ok
}

// ReadSettings reads the processor's settings from environ, as os.Environ writes it, through
// the rows of Settings alone, and refuses a malformed value naming its setting, before any dial
// and with no fallback: it prints no credential's value or URL.
func ReadSettings(environ []string) (Values, error) {
	values := map[string]string{}
	for _, row := range Settings() {
		values[row.Name] = ""
	}
	set := make(map[string]string, len(values))
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if _, row := values[name]; ok && row {
			set[name] = value
		}
	}
	v := Values{environment: set}
	var err error
	path := strings.TrimSpace(set[hooks.ListSetting])
	if path == "" {
		return Values{}, fmt.Errorf("%s is required: the path of the hook list file", hooks.ListSetting)
	}
	if v.Hooks, err = hooks.Load(path); err != nil {
		return Values{}, fmt.Errorf("%s: %w", hooks.ListSetting, err)
	}
	if v.FaultRepositories, err = repositories("ENVOY_INTAKE_FAULT_REPOSITORIES", set["ENVOY_INTAKE_FAULT_REPOSITORIES"]); err != nil {
		return Values{}, err
	}
	if v.AdminListen, err = listenAddress(set, "ENVOY_INTAKE_ADMIN_LISTEN", defaultAdminListen); err != nil {
		return Values{}, err
	}
	if host, _, _ := net.SplitHostPort(v.AdminListen); host != "localhost" && !net.ParseIP(host).IsLoopback() {
		return Values{}, fmt.Errorf("invalid ENVOY_INTAKE_ADMIN_LISTEN: the admin port listens on the loopback address alone (127.0.0.1, ::1 or localhost)")
	}
	if v.MetricsListen, err = listenAddress(set, "ENVOY_INTAKE_METRICS_LISTEN", defaultMetricsListen); err != nil {
		return Values{}, err
	}
	if v.NATSURLs, err = natsURLs(set["NATS_URLS"]); err != nil {
		return Values{}, err
	}
	if err := natsCredential(set); err != nil {
		return Values{}, err
	}
	if v.VerdictAppID, err = appID("ENVOY_VERDICT_APP_ID", set["ENVOY_VERDICT_APP_ID"]); err != nil {
		return Values{}, err
	}
	if v.VerdictAppID == "" {
		return Values{}, fmt.Errorf("ENVOY_VERDICT_APP_ID is required: the verdict App's id")
	}
	v.MentionTrigger = strings.TrimSpace(set["ENVOY_GITHUB_MENTION_TRIGGER"])
	if v.MentionTrigger == "" {
		v.MentionTrigger = defaultMentionTrigger
	}
	if v.Renames, err = ghrename.Parse(set["ENVOY_GITHUB_REPOSITORY_RENAMES"]); err != nil {
		return Values{}, fmt.Errorf("ENVOY_GITHUB_REPOSITORY_RENAMES: %w", err)
	}
	switch verify := set["ENVOY_CI_VERIFY"]; verify {
	case "", "off":
	case "on":
		v.Verify = true
	default:
		return Values{}, fmt.Errorf("ENVOY_CI_VERIFY=%q: the setting is on or off", verify)
	}
	if err := cipherEnrolment(set); err != nil {
		return Values{}, err
	}
	if v.GitHubReadProfile = strings.TrimSpace(set["ENVOY_INTAKE_GITHUB_READ_PROFILE"]); v.GitHubReadProfile == "" {
		return Values{}, fmt.Errorf("ENVOY_INTAKE_GITHUB_READ_PROFILE is required: the Cipher profile entry of the processor's GitHub read grants")
	}
	if v.DispatchURL, err = baseURL("DISPATCH_URL", set["DISPATCH_URL"]); err != nil {
		return Values{}, err
	}
	// The merge window's App is read as the listener reads it (webhook.LoadWebhookConfig).
	if v.MergeWindowApp, err = appID("ENVOY_MERGE_WINDOW_APP_ID", set["ENVOY_MERGE_WINDOW_APP_ID"]); err != nil {
		return Values{}, err
	}
	if v.PodTokenFile = strings.TrimSpace(set[PodTokenFileSetting]); v.PodTokenFile == "" {
		return Values{}, fmt.Errorf("%s is required: the file of the token for the broker's pod audience, which the processor enrolls with", PodTokenFileSetting)
	}
	if _, err := PodToken(v.PodTokenFile); err != nil {
		return Values{}, err
	}
	return v, nil
}

// PodToken is the token the file path holds, trimmed: the processor's projected token for the
// broker's pod audience, which PodTokenFileSetting names. The kubelet rewrites that file in place
// before the token lapses, so the processor reads it at each enrollment and each renewal, and
// never once at start. A refusal names PodTokenFileSetting and the read's reason alone
// (redact.File), never the path or the file's contents.
func PodToken(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s names a file that could not be read: %w", PodTokenFileSetting, redact.File(err))
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("%s names a blank file", PodTokenFileSetting)
	}
	return token, nil
}

// listenAddress is the listen address of the setting name, its fallback where set holds none, its
// port read by serviceboot.ParsePort.
func listenAddress(set map[string]string, name, fallback string) (string, error) {
	address, ok := set[name]
	if !ok {
		address = fallback
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("invalid %s: want host:port", name)
	}
	if _, err := serviceboot.ParsePort(name, port); err != nil {
		return "", err
	}
	return address, nil
}

// repositories is the comma-separated <owner>/<name> list raw, the setting name holds, blank
// entries passed over.
func repositories(name, raw string) ([]string, error) {
	var list []string
	for index, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		owner, repo, ok := strings.Cut(entry, "/")
		if !ok || owner == "" || repo == "" || strings.ContainsAny(repo, "/ \t") || strings.ContainsAny(owner, " \t") {
			return nil, fmt.Errorf("%s entry %d is no <owner>/<name>", name, index+1)
		}
		list = append(list, entry)
	}
	return list, nil
}

// natsURLs is NATS_URLS read as the receiver reads it: each URL as nats.go would read it
// (natsurl.Check), of a NATS scheme, its port 1 to 65535, named by its position alone.
func natsURLs(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("NATS_URLS is required")
	}
	urls, position, reason := natsurl.Check(strings.Split(raw, ","))
	if reason != "" {
		return nil, fmt.Errorf("NATS_URLS entry %d: %s", position, reason)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("NATS_URLS must name at least one server")
	}
	for i, server := range urls {
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.Hostname() == "" {
			return nil, fmt.Errorf("NATS_URLS entry %d is not a server URL", i+1)
		}
		switch parsed.Scheme {
		case "nats", "tls", "ws", "wss":
		default:
			return nil, fmt.Errorf("NATS_URLS entry %d has no NATS scheme", i+1)
		}
		if port := parsed.Port(); port != "" {
			if _, err := serviceboot.ParsePort("NATS_URLS", port); err != nil {
				return nil, fmt.Errorf("NATS_URLS entry %d has an invalid port", i+1)
			}
		}
	}
	return urls, nil
}

// natsCredential refuses a NATS credential the client could not connect as: one identity (a
// service token or a seed, the seed's file winning over the seed), each set row nonblank, a token
// file that reads, and a seed that is a user's. It names the setting and never the seed or the
// token.
func natsCredential(set map[string]string) error {
	seedFile := bus.NkeySeedEnvVar + "_FILE"
	var credential string
	for _, name := range []string{bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar, seedFile, bus.NkeySeedEnvVar} {
		value, ok := set[name]
		if !ok {
			continue
		}
		if credential == seedFile && name == bus.NkeySeedEnvVar {
			continue
		}
		if credential != "" {
			return fmt.Errorf("%s and %s are both set; the processor connects to NATS as one identity", credential, name)
		}
		credential = name
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is set but empty", name)
		}
		switch name {
		case bus.ServiceTokenFileEnvVar:
			if _, err := natscred.ServiceFile(value, name).Read(); err != nil {
				return err
			}
		case seedFile, bus.NkeySeedEnvVar:
			seed := []byte(strings.TrimSpace(value))
			if name == seedFile {
				contents, err := os.ReadFile(value)
				if err != nil {
					return fmt.Errorf("%s names a file that could not be read: %w", name, redact.File(err))
				}
				seed = []byte(strings.TrimSpace(string(contents)))
			}
			key, err := nkeys.FromSeed(seed)
			clear(seed)
			if err != nil {
				return fmt.Errorf("%s holds no valid user nkey seed", name)
			}
			public, err := key.PublicKey()
			key.Wipe()
			if err != nil || !nkeys.IsValidPublicUserKey(public) {
				return fmt.Errorf("%s holds no valid user nkey seed", name)
			}
		}
	}
	return nil
}

// appID is the GitHub App id the setting name holds, trimmed, "" where it is unset or blank, as
// the listener reads ENVOY_VERDICT_APP_ID and ENVOY_MERGE_WINDOW_APP_ID: a value that is no App's
// id would match no App, so it refuses the start.
func appID(name, raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if id != "" && !contracts.IsGithubAppID(id) {
		return "", fmt.Errorf("%s %q is not a GitHub App id: a whole number above 0, with no leading zero", name, id)
	}
	return id, nil
}

// cipherEnrolment refuses a Cipher setting the processor could not use: the broker's address an
// http or https URL, the identity its Dispatch credential trades, which one
// cipherclient.MachineIdentity proves from the table's rows, and each set row of that identity
// nonblank. The token its enrollment presents is PodTokenFileSetting's (PodToken).
func cipherEnrolment(set map[string]string) error {
	if _, err := baseURL(cipherclient.BrokerURLVar, set[cipherclient.BrokerURLVar]); err != nil {
		return err
	}
	for _, name := range []string{cipherclient.MachineTokenFileVar, cipherclient.MachineAudienceVar} {
		if value, ok := set[name]; ok && strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is set but empty", name)
		}
	}
	identity, err := cipherclient.MachineIdentity(func(name string) string { return set[name] })
	if err != nil {
		return err
	}
	if identity == nil {
		return fmt.Errorf("%s is required: the identity the processor trades at the broker for its Dispatch credential", cipherclient.IdentityVar)
	}
	return nil
}

// baseURL is the URL the setting name holds: absolute, http or https, with a host. A refusal
// names the setting and not the value, which can carry a credential.
func baseURL(name, raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return "", fmt.Errorf("invalid %s: want an absolute http or https URL with a host", name)
	}
	return value, nil
}
