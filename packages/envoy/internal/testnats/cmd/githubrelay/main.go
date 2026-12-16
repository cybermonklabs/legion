// Command githubrelay stands in, for a Legion run on one machine, for the two parts of GitHub such
// a run cannot reach. It is a test fixture, not a product: nothing deployed runs it.
//
//	githubrelay relay --repo OWNER/NAME --head-prefix PREFIX --listener URL --secret-file FILE \
//		--token-command SH --log FILE [--interval 15s] [--api URL] [--target-id ID] \
//		[--bodies DIR] [--min-remaining 2000] [--once]
//	githubrelay front --port-file FILE --repo OWNER/NAME --token-command SH --app-id N \
//		--app-slug SLUG --app-key FILE [--listen 127.0.0.1:0] [--upstream URL] [--log FILE]
//
// relay reads the repository through GitHub's REST API every few seconds and posts each change it
// sees to the listener's GitHub webhook route as the delivery GitHub would send for it, since
// GitHub's own webhooks cannot reach a machine with no public endpoint (relay.go). front is the
// loopback GitHub stand-in a scratch Dispatch's App client is pointed at with
// DISPATCH_GITHUB_API_BASE: it answers the App-JWT routes itself and forwards every read to GitHub
// (front.go). Both take their installation token from a token command (token.go), and neither
// logs, prints or writes it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stderr)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "githubrelay: %v\n", err)
		os.Exit(1)
	}
}

const usage = "usage: githubrelay relay --repo OWNER/NAME --head-prefix PREFIX --listener URL --secret-file FILE --token-command SH --log FILE [flags], " +
	"or githubrelay front --port-file FILE --repo OWNER/NAME --token-command SH --app-id N --app-slug SLUG --app-key FILE [flags]"

// run runs the subcommand args name until it ends, or until ctx ends (SIGINT or SIGTERM), which ends
// it with no error. stderr takes the flag errors and the token command's own standard error.
func run(ctx context.Context, args []string, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "relay":
		cfg, err := parseRelayFlags(args[1:], stderr)
		if err != nil {
			return err
		}
		return runRelay(ctx, cfg)
	case "front":
		cfg, err := parseFrontFlags(args[1:], stderr)
		if err != nil {
			return err
		}
		return runFront(ctx, cfg, stderr)
	}
	return errors.New(usage)
}

// parseRelayFlags reads the relay's flags into its configuration, with the webhook secret read
// from its file and a token source for the repository's owner.
func parseRelayFlags(args []string, stderr io.Writer) (relayConfig, error) {
	flags := flag.NewFlagSet("githubrelay relay", flag.ContinueOnError)
	flags.SetOutput(stderr)
	repo := flags.String("repo", "", "the repository, OWNER/NAME")
	headPrefix := flags.String("head-prefix", "", "the run's head branch prefix: its pull requests' head.ref and its refs/heads/PREFIX* refs start with it")
	listener := flags.String("listener", "", "the listener's GitHub webhook route, http://127.0.0.1:<port>/webhook/github")
	secretFile := flags.String("secret-file", "", "the file holding the webhook secret the listener checks")
	command := flags.String("token-command", "", "the shell text whose output is the token release")
	interval := flags.Duration("interval", 15*time.Second, "the time between two reads of the repository")
	api := flags.String("api", "https://api.github.com", "GitHub's REST API")
	targetID := flags.String("target-id", "", "the X-GitHub-Hook-Installation-Target-ID each delivery carries")
	logPath := flags.String("log", "", "the JSON-lines log of the relay's events")
	bodies := flags.String("bodies", "", "a directory each delivered body is written to (optional)")
	minRemaining := flags.Int("min-remaining", 2000, "the fewest REST requests left in the installation's budget below which the relay reads nothing until the budget resets")
	once := flags.Bool("once", false, "run the baseline and one cycle after it, then exit")
	if err := flags.Parse(args); err != nil {
		return relayConfig{}, err
	}
	if flags.NArg() > 0 {
		return relayConfig{}, fmt.Errorf("relay takes flags only, not %q", flags.Args())
	}
	if err := missingFlags(
		requiredFlag{"repo", *repo}, requiredFlag{"head-prefix", *headPrefix}, requiredFlag{"listener", *listener},
		requiredFlag{"secret-file", *secretFile}, requiredFlag{"token-command", *command}, requiredFlag{"log", *logPath},
	); err != nil {
		return relayConfig{}, err
	}
	owner, name, err := splitRepo(*repo)
	if err != nil {
		return relayConfig{}, err
	}
	hookURL, err := httpURL("listener", *listener)
	if err != nil {
		return relayConfig{}, err
	}
	apiURL, err := httpURL("api", *api)
	if err != nil {
		return relayConfig{}, err
	}
	if *interval <= 0 {
		return relayConfig{}, fmt.Errorf("--interval %s is not above zero", *interval)
	}
	if *minRemaining < 0 {
		return relayConfig{}, fmt.Errorf("--min-remaining %d is below zero", *minRemaining)
	}
	secret, err := readSecret(*secretFile)
	if err != nil {
		return relayConfig{}, err
	}
	return relayConfig{
		owner:        owner,
		name:         name,
		headPrefix:   *headPrefix,
		listener:     hookURL,
		secret:       secret,
		tokens:       newTokenSource(*command, owner, stderr),
		interval:     *interval,
		api:          strings.TrimSuffix(apiURL, "/"),
		targetID:     *targetID,
		logPath:      *logPath,
		bodies:       *bodies,
		minRemaining: *minRemaining,
		once:         *once,
	}, nil
}

// parseFrontFlags reads the front's flags into its configuration, with a token source for the
// repository's owner and the public key of --app-key, read once here.
func parseFrontFlags(args []string, stderr io.Writer) (frontConfig, error) {
	flags := flag.NewFlagSet("githubrelay front", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", "127.0.0.1:0", "the address the front listens on")
	portFile := flags.String("port-file", "", "the file the bound port is written to once the front listens")
	repo := flags.String("repo", "", "the repository, OWNER/NAME")
	command := flags.String("token-command", "", "the shell text whose output is the token release")
	appID := flags.Int64("app-id", 0, "the numeric id of the App the front answers for")
	appSlug := flags.String("app-slug", "", "the slug of the App the front answers for")
	appKey := flags.String("app-key", "", "the PEM private key the run's Dispatch signs its App JWT with (PKCS#8 or PKCS#1): the App routes answer only a JWT its public key verifies")
	upstream := flags.String("upstream", "https://api.github.com", "GitHub's REST API, which every read is forwarded to")
	logPath := flags.String("log", "", "the JSON-lines log of the requests the front serves (standard error when not given)")
	if err := flags.Parse(args); err != nil {
		return frontConfig{}, err
	}
	if flags.NArg() > 0 {
		return frontConfig{}, fmt.Errorf("front takes flags only, not %q", flags.Args())
	}
	if err := missingFlags(
		requiredFlag{"port-file", *portFile}, requiredFlag{"repo", *repo}, requiredFlag{"token-command", *command},
		requiredFlag{"app-slug", *appSlug}, requiredFlag{"app-key", *appKey},
	); err != nil {
		return frontConfig{}, err
	}
	if *appID <= 0 {
		return frontConfig{}, errors.New("missing --app-id, a whole number above zero")
	}
	owner, name, err := splitRepo(*repo)
	if err != nil {
		return frontConfig{}, err
	}
	upstreamURL, err := httpURL("upstream", *upstream)
	if err != nil {
		return frontConfig{}, err
	}
	publicKey, err := readAppKey(*appKey)
	if err != nil {
		return frontConfig{}, err
	}
	return frontConfig{
		listen:   *listen,
		portFile: *portFile,
		owner:    owner,
		name:     name,
		tokens:   newTokenSource(*command, owner, stderr),
		appID:    *appID,
		appSlug:  *appSlug,
		appKey:   publicKey,
		upstream: strings.TrimSuffix(upstreamURL, "/"),
		logPath:  *logPath,
	}, nil
}

// requiredFlag is a flag that must be given, by its name and the value it was given.
type requiredFlag struct {
	name, value string
}

// missingFlags names every flag of flags that was given no value, in the order given.
func missingFlags(flags ...requiredFlag) error {
	var missing []string
	for _, f := range flags {
		if strings.TrimSpace(f.value) == "" {
			missing = append(missing, "--"+f.name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("missing %s (%s)", strings.Join(missing, ", "), usage)
}

// splitRepo splits OWNER/NAME.
func splitRepo(repo string) (owner, name string, err error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("--repo %q is not OWNER/NAME", repo)
	}
	return owner, name, nil
}

// httpURL is raw when it is an absolute http(s) URL with a host, and an error naming the flag
// otherwise.
func httpURL(flagName, raw string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("--%s %q is not an absolute http(s) URL", flagName, raw)
	}
	return raw, nil
}

// readSecret is the webhook secret path holds, trimmed as the listener trims
// ENVOY_GITHUB_WEBHOOK_SECRET (strings.TrimSpace, packages/envoy/internal/webhook/config.go:155),
// so the relay signs with the very secret the route checks
// (packages/envoy/internal/webhook/github.go:137).
func readSecret(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read --secret-file: %w", err)
	}
	secret := strings.TrimSpace(string(raw))
	if secret == "" {
		return "", errors.New("--secret-file holds no secret")
	}
	return secret, nil
}

// jsonLog writes one JSON object a line. The front's handlers share one, so each line is written
// whole under its lock.
type jsonLog struct {
	mu  sync.Mutex
	out io.Writer
}

// openLog opens the log at path for appending, or writes to fallback when path is empty. The
// returned function closes what openLog opened.
func openLog(path string, fallback io.Writer) (*jsonLog, func() error, error) {
	if path == "" {
		return &jsonLog{out: fallback}, func() error { return nil }, nil
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open the log: %w", err)
	}
	return &jsonLog{out: file}, file.Close, nil
}

// line writes entry as one JSON line.
func (l *jsonLog) line(entry any) {
	encoded, err := json.Marshal(entry)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.out.Write(append(encoded, '\n'))
}

// logTime is the time a log line is stamped with.
func logTime(now time.Time) string {
	return now.UTC().Format(time.RFC3339Nano)
}
