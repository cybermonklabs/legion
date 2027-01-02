import os, shutil
R="/legion/scratch/tmp/impl/login-log/"
def rep(s,a,b,n=1):
    assert s.count(a)==n,(s.count(a),a); return s.replace(a,b)
for t in ("t28","t29"): shutil.rmtree(R+t,ignore_errors=True); shutil.copytree(R+"p8c",R+t)
H,HT,C,CT,G=("packages/envoy/internal/hubend/hubend.go","packages/envoy/internal/hubend/hubend_test.go","packages/envoy/cmd/envoy-admin/hub.go","packages/envoy/cmd/envoy-admin/hub_test.go","packages/envoy/deploy/hub-end.md")
get=lambda p: open(R+"p8c/"+p).read()
def put(t,p,s): open(R+t+"/"+p,"w").write(s)
h=rep(get(H),'''// End names the pod or the account that ends, and why.
type End struct{ PodUID, Account, Reason string }
''','''// End names the pod or the account that ends, and why.
type End struct {
	PodUID, Account, Reason string
	WithoutCipher           bool // the stack has no secrets broker, so the hub's half is the whole end
}
''')
put("t28",H,h)
h=rep(h,'''	for _, half := range []string{Broker, Hub} {
		if !report.Cipher.proves(half)''','''	needed := []string{Broker, Hub}
	if end.WithoutCipher && (report.Login == nil || report.Login.Elsewhere == "") {
		needed = []string{Hub}
	}
	for _, half := range needed {
		if !report.Cipher.proves(half)''')
h=rep(h,'	OtherHalf   struct {\n','	OtherHalf   *struct {\n')
h=rep(h,'Message: said.Error, Elsewhere: said.OtherHalf.URL,\n','Message: said.Error,\n')
h=rep(h,'''	if heard.Code == "" {
		heard.Code, heard.Message = said.Error, said.Message
	}
''','''	if said.OtherHalf != nil {
		heard.Elsewhere = cmp.Or(said.OtherHalf.URL, "no address")
	}
	if heard.Code == "" {
		heard.Code, heard.Message = said.Error, said.Message
	}
''')
h=rep(h,'	"bytes"\n','	"bytes"\n	"cmp"\n')
h=rep(h,'''		fmt.Fprintf(&said, "out: the broker's routes and the hub refuse %s%s\\n", ended, sinceWhen(since))
''','''		refuse := "the broker's routes and the hub refuse"
		if end.WithoutCipher {
			refuse = "the hub refuses"
		}
		fmt.Fprintf(&said, "out: %s %s%s\\n", refuse, ended, sinceWhen(since))
''')
h=rep(h,'''	switch {
	case r.againHelps():''','''	switch {
	case end.WithoutCipher && slices.Contains(r.Missing, Broker):
		fmt.Fprintf(&said, "NOT OUT YET: %s. This stack has a secrets broker (the answer names %s). Leave out --without-cipher and add --cipher-url with its address.\\n", missing, plain(r.Login.Elsewhere))
		return said.String(), ExitNotYet
	case r.againHelps():''')
put("t29",H,h)
ht=rep(get(HT),'func TestTheTokenGoesToTheNamedAddressesAlone','''func TestWithoutACipherTheHubsHalfAloneIsOut(t *testing.T) {
	t.Parallel()
	const (
		of     = `{RECORD,"ended_at":"` + started + `"`
		cipher = `,"other_half":{"half":"broker","url":"https://broker.example.test"}}`
		asks   = " This stack has a secrets broker (the answer names https://broker.example.test). Leave out --without-cipher and add --cipher-url with its address."
	)
	broker, hub := []string{hubend.Broker}, []string{hubend.Hub}
	both := slices.Concat(broker, hub)
	for _, row := range []struct {
		said    answer
		missing []string
		code    int
		last    string
	}{
		{answer{name: "its half", status: 200, body: of + `,"confirms":["hub"]}`}, nil, 0, "out: the hub refuses "},
		{answer{name: "its half beside a Cipher", status: 200, body: of + `,"confirms":["hub"]` + cipher}, broker, 75, "NOT OUT YET: the broker's half is missing." + asks},
		{answer{name: "its half beside a Cipher without an address", status: 200, body: of + `,"confirms":["hub"],"other_half":{"half":"broker"}}`}, broker, 75, "NOT OUT YET: the broker's half is missing. This stack has a secrets broker (the answer names no address)."},
		{answer{name: "its database away beside a Cipher", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"Not confirmed.","confirms":[]` + cipher}, both, 75, "NOT OUT YET: the broker's half and the hub's half are missing." + asks},
		{answer{name: "its database away", status: 503, body: `{"code":"DATABASE_UNAVAILABLE","error":"Not confirmed.","confirms":[]}`}, hub, 75, "NOT OUT YET: the hub's half is missing. Send the same command again."},
		{answer{name: "its cut off", status: 409, body: `{"error":"cut_off","message":"this program cuts no connection","confirms":[]}`}, hub, 1, "NOT OUT: the hub's half is missing, and the same command again does not change that. Switch the cut on"},
		{answer{name: "a refused caller", status: 403, body: `{"error":"not_operator","message":"another account"}`}, hub, 1, "NOT OUT: the hub's half is missing"},
		{answer{name: "a page", status: 200, body: `<html>Sign in</html>`}, hub, 1, "NOT OUT: the hub's half is missing"},
		{answer{name: "a lost connection"}, hub, 75, "NOT OUT YET: the hub's half is missing. Send the same command again."},
	} {
		for what, end := range ends() {
			t.Run(what+"/"+row.said.name, func(t *testing.T) {
				t.Parallel()
				at := hubend.Programs{Login: serve(t, end, row.said)}
				end.WithoutCipher = true
				report := hubend.Run(t.Context(), end, at, token("example-token"))
				require.Equal(t, row.missing, report.Missing)
				text, code := report.Told(end, at)
				lines := strings.Split(strings.TrimSuffix(text, "\\n"), "\\n")
				require.Equal(t, row.code, code, text)
				require.True(t, strings.HasPrefix(lines[len(lines)-1], row.last), text)
			})
		}
	}
}

func TestTheTokenGoesToTheNamedAddressesAlone''')
c=get(C)
c=rep(c,'''  --token-file <path>   The operator's''','''  --without-cipher      The stack has no secrets broker, so the hub's half alone
                        is the whole end. It goes with --login-url, in place of
                        --cipher-url.
  --token-file <path>   The operator's''')
c=rep(c,'''                        (required). Not one that does not''','''                        (required, but for a stack without one). Not one that does not''') if False else c
c=rep(c,'''	flags.StringVar(&tokenFile, "token-file"''','''	flags.BoolVar(&end.WithoutCipher, "without-cipher", false, "the stack has no secrets broker")
	flags.StringVar(&tokenFile, "token-file"''')
c=rep(c,'''	case strings.TrimSpace(end.Reason) == "" || at.Cipher == "" || tokenFile == "":
		return wrong("--reason, --cipher-url and --token-file are required")
	}
	if err := hubend.CheckAddress(at.Cipher); err != nil {
		return wrong("--cipher-url: " + err.Error())
	}
''','''	case end.WithoutCipher && (at.Cipher != "" || at.Login == ""):
		return wrong("--without-cipher goes with --login-url, in place of --cipher-url")
	case strings.TrimSpace(end.Reason) == "" || at.Cipher == "" && !end.WithoutCipher || tokenFile == "":
		return wrong("--reason, --cipher-url and --token-file are required")
	}
	if at.Cipher != "" {
		if err := hubend.CheckAddress(at.Cipher); err != nil {
			return wrong("--cipher-url: " + err.Error())
		}
	}
''')
put("t29",C,c)
ct=rep(get(CT),'''		"help":  {[]string{"--help"}, 0, endUsage},
''','''		"a stack without a broker": {with("--pod", uid, "--without-cipher", "--login-url", cipher.URL), 0, "\\nout: the hub refuses pod " + uid + " since 2027-01-02T03:04:05Z\\n"},
		"help":  {[]string{"--help"}, 0, endUsage},
''')
ct=rep(ct,'''		"no token file":  ''','''		"no address of the login": {with("--pod", uid, "--without-cipher"), 2, "--without-cipher goes with --login-url, in place of --cipher-url"},
		"a broker of a stack without one": {with("--pod", uid, "--without-cipher", "--login-url", cipher.URL, "--cipher-url", cipher.URL), 2, "--without-cipher goes with --login-url, in place of --cipher-url"},
		"no token file":  ''')
ct=rep(ct,'''		if len(asked) != 1 {
			t.Errorf("the broker was asked %d times, want once", len(asked))
		} else if got := <-asked; got != want {
			t.Errorf("the broker was asked %q, want %q", got, want)
		}
''','''		if len(asked) != 2 {
			t.Fatalf("the programs were asked %d times, want once for each of the two commands that end a pod", len(asked))
		}
		for range 2 {
			if got := <-asked; got != want {
				t.Errorf("a program was asked %q, want %q", got, want)
			}
		}
''')
for t in ("t28","t29"): put(t,HT,ht); put(t,CT,ct)
g=rep(get(G),'''Each address must be https,''','''- `--without-cipher` is for a stack that has the login and no secrets broker.
  Give it with `--login-url` and in place of `--cipher-url`, and the hub's half alone is `out`.
  If the answer names another program for the broker's half, the stack has a secrets broker, and the command asks for its address.

Each address must be https,''')
g=rep(g,'''| `NOT OUT: …` | 1 |''','''| `NOT OUT YET: … Leave out --without-cipher …` | 75 | The stack has a secrets broker. Name it with `--cipher-url` |
| `NOT OUT: …` | 1 |''')
g=rep(g,'The command says `out` only where an answer proves both.\n','The command says `out` only where an answer proves both, or the hub\'s half in a stack without a secrets broker.\n')
put("t29",G,g)
