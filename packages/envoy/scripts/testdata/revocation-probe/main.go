// Command revocation-probe drives the token and airlock runtime scenarios and the production
// revocation check. It lives under scripts/testdata so that no CI inventory lists it
// (go list ./... skips testdata); scripts/revocation-check.sh builds it.
//
// It drives the brokers the script started over HTTP alone. The token holder is
// internal/ciphertoken's Verifier, this module's production code; the batch renewer is the probe's
// own renewer of POST /v1/oauth/introspect/batch, on oauthwire's types and ciphertoken.ValidFor; a
// session signs with internal/cipher/proof and internal/cipher/record, and a DPoP proof is
// internal/dpopproof's. It verifies no token itself. The stand-ins a mode needs before a broker
// starts are the module's test stand-ins for the cluster's and the sign-in's OIDC issuer
// (internal/oidc/oidctest) and for the GitHub App and the airlock's upstream
// (internal/cipher/proxyrules/proxyrulestest), and the probe's own Dispatch for the hold gate
// (stack.go), all served in this process. Loss mode alone runs the real Dispatch and the real listener
// (loss.go), each a process of its own.
//
// One run is a handshake with the script. The probe starts its stand-ins and writes, into --dir,
// broker-<role>.env (the settings each broker role takes from the stand-ins, one NAME=value a
// line) and ready; the script starts the brokers with those settings and writes brokers.json (each
// role's URL, metrics URL, proxy address, pid and edge, and the introspection clock's offset
// file); the probe then runs the mode's rows. Each row is one JSON line appended to --summary and
// one PASS or FAIL line on standard output. A row the mode expects and never reported is written
// as FAIL at the end, so a cut-off run never reads as a pass. It exits 0 when every row passed, 1
// when one did not, and 2 on a usage error.
//
// No line it prints or writes is a credential: tokens, proofs, placeholders and values stay in
// this process's memory, and an answer is reported by its status, its code and the fields a row
// reads, never by its body.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// renewerValidity is when the probe's batch renewer counts an answer's validity from: "send",
// its own send of the call. scripts/revocation-check.sh builds the
// receipt-validity control with -ldflags "-X main.renewerValidity=receipt", which counts it from
// the answer's arrival instead, beside the same change to ciphertoken's Verifier.
var renewerValidity = "send"

// buildCommit is the commit this probe was built from: scripts/revocation-check.sh stamps it
// (-ldflags "-X main.buildCommit=<sha>") with the HEAD of the checkout it builds the probe from,
// which tenfold.report holds to the head and to each broker's own build.
var buildCommit string

// The controls REVOCATION_CHECK_CONTROL names, which the script passes as --control. Each makes
// one row of its check fail; the rows of a run without one must all pass. receipt-validity,
// undercounted-peak and short-steady are builds of this probe (renewerValidity above and the
// patches the script applies), shared-bucket, watch-16s, json-jws, edge-gate-verify,
// edge-trust-hint, bucket-moves-back and ends-without-index builds of the broker and baseline the
// baseline broker in the candidate's place, all the script's; the other three are this process's.
const (
	controlNone             = ""
	controlReceiptValidity  = "receipt-validity"
	controlSharedBucket     = "shared-bucket"
	controlUndercountedPeak = "undercounted-peak"
	controlShortSteady      = "short-steady"
	controlIntrospect503    = "introspect-503"
	controlIntrospectHang   = "introspect-timeout"
	controlBaseline         = "baseline"
	controlHeaderShim       = "header-shim"
	controlWatch16s         = "watch-16s"
	controlJSONJWS          = "json-jws"
	controlEdgeGateVerify   = "edge-gate-verify"
	controlEdgeTrustHint    = "edge-trust-hint"
	controlBucketMovesBack  = "bucket-moves-back"
	controlEndsWithoutIndex = "ends-without-index"
)

// options is what the command line says.
type options struct {
	mode          string
	dir           string
	summary       string
	control       string
	head          string
	baseline      string
	cipherBinary  string
	candidateHold string
	baselineHold  string
	stackWait     time.Duration
	watchInterval time.Duration
	scalarCycle   time.Duration
	databaseURL   string
	adminURL      string
	databaseName  string

	tokens, endedRows              int
	dispatchBinary, listenerBinary string
	lossBinary                     string
	dispatchURL                    string
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: revocation-probe tokens|airlock|tenfold|loss|production|production-proof --dir <dir> --summary <file> [flags]")
		return 2
	}
	o := options{mode: args[0]}
	fs := flag.NewFlagSet("revocation-probe "+o.mode, flag.ContinueOnError)
	fs.StringVar(&o.dir, "dir", "", "the work directory the script and the probe share")
	fs.StringVar(&o.summary, "summary", "", "the JSON-lines summary each row is appended to")
	fs.StringVar(&o.control, "control", "", "the negative control this run is (REVOCATION_CHECK_CONTROL)")
	fs.StringVar(&o.head, "head", "", "the candidate broker's recorded commit")
	fs.StringVar(&o.baseline, "baseline", "", "the baseline broker's recorded commit")
	fs.StringVar(&o.cipherBinary, "cipher-binary", "", "the candidate cipherd, for issuer-keys")
	fs.StringVar(&o.candidateHold, "candidate-holder", "", "the scalar holder built from this checkout")
	fs.StringVar(&o.baselineHold, "baseline-holder", "", "the scalar holder built from the baseline's source")
	fs.DurationVar(&o.stackWait, "stack-wait", 10*time.Minute, "how long to wait for brokers.json")
	fs.DurationVar(&o.watchInterval, "watch-interval", 0, "airlock: the candidate broker's watch interval, which the WebSocket rows phase each revocation on")
	fs.DurationVar(&o.scalarCycle, "scalar-cycle", defaultScalarCycle, "tenfold: how long after a token's last validation its next one is scheduled, 8s or 6s (REVOCATION_CHECK_SCALAR_SECONDS)")
	fs.IntVar(&o.tokens, "tokens", 0, "loss: how many tokens the load has, tenfold's when 0 (REVOCATION_CHECK_TOKENS)")
	fs.IntVar(&o.endedRows, "ended-rows", 0, "tenfold: how many ended pods and accounts are stored before the load, at most 200000 (REVOCATION_CHECK_ENDED_ROWS)")
	fs.StringVar(&o.dispatchBinary, "dispatch-binary", "", "loss: the Dispatch server built from this checkout")
	fs.StringVar(&o.listenerBinary, "listener-binary", "", "loss: the listener built from this checkout")
	fs.StringVar(&o.lossBinary, "loss-binary", "", "loss: the program built from this checkout that takes access away")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if o.mode == "loss" {
		o.scalarCycle = lossScalarCycle
	}
	// The database settings come through the environment alone: a URL can hold a password, and a
	// process's arguments are in the process list for anyone on the machine to read.
	o.databaseURL = os.Getenv("REVOCATION_PROBE_DATABASE_URL")
	o.adminURL = os.Getenv("REVOCATION_PROBE_ADMIN_DATABASE_URL")
	o.databaseName = os.Getenv("REVOCATION_PROBE_DATABASE")
	o.dispatchURL = os.Getenv("REVOCATION_PROBE_DISPATCH_DATABASE_URL")
	if o.dir == "" || o.summary == "" {
		fmt.Fprintln(os.Stderr, "revocation-probe: --dir and --summary are required")
		return 2
	}
	if o.mode == "airlock" && o.watchInterval <= 0 {
		fmt.Fprintln(os.Stderr, "revocation-probe: airlock mode requires --watch-interval, the broker's watch interval")
		return 2
	}
	if !slices.Contains(checkCycles, o.scalarCycle) {
		fmt.Fprintf(os.Stderr, "revocation-probe: --scalar-cycle %s is neither 8s nor 6s\n", o.scalarCycle)
		return 2
	}
	if o.endedRows < 0 || o.endedRows > mostEndedRows {
		fmt.Fprintf(os.Stderr, "revocation-probe: --ended-rows %d is not from 0 to %d\n", o.endedRows, mostEndedRows)
		return 2
	}
	if o.mode == "production" {
		if _, err := productionEnvironment(); err != nil {
			fmt.Fprintf(os.Stderr, "revocation-probe: %v\n", err)
			return 2
		}
	}
	known := []string{controlNone, controlReceiptValidity, controlSharedBucket, controlUndercountedPeak, controlShortSteady,
		controlIntrospect503, controlIntrospectHang, controlBaseline, controlHeaderShim, controlWatch16s,
		controlJSONJWS, controlEdgeGateVerify, controlEdgeTrustHint, controlBucketMovesBack, controlEndsWithoutIndex}
	if !slices.Contains(known, o.control) {
		fmt.Fprintf(os.Stderr, "revocation-probe: --control %q is none of %s\n", o.control, strings.Join(known[1:], ", "))
		return 2
	}
	var expected []string
	var mode func(context.Context, *report, options) error
	switch o.mode {
	case "tokens":
		expected, mode = tokensRows, runTokens
	case "airlock":
		expected, mode = airlockRows, runAirlock
	case "tenfold":
		expected, mode = tenfoldRows(), runTenfold
	case "loss":
		expected, mode = append(tenfoldRows(), lossRows()...), runTenfold
	case "production":
		expected, mode = productionRows(), runProduction
	case "production-proof":
		expected, mode = []string{"production-proof.client", "production-proof.monitoring-read"}, runAirlock
	default:
		fmt.Fprintf(os.Stderr, "revocation-probe: unknown mode %q; the modes are tokens, airlock, tenfold, loss, production and production-proof\n", o.mode)
		return 2
	}
	rep, err := newReport(o.mode, o.control, o.summary)
	if err != nil {
		fmt.Fprintf(os.Stderr, "revocation-probe: open the summary: %v\n", err)
		return 2
	}
	defer rep.close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer func() { _ = runCleanups() }()
	if err := guarded(func() error { return mode(ctx, rep, o) }); err != nil {
		rep.add(o.mode+".setup", false, "the mode's stand-ins, brokers and credentials are in place", "the run stopped: "+err.Error(), nil)
	}
	if err := runCleanups(); err != nil {
		rep.add(o.mode+".cleanup", false, "the mode's stand-ins end well", err.Error(), nil)
	}
	rep.missing(expected)
	if !rep.passed() {
		return 1
	}
	return 0
}

// guarded runs f and turns a stand-in's Fatalf (fatalError) into an error, so a stand-in that
// cannot start ends the run with a row rather than a stack trace.
func guarded(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if fatal, ok := r.(fatalError); ok {
				err = errors.New(fatal.message)
				return
			}
			panic(r)
		}
	}()
	return f()
}

// --- What a run says --------------------------------------------------------------------------

// row is one line of the summary: which row of which mode, whether it passed, what it expected
// and what it observed, in words, with the numbers a reader checks in detail.
type row struct {
	Mode     string         `json:"mode"`
	Row      string         `json:"row"`
	Pass     bool           `json:"pass"`
	Expected string         `json:"expected"`
	Observed string         `json:"observed"`
	Control  string         `json:"control,omitempty"`
	At       string         `json:"at"`
	Detail   map[string]any `json:"detail,omitempty"`
}

// report is the run's rows: appended to the summary file and printed as they are judged.
type report struct {
	mode, control string
	file          *os.File
	mu            sync.Mutex
	seen          map[string]bool
	failed        int
}

func newReport(mode, control, path string) (*report, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &report{mode: mode, control: control, file: file, seen: map[string]bool{}}, nil
}

// add records one row. A row reported twice keeps both lines, and fails the run if either failed.
func (r *report) add(id string, pass bool, expected, observed string, detail map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen[id] = true
	if !pass {
		r.failed++
	}
	line, err := json.Marshal(row{Mode: r.mode, Row: id, Pass: pass, Expected: expected, Observed: observed,
		Control: r.control, At: time.Now().UTC().Format(time.RFC3339Nano), Detail: detail})
	if err == nil {
		_, _ = r.file.Write(append(line, '\n'))
	}
	if pass {
		fmt.Printf("PASS %s: %s\n", id, observed)
	} else {
		fmt.Printf("FAIL %s: %s (expected: %s)\n", id, observed, expected)
	}
}

// check is add with the verdict a condition: the row passes when ok holds.
func (r *report) check(id string, ok bool, expected, observed string, detail map[string]any) bool {
	r.add(id, ok, expected, observed, detail)
	return ok
}

// missing writes FAIL for each expected row that no step reported.
func (r *report) missing(expected []string) {
	r.mu.Lock()
	var absent []string
	for _, id := range expected {
		if !r.seen[id] {
			absent = append(absent, id)
		}
	}
	r.mu.Unlock()
	for _, id := range absent {
		r.add(id, false, "this row is judged", "the row was never reached, so nothing was observed", nil)
	}
}

func (r *report) passed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed == 0
}

func (r *report) close() { _ = r.file.Close() }

// --- Stand-ins' harness -------------------------------------------------------------------------

// fatalError is a stand-in's Fatalf, which guarded turns into the run's error.
type fatalError struct{ message string }

// standTB is the part of testing.TB the module's stand-ins call (oidctest.TB, lossdispatchtest.TB): Fatalf ends the
// mode through guarded, and Cleanup runs at the process's end.
type standTB struct{}

func (standTB) Helper() {}

func (standTB) Context() context.Context { return context.Background() }

func (standTB) Fatalf(format string, args ...any) {
	panic(fatalError{message: fmt.Sprintf(format, args...)})
}

func (standTB) Cleanup(f func()) {
	cleanupsMu.Lock()
	defer cleanupsMu.Unlock()
	cleanups = append(cleanups, f)
}

var (
	cleanupsMu sync.Mutex
	cleanups   []func()
)

// runCleanups runs every Cleanup in the reverse of the order they were registered, and answers what failed.
func runCleanups() error {
	cleanupsMu.Lock()
	defer cleanupsMu.Unlock()
	var failed error
	for i := len(cleanups) - 1; i >= 0; i-- {
		failed = errors.Join(failed, guarded(func() error { cleanups[i](); return nil }))
	}
	cleanups = nil
	return failed
}

// --- The handshake with the script --------------------------------------------------------------

// brokerRole is one broker the script started, as brokers.json names it: its URL, metrics URL,
// proxy address and process id, whose CPU time tenfold mode reads from /proc, and for tokens
// mode's candidate its edge: the edge listener's URL, the address the edge's callers name
// (BROKER_EDGE_URL) and the page its device authorizations send a person to
// (BROKER_EDGE_MACHINE_LOGIN_URL), each "" for a role started with no edge.
type brokerRole struct {
	URL                 string `json:"url"`
	Metrics             string `json:"metrics"`
	Proxy               string `json:"proxy"`
	PID                 int    `json:"pid"`
	Edge                string `json:"edge"`
	EdgeURL             string `json:"edge_url"`
	EdgeMachineLoginURL string `json:"edge_machine_login_url"`
}

// stackFile is brokers.json.
type stackFile struct {
	Brokers   map[string]brokerRole `json:"brokers"`
	ClockFile string                `json:"clock_offset_file"`
}

// handshake writes each role's settings and the ready mark, then waits for the script's
// brokers.json, bounded by o.stackWait.
func handshake(ctx context.Context, o options, settings map[string][]string) (stackFile, error) {
	for role, lines := range settings {
		path := filepath.Join(o.dir, "broker-"+role+".env")
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			return stackFile{}, fmt.Errorf("write %s: %w", path, err)
		}
	}
	if err := os.WriteFile(filepath.Join(o.dir, "ready"), []byte("ready\n"), 0o600); err != nil {
		return stackFile{}, fmt.Errorf("write the ready mark: %w", err)
	}
	path := filepath.Join(o.dir, "brokers.json")
	deadline := time.Now().Add(o.stackWait)
	for {
		if data, err := os.ReadFile(path); err == nil {
			var stack stackFile
			if err := json.Unmarshal(data, &stack); err != nil {
				return stackFile{}, fmt.Errorf("brokers.json does not decode: %w", err)
			}
			for role := range settings {
				if stack.Brokers[role].URL == "" {
					return stackFile{}, fmt.Errorf("brokers.json names no URL for the %s broker", role)
				}
			}
			return stack, nil
		}
		if time.Now().After(deadline) {
			return stackFile{}, fmt.Errorf("the script wrote no brokers.json within %s", o.stackWait)
		}
		select {
		case <-ctx.Done():
			return stackFile{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// pause waits d or until ctx ends, and reports whether the whole wait passed.
func pause(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// until polls cond every step until it holds or within passes, and reports whether it held.
func until(ctx context.Context, within, step time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(within)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) || !pause(ctx, step) {
			return false
		}
	}
}

// seconds is d as a number of seconds to the millisecond, for a row's words and detail.
func seconds(d time.Duration) float64 {
	return float64(d.Round(time.Millisecond)) / float64(time.Second)
}
