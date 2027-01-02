package envoylogin

import (
	"maps"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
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

func TestEachRefusalOfASettingNamesIt(t *testing.T) {
	t.Parallel()
	const mode, keys = "ENVOY_LOGIN_MODE", "ENVOY_LOGIN_HUB_KEYS"
	good := exampleSettings(t)
	for name, row := range map[string]struct{ setting, value string }{
		"no mode":                                 {mode, ""},
		"the mode of a later release":             {mode, "answer"},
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
