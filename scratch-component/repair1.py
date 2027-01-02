import os
R='/legion/scratch/tmp/impl/component/tree/packages/envoy/infra/'
def edit(path, pairs):
    p=R+path; s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,a[:90],s.count(a)); s=s.replace(a,b)
    open(p,'w').write(s)

edit('core/envoy_login.go',[
('import (\n\t"maps"\n\t"net/url"\n\t"path"\n\t"slices"\n','import (\n\t"cmp"\n\t"maps"\n\t"net"\n\t"net/url"\n\t"path"\n\t"regexp"\n\t"slices"\n'),
('\tenvoyLoginCiphersOwn    = ','\tenvoyLoginHoldRead      = "BROKER_NATS_HOLD_READ"\n\tenvoyLoginPodIssuer     = "BROKER_K8S_OIDC_ISSUER"\n\tenvoyLoginPodAudience   = "BROKER_K8S_OIDC_AUDIENCE"\n\tenvoyLoginCiphersOwn    = '),
('\tenvoyLoginDatabaseEntry = "database-url"\n)\n','\tenvoyLoginDatabaseEntry = "database-url"\n)\n\nvar envoyLoginDatabaseID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)\n'),
('''// EnvoyLoginFiles says where a setup puts the files of the seeds and of the tokens. ProgramRecords is the
// whole path of the file that says what Dispatch and other programs may do at the hub, and it is empty where a
// setup has none.
type EnvoyLoginFiles struct{ SeedDir, TokenDir, ProgramRecords string }
''','''// EnvoyLoginFiles says where a setup puts the files. TokenPath gives the whole path of each token, since one
// platform keeps them all in one directory and another gives each a directory of its own. ProgramRecords is
// the whole path of the file that says what Dispatch and other programs may do at the hub, and it is empty
// where a setup has none.
type EnvoyLoginFiles struct {
	SeedDir        string
	TokenPath      func(EnvoyLoginToken) string
	ProgramRecords string
}
'''),
('''// of a copy. The ports, the times and the order of a rollout stand here and not in a setup, so that no two
// setups can differ in them.
''','''// of a copy. The ports and the times stand here and not in a setup, so that no two setups can differ in them.
// MaxUnavailable and MaxSurge are for a platform that replaces the copies one after another.
'''),
('''	names := slices.Sorted(maps.Keys(settings))
	if err := w.CheckSettings(names); err != nil {
		return nil, err
	}
	for _, name := range names {
		if bus.HoldsSeed(settings[name]) {
			return nil, InputErrorf("settings", "%w", SeedRefusal("settings."+name))
		}
	}
	for _, name := range []string{envoyLoginProjects, envoyLoginListeners} {
		if strings.TrimSpace(settings[name]) == "" {
			return nil, requiredLoginSetting(name)
		}
	}
	if files.ProgramRecords == "" {
		for _, entry := range strings.Fields(settings[envoyLoginServices]) {
			if strings.HasPrefix(entry, natsgrant.KindDispatch+"/") {
				return nil, InputErrorf("programRecords", "programRecords is required with the entry %q of settings.%s: Dispatch has the rights that the program records give it, and a copy does not start without them", entry, envoyLoginServices)
			}
		}
	}
	c := w.config
''','''	if err := checkLoginSets(natsURLs, nativeURLs); err != nil {
		return nil, err
	}
	names := slices.Sorted(maps.Keys(settings))
	if err := w.CheckSettings(names); err != nil {
		return nil, err
	}
	if err := w.checkValues(names, settings, files); err != nil {
		return nil, err
	}
	c := w.config
'''),
('Value: path.Join(files.TokenDir, token.File)})','Value: files.TokenPath(token)})'),
('''	for _, name := range []string{envoyLoginProjects, envoyLoginListeners} {
		if !slices.Contains(names, name) {
			return requiredLoginSetting(name)
		}
	}
	return nil
}
''','''	for _, needed := range w.config.HubTokens.required() {
		if !slices.Contains(names, needed.name) {
			return needed.refusal()
		}
	}
	return nil
}

// CutWarning is what a setup tells the operator whose settings have these names. It is empty where they name
// the hub's servers, which the program needs to end a connection.
func (w EnvoyLoginWorkload) CutWarning(names []string) string {
	if slices.Contains(names, envoyLoginServerNames) {
		return ""
	}
	return "settings." + envoyLoginServerNames + " is not given, so this login ends no connection at the hub. " +
		"It does not learn which accounts have ended either, and lets them in again. " +
		"Name every server of the hub there to have both."
}

func (w EnvoyLoginWorkload) checkValues(names []string, settings map[string]string, files EnvoyLoginFiles) error {
	for _, name := range names {
		if bus.HoldsSeed(settings[name]) {
			return InputErrorf("settings", "%w", SeedRefusal("settings."+name))
		}
	}
	for _, needed := range w.config.HubTokens.required() {
		if strings.TrimSpace(settings[needed.name]) == "" {
			return needed.refusal()
		}
	}
	first := func(kind string) string {
		for _, entry := range strings.Fields(settings[envoyLoginServices]) {
			if strings.HasPrefix(entry, kind+"/") {
				return entry
			}
		}
		return ""
	}
	if entry := first(natsgrant.KindDispatch); entry != "" && files.ProgramRecords == "" {
		return InputErrorf("programRecords", "programRecords is required with the entry %q of settings.%s: Dispatch has the rights that the program records give it, and a copy does not start without them", entry, envoyLoginServices)
	}
	servers, cut := strings.TrimSpace(settings[envoyLoginServerNames]) != "", first(natsgrant.KindConnectionCut)
	switch {
	case servers && cut == "":
		return InputErrorf("settings", "settings.%s needs an entry %s/-/*=<the login's own account> in settings.%s: the program ends connections by that entry, and a copy does not start without it", envoyLoginServerNames, natsgrant.KindConnectionCut, envoyLoginServices)
	case !servers && cut != "":
		return InputErrorf("settings", "settings.%s is required with the entry %q of settings.%s: a connection has ended only when each server of the hub has said so, and a copy does not start without their names", envoyLoginServerNames, cut, envoyLoginServices)
	case strings.TrimSpace(settings[envoyLoginHoldRead]) == "true":
		return InputErrorf("settings", "settings.%s is true, and a copy does not start with it: the program does not know whom the broker holds", envoyLoginHoldRead)
	case w.config.HubTokens.Kubernetes != nil && slices.Contains(strings.Fields(settings[envoyLoginPodAudience]), w.config.HubTokens.audience()):
		return InputErrorf("settings", "settings.%s lists natsAudience, and a copy does not start with it: a token for the program's routes could sign in to the hub too", envoyLoginPodAudience)
	}
	return nil
}
'''),
('''func requiredLoginSetting(name string) error {
	return InputErrorf("settings", "settings.%s is required: no other login of the hub may reach what it names", name)
}
''','''type requiredLoginSetting struct{ name, why string }

func (r requiredLoginSetting) refusal() error {
	return InputErrorf("settings", "settings.%s is required: %s", r.name, r.why)
}

func (t EnvoyLoginHubTokens) required() []requiredLoginSetting {
	const (
		reach = "no other login of the hub may reach what it names"
		pods  = "the program checks the tokens of the cluster's accounts by it, and a copy does not start without it"
	)
	required := []requiredLoginSetting{{envoyLoginProjects, reach}, {envoyLoginListeners, reach}}
	if t.Kubernetes != nil {
		required = append(required, requiredLoginSetting{envoyLoginPodIssuer, pods}, requiredLoginSetting{envoyLoginPodAudience, pods})
	}
	return required
}
'''),
('''	switch {
	case !isPublicKey(c.AuthCallout.Issuer, nkeys.PrefixByteAccount):
''','''	if c.DatabaseID != "" && !envoyLoginDatabaseID.MatchString(c.DatabaseID) {
		return InputErrorf("databaseId", "databaseId %q must be the id of the login's database as Cipher or envoy-login migrate writes it: a UUID in lower case, with its four hyphens", c.DatabaseID)
	}
	switch {
	case !isPublicKey(c.AuthCallout.Issuer, nkeys.PrefixByteAccount):
'''),
('		return checkLoginAudience("signInService.audience", c.SignInService.Audience)\n','		return c.checkOtherAudience("signInService.audience", c.SignInService.Audience)\n'),
('	if err := checkLoginAudience("cipher.audience", s.Audience); err != nil {','	if err := c.checkOtherAudience("cipher.audience", s.Audience); err != nil {'),
('	if err := checkLoginAudience("cipher.exchangeAudience", s.ExchangeAudience); err != nil {','	if err := c.checkOtherAudience("cipher.exchangeAudience", s.ExchangeAudience); err != nil {'),
('''func checkLoginAddress(input, address string) error {
''','''func (c EnvoyLoginConfig) checkOtherAudience(input, audience string) error {
	if err := checkLoginAudience(input, audience); err != nil {
		return err
	}
	if audience == c.HubTokens.audience() {
		return InputErrorf(input, "%s is natsAudience too: whoever gets such a token from the program could sign in to the hub with it", input)
	}
	return nil
}

func checkLoginAddress(input, address string) error {
'''),
('''put such an address in the Secret's entry %s", envoyLoginDatabaseEntry)
	}
	return nil
}
''','''put such an address in the Secret's entry %s", envoyLoginDatabaseEntry)
	}
	if natsurl.UserinfoPastHost(parsed) {
		return InputErrorf("databaseUrl", "databaseUrl has an @ behind its host (not echoed), as it does where a password holds a /, a ? or a #: put an address with a password in the Secret's entry %s, and write any other @ as %%40", envoyLoginDatabaseEntry)
	}
	return nil
}

func checkLoginSets(natsURLs, nativeURLs []string) error {
	server := func(address string) string {
		parsed, err := url.Parse(address)
		if err != nil {
			return address
		}
		port := cmp.Or(parsed.Port(), map[string]string{"ws": "80", "wss": "443"}[parsed.Scheme], "4222")
		return net.JoinHostPort(strings.ToLower(parsed.Hostname()), port)
	}
	var first []string
	for _, address := range natsurl.Named(natsURLs) {
		first = append(first, server(address))
	}
	for i, address := range natsurl.Named(nativeURLs) {
		if slices.Contains(first, server(address)) {
			return InputErrorf("nativeNatsUrls", "nativeNatsUrls[%d] is a server of natsUrls too, and a copy does not start with it: name each server in the list of its own set alone", i)
		}
	}
	return nil
}
'''),
])

CUT='connection-cut/-/*=system:serviceaccount:envoy:example-login'
edit('core/envoy_login_test.go',[
('	"github.com/sjawhar/envoy/infra/core"\n','	"github.com/sjawhar/envoy/infra/core"\n	"github.com/sjawhar/envoy/infra/internal/logintest"\n'),
('	loginAWSIssuer  = ','	loginPodIssuer  = "https://cluster.example.invalid"\n	loginCut        = "'+CUT+'"\n	loginAWSIssuer  = '),
('	return core.EnvoyLoginFiles{SeedDir: "/seeds", TokenDir: "/tokens", ProgramRecords: "/records/program-records.json"}\n',
'''	return core.EnvoyLoginFiles{
		SeedDir: "/seeds", ProgramRecords: "/records/program-records.json",
		TokenPath: func(token core.EnvoyLoginToken) string { return "/tokens/" + token.File + "/token" },
	}
'''),
('''func loginSettings(more map[string]string) map[string]string {
	settings := map[string]string{
		"BROKER_NATS_LEGION_PROJECTS":      "EXAMPLE",
		"BROKER_NATS_LISTENER_MACHINE_IDS": "example-listener",
	}
	maps.Copy(settings, more)
	return settings
}
''','''func loginSettingsOnAWS(more map[string]string) map[string]string {
	settings := map[string]string{
		"BROKER_NATS_LEGION_PROJECTS":      "EXAMPLE",
		"BROKER_NATS_LISTENER_MACHINE_IDS": "example-listener",
	}
	maps.Copy(settings, more)
	return settings
}

func loginSettings(more map[string]string) map[string]string {
	settings := loginSettingsOnAWS(map[string]string{
		"BROKER_K8S_OIDC_ISSUER": loginPodIssuer, "BROKER_K8S_OIDC_AUDIENCE": "example-login",
	})
	maps.Copy(settings, more)
	return settings
}

func loginSettingsWithout(name string) map[string]string {
	settings := loginSettings(nil)
	delete(settings, name)
	return settings
}
'''),
('		{name: "with Cipher on one set of servers", config: loginWithCipher()},\n','		{name: "with Cipher on one set of servers", config: loginWithCipher(), settings: loginSettings(nil)},\n'),
('			settings: map[string]string{"BROKER_NATS_SERVER_NAMES": "example-nats-0", "BROKER_NATIVE_NATS_SERVER_NAMES": "example-mailboxes-0"},\n',
'''			settings: loginSettings(map[string]string{
				"BROKER_NATS_SERVER_NAMES": "example-nats-0", "BROKER_NATIVE_NATS_SERVER_NAMES": "example-mailboxes-0", "BROKER_NATS_SERVICES": loginCut,
			}),
'''),
('		{name: "without Cipher", config: loginWithoutCipher()},\n','		{name: "without Cipher", config: loginWithoutCipher(), settings: loginSettings(nil)},\n'),
('with the database\'s id", config: known},\n','with the database\'s id", config: known, settings: loginSettings(nil)},\n'),
('		{name: "without Cipher on AWS", config: loginOnAWS()},\n','		{name: "without Cipher on AWS", config: loginOnAWS(), settings: loginSettingsOnAWS(nil)},\n'),
('			settings: map[string]string{"BROKER_AWS_OIDC_ISSUER": loginAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"},\n','			settings: loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": loginAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"}),\n'),
('			settings: map[string]string{"BROKER_K8S_OIDC_ISSUER": "https://cluster.example.invalid", "BROKER_NATS_K8S_AUDIENCE": "example-nats"},\n','			settings: loginSettings(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example-nats"}),\n'),
('NATS_SERVICE_TOKEN_FILE=/tokens/nats-token"','NATS_SERVICE_TOKEN_FILE=/tokens/nats-token/token"'),
('ENVOY_LOGIN_CIPHER_TOKEN_FILE=/tokens/cipher-token"','ENVOY_LOGIN_CIPHER_TOKEN_FILE=/tokens/cipher-token/token"'),
('ENVOY_LOGIN_EXCHANGE_TOKEN_FILE=/tokens/exchange-token"','ENVOY_LOGIN_EXCHANGE_TOKEN_FILE=/tokens/exchange-token/token"'),
('ENVOY_LOGIN_CIPHER_TOKEN_FILE=/tokens/sign-in-token"','ENVOY_LOGIN_CIPHER_TOKEN_FILE=/tokens/sign-in-token/token"'),
('	cluster := []string{"BROKER_NATS_K8S_AUDIENCE=example-nats", "BROKER_NATS_LOGIN_DATABASE_URL from database-url"}\n',
'''	pods := []string{"BROKER_K8S_OIDC_AUDIENCE=example-login", "BROKER_K8S_OIDC_ISSUER=" + loginPodIssuer, "BROKER_NATS_K8S_AUDIENCE=example-nats"}
	cluster := append([]string{"BROKER_NATS_LOGIN_DATABASE_URL from database-url"}, pods...)
'''),
('"BROKER_NATS_SERVER_NAMES=example-nats-0",\n','"BROKER_NATS_SERVER_NAMES=example-nats-0",\n			"BROKER_NATS_SERVICES=" + loginCut,\n'),
('		slices.Concat(aws, signIn, []string{withoutCut, "BROKER_K8S_OIDC_ISSUER=https://cluster.example.invalid", "BROKER_NATS_K8S_AUDIENCE=example-nats"}),\n','		slices.Concat(aws, signIn, pods, []string{withoutCut}),\n'),
('setup.native, loginSettings(setup.settings), loginFiles())\n','setup.native, setup.settings, loginFiles())\n'),
('func TestALoginSetupWritesAnAddressWithoutAPasswordAsASetting(','''func TestEachLoginSetupIsOneThatTheProgramReads(t *testing.T) {
	t.Parallel()
	for _, setup := range loginSetups() {
		t.Run(setup.name, func(t *testing.T) {
			w, err := setup.config.Workload()
			require.NoError(t, err)
			env, err := w.Env([]string{loginHubURL}, setup.native, setup.settings, loginFiles())
			require.NoError(t, err)
			values := map[string]string{}
			for _, setting := range env {
				values[setting.Name] = setting.Value
				if setting.SecretEntry != "" {
					values[setting.Name] = loginAWSAddress
				}
			}
			require.NoError(t, logintest.Refusal(t, values))
		})
	}
}

func TestALoginSetupSaysThatItEndsNoConnection(t *testing.T) {
	t.Parallel()
	w, err := loginWithCipher().Workload()
	require.NoError(t, err)
	require.Contains(t, w.CutWarning([]string{"BROKER_NATS_SERVICES"}), "settings.BROKER_NATS_SERVER_NAMES is not given, so this login ends no connection at the hub.")
	require.Empty(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES"}))
}

func TestALoginSetupWritesAnAddressWithoutAPasswordAsASetting('''),
('		{"no issuer", func(c *C) { c.AuthCallout.Issuer = "" }','''		{"a password with a slash", func(c *C) { c.DatabaseURL = "postgres://example:/secret@example.invalid/example" }, "databaseUrl", "databaseUrl has an @ behind its host (not echoed)"},
		{"a password with a question mark", func(c *C) { c.DatabaseURL = "postgres://example:12?secret@example.invalid/example" }, "databaseUrl", "databaseUrl has an @ behind its host (not echoed)"},
		{"a password with a hash", func(c *C) { c.DatabaseURL = "postgres://example:#secret@example.invalid/example" }, "databaseUrl", "databaseUrl has an @ behind its host (not echoed)"},
		{"a database's id of another form", func(c *C) { c.DatabaseID = strings.ToUpper(loginDatabaseID) }, "databaseId", "must be the id of the login's database"},
		{"a name as the database's id", func(c *C) { *c = loginWithoutCipher(); c.DatabaseID = "example" }, "databaseId", `databaseId "example" must be the id of the login's database`},
		{"no issuer", func(c *C) { c.AuthCallout.Issuer = "" }'''),
('		{"Cipher without an account", ','''		{"the hub's audience for a question to Cipher", func(c *C) { c.Cipher.Audience = "example-nats" }, "cipher.audience", "cipher.audience is natsAudience too"},
		{"the hub's audience for the trade", func(c *C) { c.Cipher.ExchangeAudience = "example-nats" }, "cipher.exchangeAudience", "cipher.exchangeAudience is natsAudience too"},
		{"the hub's audience for the sign-in service", func(c *C) { *c = loginWithoutCipher(); c.SignInService.Audience = "example-nats" }, "signInService.audience", "signInService.audience is natsAudience too"},
		{"Cipher without an account", '''),
('		{"an empty list of projects", ','''		{"no issuer of the cluster", loginSettingsWithout("BROKER_K8S_OIDC_ISSUER"), "settings.BROKER_K8S_OIDC_ISSUER is required"},
		{"no audience of the program's routes", loginSettingsWithout("BROKER_K8S_OIDC_AUDIENCE"), "settings.BROKER_K8S_OIDC_AUDIENCE is required"},
		{"an empty issuer of the cluster", loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": " "}), "settings.BROKER_K8S_OIDC_ISSUER is required"},
		{"the hub's audience for the program's routes", loginSettings(map[string]string{"BROKER_K8S_OIDC_AUDIENCE": "example-login example-nats"}), "settings.BROKER_K8S_OIDC_AUDIENCE lists natsAudience"},
		{"the names of the servers without the right to end a connection", loginSettings(map[string]string{"BROKER_NATS_SERVER_NAMES": "example-nats-0"}), "settings.BROKER_NATS_SERVER_NAMES needs an entry connection-cut/-/*="},
		{"the right to end a connection without the names of the servers", loginSettings(map[string]string{"BROKER_NATS_SERVICES": loginCut}), `settings.BROKER_NATS_SERVER_NAMES is required with the entry "connection-cut/-/*=`},
		{"whom the broker holds", loginSettings(map[string]string{"BROKER_NATS_HOLD_READ": "true"}), "settings.BROKER_NATS_HOLD_READ is true"},
		{"an empty list of projects", '''),
('''	requireInputError(t, err, "natsUrls", "natsUrls needs at least one URL")
''','''	requireInputError(t, err, "natsUrls", "natsUrls needs at least one URL")
	for _, same := range []string{loginHubURL, "EXAMPLE-nats.envoy.svc.cluster.local", "tls://example-nats.envoy.svc.cluster.local"} {
		_, err = w.Env([]string{loginHubURL}, []string{loginNativeURL, same}, loginSettings(nil), loginFiles())
		requireInputError(t, err, "nativeNatsUrls", "nativeNatsUrls[1] is a server of natsUrls too")
	}
'''),
])
edit('core/BUILD.bazel',[('        "//packages/envoy/infra/aws/rendering",\n        "//packages/envoy/internal/bus",\n','        "//packages/envoy/infra/aws/rendering",\n        "//packages/envoy/infra/internal/logintest",\n        "//packages/envoy/internal/bus",\n')])
edit('gcp/BUILD.bazel',[('        "//packages/envoy/infra/internal/kubeclient",\n        "//packages/envoy/infra/internal/natschart",\n','        "//packages/envoy/infra/internal/kubeclient",\n        "//packages/envoy/infra/internal/logintest",\n        "//packages/envoy/infra/internal/natschart",\n')])
d=R+'internal/logintest'; os.makedirs(d,exist_ok=True)
open(d+'/BUILD.bazel','w').write('''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "logintest",
    srcs = ["logintest.go"],
    importpath = "github.com/sjawhar/envoy/infra/internal/logintest",
    visibility = ["//packages/envoy/infra:__subpackages__"],
    deps = [
        "//packages/envoy/internal/cipher/config",
        "@com_github_nats_io_nkeys//:nkeys",
    ],
)
''')
open(d+'/logintest.go','w').write('''// Package logintest gives the settings of a login to the code that reads them in the program, so that a test
// finds a setup with which the program does not start.
package logintest

import (
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
)

// Refusal is what that code says of env, the settings of one copy, and nil where it takes them. It reads them as
// the broker does, which shares all of them but those that start with ENVOY_LOGIN_, and it adds what only the
// broker needs. Files with new seeds take the place of the three that env names.
func Refusal(t testing.TB, env map[string]string) error {
	t.Helper()
	dir, settings := t.TempDir(), maps.Clone(env)
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for setting, create := range map[string]func() (nkeys.KeyPair, error){
		"BROKER_NATS_SEED_FILE":        nkeys.CreateUser,
		"BROKER_NATS_ISSUER_SEED_FILE": nkeys.CreateAccount,
		"BROKER_NATS_XKEY_SEED_FILE":   nkeys.CreateCurveKeys,
	} {
		if settings[setting] == "" {
			continue
		}
		pair, err := create()
		if err != nil {
			t.Fatal(err)
		}
		seed, err := pair.Seed()
		if err != nil {
			t.Fatal(err)
		}
		settings[setting] = write(setting, seed)
	}
	maps.Copy(settings, map[string]string{
		"BROKER_DATABASE_URL":              "postgres://example@db.example.invalid/example",
		"BROKER_PUBLIC_URL":                "https://cipher.example.invalid",
		"BROKER_SECRETS_PREFIX":            "example/agent-secrets/",
		"BROKER_SECRETS_KMS_KEY_ARN":       "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
		"BROKER_SIGNIN_ISSUER":             "https://accounts.example.invalid",
		"BROKER_SIGNIN_CLIENT_ID":          "example-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": write("client-secret", []byte("example")),
		"BROKER_SIGNIN_DOMAIN":             "example.com",
	})
	_, err := config.Load(func(name string) string { return settings[name] })
	return err
}
''')
for g,cut in (('envoy-login-objects',True),('envoy-login-objects-without-cipher',False)):
    p=R+'gcp/testdata/%s.golden'%g; s=open(p).read(); i=' '*16
    def item(n,v): return i+'{\n'+i+'  "name": "%s",\n'%n+i+'  "value": "%s"\n'%v+i+'}'
    a=item('BROKER_NATS_LEGION_PROJECTS','EXAMPLE'); assert s.count(a)==1
    s=s.replace(a,item('BROKER_K8S_OIDC_AUDIENCE','example-login')+',\n'+item('BROKER_K8S_OIDC_ISSUER','https://cluster.example.invalid')+',\n'+a)
    if cut:
        a=item('BROKER_NATS_SERVER_NAMES','example-nats-0'); assert s.count(a)==1
        s=s.replace(a,a+',\n'+item('BROKER_NATS_SERVICES',CUT))
    open(p,'w').write(s)
