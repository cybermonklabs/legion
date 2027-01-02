import os
B="/legion/scratch/tmp/impl/"; W=B+"login-log/m9/"; T=B+"login-log/p8c/"
def rd(p): return open((T if os.path.exists(T+p) else W)+p).read()
def wr(p,s): os.makedirs(os.path.dirname(T+p),exist_ok=True); open(T+p,"w").write(s)
def sub(p,*pairs):
    s=open(W+p).read()
    for o,n in pairs:
        assert s.count(o)==1,(p,s.count(o),o[:100]); s=s.replace(o,n)
    wr(p,s)
C="packages/envoy/cmd/envoy-admin/"
sub(C+"hub.go",
 ('import (\n	"errors"\n','import (\n	"context"\n	"errors"\n'),
 ('	"github.com/sjawhar/envoy/internal/cipher/signinlog"\n)\n','	"github.com/sjawhar/envoy/internal/cipher/signinlog"\n	"github.com/sjawhar/envoy/internal/hubend"\n	"github.com/sjawhar/envoy/natscred"\n)\n'),
 ('''func hubCommand(args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\\n%s", message, compareUsage)
		return signinlog.ExitUnread
	}
	if len(args) == 0 || args[0] != "compare" {
		return wrong("name the hub command compare")
	}
''','''const endUsage = `usage: envoy-admin hub end --pod <uid> [flags]
       envoy-admin hub end --account google:<email> [flags]
  --pod <uid>           The pod that ends for ever, by its metadata.uid.
  --account <account>   The Google service account whose tokens end, each one
                        that was made up to now.
  --reason <why>        Why, which is stored with the end (required).
  --cipher-url <url>    The secrets broker that signs connections in at the hub
                        (required). Not one that does not cut connections, such
                        as cipherd: it answers cut_off.
  --login-url <url>     The login of the hub, where the stack has it as a
                        program of its own. Its port has no TLS, so name what
                        stands in front of it with https, or forward the port
                        to this machine and name http://127.0.0.1:<port>.
  --token-file <path>   The operator's platform identity token (required). It
                        goes to these two addresses and nowhere else.

The end is stored in two halves, for the routes of the broker and for the hub.
The last line says "out" only where an answer proves each of them. The command
sends the end once to each address, and you send it again.
Repeat the end of an account within two hours at most: a later one also ends
the tokens that were made in between. An ended pod goes on running, so delete
it too.
Exit codes: 0 out, 1 not out and the same command does not help, 2 usage,
75 not out yet.
`

func hubCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "compare":
			return hubCompare(args[1:], stdout, stderr)
		case "end":
			return hubEnd(ctx, args[1:], stdout, stderr)
		}
	}
	fmt.Fprintf(stderr, "envoy-admin: name the hub command compare or end\\n%s", usage)
	return hubend.ExitUsage
}

func hubEnd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\\n%s", message, endUsage)
		return hubend.ExitUsage
	}
	flags := flag.NewFlagSet("envoy-admin hub end", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var end hubend.End
	var at hubend.Programs
	var tokenFile string
	flags.StringVar(&end.PodUID, "pod", "", "the pod that ends")
	flags.StringVar(&end.Account, "account", "", "the account whose tokens end")
	flags.StringVar(&end.Reason, "reason", "", "why")
	flags.StringVar(&at.Cipher, "cipher-url", "", "the secrets broker's URL")
	flags.StringVar(&at.Login, "login-url", "", "the login program's URL")
	flags.StringVar(&tokenFile, "token-file", "", "the operator's token file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, endUsage)
			return hubend.ExitOut
		}
		return wrong("a flag or its value cannot be read")
	}
	switch {
	case flags.NArg() > 0:
		return wrong("nothing stands beside the flags")
	case (end.PodUID == "") == (end.Account == ""):
		return wrong("--pod or --account is required, and not both")
	case strings.TrimSpace(end.Reason) == "" || at.Cipher == "" || tokenFile == "":
		return wrong("--reason, --cipher-url and --token-file are required")
	}
	if err := hubend.CheckAddress(at.Cipher); err != nil {
		return wrong("--cipher-url: " + err.Error())
	}
	if at.Login != "" {
		if err := hubend.CheckAddress(at.Login); err != nil {
			return wrong("--login-url: " + err.Error())
		}
	}
	token := natscred.ServiceFile(tokenFile, "--token-file")
	if _, err := token.Read(); err != nil {
		return wrong(err.Error())
	}
	text, code := hubend.Run(ctx, end, at, token).Told(end, at)
	fmt.Fprint(stdout, text)
	return code
}

func hubCompare(args []string, stdout, stderr io.Writer) int {
	wrong := func(message string) int {
		fmt.Fprintf(stderr, "envoy-admin: %s\\n%s", message, compareUsage)
		return signinlog.ExitUnread
	}
'''),
 ('	if err := flags.Parse(args[1:]); err != nil {\n		if errors.Is(err, flag.ErrHelp) {\n			fmt.Fprint(stdout, compareUsage)\n','	if err := flags.Parse(args); err != nil {\n		if errors.Is(err, flag.ErrHelp) {\n			fmt.Fprint(stdout, compareUsage)\n'))
sub(C+"main.go",
 ('       envoy-admin hub compare [flags]\n"envoy-admin session move --help" says what move takes, and\n"envoy-admin hub compare --help" what compare takes. The others take:\n',
  '       envoy-admin hub <compare|end> [flags]\n"envoy-admin session move --help" says what move takes, and\n"envoy-admin hub compare --help" and "envoy-admin hub end --help" what those\ntwo take. The others take:\n'),
 ('		return hubCommand(args[1:], stdout, stderr)\n','		return hubCommand(ctx, args[1:], stdout, stderr)\n'))
sub(C+"hub_test.go",
 ('import (\n	"bytes"\n	"encoding/json"\n	"fmt"\n	"os"\n','import (\n	"bytes"\n	"encoding/json"\n	"fmt"\n	"io"\n	"net/http"\n	"net/http/httptest"\n	"os"\n'),
 ('''	for _, args := range [][]string{{"hub"}, {"hub", "end"}} {
		var out, errout bytes.Buffer
		if code := run(t.Context(), args, nil, &out, &errout); code != 2 || !strings.HasPrefix(errout.String(), "envoy-admin: name the hub command compare\\nusage: envoy-admin hub compare ") {
			t.Errorf("%v ended with %d and\\n%s", args, code, errout.String())
		}
	}
}
''','''	for _, args := range [][]string{{"hub"}, {"hub", "cut"}} {
		var out, errout bytes.Buffer
		if code := run(t.Context(), args, nil, &out, &errout); code != 2 || errout.String() != "envoy-admin: name the hub command compare or end\\n"+usage {
			t.Errorf("%v ended with %d and\\n%s", args, code, errout.String())
		}
	}
}

func TestAnEndTakesItsFlags(t *testing.T) {
	t.Parallel()
	const uid = "0f7c1c0e-1111-4222-8333-444455556666"
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("example-token\\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := make(chan string, 2)
	cipher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked <- r.Header.Get("Authorization") + " " + string(body)
		fmt.Fprintf(w, `{"pod_uid":%q,"ended_at":"2027-01-02T03:04:05Z","confirms":["broker","hub"]}`, uid)
	}))
	t.Cleanup(cipher.Close)
	with := func(flags ...string) []string {
		return append([]string{"--reason", "its token leaked", "--token-file", tokenFile}, flags...)
	}
	for name, row := range map[string]struct {
		args []string
		code int
		want string
	}{
		"a pod": {with("--pod", uid, "--cipher-url", cipher.URL), 0, "\\nout: the broker's routes and the hub refuse pod " + uid + " since 2027-01-02T03:04:05Z\\n"},
		"help":  {[]string{"--help"}, 0, endUsage},

		"no flag":                     {nil, 2, "--pod or --account is required, and not both"},
		"neither pod nor account":     {with("--cipher-url", cipher.URL), 2, "--pod or --account is required, and not both"},
		"a pod and an account":        {with("--pod", uid, "--account", "google:a@example.com", "--cipher-url", cipher.URL), 2, "--pod or --account is required, and not both"},
		"no reason":                   {[]string{"--pod", uid, "--cipher-url", cipher.URL, "--token-file", tokenFile}, 2, "--reason, --cipher-url and --token-file are required"},
		"an empty reason":             {with("--pod", uid, "--cipher-url", cipher.URL, "--reason", " "), 2, "--reason, --cipher-url and --token-file are required"},
		"no address of the broker":    {with("--pod", uid, "--login-url", cipher.URL), 2, "--reason, --cipher-url and --token-file are required"},
		"no token file":               {[]string{"--pod", uid, "--cipher-url", cipher.URL, "--reason", "x"}, 2, "--reason, --cipher-url and --token-file are required"},
		"a token file that is absent": {with("--pod", uid, "--cipher-url", cipher.URL, "--token-file", tokenFile+"-none"), 2, "--token-file"},
		"an address with a credential": {with("--pod", uid, "--cipher-url", "https://user:example-password@broker.example.test"), 2,
			"--cipher-url: the URL must be https, or http on a loopback host, with no credential and no query\\n"},
		"an address without TLS": {with("--pod", uid, "--cipher-url", cipher.URL, "--login-url", "http://login.example.test"), 2,
			"--login-url: the URL must be https, or http on a loopback host, with no credential and no query\\n"},
		"a word beside":   {with("--pod", uid, "--cipher-url", cipher.URL, "now"), 2, "nothing stands beside the flags"},
		"an unknown flag": {with("--uid", uid), 2, "a flag or its value cannot be read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, errout bytes.Buffer
			code := run(t.Context(), append([]string{"hub", "end"}, row.args...), nil, &out, &errout)
			said, silent := out.String(), errout.String()
			if row.code == 2 {
				said, silent = silent, said
			}
			if code != row.code || !strings.Contains(said, row.want) || silent != "" || strings.Contains(said, "example-password") {
				t.Errorf("ended with %d, want %d and %q:\\n%s%s", code, row.code, row.want, out.String(), errout.String())
			}
		})
	}
	t.Cleanup(func() {
		want := `Bearer example-token {"pod_uid":"` + uid + `","reason":"its token leaked"}`
		if len(asked) != 1 {
			t.Errorf("the broker was asked %d times, want once", len(asked))
		} else if got := <-asked; got != want {
			t.Errorf("the broker was asked %q, want %q", got, want)
		}
	})
}
'''))
sub(C+"BUILD.bazel",
 ('        "//packages/envoy/internal/cipher/signinlog",\n        "//packages/envoy/internal/id",\n','        "//packages/envoy/internal/cipher/signinlog",\n        "//packages/envoy/internal/hubend",\n        "//packages/envoy/internal/id",\n'))
D="docs/site/src/content/docs/broker/operate.md"
sub(D,
 ('''**To end one pod, or a Google service account's tokens**, the operator's entry of
`BROKER_NATS_SERVICES` sends `POST /v1/nats/ends` with its platform token and a `reason`:
''','''**To end one pod, or a Google service account's tokens**, run `envoy-admin hub end` with the platform
token of the operator's entry of `BROKER_NATS_SERVICES`:

```sh
envoy-admin hub end --pod <metadata.uid> --reason '<why>' \\
  --cipher-url https://<the broker> --token-file <the operator's token>
```

`--account google:<email>` in place of `--pod` ends the tokens of an account. The last line says `out` once
both halves of the end stand, and else which half is missing and what to do. [The command's guide](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/hub-end.md)
has each answer. Send it to a broker that cuts connections. The command sends `POST /v1/nats/ends`, which
takes one of these bodies:
'''))
sub("packages/envoy/README.md",
 ('[session move](deploy/session-move.md), ','[session move](deploy/session-move.md), [the end of a pod or an account](deploy/hub-end.md), '))
wr("packages/envoy/infra/docs/nats-hub.md",(lambda s:(s.count("The operator also ends a pod or a Google service account's tokens with `POST /v1/nats/ends`, at the hub and on every route of the broker.\n")==1 or 1/0) and s.replace("The operator also ends a pod or a Google service account's tokens with `POST /v1/nats/ends`, at the hub and on every route of the broker.\n","The operator also ends a pod or a Google service account's tokens with [`envoy-admin hub end`](../../deploy/hub-end.md), at the hub and on every route of the broker.\n"))(open(W+"packages/envoy/infra/docs/nats-hub.md").read()))
sub("packages/envoy/ARCHITECTURE.md",
 ('moves a session to the native path and back, and compares the logs of two programs that judge the sign-ins at the hub.\n','moves a session to the native path and back, compares the logs of two programs that judge the sign-ins at the hub, and ends a pod or an account at the broker and at the hub.\n'),
 ('  Where the broker cuts no connection, nobody reads the login\'s half, so the call stores the broker\'s alone and answers 409.\n',
  '  Where the broker cuts no connection, nobody reads the login\'s half, so the call stores the broker\'s alone and answers 409.\n  `envoy-admin hub end` (`internal/hubend`) is the operator\'s command for it: it sends the end once to each address that its flags name, counts a half only where an answer proves it, and never calls an address that an answer names, since the operator\'s token goes along.\n'))
wr("packages/envoy/deploy/hub-end.md",'''# Ending a pod or an account at the hub

`envoy-admin hub end` ends one pod of a service for ever, or each token of a Google service account that was made up to now.
Use it when a token or a key has leaked.
What ends with it, and what goes on, is in the broker's guide under [The cut of a connection whose right has ended](../../../docs/site/src/content/docs/broker/operate.md#the-cut-of-a-connection-whose-right-has-ended).

```sh
envoy-admin hub end --pod 0f7c1c0e-1111-4222-8333-444455556666 \\
  --reason 'its token leaked' \\
  --cipher-url https://broker.example.test \\
  --token-file /run/operator/token
```

For an account, write `--account google:<email>` in place of `--pod`.
Take the leaked key away first, since a token that is made later is let in.

The end has two halves.
By the broker's half the routes of the secrets broker refuse the ended one.
By the hub's half the NATS hub refuses it, and its open connections are cut within 10 seconds.
The command says `out` only where an answer proves both.

## The addresses

- `--cipher-url` is the secrets broker that signs connections in at the hub.
  Do not name a broker that cuts no connection, such as one that serves the routes alone: it answers `cut_off`, and the hub goes on letting the ended one in.

- `--login-url` is the login of the hub, where the stack has it as a program of its own.
  No release has that program yet, so leave the flag out.

Each address must be https, or http on this machine.
The operator's token goes to these addresses and nowhere else: the command follows no redirect, and it only prints an address that an answer names.

A port without TLS can be forwarded to this machine with `kubectl port-forward` and named as `http://127.0.0.1:<port>`.
Who may forward one port of a pod reaches each port on the loopback of that pod.
Where a proxy to a database listens there, that right is worth as much as the database, so give it to the operator alone.

## What it says

For each address the output names the halves that its answer proves, since when the end counts, and how many machine logins and enrollments ended with it.
For an account it also names each pane that goes on, and the broker's guide says how to release one.
The last line is the result:

| Last line | Exit code | What to do |
| --- | --- | --- |
| `out: …` | 0 | Both halves stand. An ended pod goes on running, so delete it too |
| `NOT OUT YET: … Send the same command again.` | 75 | A database or a program did not answer. Send the same command again until it says `out` |
| `NOT OUT YET: … Add --login-url …` | 75 | The broker at `--cipher-url` cuts no connection. Name the program that does, or delete the pod |
| `NOT OUT: …` | 1 | The same command does not help. The lines above have the code and the reason of each refusal |

A wrong flag ends with 2, and nothing was sent.

The command sends the end once to each address, and it is you who sends it again.
Repeat the end of an account within two hours at most: each repetition also ends the tokens that were made in between, with the sessions that the account's machines have enrolled since.
''')
wr("packages/envoy/.changes/unreleased/INFRA-9351-Added-20270102-054000.yaml",'''kind: Added
body: |-
  `envoy-admin hub end --pod <uid>` or `--account google:<email>`, with `--reason`, `--cipher-url` and `--token-file`, ends a pod or a Google service account's tokens at the broker's routes and at the NATS hub. It says `out` and ends with 0 only where the answers prove both halves of the end. Else it names the missing half and ends with 75 where the same command, or one more flag, can still bring it, and with 1 where neither can. The operator's token goes to the addresses of the flags alone. It works with the broker of this release and of earlier ones.
time: 2027-01-02T05:40:00Z
custom:
    Issue: INFRA-9351
''')
