package main

// loadgen signin-check (README.md, "The polls run"): the proof that a scenario step's people were
// admitted by the session cookie of a sign-in made before its window, with a membership confirmed
// before the window and not refreshed in it. polls-limits.sh runs it after each scenario step and
// records it in verdicts.txt as <step>-identity; and, with --header-control, after head-scenario
// over head-polls, the header step beside it, recorded as head-polls-identity-control.

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// readPeopleConfirmed reads, in the Postgres of the stack whose stack.json is at stackPath, the
// people row of each of logins: its confirmed_at, nil where it is null. A login with no row is
// absent from the answer. signin-check takes it as an argument so that its test stands in for
// Postgres.
type readPeopleConfirmed func(ctx context.Context, stackPath string, logins []string) (map[string]*time.Time, error)

// readStackPeopleConfirmed is readPeopleConfirmed on the stack's own Postgres, the database the
// stack's commands reach (endpointFlags.resolve: ports.postgres of stack.json, database dispatch),
// which holds the people rows of the step that ran last.
func readStackPeopleConfirmed(ctx context.Context, stackPath string, logins []string) (map[string]*time.Time, error) {
	ep, err := endpointFlags{stack: stackPath}.resolve()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, ep.pg)
	if err != nil {
		return nil, fmt.Errorf("connect to the stack's Postgres: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	rows, err := conn.Query(ctx, `select email, confirmed_at from people where email = any($1)`, logins)
	if err != nil {
		return nil, fmt.Errorf("read people: %w", err)
	}
	defer rows.Close()
	out := map[string]*time.Time{}
	for rows.Next() {
		var email string
		var confirmed *time.Time
		if err := rows.Scan(&email, &confirmed); err != nil {
			return nil, fmt.Errorf("read people: %w", err)
		}
		out[email] = confirmed
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read people: %w", err)
	}
	return out, nil
}

// identityCondition is one condition of signin-check: the lines or addresses that break it, how
// many, and the first of them.
type identityCondition struct {
	name  string
	count int
	first string
}

func (c *identityCondition) add(what string) {
	if c.count == 0 {
		c.first = what
	}
	c.count++
}

// identityLineText names request line n by its line number and what signin-check read of it.
func identityLineText(n int, r requestLine) string {
	return fmt.Sprintf("line %d (%s %s %s, caller_kind=%s caller=%s user_agent=%s, status %d)", n, r.at.Format(time.RFC3339Nano),
		r.method, r.route, r.callerKind, orEmptyQuotes(r.caller), orEmptyQuotes(r.userAgent), r.status)
}

// orEmptyQuotes is s, or "" quoted for an empty s, as slog writes an empty value.
func orEmptyQuotes(s string) string {
	if s == "" {
		return `""`
	}
	return s
}

// addresses is n addresses in words.
func addresses(n int) string {
	if n == 1 {
		return "1 address"
	}
	return num(float64(n), 0) + " addresses"
}

func runSignInCheck(args []string) error {
	return signInCheck(args, os.Stdout, os.Stderr, readStackPeopleConfirmed)
}

// signInCheck runs signin-check with args, reading the stack's people rows with readPeople, writes
// one line for each condition the step fails and a last line, and answers an error naming each
// failed condition when one fails.
//
// It reads the step's meta.json (window_start), dispatch.log, signins.json (none where the file is
// absent: a header step writes none) and the --scenario file's clients, and the people row of each
// address signins.json lists. Over the request lines from window_start to the log's end it requires:
// each line parses, with its caller_kind, caller and user_agent; each caller_kind=user line names
// an address signins.json lists; no line answered 401; no caller_kind=anonymous line is on another
// route than /healthz; each of the scenario's ten User-Agents is one the --scenario file lists, and
// has request lines; no line is on /auth/start or /auth/callback; and each address signins.json
// lists has a people row whose confirmed_at is set and earlier than window_start.
//
// With --header-control it judges the step as the check's negative control on a header step, one
// whose people the identity header admitted: after the same reads and FAIL lines, it answers no
// error only where the unsigned-callers condition fails, a request line in the window naming a
// caller_kind=user caller that signins.json does not list. Any other failed condition is no
// control pass: a header step has none of the scenario's clients' lines, so its clients condition
// fails whatever admitted its people. A step or scenario file it cannot read is no control pass
// either.
func signInCheck(args []string, stdout, stderr io.Writer, readPeople readPeopleConfirmed) error {
	fset := flag.NewFlagSet("signin-check", flag.ContinueOnError)
	fset.SetOutput(stderr)
	stepDir := fset.String("step", "", "the step's directory: its meta.json, dispatch.log and signins.json (required)")
	scenarioPath := fset.String("scenario", "", "the scenario step's scenario-summary.json, whose clients' User-Agents must have request lines (required)")
	stackPath := fset.String("stack", "", "stack.json path, which names the Postgres of the step's people rows (default $LOADTEST_ROOT/stack.json)")
	headerControl := fset.Bool("header-control", false, "judge the step as the negative control on a header step: pass only where a request line in the window names a caller_kind=user caller signins.json does not list")
	if err := fset.Parse(args); err != nil {
		return err
	}
	if fset.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fset.Args())
	}
	if *stepDir == "" || *scenarioPath == "" {
		return errors.New("--step and --scenario are required")
	}
	var meta struct {
		WindowStart time.Time `json:"window_start"`
	}
	metaPath := filepath.Join(*stepDir, "meta.json")
	if err := readJSONFile(metaPath, &meta); err != nil {
		return err
	}
	if meta.WindowStart.IsZero() {
		return fmt.Errorf("%s holds no window_start", metaPath)
	}
	from := meta.WindowStart
	var scen pageScenarioSummary
	if err := readJSONFile(*scenarioPath, &scen); err != nil {
		return err
	}
	signinsPath := filepath.Join(*stepDir, signInsFile)
	var signins []signInRecord
	switch b, err := os.ReadFile(signinsPath); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := decodeStrictJSON(b, &signins); err != nil {
			return fmt.Errorf("%s: %w", signinsPath, err)
		}
	}
	listed := map[string]bool{}
	var logins []string
	for _, s := range signins {
		if !listed[s.Login] {
			listed[s.Login] = true
			logins = append(logins, s.Login)
		}
	}

	unparsed := identityCondition{name: "unparsed lines"}
	unsigned := identityCondition{name: "unsigned callers"}
	refused := identityCondition{name: "401 answers"}
	anonymous := identityCondition{name: "anonymous requests"}
	agents := identityCondition{name: "scenario clients"}
	signIns := identityCondition{name: "sign-in lines"}
	memberships := identityCondition{name: "memberships"}

	logPath := filepath.Join(*stepDir, "dispatch.log")
	f, err := os.Open(logPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	seenAgent := map[string]int{}
	var inWindow, before, other int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<22)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if !isRequestLine(line) {
			other++
			continue
		}
		r, err := parseRequestLine(line, identityFields)
		if !r.at.IsZero() && r.at.Before(from) {
			before++
			continue
		}
		inWindow++
		if err != nil {
			unparsed.add(fmt.Sprintf("line %d: %v", n, err))
			continue
		}
		seenAgent[r.userAgent]++
		if r.callerKind == "user" && !listed[r.caller] {
			unsigned.add(identityLineText(n, r))
		}
		if r.status == 401 {
			refused.add(identityLineText(n, r))
		}
		if r.callerKind == "anonymous" && r.route != "/healthz" {
			anonymous.add(identityLineText(n, r))
		}
		if r.route == "/auth/start" || r.route == "/auth/callback" {
			signIns.add(identityLineText(n, r))
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read %s: %w", logPath, err)
	}
	scenAgents := map[string]bool{}
	for _, c := range scen.Clients {
		scenAgents[c.UserAgent] = true
	}
	for _, c := range pageScenarioClients() {
		switch {
		case !scenAgents[c.UserAgent]:
			agents.add(c.UserAgent + ", which " + *scenarioPath + " does not list")
		case seenAgent[c.UserAgent] == 0:
			agents.add(c.UserAgent + ", which has no request line in the window")
		}
	}
	if len(logins) > 0 {
		confirmed, err := readPeople(context.Background(), *stackPath, logins)
		if err != nil {
			return err
		}
		for _, login := range logins {
			at, ok := confirmed[login]
			switch {
			case !ok:
				memberships.add(login + ": no people row")
			case at == nil:
				memberships.add(login + ": its confirmed_at is null")
			case !at.Before(from):
				memberships.add(fmt.Sprintf("%s: its confirmed_at %s is not before the window's start", login, at.UTC().Format(time.RFC3339Nano)))
			}
		}
	}

	signinsText := addresses(len(logins))
	if signins == nil {
		signinsText = "none: the step has no signins.json, read as an empty list"
	}
	if _, err := fmt.Fprintf(stdout, "signin-check: %s from meta.json's window_start %s to the log's end: %s in the window, %s before it, %s that are no request line; signins.json lists %s; %s lists %s.\n",
		logPath, from.Format(time.RFC3339Nano), plural(inWindow, "request line"), num(float64(before), 0), plural(other, "line"),
		signinsText, *scenarioPath, plural(len(scen.Clients), "client")); err != nil {
		return err
	}
	var failures []string
	for _, c := range []struct {
		cond *identityCondition
		what string
	}{
		{&unparsed, "request lines in the window that do not parse with a caller_kind, a caller and a user_agent, so that no caller of theirs is known"},
		{&unsigned, "request lines in the window whose caller_kind=user caller signins.json does not list"},
		{&refused, "request lines in the window answered 401"},
		{&anonymous, "request lines in the window of caller_kind=anonymous on another route than /healthz"},
		{&agents, "User-Agents of the scenario's 10 that the --scenario file does not list or that have no request line in the window"},
		{&signIns, "request lines in the window on /auth/start or /auth/callback"},
		{&memberships, "addresses of signins.json with no people row whose confirmed_at is set and before the window's start " + from.Format(time.RFC3339Nano)},
	} {
		if c.cond.count == 0 {
			continue
		}
		text := fmt.Sprintf("%s: %s: %s; the first, %s", c.cond.name, c.what, num(float64(c.cond.count), 0), c.cond.first)
		failures = append(failures, text)
		if _, err := fmt.Fprintf(stdout, "FAIL: %s\n", text); err != nil {
			return err
		}
	}
	if *headerControl {
		return headerControlVerdict(stdout, &unsigned)
	}
	if len(failures) > 0 {
		return fmt.Errorf("FAIL: %s", strings.Join(failures, "; "))
	}
	_, err = fmt.Fprintf(stdout, "verdict: pass: every person request line in the window names an address signins.json lists, none answered 401, none is anonymous but /healthz and none is a sign-in; each of the scenario's 10 User-Agents has request lines in the window; and each of the %s signins.json lists was confirmed before the window's start and not since.\n",
		addresses(len(logins)))
	return err
}

// headerControlVerdict writes the negative control's verdict on a header step from its
// unsigned-callers condition, and answers an error where the step does not pass as the control: no
// request line in the window names a caller_kind=user caller that signins.json does not list.
func headerControlVerdict(stdout io.Writer, unsigned *identityCondition) error {
	if unsigned.count == 0 {
		why := "no request line in the window names a caller_kind=user caller that signins.json does not list, so nothing shows a person the identity header admitted"
		if _, err := fmt.Fprintf(stdout, "verdict: no control pass: %s\n", why); err != nil {
			return err
		}
		return errors.New("no control pass: " + why)
	}
	_, err := fmt.Fprintf(stdout, "verdict: control passes: the unsigned-callers condition fails on %s whose caller_kind=user caller signins.json does not list, as on a step whose people the identity header admitted; the first, %s\n",
		plural(unsigned.count, "request line"), unsigned.first)
	return err
}
