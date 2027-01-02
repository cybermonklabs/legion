package receiver_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver"
	"github.com/stretchr/testify/require"
)

func validEnvironment() []string {
	return []string{
		"ENVOY_GITHUB_WEBHOOK_SECRET=github-test",
		"ENVOY_SLACK_SIGNING_SECRET=slack-test",
		"ENVOY_INTAKE_QUEUE_CI=pubsub://example/ci",
		"ENVOY_INTAKE_QUEUE_OTHER=pubsub://example/other",
	}
}

func TestReceiverRequiresTheTwoQueueAddresses(t *testing.T) {
	t.Parallel()
	env := []string{
		"ENVOY_GITHUB_WEBHOOK_SECRET=github-test",
		"ENVOY_SLACK_SIGNING_SECRET=slack-test",
		"ENVOY_INTAKE_QUEUE_CI=pubsub://example/ci",
		"ENVOY_INTAKE_QUEUE_OTHER=https://sqs.us-east-1.amazonaws.com/123456789012/other",
	}
	_, err := receiver.ReadSettings(env)
	require.NoError(t, err)
	for i, name := range []string{"ENVOY_INTAKE_QUEUE_CI", "ENVOY_INTAKE_QUEUE_OTHER"} {
		missing := append(append([]string{}, env[:i+2]...), env[i+3:]...)
		_, err := receiver.ReadSettings(missing)
		require.ErrorContains(t, err, name)
	}
}

func TestReceiverRejectsMalformedSettings(t *testing.T) {
	t.Parallel()
	malformed := map[string][]string{
		"ENVOY_GITHUB_WEBHOOK_SECRET": {"", " \n"}, "ENVOY_GITHUB_WEBHOOK_SECRET_FILE": {"", "/a-file-that-does-not-exist"},
		"ENVOY_SLACK_SIGNING_SECRET": {"", " \n"}, "ENVOY_SLACK_SIGNING_SECRET_FILE": {"", "/a-file-that-does-not-exist"},
		"ENVOY_INTAKE_QUEUE_CI":       {"", "pubsub:///missing-project", "pubsub://example/", "nats://127.0.0.1:4222"},
		"ENVOY_INTAKE_QUEUE_OTHER":    {"", "http://example.com/queue", "https://user:password@sqs.us-east-1.amazonaws.com/123456789012/other"},
		"ENVOY_INTAKE_LISTEN":         {"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:no", "127.0.0.1", ""},
		"ENVOY_INTAKE_METRICS_LISTEN": {"127.0.0.1:0", "127.0.0.1:65536", "127.0.0.1:no", "127.0.0.1", ""},
		"ENVOY_INTAKE_BODY_BUDGET":    {"", "not-a-number", "0", "-1", "+100", " 100", "1.5", "9223372036854775808"},
	}
	for name, values := range malformed {
		for _, value := range values {
			t.Run(name+"/"+value, func(t *testing.T) {
				_, err := receiver.ReadSettings(append(validEnvironment(), name+"="+value))
				require.ErrorContains(t, err, name)
			})
		}
	}
	values, err := receiver.ReadSettings(validEnvironment())
	require.NoError(t, err)
	require.Equal(t, int64(64<<20), values.BodyBudget)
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
	for _, name := range []string{"ENVOY_NOT_OWNED", "DISPATCH_UNKNOWN", "GITHUB_TOKEN", "GH_TOKEN", "NATS_URLS", "NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE", "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE", "LEGION_PRIVATE_NAME_RULES_FILE", "DATABASE_URL", "OMP_SESSION_ID", "AGENT_SECRETS_URL", "MERGE_WINDOW_LISTEN"} {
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

func TestFargatePlatformVariablesAreNotReceiverSettings(t *testing.T) {
	t.Parallel()
	env := append(validEnvironment(),
		"AWS_EXECUTION_ENV=AWS_ECS_FARGATE", "AWS_DEFAULT_REGION=us-east-1", "AWS_REGION=us-east-1",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/v2/credentials/test",
		"ECS_AGENT_URI=http://127.0.0.1/agent",
		"ECS_CONTAINER_METADATA_URI=http://127.0.0.1/v3",
		"ECS_CONTAINER_METADATA_URI_V4=http://127.0.0.1/v4",
	)
	_, err := receiver.ReadSettings(env)
	require.NoError(t, err)
}
