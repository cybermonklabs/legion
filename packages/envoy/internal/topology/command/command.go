// Package command runs the commands that apply and check Envoy's declared JetStream topology:
// `envoy-infra topology` (packages/envoy/infra) and envoy-topology, the envoy image's binary that
// the hub's provisioning Job runs (cmd/envoy-topology). It is in the Envoy module, so the image
// builds it with no file of the infra module.
package command

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/redact"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// usageText is the help of the command named name, with "<name>" in place of the name.
const usageText = `usage: <name> apply --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
       <name> check --servers <urls> (--token-file <path> | --seed-file <path>) [--admit-wait <duration>]
  apply makes missing stores and, in fixed consumer-name mode, their declared consumers, and
    updates toward the declared settings without deleting anything or lowering a limit. In fresh
    mode it makes no consumer and prints each missing one as owed: to Dispatch, or to the hub's
    operator for one a reader binds by a fixed name.
  check reads the declared stores and consumers without changing anything and compares every
    key of each configuration; each difference is printed on its own line, named by its JSON
    key. A missing consumer that Dispatch makes in fresh mode is reported as owed to Dispatch,
    not as a difference; a missing one a reader binds by a fixed name is a difference in both
    modes.
  --servers is the hub's NATS URLs, comma-separated.
  --token-file holds the topology service's token for the auth service. --seed-file instead
    holds a static topology user's nkey seed. Exactly one credential file is required.
  --admit-wait defaults to 0. Authorization refusals are logged with the time and retried every
    10 seconds until this duration passes. Any other connection error ends the command at once.
  --help prints this help.
  ENVOY_CONSUMER_NAMES: unset or fixed makes every declared consumer; fresh makes none. Any other
    value is a usage error.
  Exit codes: 0 applied, owed consumers included, or no differences; 1 a difference, refusal or
    failed request; 2 usage.
`

// admissionInterval is the fixed wait between authorization refusals, not a reconnect backoff.
const admissionInterval = 10 * time.Second

// Command runs the command named name (`envoy-infra topology` or `envoy-topology`) with args, the
// words after its name, and returns its exit code. It reads the consumer-name mode once through
// the caller's environment lookup before connecting, so concurrent calls need not change the
// process environment.
func Command(ctx context.Context, name string, args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	help := strings.ReplaceAll(usageText, "<name>", name)
	word := ""
	if len(args) > 0 {
		word = args[0]
	}
	switch word {
	case "-h", "-help", "--help":
		fmt.Fprint(stderr, help)
		return 0
	case "apply", "check":
	default:
		// A seed pasted as a word must never be repeated in a usage error.
		fmt.Fprintln(stderr, name+": the subcommand is apply or check")
		fmt.Fprint(stderr, help)
		return 2
	}
	program := name + " " + word
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma-separated")
	tokenFile := flags.String("token-file", "", "the topology service's token file")
	seedFile := flags.String("seed-file", "", "the static topology user's nkey seed file")
	admitWait := flags.Duration("admit-wait", 0, "the bound on waiting for authorization")
	usage := func(problem string) int {
		fmt.Fprintf(stderr, "%s: %s\n", program, problem)
		fmt.Fprint(stderr, help)
		return 2
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, help)
			return 0
		}
		// flag's own error quotes rejected words and values, which may hold a credential.
		return usage("a flag it does not take, or a value it cannot parse")
	}
	if flags.NArg() > 0 {
		return usage("it takes no words after its flags")
	}
	if (*tokenFile == "") == (*seedFile == "") {
		return usage("exactly one of --token-file and --seed-file is required, not both or neither")
	}
	if *servers == "" {
		return usage("--servers is required")
	}
	if *admitWait < 0 {
		return usage("--admit-wait must be 0 or greater")
	}
	value := getenv(consumernames.ModeEnvVar)
	if err := checkConsumerNames(value); err != nil {
		return usage(err.Error())
	}
	names := reconcile.FixedNames
	if value == reconcile.FreshNames.String() {
		names = reconcile.FreshNames
	}

	// A publish denied by the grant gets an asynchronous permissions error, not a JetStream
	// reply. End that request with its refusal rather than leaving it waiting for a reply.
	work, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	handler := nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
		if errors.Is(err, nats.ErrPermissionViolation) {
			cancel(err)
		}
	})
	conn, err := awaitAdmission(work, *servers, *tokenFile, *seedFile, *admitWait, stderr, handler)
	if err != nil {
		fmt.Fprintf(stderr, "%s: connect: %v\n", program, err)
		return 1
	}
	defer conn.Close()
	if word == "apply" {
		changes, owed, err := reconcile.Apply(work, conn, topology.Declared(), names)
		for _, change := range changes {
			fmt.Fprintln(stdout, change.String())
		}
		for _, consumer := range owed {
			fmt.Fprintln(stdout, consumer.String())
		}
		if err != nil {
			printErrors(stderr, program, requestError(work, err))
			return 1
		}
		return 0
	}
	differences, owed, err := reconcile.Check(work, conn, topology.Declared(), names)
	for _, difference := range differences {
		fmt.Fprintln(stdout, difference.String())
	}
	for _, consumer := range owed {
		fmt.Fprintln(stdout, consumer.String())
	}
	if err != nil {
		printErrors(stderr, program, requestError(work, err))
		return 1
	}
	if len(differences) > 0 {
		return 1
	}
	return 0
}

// checkConsumerNames refuses an ENVOY_CONSUMER_NAMES a consumer creator would refuse at its start
// (consumernames.ParseMode): "" (unset), "fixed" and "fresh", exactly as written. A value holding
// an nkey seed is refused first, naming the setting and never the value, since the refusal below
// quotes it. Its words are infra/core's CheckConsumerNames', which a component's input takes.
func checkConsumerNames(value string) error {
	if bus.HoldsSeed(value) {
		return errors.New(consumernames.ModeEnvVar + " holds an nkey seed (not echoed)")
	}
	if _, err := consumernames.ParseMode(value); err == nil {
		return nil
	}
	return fmt.Errorf("%s %q must be %q or %q (%s); leave it unset for %s",
		consumernames.ModeEnvVar, value, consumernames.ModeFixed, consumernames.ModeFresh, consumernames.ModeEnvVar, consumernames.ModeFixed)
}

// connect reads the chosen credential on each attempt. File errors name the flag and system
// reason, never the path: a pasted token or seed may have been given where the path belongs.
func connect(servers, tokenFile, seedFile string, handler nats.Option) (*nats.Conn, error) {
	options := []nats.Option{nats.Name("envoy-infra-topology"), nats.CustomInboxPrefix(natsgrant.TopologyInbox),
		nats.Timeout(10 * time.Second), nats.MaxReconnects(0), handler}
	if seedFile != "" {
		credential, err := nats.NkeyOptionFromSeed(seedFile)
		if err != nil {
			if errors.As(err, new(*fs.PathError)) {
				err = redact.File(err)
			}
			return nil, fmt.Errorf("--seed-file names a seed file that could not be read: %w", err)
		}
		options = append(options, credential)
	} else {
		token, err := natscred.ServiceFile(tokenFile, "--token-file").Read()
		if err != nil {
			return nil, err
		}
		options = append(options, nats.UserInfo(natscred.ServiceUser, token))
	}
	return nats.Connect(servers, options...)
}

// awaitAdmission retries only the server's authorization refusals, every ten seconds, until
// wait passes. A cancelled context interrupts the wait without another connection attempt.
func awaitAdmission(ctx context.Context, servers, tokenFile, seedFile string, wait time.Duration, stderr io.Writer, handler nats.Option) (*nats.Conn, error) {
	end := time.Now().Add(wait)
	ended := func(err error) error {
		return fmt.Errorf("admission wait of %s ended; last refusal: %w", wait, err)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := connect(servers, tokenFile, seedFile, handler)
		if err == nil {
			return conn, nil
		}
		if !authorizationRefusal(err) {
			return nil, err
		}
		fmt.Fprintf(stderr, "%s refused: %v\n", time.Now().Format(time.RFC3339Nano), err)
		if wait == 0 {
			return nil, err
		}
		remaining := time.Until(end)
		if remaining <= 0 {
			return nil, ended(err)
		}
		timer := time.NewTimer(min(admissionInterval, remaining))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		if !time.Now().Before(end) {
			return nil, ended(err)
		}
	}
}

// authorizationRefusal is the same set of credential refusals the bus's connection loop uses.
// No dial, protocol or file-read error belongs to this set.
func authorizationRefusal(err error) bool {
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, nats.ErrAuthExpired) ||
		errors.Is(err, nats.ErrAuthRevoked) || errors.Is(err, nats.ErrAccountAuthExpired)
}

// requestError preserves the request's error and any asynchronous permission refusal that
// cancelled it, so a refused publish is not reported merely as context cancellation.
func requestError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) && !errors.Is(context.Cause(ctx), context.Canceled) {
		return errors.Join(err, context.Cause(ctx))
	}
	return err
}

// printErrors prints every joined error on its own line, including each Refusal Apply returns.
func printErrors(w io.Writer, program string, err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			printErrors(w, program, child)
		}
		return
	}
	fmt.Fprintf(w, "%s: %v\n", program, err)
}
