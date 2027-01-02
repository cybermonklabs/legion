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
	"io/fs"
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
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/testnats/calloutinventory"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "calloutd: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("calloutd", flag.ContinueOnError)
	keys := flags.String("keys", "", "the directory natsd -callout-keys keeps service.seed, issuer.seed and xkey.seed in")
	server := flags.String("nats", "", "the servers' client URLs, comma separated")
	introspect := flags.String("introspect", "", "the broker's introspection route, which every session's token is asked of; without it every session is refused")
	sessionsNative := flags.Bool("sessions-native", false, "admit every session on the path native, with the rights that the broker gives a session there; no session's path or list of projects is stored, so none is refused for another one")
	listed := flags.String("services", "", "the services admitted by their token, as BROKER_NATS_SERVICES lists them")
	tokenDir := flags.String("service-tokens", "", "the directory of the services' tokens: each file is named by an account and holds that account's token")
	daemonProjects := flags.String("daemon-projects", "", "the verified daemon account's exchange row, account=PROJECT[,PROJECT]")
	refuseFor := flags.Duration("refuse-services-for", 0, "how long after its first service request every service is refused")
	operatorMade := flags.Bool("streams-operator-made", false, "answer every client but the operator and the topology service without a stream create, update, delete or restore, except that the two audit drills keep the delete of audit/drill, a stream that cannot exist")
	account := flags.String("account", "", "the hub account every client is placed in, as BROKER_NATS_ACCOUNT names it")
	clickHouse := flags.String("clickhouse-issuer", "", "the public key ClickHouse's user JWTs are signed by, as BROKER_NATS_CLICKHOUSE_ISSUER names it")
	clickHouseGrant := flags.String("clickhouse-grant", "", "a JSON file of the grant ClickHouse's reader is answered with in place of its own, for a negative control")
	serviceGrants := flags.String("service-grants", "", "a directory whose file <kind>.json holds the grant a user named <kind>/… is answered with in place of its own, read at each decision")
	holdPhase := flags.String("hold-phase", "", "the phase of the writer hold row the service reads, released, prepare or held; without it the service reads no row")
	wakeReaders := flags.String("wake-readers", "", "the wake readers the wake-advisories subscriber's grant enrolls, as BROKER_NATS_WAKE_READERS lists them")
	if err := flags.Parse(args); err != nil {
		return err
	}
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
	var projectLookup func(account, issuer string) ([]string, bool)
	if *daemonProjects != "" {
		daemonAccount, projectList, ok := strings.Cut(*daemonProjects, "=")
		if !ok || daemonAccount == "" {
			return errors.New("-daemon-projects must be account=PROJECT[,PROJECT]")
		}
		projects := strings.Split(projectList, ",")
		for _, project := range projects {
			if _, err := natsgrant.DaemonConsumers(project); err != nil {
				return fmt.Errorf("-daemon-projects: %w", err)
			}
		}
		projectLookup = func(caller, _ string) ([]string, bool) {
			if caller != daemonAccount {
				return nil, false
			}
			return projects, true
		}
	}
	protected, err := calloutinventory.Of(services, projectLookup)
	if err != nil {
		return fmt.Errorf("-services protected consumers: %w", err)
	}
	readers, err := config.ParseNATSWakeReaders(*wakeReaders, protected.Projects(), services)
	if err != nil {
		return fmt.Errorf("-wake-readers: %w", err)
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
	decide, err = serviceGrantsDecision(*serviceGrants, decide)
	if err != nil {
		return err
	}
	hold, err := holdView(*holdPhase)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	deps := natscallout.Deps{
		Introspect:          sessions,
		ServiceToken:        tokens.caller,
		Log:                 slog.New(slog.NewTextHandler(os.Stdout, nil)),
		StreamsOperatorMade: *operatorMade,
		ClickHouseIssuer:    clickHouseIssuer,
		DaemonProjects:      projectLookup,
		Hold:                hold,
	}
	if *sessionsNative {
		deps.Paths, deps.NativeGrant, deps.Lists = onNative, natsgrant.NativeSession, anyList
	}
	service, err := natscallout.StartDeciding(ctx, natscallout.Settings{
		URLs:           strings.Split(*server, ","),
		SeedFile:       filepath.Join(*keys, "service.seed"),
		IssuerSeedFile: filepath.Join(*keys, "issuer.seed"),
		XKeySeedFile:   filepath.Join(*keys, "xkey.seed"),
		Services:       services,
		Account:        *account,
		Protected:      protected,
		WakeReaders:    readers,
	}, deps, decide)
	if err != nil {
		return err
	}
	defer service.Close()
	if err := service.Ready(ctx); err != nil {
		return fmt.Errorf("stopped before the service reached %s: %w", *server, err)
	}
	fmt.Println("calloutd: ready")
	<-ctx.Done()
	return nil
}

func onNative(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
	return sessionpath.Admission{Path: sessionpath.Native}, nil, nil
}

func anyList(context.Context, string, sessionlist.List, time.Duration) (string, []string, error) {
	return "calloutd", nil, nil
}

const holdID = "calloutd"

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

func serviceGrantsDecision(dir string, decide natscallout.DecideFunc) (natscallout.DecideFunc, error) {
	if dir == "" {
		return decide, nil
	}
	if _, err := os.ReadDir(dir); err != nil {
		return nil, fmt.Errorf("-service-grants: %w", err)
	}
	return func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, req natscallout.Request) (natscallout.Decision, error) {
		decision, err := decide(ctx, deps, services, req)
		if err != nil {
			return decision, err
		}
		kind, _, _ := strings.Cut(decision.Name, "/")
		path := filepath.Join(dir, kind+".json")
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return decision, nil
		}
		if err != nil {
			return natscallout.Decision{}, fmt.Errorf("-service-grants: %w", err)
		}
		var grant natsgrant.Permissions
		if err := json.Unmarshal(raw, &grant); err != nil {
			return natscallout.Decision{}, fmt.Errorf("-service-grants %s: %w", path, err)
		}
		decision.Grant = grant
		return decision, nil
	}, nil
}

const serviceTokenLife = 50 * time.Minute

type serviceTokens struct {
	accounts   map[string]identity.Account
	refuseFor  time.Duration
	firstAsked atomic.Pointer[time.Time]
}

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

func (s *serviceTokens) caller(_ context.Context, raw string) (identity.Caller, error) {
	if s.refusing() {
		return identity.Caller{}, fmt.Errorf("calloutd refuses every service for -refuse-services-for %s after its first service request", s.refuseFor)
	}
	account, held := s.accounts[raw]
	if !held {
		return identity.Caller{}, errors.New("no file of -service-tokens holds the token")
	}
	now := time.Now()
	return identity.Caller{Account: account, IssuedAt: now, Expiry: now.Add(serviceTokenLife)}, nil
}

func (s *serviceTokens) refusing() bool {
	if s.refuseFor <= 0 {
		return false
	}
	now := time.Now()
	s.firstAsked.CompareAndSwap(nil, &now)
	return time.Since(*s.firstAsked.Load()) < s.refuseFor
}

func noIntrospection(context.Context, string) (oauthwire.Introspection, error) {
	return oauthwire.Introspection{}, errors.New("calloutd was started with no -introspect, so it refuses every session")
}

func introspector(route string) func(context.Context, string) (oauthwire.Introspection, error) {
	client := &http.Client{}
	return func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		form := url.Values{"token": {token}}.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(form))
		if err != nil {
			return oauthwire.Introspection{}, err
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Authorization", "Bearer calloutd")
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
