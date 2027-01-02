package processcmd_test

import (
	"strings"
	"testing"
)

func TestEnvoyCredentialIsHiddenAndParsesItsOwnArguments(t *testing.T) {
	t.Parallel()
	cmd, command := leaf(t, "envoy-credential")
	if !cmd.Hidden || !cmd.DisableFlagParsing || command.Tool != "" {
		t.Fatalf("hidden %v, own parsing %v, tool %q; want a hidden leaf outside the declarations that parses as today", cmd.Hidden, cmd.DisableFlagParsing, command.Tool)
	}
}

func TestEnvoyCredentialPrintsTodaysHelpForHelpAndH(t *testing.T) {
	t.Parallel()
	for _, word := range []string{"--help", "-h"} {
		x, err := run(t, "envoy-credential", envoyEnv(t), "--method", "GET", word)
		if err != nil {
			t.Fatalf("%s: Run() = %v", word, err)
		}
		help := printed(x)
		for _, line := range []string{
			"Usage: dispatch envoy-credential --method <method> --url <url> [--session <id>]\n",
			"\n  0  The command printed the headers.\n",
			"\n  1  The command could not mint a credential. Read the error on standard error.\n",
			"\n  3  No bearer or broker route is available. Standard output is empty. Read the reason on standard error.\n",
			"\n  2  Invalid arguments, Envoy is off, or the request URL has a different origin from the listener.\n",
			"\nExample: dispatch envoy-credential --method POST --url http://127.0.0.1:9020/v1/messages/send\n",
		} {
			if !strings.Contains(help, line) {
				t.Fatalf("%s: help %q lacks %q", word, help, line)
			}
		}
		if !strings.HasPrefix(help, "Usage: dispatch envoy-credential") || len(x.Warnings) != 0 {
			t.Fatalf("%s: help %q, stderr %q", word, help, x.Warnings)
		}
	}
}

func TestEnvoyCredentialRefusesAsTodayWithItsOwnPrefix(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown argument", []string{"--mehtod", "GET"}, `dispatch envoy-credential: unknown argument "--mehtod". Run dispatch envoy-credential --help.`},
		{"a positional word", []string{"GET"}, `dispatch envoy-credential: unknown argument "GET". Run dispatch envoy-credential --help.`},
		{"a flag with no value", []string{"--url", listener + "/x", "--method"}, "dispatch envoy-credential: --method needs a value. Run dispatch envoy-credential --help."},
		{"an empty inline value", []string{"--method=", "--url", listener + "/x"}, "dispatch envoy-credential: --method needs a value. Run dispatch envoy-credential --help."},
		{"a blank value", []string{"--method", " ", "--url", listener + "/x"}, "dispatch envoy-credential: --method needs a value. Run dispatch envoy-credential --help."},
		{"no method", []string{"--url", listener + "/x"}, "dispatch envoy-credential: --method is required. Run dispatch envoy-credential --help."},
		{"help as the value of a flag", []string{"--method", "--help"}, "dispatch envoy-credential: --url is required. Run dispatch envoy-credential --help."},
		{"the last url is another origin", []string{"--method", "GET", "--url", listener + "/x", "--url=http://127.0.0.1:9021/x"}, "dispatch envoy-credential: --url names another origin than the Envoy listener the settings name (ENVOY_URL or envoy.url), and no credential goes to it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x, err := run(t, "envoy-credential", envoyEnv(t, "ENVOY_TOKEN", "t"), row.args...)
			wantExit(t, err, 2)
			if len(x.Warnings) != 1 || x.Warnings[0] != row.want || len(x.Printed) != 0 {
				t.Fatalf("stderr %q, stdout %q; want %q", x.Warnings, printed(x), row.want)
			}
		})
	}
}

func TestEnvoyCredentialPrintsTheHeadersAndExits3WithNoCredential(t *testing.T) {
	t.Parallel()
	x, err := run(t, "envoy-credential", envoyEnv(t, "ENVOY_TOKEN", "listener-token-3"), "--url="+listener+"/v1/messages/send", "--method=post", "--session", " s1 ")
	if err != nil || printed(x) != "Authorization: Bearer listener-token-3\n" || len(x.Warnings) != 0 {
		t.Fatalf("Run() = %v, stdout %q, stderr %q", err, printed(x), x.Warnings)
	}
	x, err = run(t, "envoy-credential", envoyEnv(t), "--method", "GET", "--url", listener+"/x")
	wantExit(t, err, 3)
	want := "dispatch envoy-credential: no credential: ENVOY_TOKEN, ENVOY_TOKEN_FILE and envoy.token name no bearer, and AGENT_SECRETS_URL names no secrets broker to trade it at"
	if len(x.Warnings) != 1 || x.Warnings[0] != want || len(x.Printed) != 0 {
		t.Fatalf("stderr %q, stdout %q; want %q", x.Warnings, printed(x), want)
	}
}
