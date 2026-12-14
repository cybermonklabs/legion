package receiver_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	// PORT is the listener's own port (internal/config), not a platform input.
	for _, name := range []string{"ENVOY_NOT_OWNED", "DISPATCH_UNKNOWN", "GITHUB_TOKEN", "GH_TOKEN", "NATS_OTHER_CREDENTIAL", "LEGION_PRIVATE_NAME_RULES_FILE", "DATABASE_URL", "OMP_SESSION_ID", "AGENT_SECRETS_URL", "MERGE_WINDOW_LISTEN", "PORT"} {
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

// The NATS dial reads its credential through Values.Lookup, and no other setting: neither webhook
// secret, set directly or through its file, reaches the NATS client.
func TestTheNATSDialSeesOnlyItsCredentialRows(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "slack-secret")
	require.NoError(t, os.WriteFile(file, []byte("slack-file\n"), 0o600))
	values, err := receiver.ReadSettings(append(validEnvironment(), "ENVOY_SLACK_SIGNING_SECRET_FILE="+file, "NATS_SERVICE_GOOGLE_AUDIENCE=receiver-audience"))
	require.NoError(t, err)
	audience, ok := values.Lookup("NATS_SERVICE_GOOGLE_AUDIENCE")
	require.True(t, ok)
	require.Equal(t, "receiver-audience", audience)
	for _, row := range receiver.Settings() {
		if strings.HasPrefix(row.Name, "NATS_") && row.Name != "NATS_URLS" {
			continue
		}
		value, ok := values.Lookup(row.Name)
		require.False(t, ok, "the dial reads %s as %q", row.Name, value)
	}
}
