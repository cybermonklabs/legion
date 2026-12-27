package main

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

type readPeopleConfirmed func(ctx context.Context, stackPath string, logins []string) (map[string]*time.Time, error)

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

func identityLineText(n int, r requestLine) string {
	return fmt.Sprintf("line %d (%s %s %s, caller_kind=%s caller=%s user_agent=%s, status %d)", n, r.at.Format(time.RFC3339Nano),
		r.method, r.route, r.callerKind, orEmptyQuotes(r.caller), orEmptyQuotes(r.userAgent), r.status)
}

func orEmptyQuotes(s string) string {
	if s == "" {
		return `""`
	}
	return s
}

func addresses(n int) string {
	if n == 1 {
		return "1 address"
	}
	return num(float64(n), 0) + " addresses"
}

func runSignInCheck(args []string) error {
	return signInCheck(args, os.Stdout, os.Stderr, readStackPeopleConfirmed)
}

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
	expectedScenario := map[string]string{}
	signedScenario := map[string]bool{}
	for _, c := range pageScenarioClients() {
		login := signInLogin(c.Name)
		expectedScenario[c.UserAgent] = login
		for _, s := range signins {
			if s.Name == c.Name && s.Login == login {
				signedScenario[c.UserAgent] = true
			}
		}
	}

	unparsed := identityCondition{name: "unparsed lines"}
	unsigned := identityCondition{name: "unsigned callers"}
	refused := identityCondition{name: "401 answers"}
	anonymous := identityCondition{name: "anonymous requests"}
	agents := identityCondition{name: "scenario clients"}
	signIns := identityCondition{name: "sign-in lines"}
	scenarioIdentity := identityCondition{name: "scenario identity"}
	mapIdentity := identityCondition{name: "question-map identity"}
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
		if login, ok := expectedScenario[r.userAgent]; ok && (r.callerKind != "user" || r.caller != login) {
			scenarioIdentity.add(fmt.Sprintf("%s: want caller_kind=user caller=%s for this scenario client", identityLineText(n, r), login))
		}
		if r.routeKey == questionMapPollRoute && (r.callerKind != "user" || r.caller == "") {
			mapIdentity.add(fmt.Sprintf("%s: want caller_kind=user and a listed login for %s", identityLineText(n, r), questionMapPollRoute))
		}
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
		if seenAgent[c.UserAgent] > 0 && !signedScenario[c.UserAgent] {
			scenarioIdentity.add(fmt.Sprintf("%s: no corresponding sign-in record for name=%s login=%s", c.UserAgent, c.Name, signInLogin(c.Name)))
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
		{&scenarioIdentity, "scenario clients whose request identity is not their own caller_kind=user login or whose own sign-in record is absent"},
		{&mapIdentity, "request lines in the window on " + questionMapPollRoute.String() + " without caller_kind=user and a non-empty login"},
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
	_, err = fmt.Fprintf(stdout, "verdict: pass: every person request line and every %s line in the window has caller_kind=user naming an address signins.json lists, none answered 401, none is anonymous but /healthz and none is a sign-in; each of the scenario's 10 User-Agents names its own signed-in caller_kind=user login and has request lines in the window; and each of the %s signins.json lists was confirmed before the window's start and not since.\n",
		questionMapPollRoute, addresses(len(logins)))
	return err
}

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
