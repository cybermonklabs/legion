// Command calloutd runs the NATS auth service (internal/cipher/natscallout) for a server with the
// auth callout, the one natsd -callout-keys runs or a test's testnats.StartWithCallout, deciding a
// session's token by what a broker's introspection route answers over HTTP. The secrets broker
// runs the same service in its replicas (cmd/cipherd) with its own introspection in process; this
// stands in for it where a client's test holds the broker's answers itself:
// packages/envoy-client's src/__tests__/nats-credential.test.ts serves the token exchange and the
// introspection route, and so decides which token the service admits and when.
//
// It also admits the services -services lists, in the form BROKER_NATS_SERVICES writes them
// (config.ParseNATSServices), each by the token a file holds: every file of the -service-tokens
// directory is named by an account as the setting writes one, such as
// system:serviceaccount:envoy:topology, and holds that account's token. A service that presents a
// file's token as its CONNECT password is answered as that account's caller, live at the request,
// and so with its entry's kind's grant, as the broker answers a platform token it verified. So a
// test drives a service through the auth callout, the path a deployed hub admits it by, rather
// than through a static user. -refuse-services-for refuses every service for that long after the
// ready line, for a test of a client's wait for its admission. With -services, -introspect may be
// left out, and every session is then refused.
//
// -hold-phase gives the service a writer hold row in that phase, which calloutd signs at its start
// with a key of its own and serves at every read, so the operator entry's users are answered as
// under a deployed hold; without it the service reads no row, as a broker whose
// BROKER_NATS_HOLD_READ is false. The layout step of each request comes from the server tags the
// request carries, as in production, and -account names the account a request with no step tag
// places its clients in.
//
// It is a test fixture, not a product. It verifies no platform token, reads the three seeds natsd
// -callout-keys writes from the -keys directory, and lives under internal/testnats so nothing
// outside this module can import it.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// The wait for the service's subscription to reach the server has no bound of its own, as natsd's
// wait for its server has none: a server that is slow to answer, as on a loaded machine, is waited
// for for as long as it takes, and the caller's own wait for the "calloutd: ready" line, which is
// bounded by its test's deadline alone, decides when that is too long. A signal ends the wait.
//
// An introspection has no bound of its own either: the service hands each one the context of its
// decision, whose deadline is the request's budget (natscallout's deliver), so a route that does
// not answer is refused at that budget as the deployed service refuses it.

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "calloutd: %v\n", err)
		os.Exit(1)
	}
}

// run starts the service on the servers -nats names with the keys in -keys, admitting the services
// -services lists by the tokens of -service-tokens and ClickHouse's user JWTs -clickhouse-issuer
// signed, placing every client of a request with no step tag in the account -account names, under
// the hold row -hold-phase names, prints "calloutd: ready" once its subscription has reached the
// server, and returns once a signal has stopped it. -clickhouse-grant names a JSON file of a
// natsgrant.Permissions that ClickHouse's reader is answered with in place of
// natsgrant.ClickHouse, for a negative control that gives the reader another identity's grant.
func run(args []string) error {
	flags := flag.NewFlagSet("calloutd", flag.ContinueOnError)
	keys := flags.String("keys", "", "the directory natsd -callout-keys keeps service.seed, issuer.seed and xkey.seed in")
	server := flags.String("nats", "", "the servers' client URLs, comma separated")
	introspect := flags.String("introspect", "", "the broker's introspection route, which every session's token is asked of; without it every session is refused")
	listed := flags.String("services", "", "the services admitted by their token, as BROKER_NATS_SERVICES lists them")
	tokenDir := flags.String("service-tokens", "", "the directory of the services' tokens: each file is named by an account and holds that account's token")
	refuseFor := flags.Duration("refuse-services-for", 0, "how long after the ready line every service is refused")
	account := flags.String("account", "", "the hub account every client is placed in, as BROKER_NATS_ACCOUNT names it")
	clickHouse := flags.String("clickhouse-issuer", "", "the public key ClickHouse's user JWTs are signed by, as BROKER_NATS_CLICKHOUSE_ISSUER names it")
	clickHouseGrant := flags.String("clickhouse-grant", "", "a JSON file of the grant ClickHouse's reader is answered with in place of its own, for a negative control")
	holdPhase := flags.String("hold-phase", "", "the phase of the writer hold row the service reads, released, prepare or held; without it the service reads no row")
	if err := flags.Parse(args); err != nil {
		return err
	}
	// The broker behind this service is told about no Kubernetes issuer, so a listed account names
	// none (boot.Settings{}), as testnatscallout's hub lists its services.
	services, err := config.ParseNATSServices(*listed, boot.Settings{})
	if err != nil {
		return fmt.Errorf("-services: %w", err)
	}
	clickHouseIssuer, err := config.ParseNATSClickHouseIssuer(*clickHouse)
	if err != nil {
		return fmt.Errorf("-clickhouse-issuer: %w", err)
	}
	if *keys == "" || *server == "" || (*introspect == "" && len(services) == 0 && clickHouseIssuer == "") {
		return errors.New("-keys and -nats are each required, and -introspect unless -services or -clickhouse-issuer is given")
	}
	accounts, err := readServiceTokens(*tokenDir)
	if err != nil {
		return err
	}
	tokens := &serviceTokens{accounts: accounts, refuseFor: *refuseFor}
	sessions := noIntrospection
	if *introspect != "" {
		sessions = introspector(*introspect)
	}
	decide, err := clickHouseDecision(*clickHouseGrant)
	if err != nil {
		return err
	}
	hold, err := holdView(*holdPhase)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	service, err := natscallout.StartDeciding(ctx, natscallout.Settings{
		URLs:           strings.Split(*server, ","),
		SeedFile:       filepath.Join(*keys, "service.seed"),
		IssuerSeedFile: filepath.Join(*keys, "issuer.seed"),
		XKeySeedFile:   filepath.Join(*keys, "xkey.seed"),
		Services:       services,
		Account:        *account,
	}, natscallout.Deps{
		Introspect:       sessions,
		ServiceToken:     tokens.caller,
		Log:              slog.New(slog.NewTextHandler(os.Stdout, nil)),
		ClickHouseIssuer: clickHouseIssuer,
		Hold:             hold,
	}, decide)
	if err != nil {
		return err
	}
	defer service.Close()
	if err := service.Ready(ctx); err != nil {
		// Only the signal ends Ready before the subscription reaches the server.
		return fmt.Errorf("stopped before the service reached %s: %w", *server, err)
	}
	tokens.readyNow()
	fmt.Println("calloutd: ready")
	<-ctx.Done()
	return nil
}

// holdID is the hold id of the row -hold-phase gives the service.
const holdID = "calloutd"

// holdView is the service's view of a hold row in phase, signed now by a key calloutd makes and
// lists as the one key rows verify against, and read back unchanged at every decision; nil, no
// row read, for no phase. A phase the row cannot hold is refused, naming it.
func holdView(phase string) (*natscallout.HoldView, error) {
	switch natsgrant.OperatorPhase(phase) {
	case "":
		return nil, nil
	case natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld:
	default:
		return nil, fmt.Errorf("-hold-phase %q is no phase of the hold row: released, prepare or held", phase)
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("-hold-phase: make the row's key: %w", err)
	}
	signedAt := time.Now().UTC().Truncate(time.Microsecond)
	sig, err := signedrecord.Sign(private, signedrecord.HoldRow(1, phase, holdID, signedAt))
	if err != nil {
		return nil, fmt.Errorf("-hold-phase: sign the row: %w", err)
	}
	row := natshold.Reading{Gen: 1, Phase: phase, HoldID: holdID, SignedAt: signedAt, Sig: sig}
	read := func(context.Context) (natshold.Reading, bool, error) { return row, true, nil }
	return natscallout.NewHoldView(read, []ed25519.PublicKey{public}, nil, nil), nil
}

// clickHouseDecision is natscallout.Decide, or, when path names a file, Decide with the grant that
// file holds (a natsgrant.Permissions in JSON) in place of the one it answers ClickHouse's reader
// with: a request of the CONNECT user natscred.ClickHouseUser that Decide admitted.
func clickHouseDecision(path string) (natscallout.DecideFunc, error) {
	if path == "" {
		return natscallout.Decide, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-clickhouse-grant: %w", err)
	}
	var grant natsgrant.Permissions
	if err := json.Unmarshal(raw, &grant); err != nil {
		return nil, fmt.Errorf("-clickhouse-grant %s: %w", path, err)
	}
	return func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
		decision, err := natscallout.Decide(ctx, deps, services, req)
		if err == nil && req.User == natscred.ClickHouseUser {
			decision.Grant = grant
		}
		return decision, err
	}, nil
}

// serviceTokenLife is how long the caller of a service's token lives from the moment calloutd
// answers it: within natscallout's longestServiceToken, a token login's hour beside the proof
// clock skew, past which the service refuses a token as too long-lived, so a listed account's
// caller is live at its request and admitted.
const serviceTokenLife = 50 * time.Minute

// serviceTokens answers a service's token (natscallout.Deps.ServiceToken): accounts is the account
// each token of the -service-tokens directory names, read once at the start, and refuseFor how long
// after the ready line every service is refused (-refuse-services-for).
type serviceTokens struct {
	accounts  map[string]identity.Account
	refuseFor time.Duration
	// readyAt holds the moment of the ready line, or nil before the service is ready.
	readyAt atomic.Pointer[time.Time]
}

// readServiceTokens reads dir, whose every file is named by an account, written as
// BROKER_NATS_SERVICES writes one (config.ParseAccount), and holds that account's token, less a
// trailing newline, and answers each token's account. It refuses a file whose name is no account,
// and two files that hold one token, which would be no one account's. With no -service-tokens, dir
// is empty and holds no token.
func readServiceTokens(dir string) (map[string]identity.Account, error) {
	accounts := map[string]identity.Account{}
	if dir == "" {
		return accounts, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("-service-tokens: %w", err)
	}
	holders := map[string]string{}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		account, err := config.ParseAccount("-service-tokens", path, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("-service-tokens: %s is named by no account: %w", path, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("-service-tokens: %w", err)
		}
		token := strings.TrimSuffix(string(raw), "\n")
		if other, twice := holders[token]; twice {
			return nil, fmt.Errorf("-service-tokens: %s and %s hold one token", other, path)
		}
		holders[token] = path
		accounts[token] = account
	}
	return accounts, nil
}

// caller answers raw: refused while -refuse-services-for has not passed since the ready line,
// refused when no file holds it, and otherwise the caller of the account whose file holds it,
// issued now and expiring serviceTokenLife on. No refusal names the token, since the service logs
// each refusal's cause.
func (s *serviceTokens) caller(_ context.Context, raw string) (identity.Caller, error) {
	if s.refusing() {
		return identity.Caller{}, fmt.Errorf("calloutd refuses every service for -refuse-services-for %s after its ready line", s.refuseFor)
	}
	account, held := s.accounts[raw]
	if !held {
		return identity.Caller{}, errors.New("no file of -service-tokens holds the token")
	}
	now := time.Now()
	return identity.Caller{Account: account, IssuedAt: now, Expiry: now.Add(serviceTokenLife)}, nil
}

// refusing is whether refuseFor has not yet passed since the ready line, which before that line it
// has not.
func (s *serviceTokens) refusing() bool {
	if s.refuseFor <= 0 {
		return false
	}
	readyAt := s.readyAt.Load()
	return readyAt == nil || time.Since(*readyAt) < s.refuseFor
}

// readyNow records now as the moment of the ready line, which run prints right after, so the
// line a caller reads comes no earlier than the moment refuseFor counts from.
func (s *serviceTokens) readyNow() {
	now := time.Now()
	s.readyAt.Store(&now)
}

// noIntrospection is the introspection of a calloutd started with no -introspect: an error, over
// which the service refuses every session as it refuses one whose broker it cannot reach.
func noIntrospection(context.Context, string) (oauthwire.Introspection, error) {
	return oauthwire.Introspection{}, errors.New("calloutd was started with no -introspect, so it refuses every session")
}

// introspector asks route what the broker knows of a token: an RFC 7662 form POST, answered by
// the broker's own wire (oauthwire.Introspection). A route that does not answer 200 with that
// shape is an error, which the service refuses the connection over as a broker it cannot reach.
func introspector(route string) func(context.Context, string) (oauthwire.Introspection, error) {
	client := &http.Client{}
	return func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		form := url.Values{"token": {token}}.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(form))
		if err != nil {
			return oauthwire.Introspection{}, err
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response, err := client.Do(request)
		if err != nil {
			return oauthwire.Introspection{}, err
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != http.StatusOK {
			return oauthwire.Introspection{}, fmt.Errorf("the introspection route answered HTTP %d", response.StatusCode)
		}
		var answer oauthwire.Introspection
		if err := json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&answer); err != nil {
			return oauthwire.Introspection{}, fmt.Errorf("read the introspection answer: %w", err)
		}
		return answer, nil
	}
}
