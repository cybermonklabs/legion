package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// TestAForeignRunsMetaHoldsNoTokenOrPassword: under -allow-foreign the URLs are flags and the
// tokens come from files, and meta.json records them as the normalized flag list: each token file
// as its path alone, each URL without its userinfo, the user too, since nats.go takes a user with
// no password as the auth token; a comma-separated -nats server list loses every element's, and
// -pg is recorded from pgx's own parse as its hosts, ports and database alone. A -pg that sets a
// password is refused before a run records anything (readCredentials), and the cases below that
// give one hold the redactor itself to every spelling of it, since a URL read from -pg-file is
// recorded through the same redactEndpoint. Neither meta.json nor the log holds a token, a
// password or a NATS token user.
func TestAForeignRunsMetaHoldsNoTokenOrPassword(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	isolatePG(t)
	const agent, listener, password, natsToken = "agent-token-7f3a", "listener-token-9c1e", "url-password-51d2", "nats-token-4b2e"
	agentFile, listenerFile := credentialFileAt(t, "dispatch-token", agent+"\n"), credentialFileAt(t, "listener-token", listener+"\n")
	pg, pgRecorded := "postgres://127.0.0.1:1/dispatch?sslmode=disable", "postgres://127.0.0.1:1/dispatch"
	foreignPG := func(pg string) []string {
		return []string{"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile, "-pg", pg}
	}
	recordedPG := func(pg string) []string {
		return []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-pg=" + pg, "-token-file=" + agentFile}
	}
	for _, c := range []struct {
		args, want []string
		// Fragments of a case's own credentials, found in no output. meta.json and the log
		// also hold text this machine supplies: the temporary root's path, the CPU model, the
		// kernel release, and the login name and the resolver's address in pgx's connect
		// error. Only the root's path changes between runs, in one run of decimal digits -
		// os.MkdirTemp writes a uint32, so at most ten of them, between the test's name and a
		// "/" - so every fragment here holds a character that is not a digit, or more than
		// ten digits. A shorter run of digits, "123", matched that path by chance and failed
		// the test at random on any pull request.
		secrets []string
	}{
		{
			args: []string{"-allow-foreign", "-token-file", agentFile, "--listener-token-file=" + listenerFile, "-name", "-token", "-pg", pg},
			want: []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-name=-token", "-pg=" + pgRecorded, "-token-file=" + agentFile},
		},
		{
			args: []string{
				"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile,
				"-url", "http://agent:" + password + "@127.0.0.1:1", "-listener", "http://agent:" + password + "@127.0.0.1:2",
				"-nats", "nats://loadgen:" + password + "@127.0.0.1:3", "-nats-mon", "http://monitor:" + password + "@127.0.0.1:4",
				"-pprof", "http://pprof:" + password + "@127.0.0.1:5",
				"-pg", "postgres://postgres:" + password + "@127.0.0.1:1/dispatch?sslmode=disable&password=" + password,
			},
			want: []string{
				"-allow-foreign=true", "-listener=http://127.0.0.1:2", "-listener-token-file=" + listenerFile,
				"-nats=nats://127.0.0.1:3", "-nats-mon=http://127.0.0.1:4", "-pg=" + pgRecorded,
				"-pprof=http://127.0.0.1:5", "-token-file=" + agentFile, "-url=http://127.0.0.1:1",
			},
		},
		{
			// A -nats URL whose user is the NATS token.
			args: []string{"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile, "-nats", "nats://" + natsToken + "@127.0.0.1:3"},
			want: []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-nats=nats://127.0.0.1:3", "-token-file=" + agentFile},
		},
		{
			// A -nats server list and a -pg host list, credentials in more than the first element.
			args: []string{
				"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile,
				"-nats", "nats://" + natsToken + "@127.0.0.1:3,nats://loadgen:" + password + "@127.0.0.1:6",
				"-pg", "postgres://postgres:" + password + "@127.0.0.1:1,127.0.0.1:2/dispatch?sslmode=disable",
			},
			want: []string{
				"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-nats=nats://127.0.0.1:3,nats://127.0.0.1:6",
				"-pg=postgres://127.0.0.1:1,127.0.0.1:2/dispatch", "-token-file=" + agentFile,
			},
		},
		{
			// A -pg password or password parameter with a comma, which pgx reads whole: the
			// value is one URL, not a list, and no fragment of the password is recorded. The
			// password starts with digits, which net/url reads as a port, so a redactor built
			// on net/url parses this value and records the fragment instead of refusing it.
			args:    foreignPG("postgres://u:58302917406,zx-9k@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"58302917406", "zx-9k"},
		},
		{
			args:    foreignPG("postgres://h/db?password=Qx7-vv,wk3-tt"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"Qx7-vv", "wk3-tt"},
		},
		{
			args:    foreignPG("postgres://u:zq7-vk3:63019458277,mn5-jd@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"zq7-vk3", "63019458277", "mn5-jd"},
		},
		{
			// pgx ends the userinfo at the first @ before any /, so a # or ? in the password
			// stays in it, where net/url would read a fragment or a query.
			args:    foreignPG("postgres://u:#hush-6rw3@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"hush-6rw3"},
		},
		{
			args:    foreignPG("postgres://postgres:?Hunter2-vq8z@h:5432/dispatch"),
			want:    recordedPG("postgres://h:5432/dispatch"),
			secrets: []string{"Hunter2-vq8z"},
		},
		{
			args:    foreignPG("postgres://u:74120596338#vr4-mq7@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"74120596338", "vr4-mq7"},
		},
		{
			// pgx splits the query at & alone and reads no fragment, so ; and # stay in the
			// password parameter; sslpassword is a secret too.
			args:    foreignPG("postgres://h/db?sslmode=disable&password=ws4-kd9;jt6-pb"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"ws4-kd9", "jt6-pb"},
		},
		{
			args:    foreignPG("postgres://h/db?password=rn2-hq5#tb8-xw"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"rn2-hq5", "tb8-xw"},
		},
		{
			args:    foreignPG("postgres://h/db?sslpassword=keypass-m4vq"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"keypass-m4vq"},
		},
	} {
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		var ef endpointFlags
		ef.register(fs)
		name := fs.String("name", "", "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		if ef.tokenFile != agentFile || ef.listenerTokenFile != listenerFile || !ef.allowForeign {
			t.Fatalf("%q parsed to token file %q, listener token file %q: the test does not pass the tokens", c.args, ef.tokenFile, ef.listenerTokenFile)
		}
		var logged logtest.Buffer
		// The endpoints hold the tokens as readCredentials reads them out of the two files.
		cfg := runConfig{
			name: *name, allowForeign: true, boxBusyBefore: 0, args: recordedArgs(fs),
			ep: endpoints{pg: ef.pg, token: agent, listenerToken: listener, pids: map[string]int{}},
		}
		meta, err := json.Marshal(collectMeta(context.Background(), cfg, log.New(&logged, "", 0)))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range append([]string{agent, listener, password, natsToken}, c.secrets...) {
			if strings.Contains(string(meta), secret) || strings.Contains(logged.String(), secret) {
				t.Errorf("%q: meta.json or the log holds %q, a token or a password:\n%s\n%s", c.args, secret, meta, logged.String())
				break
			}
		}
		if !slices.Equal(cfg.args, c.want) {
			t.Errorf("%q recorded as %q, want %q", c.args, cfg.args, c.want)
		}
	}
}

// TestMetaRecordsTheLoopListenersWithoutCredentials: -loop-listeners is a list of listener URLs,
// and meta.json records every element of it without its userinfo, as it records the endpoint
// flags (TestAForeignRunsMetaHoldsNoTokenOrPassword).
func TestMetaRecordsTheLoopListenersWithoutCredentials(t *testing.T) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.String("loop-listeners", "", "")
	if err := fs.Parse([]string{"-loop-listeners", "http://agent:listener-password-4f1c@127.0.0.1:1, http://127.0.0.1:2"}); err != nil {
		t.Fatal(err)
	}
	got := recordedArgs(fs)
	want := []string{"-loop-listeners=http://127.0.0.1:1,http://127.0.0.1:2"}
	if !slices.Equal(got, want) {
		t.Fatalf("recorded %q, want %q", got, want)
	}
}
