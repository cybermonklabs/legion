package dispatchstack

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The services of a stack, the modes a run starts them in, and the start and stop of every stack
// of a run. One launcher process starts every stack of a run at once, as e2e/harness-pool.ts did,
// so the binaries provider's one initdb serves them all; each stack starts its services in one
// order, each once the services it depends on are ready:
//
//  1. its Postgres, its bus and its file-store bucket;
//  2. its fakes, all ready;
//  3. under DISPATCH_E2E_SIGNIN=oidc, the sign-in issuer;
//  4. in two-process mode, the round-robin proxy, in front of ports held for Dispatch A and B;
//  5. Dispatch, or Dispatch A and B (B first where it is an earlier build);
//  6. the real broker's issuer and the real broker, whose page links to the stack's Dispatch;
//  7. the plain-HTTP proxy, in front of Dispatch's port.
//
// Once every stack is ready, the launcher writes each stack's line in index order, the manifest
// file, and the ready line (manifest.go). It then watches every process: one that ends by itself is
// named in an "exited" line, and the launcher stops the rest and fails. SIGTERM, SIGINT and SIGHUP
// stop every stack and end the launcher with status 0: each process's group gets SIGTERM and, 10 s
// later, SIGKILL; then the fakes, the buses and the Postgres servers stop, and the run's directory
// is removed.

// Options are the launcher's flags, as cmd/dispatch-stack reads them.
type Options struct {
	// Stacks is how many stacks the run starts, each with services of its own: 1 or more.
	Stacks int
	// Bus gives each stack a JetStream server of its own (bus.go), or, in a run of one stack, the
	// one DISPATCH_E2E_NATS_URLS names.
	Bus bool
	// Components are the parts of a stack the run starts (ParseComponents), nil for every part.
	Components []string
	// LogDir is where each process of a stack writes its output, as <name>.log, in worker-<index>
	// in a run of more than one stack; empty for the launcher's standard error.
	LogDir string
	// ManifestFile is where the stacks are written once ready, empty for nowhere (manifest.go).
	ManifestFile string
	// ListenFrom is the unix socket of a scripts/e2e/lib/held-port.py keeper, whose socket the
	// stack's one Dispatch serves on.
	ListenFrom string
	// OwnDatabase is a database the launcher creates on DATABASE_URL's server at its start and
	// drops at its stop, which the stack's Dispatch runs on.
	OwnDatabase string
	// NoPeers points Dispatch at an Envoy and a GitHub address that refuse every connection and at
	// no broker, and starts none of their fakes.
	NoPeers bool
	// BinDir is the directory `dispatch-stack build` wrote, empty for DISPATCH_E2E_BIN_DIR's.
	BinDir string
	// DispatchDir is packages/dispatch of the checkout whose proxies and web dist the run serves,
	// beside the packages/envoy Dispatch runs in; empty for the working directory.
	DispatchDir string
}

// UsageError is a refusal of the launcher's flags, which cmd/dispatch-stack exits 2 for.
type UsageError struct{ Reason string }

func (e UsageError) Error() string { return e.Reason }

// The parts of a stack --components names.
const (
	componentPostgres   = "postgres"
	componentBus        = "bus"
	componentEnvoy      = "envoy"
	componentGitHub     = "github"
	componentBroker     = "broker"
	componentEmbedder   = "embedder"
	componentSignIn     = "signin"
	componentDispatch   = "dispatch"
	componentRealBroker = "realbroker"
	componentPlainHTTP  = "plainhttp"
)

// componentNames are the parts, in the order a stack starts them. A fake's part is its product's
// name in the fakes' registry (fakes.go).
var componentNames = []string{
	componentPostgres, componentBus, componentEnvoy, componentGitHub, componentBroker,
	componentEmbedder, componentSignIn, componentDispatch, componentRealBroker, componentPlainHTTP,
}

// ParseComponents reads --components: parts of componentNames separated by commas, each once.
func ParseComponents(list string) ([]string, error) {
	var parsed []string
	for part := range strings.SplitSeq(list, ",") {
		part = strings.TrimSpace(part)
		switch {
		case !slices.Contains(componentNames, part):
			return nil, UsageError{fmt.Sprintf("--components names %q, which is none of %s", part, strings.Join(componentNames, ", "))}
		case slices.Contains(parsed, part):
			return nil, UsageError{fmt.Sprintf("--components names %s twice", part)}
		}
		parsed = append(parsed, part)
	}
	return parsed, nil
}

// The services of a stack, by the name the launcher's lines and its inventory test call them.
const (
	servicePostgresGiven    = "Postgres (given)"
	servicePostgresBinaries = "Postgres (binaries)"
	servicePostgresImage    = "Postgres (image)"
	serviceBus              = "bus"
	serviceBucket           = "bucket"
	serviceFakeEnvoy        = "fake Envoy"
	serviceFakeGitHub       = "fake GitHub"
	serviceFakeBroker       = "fake broker"
	serviceFakeEmbedder     = "fake embedder"
	serviceSignInIssuer     = "sign-in issuer"
	serviceDispatch         = "Dispatch"
	serviceRoundRobinProxy  = "round-robin proxy"
	serviceDispatchA        = "Dispatch A"
	serviceDispatchB        = "Dispatch B"
	serviceRealBrokerIssuer = "real broker's issuer"
	serviceRealBroker       = "real broker"
	servicePlainHTTPProxy   = "plain-HTTP proxy"
)

// stackService is one service of a stack.
type stackService struct {
	name string
	// component is the part of a stack --components starts it with: a stack starts no service
	// whose part the run leaves out.
	component string
	// process is its name among the stack's processes in the launcher's lines, and its log's
	// name; empty for a service the launcher serves in its own process or a provider runs.
	process string
	// starts is whether a stack of the run p plans starts it, its part named.
	starts func(p stackPlan) bool
}

// stackServices is every service a stack can run, in the order a stack starts them. The launcher
// starts a service only where its row says the run starts it (stackPlan.starts).
var stackServices = []stackService{
	{servicePostgresGiven, componentPostgres, "", func(p stackPlan) bool {
		return !p.settings.Deployed() && p.settings.DatabaseURL != ""
	}},
	{servicePostgresBinaries, componentPostgres, "", func(p stackPlan) bool {
		return !p.settings.Deployed() && p.settings.DatabaseURL == "" && p.settings.PostgresBin != ""
	}},
	{servicePostgresImage, componentPostgres, "", func(p stackPlan) bool {
		return !p.settings.Deployed() && p.settings.DatabaseURL == "" && p.settings.PostgresBin == ""
	}},
	// --bus asks for it, and so does a --components that names it.
	{serviceBus, componentBus, "", func(p stackPlan) bool { return p.bus && p.settings.NATSURLs == nil }},
	{serviceBucket, componentDispatch, "", func(p stackPlan) bool {
		return !p.settings.Deployed() && p.settings.FileStoreEndpoint != ""
	}},
	{serviceFakeEnvoy, componentEnvoy, "", func(p stackPlan) bool { return p.startsFake(componentEnvoy) }},
	{serviceFakeGitHub, componentGitHub, "", func(p stackPlan) bool { return p.startsFake(componentGitHub) }},
	{serviceFakeBroker, componentBroker, "", func(p stackPlan) bool { return p.startsFake(componentBroker) }},
	{serviceFakeEmbedder, componentEmbedder, "", func(p stackPlan) bool { return p.startsFake(componentEmbedder) }},
	{serviceSignInIssuer, componentSignIn, "signin-issuer", func(p stackPlan) bool {
		return !p.settings.Deployed() && p.settings.SignIn == SignInOIDC
	}},
	{serviceDispatch, componentDispatch, "dispatch", func(p stackPlan) bool {
		return !p.settings.Deployed() && p.settings.Processes == 1
	}},
	{serviceRoundRobinProxy, componentDispatch, "round-robin-proxy", startsTwoProcesses},
	{serviceDispatchA, componentDispatch, "dispatch-a", startsTwoProcesses},
	{serviceDispatchB, componentDispatch, "dispatch-b", startsTwoProcesses},
	{serviceRealBrokerIssuer, componentRealBroker, "dev-oidc-issuer", startsRealBroker},
	{serviceRealBroker, componentRealBroker, "real-broker", startsRealBroker},
	{servicePlainHTTPProxy, componentPlainHTTP, "plain-http-proxy", func(stackPlan) bool { return true }},
}

func startsTwoProcesses(p stackPlan) bool {
	return !p.settings.Deployed() && p.settings.Processes == 2
}

func startsRealBroker(p stackPlan) bool { return p.settings.UsesRealBroker() }

// serviceRow is the row of stackServices named name.
func serviceRow(name string) stackService {
	for _, service := range stackServices {
		if service.name == name {
			return service
		}
	}
	panic("dispatchstack: no service " + name)
}

// stackMode is one shape of a run the switches of settings.go and the flags give.
type stackMode struct {
	name    string
	applies func(p stackPlan) bool
}

// stackModes are the modes a run can be in, more than one at once, which the launcher names for
// each stack it starts.
var stackModes = []stackMode{
	{"default", func(p stackPlan) bool {
		s := p.settings
		return s.Processes == 1 && s.SignIn == SignInDev && s.Broker == BrokerFake && !s.UsesFakeEmbedder() &&
			!s.Deployed() && s.DatabaseURL == "" && s.NATSURLs == nil
	}},
	{"two processes", func(p stackPlan) bool { return p.settings.Processes == 2 }},
	{"OIDC sign-in", func(p stackPlan) bool { return p.settings.SignIn == SignInOIDC }},
	{"real broker", func(p stackPlan) bool { return p.settings.UsesRealBroker() }},
	{"fake embedder", func(p stackPlan) bool { return p.settings.UsesFakeEmbedder() }},
	{"deployed", func(p stackPlan) bool { return p.settings.Deployed() }},
	{"given database", func(p stackPlan) bool { return p.settings.DatabaseURL != "" }},
	{"given bus", func(p stackPlan) bool { return p.settings.NATSURLs != nil }},
	{"broker off", func(p stackPlan) bool { return p.settings.Broker == BrokerNone }},
	{"external broker", func(p stackPlan) bool { return p.settings.Broker == BrokerExternal }},
}

// stackPlan is what every stack of a run starts: the run's settings, with --no-peers's broker
// applied, and its flags.
type stackPlan struct {
	settings    Settings
	components  []string
	bus         bool
	noPeers     bool
	ownDatabase string
	listenFrom  string
	stacks      int
	fakes       []fakeProduct
}

// newPlan is the plan of a run with these flags and settings and this fakes' registry, or the
// refusal of a combination no stack can run, before anything starts.
func newPlan(opts Options, s Settings, fakes []fakeProduct) (stackPlan, error) {
	p := stackPlan{
		settings:    s,
		components:  opts.Components,
		bus:         opts.Bus || (opts.Components != nil && slices.Contains(opts.Components, componentBus)),
		noPeers:     opts.NoPeers,
		ownDatabase: opts.OwnDatabase,
		listenFrom:  opts.ListenFrom,
		stacks:      opts.Stacks,
		fakes:       fakes,
	}
	if p.components == nil {
		p.components = componentNames
	}
	if p.noPeers && p.settings.Broker == BrokerFake {
		p.settings.Broker = BrokerNone
	}
	if p.stacks < 1 {
		return stackPlan{}, UsageError{fmt.Sprintf("--stacks must be 1 or more, not %d", opts.Stacks)}
	}
	if p.bus && !p.has(componentBus) {
		return stackPlan{}, UsageError{"--bus asks for each stack's bus, which --components leaves out: add " + componentBus + " to --components"}
	}
	if err := s.RefuseStacks(p.stacks); err != nil {
		return stackPlan{}, err
	}
	if p.listenFrom != "" {
		switch {
		case p.stacks != 1 || p.settings.Processes != 1:
			return stackPlan{}, UsageError{"--listen-from hands one keeper's socket to one Dispatch server: run one stack of one process with it"}
		case p.settings.Ports[dispatchPortVariable] != 0:
			return stackPlan{}, UsageError{"--listen-from names the socket Dispatch serves on, and " + dispatchPortVariable + " a port it binds: give one of them"}
		}
	}
	if p.ownDatabase != "" && (p.settings.DatabaseURL == "" || p.stacks != 1) {
		return stackPlan{}, UsageError{"--own-database makes its database on the server " + databaseURLVariable + " names, for one stack: set " + databaseURLVariable + " and run one stack"}
	}
	return p, p.refuse()
}

// refuse refuses a plan whose Dispatch or real broker would start without what it needs: a
// database, each peer it reads, and under OIDC sign-in the issuer whose secret it is handed. Each
// refusal is of the parts the flags asked for, a usage error.
func (p stackPlan) refuse() error {
	s := p.settings
	database := p.startsPostgres() || s.DatabaseURL != ""
	for _, service := range []string{serviceDispatch, serviceDispatchA, serviceRealBroker} {
		if p.starts(service) && !database {
			return UsageError{fmt.Sprintf("the stack's %s needs a database: add %s to --components, or set %s", service, componentPostgres, databaseURLVariable)}
		}
	}
	if p.startsDispatch() {
		peers := []struct {
			needed            bool
			fake, component   string
			variable, without string
		}{
			{!p.noPeers, serviceFakeEnvoy, componentEnvoy, fakeEnvoyPortVariable, ", or pass --no-peers"},
			{!p.noPeers, serviceFakeGitHub, componentGitHub, fakeGitHubPortVariable, ", or pass --no-peers"},
			{s.Broker == BrokerFake, serviceFakeBroker, componentBroker, fakeBrokerPortVariable, ", or set " + agentSecretsURLVariable + " empty for no broker"},
			{s.UsesFakeEmbedder(), serviceFakeEmbedder, componentEmbedder, fakeEmbedderPortVariable, ""},
		}
		for _, peer := range peers {
			if _, given := s.Ports[peer.variable]; peer.needed && !p.starts(peer.fake) && !given {
				return UsageError{fmt.Sprintf("the stack's Dispatch reads the %s, which the run does not start: add %s to --components, or set %s to a fake of your own%s", peer.fake, peer.component, peer.variable, peer.without)}
			}
		}
		if s.SignIn == SignInOIDC && !p.starts(serviceSignInIssuer) {
			// Without the stack's issuer, Dispatch signs people in at the caller's, which it names
			// whole: where it serves, and the client, secret, group and cookie key of its servers.
			_, issuerPort := s.Ports[signInIssuerPortVariable]
			given := []struct {
				variable string
				set      bool
			}{
				{signInIssuerPortVariable, issuerPort},
				{signInClientIDVariable, s.SignInClientID != ""},
				{signInClientSecretVariable, s.SignInClientSecret != ""},
				{signInGroupVariable, s.SignInGroup != ""},
				{signingKeyVariable, s.SigningKey != ""},
			}
			var names []string
			unset := ""
			for _, setting := range given {
				names = append(names, setting.variable)
				if !setting.set && unset == "" {
					unset = setting.variable
				}
			}
			if unset != "" {
				return UsageError{fmt.Sprintf("%s=oidc signs people in at a sign-in issuer, which the run does not start: add %s to --components, or name an issuer of your own and its client with %s; %s is unset", signInVariable, componentSignIn, strings.Join(names, ", "), unset)}
			}
		}
	}
	if p.starts(servicePlainHTTPProxy) && !s.Deployed() && !p.startsDispatch() && s.Ports[dispatchPortVariable] == 0 {
		return UsageError{fmt.Sprintf("the plain-HTTP proxy forwards to the stack's Dispatch, which the run does not start: add %s to --components, or set %s to a server of your own", componentDispatch, dispatchPortVariable)}
	}
	return nil
}

// has is whether --components names component.
func (p stackPlan) has(component string) bool { return slices.Contains(p.components, component) }

// starts is whether a stack of the run starts the service named name.
func (p stackPlan) starts(name string) bool { return p.startsService(serviceRow(name)) }

// startsService is whether a stack of the run starts service: its part is named, and its row
// starts it.
func (p stackPlan) startsService(service stackService) bool {
	return p.has(service.component) && service.starts(p)
}

// fake is product's fake in the run's registry.
func (p stackPlan) fake(product string) (fakeProduct, bool) {
	for _, fake := range p.fakes {
		if fake.product == product {
			return fake, true
		}
	}
	return fakeProduct{}, false
}

// startsFake is whether a stack starts product's fake: its part is named, its registry entry starts
// it for these settings, and --no-peers leaves Envoy's and GitHub's to an address that refuses.
func (p stackPlan) startsFake(product string) bool {
	fake, known := p.fake(product)
	if !known || !p.has(product) || !fake.starts(p.settings) {
		return false
	}
	return !p.noPeers || (product != componentEnvoy && product != componentGitHub)
}

// startsPostgres is whether a stack starts a Postgres of any provider.
func (p stackPlan) startsPostgres() bool {
	return p.starts(servicePostgresGiven) || p.starts(servicePostgresBinaries) || p.starts(servicePostgresImage)
}

// startsDispatch is whether a stack starts a Dispatch server, one or two.
func (p stackPlan) startsDispatch() bool {
	return p.starts(serviceDispatch) || p.starts(serviceDispatchA)
}

// services are the names of the services a stack of the run starts, in stackServices' order.
func (p stackPlan) services() []string {
	var started []string
	for _, service := range stackServices {
		if p.startsService(service) {
			started = append(started, service.name)
		}
	}
	return started
}

// modes are the names of the modes the run is in, in stackModes' order.
func (p stackPlan) modes() []string {
	var applied []string
	for _, mode := range stackModes {
		if mode.applies(p) {
			applied = append(applied, mode.name)
		}
	}
	return applied
}

// host is what the launcher reads of the machine it runs on, which a test gives in its place.
type host struct {
	// environ is the launcher's environment, which its settings are read from and its processes
	// inherit.
	environ []string
	// workDir is the directory a relative path a caller gave is read from.
	workDir string
	// tempDir is where the run's own directory is made.
	tempDir string
	goos    string
	numCPU  int
	// fakes is the fakes' registry (fakes.go), a seam a test gives a fake of its own through.
	fakes []fakeProduct
}

// Run starts the stacks opts and the environment ask for and serves them until ctx ends, which
// stops them and returns nil, or until a process ends by itself after the stacks are ready, which
// stops them and returns why. A start that fails stops what it started and returns why, naming the
// service and its last lines. stdout carries the launcher's lines alone (manifest.go), and stderr
// every process's output that goes to no log directory, and the launcher's own account.
func Run(ctx context.Context, opts Options, stdout, stderr io.Writer) error {
	workDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("read the working directory: %w", err)
	}
	return launch(ctx, host{
		environ: os.Environ(),
		workDir: workDir,
		tempDir: os.TempDir(),
		goos:    runtime.GOOS,
		numCPU:  runtime.NumCPU(),
		fakes:   fakeProducts,
	}, opts, stdout, stderr)
}

// launcher is one run of the launcher.
type launcher struct {
	host host
	opts Options
	plan stackPlan
	// binDir holds the run's binaries; dispatchDir is packages/dispatch and envoyDir
	// packages/envoy beside it. Each is absolute.
	binDir, dispatchDir, envoyDir string
	out                           *output
	stderr                        *syncWriter
	// runDir is the run's own directory, which the stop removes; run names its containers.
	runDir, run string
	postgres    postgresProvider
	stacks      []*stack
}

// launch is Run on the machine h describes.
func launch(ctx context.Context, h host, opts Options, stdout, stderr io.Writer) error {
	lookup := func(name string) (string, bool) {
		value, set := "", false
		for _, entry := range h.environ {
			if key, v, _ := strings.Cut(entry, "="); key == name {
				value, set = v, true
			}
		}
		return value, set
	}
	settings, err := parseSettings(lookup, signInHalvesOf(opts.Components))
	if err != nil {
		return err
	}
	plan, err := newPlan(opts, settings, h.fakes)
	if err != nil {
		return err
	}
	l := &launcher{host: h, opts: opts, plan: plan, out: &output{to: stdout}, stderr: &syncWriter{to: stderr}}
	if err := l.resolvePaths(); err != nil {
		return err
	}
	if opts.ManifestFile != "" {
		// A manifest file says the stacks are up, so one an earlier run left must not say it of
		// this run before it is.
		if err := os.Remove(opts.ManifestFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove the earlier manifest file: %w", err)
		}
	}
	if opts.LogDir != "" {
		if err := os.MkdirAll(opts.LogDir, 0o755); err != nil {
			return fmt.Errorf("make the log directory: %w", err)
		}
	}
	if l.runDir, err = os.MkdirTemp(h.tempDir, "dispatch-stack-"); err != nil {
		return fmt.Errorf("make the run's directory: %w", err)
	}
	var id [4]byte
	if _, err := rand.Read(id[:]); err != nil {
		_ = os.RemoveAll(l.runDir)
		return fmt.Errorf("name the run: %w", err)
	}
	l.run = hex.EncodeToString(id[:])
	if err := l.start(ctx); err != nil {
		l.stop(true)
		if ctx.Err() != nil {
			l.logf("stopped before the stacks were ready")
			return nil
		}
		return err
	}
	if err := l.announce(); err != nil {
		l.stop(true)
		return err
	}
	err = l.watch(ctx)
	l.stop(err != nil)
	return err
}

// resolvePaths makes the run's directories absolute, and refuses a run whose binaries or checkout
// are missing before anything starts.
func (l *launcher) resolvePaths() error {
	p, s := l.plan, l.plan.settings
	l.dispatchDir = absoluteFrom(l.host.workDir, l.opts.DispatchDir)
	l.envoyDir = filepath.Join(l.dispatchDir, "..", "envoy")
	binDir := l.opts.BinDir
	if binDir == "" {
		binDir = s.BinDir
	}
	l.binDir = absoluteFrom(l.host.workDir, binDir)
	var binaries []string
	if p.startsDispatch() && s.ServerBin == "" {
		binaries = append(binaries, binaryDispatchdTest)
	}
	if p.starts(serviceSignInIssuer) || p.starts(serviceRealBrokerIssuer) {
		binaries = append(binaries, binaryDevOIDCIssuer)
	}
	if p.starts(serviceRealBroker) {
		binaries = append(binaries, binaryCipherd, binaryRequestseed)
	}
	for _, binary := range binaries {
		if binDir == "" {
			return UsageError{fmt.Sprintf("the run starts %s, from the binaries `dispatch-stack build --out <dir>` writes: name that directory with --bin-dir or %s", binary, binDirVariable)}
		}
		if err := executableFile(filepath.Join(l.binDir, binary)); err != nil {
			return fmt.Errorf("%s holds no %s, which the run starts: run `dispatch-stack build --out %s` first: %w", l.binDir, binary, l.binDir, err)
		}
	}
	if p.startsDispatch() {
		if info, err := os.Stat(l.envoyDir); err != nil || !info.IsDir() {
			return UsageError{fmt.Sprintf("Dispatch runs in packages/envoy beside the packages/dispatch --dispatch-dir names (%s), and %s is no directory", l.dispatchDir, l.envoyDir)}
		}
	}
	return nil
}

// start starts every stack at once and returns once all are ready, or with the first failure,
// ending the others' starts.
func (l *launcher) start(ctx context.Context) error {
	p := l.plan
	if p.startsPostgres() {
		var err error
		if p.ownDatabase != "" {
			l.postgres = ownDatabaseProvider{server: p.settings.DatabaseURL, name: p.ownDatabase}
		} else if l.postgres, err = newPostgresProvider(p.settings, l.runDir, l.run, l.host.goos, l.stderr); err != nil {
			return err
		}
		l.logf("each stack's Postgres is %s", l.postgres.describe())
	}
	for index := range p.stacks {
		files := filepath.Join(l.runDir, fmt.Sprintf("worker-%d", index), "files")
		st := &stack{index: index, files: files, env: map[string]string{}}
		if l.opts.LogDir != "" {
			st.logDir = l.opts.LogDir
			if p.stacks > 1 {
				st.logDir = filepath.Join(l.opts.LogDir, fmt.Sprintf("worker-%d", index))
			}
		}
		l.stacks = append(l.stacks, st)
	}
	// The failure that ends the start is the first, which ends the other stacks' starts.
	starting, cancel := context.WithCancel(ctx)
	defer cancel()
	var failed sync.Once
	var failure error
	var started sync.WaitGroup
	for _, st := range l.stacks {
		started.Go(func() {
			if err := l.startStack(starting, st); err != nil {
				failed.Do(func() {
					failure = err
					cancel()
				})
			}
		})
	}
	started.Wait()
	return failure
}

// startStack starts st's services in the order the package comment gives.
func (l *launcher) startStack(ctx context.Context, st *stack) error {
	p, s := l.plan, l.plan.settings
	l.logf("stack %d runs as %s: %s", st.index, strings.Join(p.modes(), ", "), strings.Join(p.services(), ", "))
	if err := os.MkdirAll(st.files, 0o700); err != nil {
		return fmt.Errorf("stack %d: %w", st.index, err)
	}
	if st.logDir != "" {
		if err := os.MkdirAll(st.logDir, 0o755); err != nil {
			return fmt.Errorf("stack %d: %w", st.index, err)
		}
	}

	st.databaseURL = s.DatabaseURL
	if l.postgres != nil {
		database, err := l.postgres.start(ctx, st.index)
		if err != nil {
			return err
		}
		st.postgres, st.databaseURL = database, database.url
	}
	if st.databaseURL != "" {
		st.env[databaseURLVariable] = st.databaseURL
	}
	if p.starts(serviceBus) || s.NATSURLs != nil {
		log, err := st.output(l, "bus")
		if err != nil {
			return err
		}
		bus, err := startStackBus(ctx, s, l.runDir, st.index, log)
		if err != nil {
			return err
		}
		st.bus = bus
		st.env[natsURLsVariable] = strings.Join(bus.urls, ",")
	}
	if p.starts(serviceBucket) {
		bucket, err := stackBucket(ctx, s, st.index, p.stacks)
		if err != nil {
			return err
		}
		st.env[fileStoreBucketVariable] = bucket
	}

	var natsURLs []string
	if st.bus != nil {
		natsURLs = st.bus.urls
	}
	for _, product := range p.fakes {
		if !p.startsFake(product.product) {
			continue
		}
		fake, err := startFake(ctx, product, s, st.index, fakeInput{natsURLs: natsURLs})
		if err != nil {
			return err
		}
		st.fakes = append(st.fakes, fake)
		st.env[product.portVariable] = strconv.Itoa(fake.port)
	}

	// The OIDC sign-in's client secret, which its issuer and its servers share, and the servers'
	// cookie key: the caller's where it gave them, else made for the run.
	if s.SignIn == SignInOIDC {
		st.signIn.clientSecret, st.signIn.signingKey = s.SignInClientSecret, s.SigningKey
		for _, key := range []*string{&st.signIn.clientSecret, &st.signIn.signingKey} {
			if *key != "" {
				continue
			}
			made, err := randomKey()
			if err != nil {
				return fmt.Errorf("stack %d: make the sign-in keys: %w", st.index, err)
			}
			*key = made
		}
	}
	if p.starts(serviceSignInIssuer) {
		client := s.signInClient()
		client.secret = st.signIn.clientSecret
		port, err := l.startIssuer(ctx, st, client)
		if err != nil {
			return err
		}
		st.env[signInIssuerPortVariable] = strconv.Itoa(port)
	}

	if p.startsDispatch() {
		if err := l.startDispatchServers(ctx, st); err != nil {
			return err
		}
	}

	if p.starts(serviceRealBroker) {
		dispatchPort, _ := strconv.Atoi(st.env[dispatchPortVariable])
		if dispatchPort == 0 {
			dispatchPort = s.Ports[dispatchPortVariable]
		}
		if err := l.startRealBroker(ctx, st, dispatchPort); err != nil {
			return err
		}
	}

	if p.starts(servicePlainHTTPProxy) {
		if _, started := st.env[dispatchPortVariable]; !started && !s.Deployed() {
			st.env[dispatchPortVariable] = strconv.Itoa(s.Ports[dispatchPortVariable])
		}
		if err := l.startPlainHTTPProxy(ctx, st); err != nil {
			return err
		}
	}
	return nil
}

// announce writes each stack's line in index order, the manifest file and the ready line.
func (l *launcher) announce() error {
	stacks := make([]manifestStack, 0, len(l.stacks))
	for _, st := range l.stacks {
		stacks = append(stacks, manifestStack{Index: st.index, Env: st.env, Processes: st.processes})
	}
	for _, stack := range stacks {
		if err := l.out.stack(stack); err != nil {
			return fmt.Errorf("write stack %d's line: %w", stack.Index, err)
		}
	}
	if l.opts.ManifestFile != "" {
		if err := writeManifestFile(l.opts.ManifestFile, stacks); err != nil {
			return err
		}
	}
	if err := l.out.ready(); err != nil {
		return fmt.Errorf("write the ready line: %w", err)
	}
	l.logf("every stack is ready (%d)", len(l.stacks))
	return nil
}

// watch serves the stacks until ctx ends, which returns nil, or until one of their processes ends
// by itself, which it names in an "exited" line and returns why.
func (l *launcher) watch(ctx context.Context) error {
	var children []*child
	for _, st := range l.stacks {
		children = append(children, st.children...)
	}
	exits := make(chan *child, len(children))
	for _, process := range children {
		go func() {
			<-process.exited
			exits <- process
		}()
	}
	select {
	case <-ctx.Done():
		l.logf("stopping every stack")
		return nil
	case process := <-exits:
		if err := l.out.exited(process.name, process.status); err != nil {
			l.logf("write the exited line of %s: %v", process.what, err)
		}
		return fmt.Errorf("%s ended by itself (%s) after the stacks were ready; its last lines:\n%s", process.what, process.status, process.tail.String())
	}
}

// stopGrace is how long a stopped process's group has between its SIGTERM and its SIGKILL.
const stopGrace = 10 * time.Second

// stop stops every stack: each process's group, then the fakes, the buses, the databases the run
// made on a server it did not start, and each Postgres, and removes the run's directory and the
// manifest file, which says the stacks are up. failed asks a Postgres from the image provider to
// write its whole log first, the one record of what that server said.
func (l *launcher) stop(failed bool) {
	var children []*child
	for _, st := range l.stacks {
		children = append(children, st.children...)
	}
	stopChildren(children, stopGrace)
	ctx, cancel := context.WithTimeout(context.Background(), stopGrace)
	defer cancel()
	var stopped sync.WaitGroup
	for _, st := range l.stacks {
		stopped.Go(func() { l.stopStack(ctx, st, failed) })
	}
	stopped.Wait()
	if err := os.RemoveAll(l.runDir); err != nil {
		l.logf("the run's directory %s is left behind: %v", l.runDir, err)
	}
	if l.opts.ManifestFile != "" {
		if err := os.Remove(l.opts.ManifestFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			l.logf("the manifest file is left behind: %v", err)
		}
	}
}

// stopStack stops what st serves in the launcher's own process and the servers it holds, once its
// processes have stopped.
func (l *launcher) stopStack(ctx context.Context, st *stack, failed bool) {
	for _, fake := range st.fakes {
		fake.stop(ctx)
	}
	if st.bus != nil {
		st.bus.stop()
	}
	for _, drop := range st.drops {
		if err := dropDatabase(ctx, drop.server, drop.name); err != nil {
			l.logf("stack %d: %v", st.index, err)
		}
	}
	if st.postgres != nil {
		// The binaries provider's log is in the run's directory, which goes next.
		if st.logDir != "" && st.postgres.socketDir != "" {
			if log, err := os.ReadFile(filepath.Join(st.postgres.socketDir, "postgres.log")); err == nil {
				_ = os.WriteFile(filepath.Join(st.logDir, "postgres.log"), log, 0o644)
			}
		}
		if err := st.postgres.stop(ctx, failed); err != nil {
			l.logf("stack %d's Postgres: %v", st.index, err)
		}
	}
	for _, release := range st.releases {
		release()
	}
	for _, file := range st.logs {
		_ = file.Close()
	}
}

// logf writes one line of the launcher's own account to its standard error.
func (l *launcher) logf(format string, args ...any) {
	fmt.Fprintf(l.stderr, "dispatch-stack: "+format+"\n", args...)
}

// stack is one stack of a run, as its start leaves it for its stop. Only its own start writes it,
// and the stop and the watch read it once every start has returned.
type stack struct {
	index int
	// files is where the launcher writes the tokens and secrets of its processes, in the stack's
	// own directory of the run's, readable by the launcher's user alone.
	files string
	// logDir is where its processes' output goes, empty for the launcher's standard error.
	logDir string
	// env is its variables, and processes its processes, as its line names them.
	env       map[string]string
	processes []manifestProcess
	children  []*child
	fakes     []*runningFake
	bus       *stackBus
	postgres  *stackPostgres
	// databaseURL is its Dispatch's database.
	databaseURL string
	// signIn is the OIDC sign-in's secrets, the caller's or made for the run before its issuer.
	signIn struct{ clientSecret, signingKey string }
	// refusedPort is the address that refuses every connection under --no-peers, 0 until held.
	refusedPort int
	// drops are the databases its stop drops; releases close what it holds; logs are its log
	// files the launcher writes itself.
	drops    []databaseDrop
	releases []func()
	logs     []*os.File
}

// databaseDrop is a database the stop drops from the server the URL server names.
type databaseDrop struct{ server, name string }

// what is how a message names service of st: "stack 0's fake Envoy".
func (st *stack) what(service string) string {
	return fmt.Sprintf("stack %d's %s", st.index, service)
}

// output is where st's output named name goes: <name>.log in its log directory, which the stop
// closes, or the launcher's standard error.
func (st *stack) output(l *launcher, name string) (io.Writer, error) {
	if st.logDir == "" {
		return l.stderr, nil
	}
	path := filepath.Join(st.logDir, name+".log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, fmt.Errorf("stack %d: open the log %s: %w", st.index, path, err)
	}
	st.logs = append(st.logs, file)
	return file, nil
}

// childSpec is a process a stack starts.
type childSpec struct {
	// service is its row of stackServices, which names the process.
	service string
	path    string
	args    []string
	env     []string
	dir     string
	// extraFiles are the descriptors it inherits from 3 on, which the launcher closes its own
	// copies of once it has started.
	extraFiles []*os.File
	// listening reads one line of its output for the port it serves on; nil for a process whose
	// port the launcher holds for it.
	listening func(line string) (int, bool)
}

// childOutputWait is how long a process's output may stay open after the process has exited, as
// a process it started holds it, before the launcher stops reading it: the exit is the end it
// watches for.
const childOutputWait = time.Second

// child is one process a stack runs, the leader of a process group of its own.
type child struct {
	name, what string
	cmd        *exec.Cmd
	tail       *lineTail
	lines      *listeningLine
	// exited is closed once the process has exited and status says how.
	exited chan struct{}
	status string
}

// startChild starts spec's process for st in a process group of its own, its output to its log or
// the launcher's standard error, and records it among the stack's processes.
func (l *launcher) startChild(st *stack, spec childSpec) (*child, error) {
	service := serviceRow(spec.service)
	process := &child{name: service.process, what: st.what(service.name), exited: make(chan struct{})}
	closeExtra := func() {
		for _, file := range spec.extraFiles {
			_ = file.Close()
		}
	}
	to, err := st.output(l, process.name)
	if err != nil {
		closeExtra()
		return nil, err
	}
	process.tail = newLineTail(to)
	var out io.Writer = process.tail
	if spec.listening != nil {
		process.lines = &listeningLine{parse: spec.listening}
		out = io.MultiWriter(process.lines, process.tail)
	}
	cmd := exec.Command(spec.path, spec.args...)
	cmd.Env, cmd.Dir, cmd.ExtraFiles = spec.env, spec.dir, spec.extraFiles
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = childOutputWait
	err = cmd.Start()
	closeExtra()
	if err != nil {
		return nil, fmt.Errorf("%s: start %s: %w", process.what, spec.path, err)
	}
	process.cmd = cmd
	log := ""
	if st.logDir != "" {
		log = filepath.Join(st.logDir, process.name+".log")
	}
	st.children = append(st.children, process)
	st.processes = append(st.processes, manifestProcess{Name: process.name, PID: cmd.Process.Pid, Log: log})
	l.logf("%s started, pid %d", process.what, cmd.Process.Pid)
	go func() {
		_ = cmd.Wait()
		process.status = cmd.ProcessState.String()
		close(process.exited)
	}()
	return process, nil
}

// how is how the process ended, read once exited is closed.
func (c *child) how() string { return c.status }

// port is the port the process's listening line reported, 0 before it has.
func (c *child) port() int { return c.lines.reported() }

// readiness is the process's readiness as awaitReady waits for it: its listening line, and with
// path, GET path at the port it reported answering 200, within bound.
func (c *child) readiness(path string, bound time.Duration) readiness {
	r := readiness{service: c.what, bound: bound, ended: c.exited, howEnded: c.how, lastLines: c.tail.String}
	r.waitsFor = "print its listening line"
	if path != "" {
		r.waitsFor += " and answer GET " + path + " with 200"
	}
	r.probe = func(ctx context.Context) (bool, string) {
		port := c.port()
		if port == 0 {
			return false, "it has printed no listening line"
		}
		if path == "" {
			return true, ""
		}
		return httpReadiness(c.what, "http://127.0.0.1:"+strconv.Itoa(port)+path, bound).probe(ctx)
	}
	return r
}

// stopChildren stops every process of children: SIGTERM to each one's group, a wait of up to
// grace from those signals for every one to exit, one span all of them share, then SIGKILL to
// every group, which also ends whatever a process started that outlived it, and a wait for each
// to exit.
func stopChildren(children []*child, grace time.Duration) {
	for _, process := range children {
		_ = syscall.Kill(-process.cmd.Process.Pid, syscall.SIGTERM)
	}
	// Done stays closed once the grace has passed, so a process still running then holds none of
	// the waits after its own.
	graced, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	for _, process := range children {
		select {
		case <-process.exited:
		case <-graced.Done():
		}
	}
	for _, process := range children {
		_ = syscall.Kill(-process.cmd.Process.Pid, syscall.SIGKILL)
	}
	for _, process := range children {
		<-process.exited
	}
}

// listeningLine reads a process's output a line at a time for the first line that reports the port
// it serves on.
type listeningLine struct {
	parse func(line string) (int, bool)
	mu    sync.Mutex
	open  []byte
	port  int
}

func (w *listeningLine) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.open = append(w.open, p...)
	for {
		end := slices.Index(w.open, '\n')
		if end < 0 {
			break
		}
		if w.port == 0 {
			if port, ok := w.parse(strings.TrimSuffix(string(w.open[:end]), "\r")); ok {
				w.port = port
			}
		}
		w.open = w.open[end+1:]
	}
	return len(p), nil
}

// reported is the port the first listening line named, 0 before one has.
func (w *listeningLine) reported() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.port
}

// syncWriter is a writer every goroutine of the launcher shares, one write at a time.
type syncWriter struct {
	mu sync.Mutex
	to io.Writer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.to.Write(p)
}
