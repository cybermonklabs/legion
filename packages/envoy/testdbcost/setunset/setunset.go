// Package setunset proves that a test helper whose only change is testdbcost's measurement does the
// same database work with the recorder set and unset: the same values and errors, and the same
// statements in the same order. A scenario test in the helper's own package calls Run, which runs
// the test again in two copies of its test binary, one with DATABASE_COST_DIR naming a fresh
// directory (the recorder set) and one with DATABASE_COST_DIR and RUNNER_TEMP empty (the recorder
// unset, where testdbcost.Start answers a nil span), each with the package's database URLs
// pointing at a PostgreSQL wire-protocol proxy of the test's own, and compares what the two did.
//
// In each copy the scenario runs as the binary normally runs, its TestMain included, so the
// package's own helpers, the teardown its TestMain runs among them, do their work in the copy.
// The scenario prints the values and errors it gets through Value. The proxy records, for each
// connection and in its order, the work the copy's clients ask of the server: the SQL text of each
// Query and each Parse; each Execute, with the SQL text of the statement its portal binds, each
// parameter value with its format (a NULL apart from any value; a text value as a Go string
// literal; a binary value of 2, 4 or 8 bytes as the integer it holds, and any other byte by byte in
// decimal, but for each run of eight or more printable ASCII bytes, which reads as one Go string
// literal, as a text value does), the result formats and the row limit; each Bind the client never
// executes; each FunctionCall; and the length and SHA-256 of each COPY's data, whatever messages
// carried it. Of a session the server refuses after authentication, which asks for no work, it
// records the database and user the client asked for and each error's SQLSTATE and message
// (recordRefusal). It changes no byte it forwards. Once the copy has exited and every connection
// through the proxy has closed, Run compares the two modes' value lines exactly, and their records,
// each normalized (Normalize) and with each version-4 UUID read as <uuidN>, N the order in which
// that UUID first appears in its connection, as the sorted multiset of each connection's sequence,
// since connections that run beside each other can open in either order; and it requires the
// refused sessions' records in the same order in both modes (refusals). A UUID of any other
// version, or one a letter or digit adjoins, is compared as it is. No record is omitted and no
// repetition collapsed.
// Any difference fails the test, naming the first value or record that differs and both modes'
// text; so does a copy that fails, prints no value, or, with the recorder set, records no span of
// a helper the scenario names.
//
// A statement prepared once on a connection and run again is recorded at each run, with the values
// it was bound with, so a helper's poll that runs a number of times the clock decides is a
// difference; only a wait of the scenario's own, which is no helper's work, goes to the server
// itself (Upstream), where the comparison does not read it. A scenario keeps each connection's
// work in one order from run to run: it runs its steps one after another, and waits for background
// work a step started (a drop) before the next, where two such pieces of work would otherwise share
// a pool's connections in an order the clock decides.
//
// The package imports the standard library alone, as testdbcost does.
package setunset

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The environment of a copy Run starts: modeEnv marks the copy and names its mode, testEnv the one
// test the copy runs, proxiesEnv the proxies' addresses, which Value replaces, and
// upstreamEnvPrefix and a variable's name the URL that variable held in the test, which Upstream
// answers. A URL travels in the environment alone, never in an argument, since it can carry a
// password.
const (
	modeEnv           = "SETUNSET_MODE"
	testEnv           = "SETUNSET_TEST"
	proxiesEnv        = "SETUNSET_PROXIES"
	upstreamEnvPrefix = "SETUNSET_UPSTREAM_"
)

// The two modes: the recorder set, DATABASE_COST_DIR naming a fresh directory, and the recorder
// unset, DATABASE_COST_DIR and RUNNER_TEMP empty.
const (
	modeSet   = "set"
	modeUnset = "unset"
)

// valuePrefix opens each value line a copy prints, the value quoted after it.
const valuePrefix = "setunset value: "

// copyMargin is what a copy's -timeout leaves of the test's own deadline, for the comparison, the
// second copy's wait for its connections and the test's failure.
const copyMargin = 30 * time.Second

// copyWaitDelay is how long Run waits for a copy's output once the copy has exited or been killed.
const copyWaitDelay = 10 * time.Second

// connectionsBound is how long Run waits, once a copy has exited, for every connection through the
// proxy to close. The copy's exit closes every socket it held, so only a process the copy started
// and left running holds one past it.
const connectionsBound = time.Minute

// Scenario is what a scenario test hands Run.
type Scenario struct {
	// Variables names the environment variables that hold the package's database URLs, each a
	// postgres:// URL with a host: DISPATCH_TEST_DATABASE_URL, BROKER_TEST_DATABASE_URL,
	// LEGION_TEST_PG_DSN. In each copy each points at the proxy, which forwards to the host and
	// port the variable names in the test. Run skips the test where one is unset.
	Variables []string
	// Spans names, as "<kind> <key>", the spans the helpers the scenario covers record: with the
	// recorder set, the copy must record each, or the scenario did not run that helper with its
	// span recording. It names at least one.
	Spans []string
	// Run is the scenario, run in each copy as the test's body: it calls the helpers and prints
	// what they give through Value.
	Run func(t *testing.T)
}

// Run proves that scenario's helpers do the same database work with the recorder set and unset,
// as the package comment says. Called from a top-level test, it runs the test again in a copy of
// the test binary for each mode and fails t on any difference; in such a copy it runs scenario.Run
// in t. A copy runs the one test it was started for (-test.run naming it alone), so it starts no
// copy of its own.
func Run(t *testing.T, scenario Scenario) {
	t.Helper()
	if mode := os.Getenv(modeEnv); mode != "" {
		runInCopy(t, mode, scenario)
		return
	}
	if err := prove(t, scenario); err != nil {
		t.Fatal(err)
	}
}

// Value prints one value line of the scenario, format and args as fmt.Sprintf takes them, which Run
// compares between the modes exactly. Each address of the copy's proxies in it reads <proxy>,
// since the proxy's port differs from copy to copy; a random name the scenario prints goes through
// Normalize first. It is for a copy Run started, and fails t anywhere else.
func Value(t testing.TB, format string, args ...any) {
	t.Helper()
	if os.Getenv(modeEnv) == "" {
		t.Fatal("setunset.Value prints a value only in a copy of the test binary that setunset.Run started")
	}
	text := fmt.Sprintf(format, args...)
	for _, address := range strings.Split(os.Getenv(proxiesEnv), ",") {
		if address != "" {
			text = strings.ReplaceAll(text, address, "<proxy>")
		}
	}
	fmt.Fprintf(os.Stdout, "%s%s\n", valuePrefix, strconv.Quote(text))
}

// Upstream is, in a copy Run started, the URL variable held in the test: the server itself rather
// than the proxy, for a statement the scenario sends that is no part of the comparison, such as a
// wait until a backend it closed has ended, whose number of polls the clock decides. It fails t
// anywhere else, and where Run did not point variable at the proxy.
func Upstream(t testing.TB, variable string) string {
	t.Helper()
	upstream := os.Getenv(upstreamEnvPrefix + variable)
	if os.Getenv(modeEnv) == "" || upstream == "" {
		t.Fatalf("setunset.Upstream answers only in a copy of the test binary that setunset.Run started, for a variable its Scenario names; %s is not one", variable)
	}
	return upstream
}

// InCopy reports whether this process is a copy of its test binary that Run started, in either
// mode. It reads the copy's mark (modeEnv), which both modes set, and never DATABASE_COST_DIR or
// RUNNER_TEMP, which tell the modes apart, so it answers the same in both copies. It is for a
// package's test harness that opens pools for the helpers a scenario compares: read before the
// binary's tests and before any setup done once, it gives both copies the same policy from their
// first pool, while every other run of the binary keeps its own (Dispatch's storetest,
// runPackage).
func InCopy() bool { return os.Getenv(modeEnv) != "" }

// runInCopy runs scenario in a copy Run started in mode, once it has checked that the copy runs the
// test it was started for and that the recorder is set or unset as mode says.
func runInCopy(t *testing.T, mode string, scenario Scenario) {
	t.Helper()
	if started := os.Getenv(testEnv); started != t.Name() {
		t.Fatalf("setunset: this copy of the test binary was started to run %s, not %s, and starts no copy of its own", started, t.Name())
	}
	dir, runnerTemp := os.Getenv("DATABASE_COST_DIR"), os.Getenv("RUNNER_TEMP")
	switch {
	case mode == modeSet && dir != "" && runnerTemp == "":
	case mode == modeUnset && dir == "" && runnerTemp == "":
	default:
		t.Fatalf("setunset: a copy in mode %q has DATABASE_COST_DIR %q and RUNNER_TEMP %q, which that mode does not give it", mode, dir, runnerTemp)
	}
	scenario.Run(t)
}

// prove runs t's test in a copy of the test binary for each mode and compares the two.
func prove(t *testing.T, scenario Scenario) error {
	t.Helper()
	if strings.Contains(t.Name(), "/") {
		return fmt.Errorf("setunset.Run runs a top-level test again by its name; %s is a subtest", t.Name())
	}
	if len(scenario.Spans) == 0 {
		return errors.New("setunset.Run needs the spans of the helpers the scenario covers (Scenario.Spans)")
	}
	if len(scenario.Variables) == 0 {
		return errors.New("setunset.Run needs the variables that hold the package's database URLs (Scenario.Variables)")
	}
	for _, variable := range scenario.Variables {
		if os.Getenv(variable) == "" {
			t.Skipf("%s must be set to compare the database work of the recorder set and unset", variable)
		}
	}
	set, spans, err := runCopy(t, scenario, modeSet)
	if err != nil {
		return err
	}
	var missing []string
	for _, span := range scenario.Spans {
		if !slices.Contains(spans, span) {
			missing = append(missing, span)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("with the recorder set the copy recorded no span %q, so the scenario did not run each helper it covers with its span recording; it recorded %q", missing, spans)
	}
	unset, _, err := runCopy(t, scenario, modeUnset)
	if err != nil {
		return err
	}
	t.Logf("setunset: the recorder set gave %d value lines and %d accepted proxy connections (including empty sequences), the recorder unset %d and %d; the spans recorded: %q; the value lines with the recorder set:\n%s",
		len(set.values), len(set.sequences()), len(unset.values), len(unset.sequences()), spans, strings.Join(set.values, "\n"))
	return compare(set, unset)
}

// runCopy runs t's test in a copy of the test binary in mode, its database URLs through proxies of
// its own, and answers what the copy did, and, with the recorder set, each "<kind> <key>" of the
// spans it recorded, sorted. As each proxy closes, whether the copy passed or failed, it logs what
// that proxy observed of each connection it accepted (logProxyDiagnostics).
func runCopy(t *testing.T, scenario Scenario, mode string) (run, []string, error) {
	t.Helper()
	environment := []string{modeEnv + "=" + mode, testEnv + "=" + t.Name(), "RUNNER_TEMP="}
	dir := ""
	if mode == modeSet {
		dir = t.TempDir()
	}
	environment = append(environment, "DATABASE_COST_DIR="+dir)
	proxies := map[string]*proxy{}
	var started []*proxy
	defer func() {
		for _, p := range started {
			p.close(0)
		}
	}()
	var addresses []string
	for _, variable := range scenario.Variables {
		raw := os.Getenv(variable)
		server, err := url.Parse(raw)
		if err != nil || server.Host == "" || server.Scheme != "postgres" && server.Scheme != "postgresql" {
			// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
			return run{}, nil, fmt.Errorf("%s is no postgres:// URL with a host, which setunset points at its proxy", variable)
		}
		upstream := server.Host
		if server.Port() == "" {
			upstream = net.JoinHostPort(server.Hostname(), "5432")
		}
		p := proxies[upstream]
		if p == nil {
			if p, err = startProxy(upstream); err != nil {
				return run{}, nil, err
			}
			proxies[upstream] = p
			started = append(started, p)
			addresses = append(addresses, p.addr())
		}
		proxied := *server
		proxied.Host = p.addr()
		environment = append(environment, variable+"="+proxied.String(), upstreamEnvPrefix+variable+"="+raw)
	}
	environment = append(environment, proxiesEnv+"="+strings.Join(addresses, ","))

	ctx, timeout := context.Background(), "0"
	if deadline, ok := t.Deadline(); ok {
		guard := time.Until(deadline) - copyMargin
		if guard < time.Second {
			return run{}, nil, fmt.Errorf("the test has %s left before its deadline, too little to run a copy with the recorder %s", time.Until(deadline).Round(time.Second), mode)
		}
		timeout = guard.Round(time.Second).String()
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-copyMargin/2))
		defer cancel()
	}
	var stdout, stderr bytes.Buffer
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.count=1", "-test.v", "-test.timeout="+timeout)
	command.Env = append(os.Environ(), environment...)
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = copyWaitDelay
	ran := command.Run()

	result := run{mode: mode}
	if command.Process != nil {
		result.pid = command.Process.Pid
	}
	for proxyID, p := range started {
		connections, err := p.close(connectionsBound)
		logProxyDiagnostics(t, mode, proxyID+1, p)
		if err != nil {
			return run{}, nil, fmt.Errorf("with the recorder %s: %w", mode, err)
		}
		result.connections = append(result.connections, connections...)
	}
	started = nil
	if ran != nil {
		return run{}, nil, fmt.Errorf("the copy with the recorder %s failed (%v):\n%s\nstderr:\n%s", mode, ran, tail(stdout.String()), tail(stderr.String()))
	}
	values, err := valueLines(stdout.String())
	if err != nil {
		return run{}, nil, fmt.Errorf("the copy with the recorder %s: %w", mode, err)
	}
	if len(values) == 0 {
		return run{}, nil, fmt.Errorf("the copy with the recorder %s printed no value line (setunset.Value), so there is nothing to compare:\n%s", mode, tail(stdout.String()))
	}
	result.values = values
	if dir == "" {
		return result, nil, nil
	}
	spans, err := recordedSpans(dir)
	if err != nil {
		return run{}, nil, fmt.Errorf("the copy with the recorder set: %w", err)
	}
	return result, spans, nil
}

// valueLines is each value a copy printed (Value), in order.
func valueLines(stdout string) ([]string, error) {
	var values []string
	for _, line := range strings.Split(stdout, "\n") {
		quoted, ok := strings.CutPrefix(line, valuePrefix)
		if !ok {
			continue
		}
		value, err := strconv.Unquote(quoted)
		if err != nil {
			return nil, fmt.Errorf("a value line does not unquote: %q", line)
		}
		values = append(values, value)
	}
	return values, nil
}

// recordedSpans is each "<kind> <key>" of the lines testdbcost wrote in dir, sorted and each once;
// a binary's open line and a copy's child line are no span of a helper and are left out.
func recordedSpans(dir string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, errors.New("it wrote no span file in DATABASE_COST_DIR, so the recorder was not set in it")
	}
	var spans []string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(nil, len(data)+1)
		for scanner.Scan() {
			var line struct{ Kind, Key string }
			if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
				return nil, fmt.Errorf("a line of %s is no JSON object: %v", filepath.Base(file), err)
			}
			if line.Kind == "open" || line.Kind == "child" {
				continue
			}
			if span := line.Kind + " " + line.Key; !slices.Contains(spans, span) {
				spans = append(spans, span)
			}
		}
	}
	slices.Sort(spans)
	return spans, nil
}

// tailLines is how many of a copy's last output lines a failure quotes.
const tailLines = 200

// tail is the last tailLines lines of text, with how many it leaves out.
func tail(text string) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) <= tailLines {
		return strings.Join(lines, "\n")
	}
	return fmt.Sprintf("… %d lines before\n%s", len(lines)-tailLines, strings.Join(lines[len(lines)-tailLines:], "\n"))
}
