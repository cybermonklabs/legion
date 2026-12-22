package receiver_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/stretchr/testify/require"
)

func validEnvironment() []string {
	return []string{"ENVOY_GITHUB_WEBHOOK_SECRET=github-test", "ENVOY_SLACK_SIGNING_SECRET=slack-test", "NATS_URLS=nats://127.0.0.1:4222"}
}

func TestEachReceiverSettingIsARowOfItsTable(t *testing.T) {
	t.Parallel()
	rows := receiver.Settings()
	require.Len(t, rows, 12)
	malformed := map[string][]string{
		"ENVOY_GITHUB_WEBHOOK_SECRET": {"", " \n"}, "ENVOY_GITHUB_WEBHOOK_SECRET_FILE": {"", "/a-file-that-does-not-exist"},
		"ENVOY_SLACK_SIGNING_SECRET": {"", " \n"}, "ENVOY_SLACK_SIGNING_SECRET_FILE": {"", "/a-file-that-does-not-exist"},
		"NATS_URLS":      {"", ",,", " , ", "nats://%", "nats://127.0.0.1:65536"},
		"NATS_NKEY_SEED": {"", "not-a-user-seed"}, "NATS_NKEY_SEED_FILE": {"", "/a-file-that-does-not-exist"},
		"NATS_SERVICE_TOKEN_FILE": {"", "/a-file-that-does-not-exist"}, "NATS_SERVICE_GOOGLE_AUDIENCE": {"", " \n"},
		"ENVOY_INTAKE_LISTEN":         {"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:no", "127.0.0.1", ""},
		"ENVOY_INTAKE_METRICS_LISTEN": {"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:no", "127.0.0.1", ""},
		"ENVOY_INTAKE_BODY_BUDGET":    {"", "not-a-number", "0", "-1", "+100", " 100", "1.5", "9223372036854775808"},
	}
	for _, row := range rows {
		require.NotEmpty(t, row.Name)
		require.NotEmpty(t, row.Type)
		require.NotEmpty(t, row.RuleText)
		require.NotEmpty(t, row.Default)
		values, ok := malformed[row.Name]
		require.True(t, ok, "missing malformed row for %s", row.Name)
		for _, value := range values {
			t.Run(row.Name+"/"+value, func(t *testing.T) {
				_, err := receiver.ReadSettings(append(validEnvironment(), row.Name+"="+value))
				require.ErrorContains(t, err, row.Name)
			})
		}
	}
	values, err := receiver.ReadSettings(validEnvironment())
	require.NoError(t, err)
	require.Equal(t, int64(64<<20), values.BodyBudget)
	require.NotEmpty(t, values.Listen)
	require.NotEmpty(t, values.MetricsListen)
}

func TestReceiverSecretFilesAreAuthoritative(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "github-secret")
	require.NoError(t, os.WriteFile(file, []byte("file-secret\n"), 0600))
	values, err := receiver.ReadSettings(append(validEnvironment(), "ENVOY_GITHUB_WEBHOOK_SECRET_FILE="+file))
	require.NoError(t, err)
	require.Equal(t, "file-secret", values.GitHubSecret)
	_, err = receiver.ReadSettings(append(validEnvironment(), "ENVOY_GITHUB_WEBHOOK_SECRET_FILE="))
	require.ErrorContains(t, err, "ENVOY_GITHUB_WEBHOOK_SECRET_FILE")
	for _, name := range []string{"ENVOY_NOT_OWNED", "DISPATCH_UNKNOWN", "GITHUB_TOKEN", "GH_TOKEN", "NATS_OTHER_CREDENTIAL", "LEGION_PRIVATE_NAME_RULES_FILE", "DATABASE_URL", "OMP_SESSION_ID", "AGENT_SECRETS_URL", "MERGE_WINDOW_LISTEN"} {
		require.True(t, receiver.RefusesSetting(name), name)
		_, err := receiver.ReadSettings(append(validEnvironment(), name+"=sensitive-value"))
		require.ErrorContains(t, err, name)
		require.NotContains(t, err.Error(), "sensitive-value")
	}
	for _, row := range receiver.Settings() {
		require.False(t, receiver.RefusesSetting(row.Name))
	}
	_, err = receiver.ReadSettings(append(validEnvironment(), "HOME=/home/test", "PATH=/bin", "TMPDIR=/scratch", "GOMAXPROCS=2"))
	require.NoError(t, err)
}

func TestCloudRunPortOnlySelectsThePublicListener(t *testing.T) {
	t.Parallel()
	env := append(validEnvironment(), "PORT=8000", "K_SERVICE=receiver", "K_CONFIGURATION=config", "K_REVISION=revision")
	values, err := receiver.ReadSettings(env)
	require.NoError(t, err)
	require.Equal(t, ":8000", values.Listen)
	require.Equal(t, ":9090", values.MetricsListen)
	for _, name := range []string{"PORT", "K_SERVICE", "K_CONFIGURATION", "K_REVISION"} {
		_, ok := values.Lookup(name)
		require.False(t, ok, "NATS credential lookup exposed %s", name)
	}
	values, err = receiver.ReadSettings(append(env, "ENVOY_INTAKE_LISTEN=127.0.0.1:8000"))
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1:8000", values.Listen)
	_, err = receiver.ReadSettings(append(env, "ENVOY_INTAKE_LISTEN=:8080"))
	require.ErrorContains(t, err, "PORT")
	for _, invalid := range []string{"", "0", "65536", "not-a-port"} {
		_, err := receiver.ReadSettings(append(validEnvironment(), "PORT="+invalid))
		require.ErrorContains(t, err, "PORT")
	}
}

// Values.Lookup, the environment main hands the NATS dial, gives each credential row and no other
// setting: each credential row, set alone, reads back as given, and no other row does, neither
// webhook secret included. cmd/intake-receiver reads what the running program's dial sends.
func TestValuesLookupGivesOnlyItsCredentialRows(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "slack-secret")
	require.NoError(t, os.WriteFile(secretFile, []byte("slack-file\n"), 0o600))
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	seed, err := user.Seed()
	require.NoError(t, err)
	seedFile := filepath.Join(dir, "seed")
	require.NoError(t, os.WriteFile(seedFile, seed, 0o600))
	tokenFile := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("service-token\n"), 0o600))
	for name, value := range map[string]string{
		"NATS_NKEY_SEED":               string(seed),
		"NATS_NKEY_SEED_FILE":          seedFile,
		"NATS_SERVICE_TOKEN_FILE":      tokenFile,
		"NATS_SERVICE_GOOGLE_AUDIENCE": "receiver-audience",
	} {
		t.Run(name, func(t *testing.T) {
			values, err := receiver.ReadSettings(append(validEnvironment(), "ENVOY_SLACK_SIGNING_SECRET_FILE="+secretFile, name+"="+value))
			require.NoError(t, err)
			for _, row := range receiver.Settings() {
				got, ok := values.Lookup(row.Name)
				if row.Name == name {
					require.True(t, ok, "the dial does not read %s", name)
					require.Equal(t, value, got)
				} else {
					require.False(t, ok, "the dial reads %s as %q", row.Name, got)
				}
			}
		})
	}
}
