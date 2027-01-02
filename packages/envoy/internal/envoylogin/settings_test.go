package envoylogin

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/envoylogin/settingnames"
)

func exampleSettings(t *testing.T) map[string]string {
	t.Helper()
	user, issuer, xkey := newSeedFile(t, nkeys.PrefixByteUser), newSeedFile(t, nkeys.PrefixByteAccount), newSeedFile(t, nkeys.PrefixByteCurve)
	return map[string]string{
		"ENVOY_LOGIN_MODE":                 "judge",
		"ENVOY_LOGIN_CIPHER_URL":           "http://broker.example.svc:13380",
		"ENVOY_LOGIN_CIPHER_TOKEN_FILE":    "/var/run/secrets/broker/token",
		"ENVOY_LOGIN_DATABASE_ID":          exampleDatabase,
		"ENVOY_LOGIN_HUB_KEYS":             "user=" + user.public + ",issuer=" + issuer.public + ",xkey=" + xkey.public,
		"BROKER_NATS_URLS":                 "nats://hub.example:4222",
		"BROKER_NATS_SEED_FILE":            user.path,
		"BROKER_NATS_ISSUER_SEED_FILE":     issuer.path,
		"BROKER_NATS_XKEY_SEED_FILE":       xkey.path,
		"BROKER_NATS_LOGIN_DATABASE_URL":   "postgres://login@database.example/login",
		"BROKER_NATS_LEGION_PROJECTS":      "EXAMPLE",
		"BROKER_NATS_LISTENER_MACHINE_IDS": "example-stack",
	}
}

func from(settings map[string]string) func(string) string {
	return func(name string) string { return settings[name] }
}

func TestLoadReadsTheProgramsSettings(t *testing.T) {
	t.Parallel()
	given := exampleSettings(t)
	settings, err := Load(from(given))
	require.NoError(t, err)
	require.Equal(t, given["ENVOY_LOGIN_CIPHER_URL"], settings.CipherURL)
	require.Equal(t, given["ENVOY_LOGIN_CIPHER_TOKEN_FILE"], settings.CipherTokenFile)
	require.Equal(t, exampleDatabase, settings.DatabaseID)
	require.Equal(t, given["ENVOY_LOGIN_HUB_KEYS"], "user="+settings.HubKeys.User+",issuer="+settings.HubKeys.Issuer+",xkey="+settings.HubKeys.XKey)
	require.Equal(t, "127.0.0.1:13392", settings.MetricsListenAddr)
	require.Equal(t, []string{given["BROKER_NATS_URLS"]}, settings.Login.NATS.URLs)
	require.Equal(t, given["BROKER_NATS_LOGIN_DATABASE_URL"], settings.Login.NATS.LoginDatabaseURL)
}

// retiredSetting is one that the broker reads only to log that it does nothing any more.
const retiredSetting = "BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS"

// The guide's tables are what whoever deploys the program takes its settings from.
func TestTheGuideListsEachSettingOfTheProgram(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(os.Getenv("ENVOY_LOGIN_GUIDE"))))
	require.NoError(t, err)
	_, chapter, found := strings.Cut(string(guide), "\n### The settings that it shares with the broker\n")
	require.True(t, found, "the guide has lost the tables of the program's settings")
	tables, rest, found := strings.Cut(chapter, "\n**Not for the program:**")
	require.True(t, found, "the guide has lost the list of the settings that are not for the program")
	notForIt, _, _ := strings.Cut(rest, "\n\n")
	setting := regexp.MustCompile("`([A-Z][A-Z0-9_]+)`")
	named := func(text string) map[string]bool {
		names := map[string]bool{}
		for _, match := range setting.FindAllStringSubmatch(text, -1) {
			names[match[1]] = true
		}
		return names
	}
	listed := map[string]bool{}
	for line := range strings.Lines(tables) {
		if row := strings.Split(line, " | "); len(row) > 1 {
			maps.Copy(listed, named(row[0]))
		}
	}
	others := named(notForIt)

	asked, brokers := map[string]bool{}, map[string]bool{}
	for name, given := range exampleEnvironments(t) {
		whole, err := Load(recording(given, asked))
		require.NoError(t, err, name)
		_, err = config.Load(recording(given, brokers))
		require.NoError(t, err, "the broker with %s", name)
		onlyListed, err := Load(func(setting string) string {
			if !listed[setting] {
				return ""
			}
			return given[setting]
		})
		require.NoError(t, err, name)
		require.Equal(t, whole, onlyListed, "the settings that Load makes of the guide's names alone, with %s", name)
	}
	require.Empty(t, without(asked, listed), "the program reads these settings, and the guide's tables do not list them")
	require.Empty(t, without(listed, asked), "the guide's tables list these settings, and the program reads none of them")
	require.Empty(t, without(asked, settingNames()), "the program reads these settings, and settingnames does not list them")
	for name := range brokers {
		if name == retiredSetting || !strings.HasPrefix(name, "BROKER_NATS_") && !strings.HasPrefix(name, "BROKER_NATIVE_NATS_") && !strings.HasPrefix(name, "BROKER_EXCHANGE_") {
			delete(brokers, name)
		}
	}
	require.Empty(t, without(brokers, asked, others), "the broker reads these settings of the login and the program does not: say in the guide which list each belongs to")
	require.Empty(t, without(others, brokers), "the guide says that these are not for the program, and the broker does not read them either")
}

func settingNames() map[string]bool {
	names := map[string]bool{}
	for _, name := range settingnames.All() {
		names[name] = true
	}
	return names
}

func recording(given map[string]string, asked map[string]bool) func(string) string {
	return func(setting string) string {
		asked[setting] = true
		return given[setting]
	}
}

func without(names map[string]bool, lists ...map[string]bool) []string {
	var left []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !slices.ContainsFunc(lists, func(list map[string]bool) bool { return list[name] }) {
			left = append(left, name)
		}
	}
	return left
}

// exampleEnvironments together have the code read each setting that it reads at all.
func exampleEnvironments(t *testing.T) map[string]map[string]string {
	t.Helper()
	secret := filepath.Join(t.TempDir(), "client-secret")
	require.NoError(t, os.WriteFile(secret, []byte("example"), 0o600))
	today := exampleSettings(t)
	maps.Copy(today, map[string]string{
		"BROKER_K8S_OIDC_ISSUER":   "https://issuer.example",
		"BROKER_K8S_OIDC_AUDIENCE": "broker",
		"BROKER_NATS_K8S_AUDIENCE": "envoy-nats",

		"BROKER_DATABASE_URL":              "postgres://broker@database.example/broker",
		"BROKER_PUBLIC_URL":                "https://broker.example",
		"BROKER_SECRETS_PREFIX":            "example/agent-secrets/",
		"BROKER_SECRETS_KMS_KEY_ARN":       "arn:aws:kms:us-east-1:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab",
		"BROKER_SIGNIN_ISSUER":             "https://accounts.example.com",
		"BROKER_SIGNIN_CLIENT_ID":          "broker-client",
		"BROKER_SIGNIN_CLIENT_SECRET_FILE": secret,
		"BROKER_SIGNIN_DOMAIN":             "example.com",
	})
	with := func(changes map[string]string) map[string]string {
		environment := maps.Clone(today)
		maps.Copy(environment, changes)
		return environment
	}
	const daemon, machine = "system:serviceaccount:example-ns:example-daemon", "daemon@example-project.iam.gserviceaccount.com"
	native := map[string]string{"BROKER_NATIVE_NATS_URLS": "nats://new-hub.example:4222", "BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NATIVE_INSTALL": "envoy 1.2 or later"}
	return map[string]map[string]string{
		"today's servers alone": today,
		"both sets of servers":  with(native),
		"the cut": with(map[string]string{
			"BROKER_NATS_SERVICES":     "connection-cut/-/*=system:serviceaccount:example-ns:example-broker",
			"BROKER_NATS_SERVER_NAMES": "hub-0", "NATS_SERVICE_TOKEN_FILE": "/var/run/secrets/tokens/nats",
		}),
		"a restore": with(map[string]string{"BROKER_NATS_SESSION_PROFILES": "restore"}),
		"a daemon among the pods with a person": with(map[string]string{
			"BROKER_NATS_SERVICES":     "daemon/-/-=" + daemon,
			"BROKER_EXCHANGE_ACCOUNTS": daemon + "=EXAMPLE=person@example.com", "BROKER_EXCHANGE_K8S_AUDIENCE": "exchange",
		}),
		"a daemon among the pods without one": with(map[string]string{
			"BROKER_NATS_SERVICES":         "daemon/-/-=" + daemon,
			"BROKER_EXCHANGE_JOB_ACCOUNTS": daemon + "=EXAMPLE", "BROKER_EXCHANGE_K8S_AUDIENCE": "exchange",
		}),
		"a daemon among the machines with a person": with(map[string]string{
			"BROKER_NATS_SERVICES":        "daemon/-/-=google:" + machine,
			"BROKER_NATS_GOOGLE_AUDIENCE": "envoy-nats-google", "BROKER_GOOGLE_OIDC_AUDIENCE": "https://broker.example/machines",
			"BROKER_VM_SERVICES": "example-daemon=" + machine, "BROKER_VM_EXCHANGE_ACCOUNTS": machine + "=EXAMPLE=person@example.com",
		}),
		"a daemon among the machines without one": with(map[string]string{
			"BROKER_NATS_SERVICES":        "daemon/-/-=google:" + machine,
			"BROKER_NATS_GOOGLE_AUDIENCE": "envoy-nats-google", "BROKER_GOOGLE_OIDC_AUDIENCE": "https://broker.example/machines",
			"BROKER_VM_SERVICES": "example-daemon=" + machine, "BROKER_VM_EXCHANGE_JOB_ACCOUNTS": machine + "=EXAMPLE",
		}),
	}
}

func TestEachRefusalOfASettingNamesIt(t *testing.T) {
	t.Parallel()
	const mode, keys = "ENVOY_LOGIN_MODE", "ENVOY_LOGIN_HUB_KEYS"
	good := exampleSettings(t)
	for name, row := range map[string]struct{ setting, value string }{
		"no mode":                                 {mode, ""},
		"a public address without a scheme":       {"ENVOY_LOGIN_CIPHER_PUBLIC_URL", "broker.example"},
		"a word on the cut that is none":          {"ENVOY_LOGIN_WITHOUT_CUT", "no"},
		"an unknown mode":                         {mode, "watch"},
		"no address of the broker":                {"ENVOY_LOGIN_CIPHER_URL", ""},
		"an address without a scheme":             {"ENVOY_LOGIN_CIPHER_URL", "broker.example"},
		"no token for the broker":                 {"ENVOY_LOGIN_CIPHER_TOKEN_FILE", ""},
		"no id of the database":                   {"ENVOY_LOGIN_DATABASE_ID", ""},
		"an id of another form":                   {"ENVOY_LOGIN_DATABASE_ID", "login"},
		"no keys of the hub":                      {keys, ""},
		"two keys of the hub":                     {keys, "user=" + newSeedFile(t, nkeys.PrefixByteUser).public + ",issuer=" + newSeedFile(t, nkeys.PrefixByteAccount).public},
		"a key of another kind":                   {keys, "user=" + newSeedFile(t, nkeys.PrefixByteAccount).public + ",issuer=" + newSeedFile(t, nkeys.PrefixByteAccount).public + ",xkey=" + newSeedFile(t, nkeys.PrefixByteCurve).public},
		"an address for the metrics with no port": {"ENVOY_LOGIN_METRICS_LISTEN_ADDR", "127.0.0.1"},
		"no hub":                             {"BROKER_NATS_URLS", ""},
		"no database":                        {"BROKER_NATS_LOGIN_DATABASE_URL", ""},
		"the hold of writers":                {"BROKER_NATS_HOLD_READ", "true"},
		"mail paths that do not go together": {"BROKER_NATS_NEW_SESSION_PATH", "native"},
	} {
		given := maps.Clone(good)
		given[row.setting] = row.value
		_, err := Load(from(given))
		require.ErrorContains(t, err, row.setting, name)
	}
}

func TestNoCopyAnswersWithoutAWordOnTheCut(t *testing.T) {
	t.Parallel()
	const names, word = "BROKER_NATS_SERVER_NAMES", "ENVOY_LOGIN_WITHOUT_CUT"
	cut := map[string]string{
		"BROKER_K8S_OIDC_ISSUER": "https://issuer.example", "BROKER_K8S_OIDC_AUDIENCE": "broker", "BROKER_NATS_K8S_AUDIENCE": "envoy-nats",
		"BROKER_NATS_SERVICES": "connection-cut/-/*=system:serviceaccount:example-ns:example-broker",
		names:                  "hub-0", "NATS_SERVICE_TOKEN_FILE": "/var/run/secrets/tokens/nats",
	}
	answers := map[string]string{
		"ENVOY_LOGIN_MODE": "answer", "ENVOY_LOGIN_CIPHER_PUBLIC_URL": "https://broker.example", "ENVOY_LOGIN_EXCHANGE_TOKEN_FILE": "/var/run/secrets/exchange/token",
	}
	without := map[string]string{word: "true"}
	for name, row := range map[string]struct {
		given   []map[string]string
		refused []string
	}{
		"the names of the servers":          {given: []map[string]string{answers, cut}},
		"the word that there is no cut":     {given: []map[string]string{answers, without}},
		"both":                              {given: []map[string]string{answers, cut, without}, refused: []string{names, word, "both"}},
		"neither":                           {given: []map[string]string{answers}, refused: []string{names, word, "neither"}},
		"the word that there is one":        {given: []map[string]string{answers, {word: "false"}}, refused: []string{names, word, "neither"}},
		"a judge with neither":              {},
		"a judge with both":                 {given: []map[string]string{cut, without}},
		"no public address of the broker":   {given: []map[string]string{answers, cut, {"ENVOY_LOGIN_CIPHER_PUBLIC_URL": ""}}, refused: []string{"ENVOY_LOGIN_CIPHER_PUBLIC_URL"}},
		"no token to trade for a session's": {given: []map[string]string{answers, cut, {"ENVOY_LOGIN_EXCHANGE_TOKEN_FILE": ""}}, refused: []string{"ENVOY_LOGIN_EXCHANGE_TOKEN_FILE"}},
	} {
		given := exampleSettings(t)
		for _, more := range row.given {
			maps.Copy(given, more)
		}
		settings, err := Load(from(given))
		if row.refused == nil {
			require.NoError(t, err, name)
			require.Equal(t, given["ENVOY_LOGIN_MODE"] == "answer", settings.Answers, name)
			continue
		}
		for _, says := range row.refused {
			require.ErrorContains(t, err, says, name)
		}
	}
}
