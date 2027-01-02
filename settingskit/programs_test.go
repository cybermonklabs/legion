package envoylogin

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	exampleProjects = "example-project other-example"
	exampleAgents   = "system:serviceaccount:example-agents:agent-session\n google:agent-vm@example-project.iam.gserviceaccount.com"
)

func programSettings(projects, accounts string) func(string) string {
	return func(name string) string {
		return map[string]string{programProjectsSetting: projects, agentAccountsSetting: accounts}[name]
	}
}

func TestProgramsMaySignInWithBothSettings(t *testing.T) {
	t.Parallel()
	programs, err := loadPrograms(programSettings(exampleProjects, exampleAgents), true)
	require.NoError(t, err)
	require.Equal(t, &natscallout.Programs{
		GoogleProjects: []string{"example-project", "other-example"},
		AgentAccounts: []identity.Account{
			{Kind: kubernetes.Kind, Address: "system:serviceaccount:example-agents:agent-session"},
			{Kind: google.Kind, Address: "agent-vm@example-project.iam.gserviceaccount.com"},
		},
	}, programs)

	for _, cuts := range []bool{true, false} {
		programs, err = loadPrograms(programSettings("", " "), cuts)
		require.NoError(t, err)
		require.Nil(t, programs, "programs sign in with neither setting")
	}
}

func keyPair(t *testing.T, create func() (nkeys.KeyPair, error)) (public, seedFile string) {
	t.Helper()
	pair, err := create()
	require.NoError(t, err)
	public, err = pair.PublicKey()
	require.NoError(t, err)
	seed, err := pair.Seed()
	require.NoError(t, err)
	seedFile = filepath.Join(t.TempDir(), "seed")
	require.NoError(t, os.WriteFile(seedFile, seed, 0o600))
	return public, seedFile
}

func TestTheProgramsOfTheSettingsReachTheLogin(t *testing.T) {
	t.Parallel()
	user, userSeed := keyPair(t, nkeys.CreateUser)
	issuer, issuerSeed := keyPair(t, nkeys.CreateAccount)
	xkey, xkeySeed := keyPair(t, nkeys.CreateCurveKeys)
	values := map[string]string{
		modeSetting: judgeMode, cipherURLSetting: "https://cipher.example.com", cipherTokenFileSetting: "/tokens/cipher",
		databaseIDSetting:                "3f0c6c0e-6c0f-4e0a-9f63-0d1f6f0b7a11",
		hubKeysSetting:                   "user=" + user + ",issuer=" + issuer + ",xkey=" + xkey,
		config.NATSLoginDatabaseVariable: "postgres://login@db.example.com/login",
		"BROKER_NATS_URLS":               "nats://hub-0:4222", "BROKER_NATS_SEED_FILE": userSeed, "BROKER_NATS_ISSUER_SEED_FILE": issuerSeed, "BROKER_NATS_XKEY_SEED_FILE": xkeySeed,
		"BROKER_NATS_LEGION_PROJECTS": "ACME", "BROKER_NATS_LISTENER_MACHINE_IDS": "hub",
		config.NATSServicesVariable: "listener/hub/*=system:serviceaccount:example-ns:example-listener connection-cut/-/*=system:serviceaccount:example-ns:example-broker",
		"BROKER_K8S_OIDC_ISSUER":    "https://issuer.example.com", "BROKER_K8S_OIDC_AUDIENCE": "broker", "BROKER_NATS_K8S_AUDIENCE": "envoy-nats",
		config.NATSServerNamesVariable: "hub-0", "NATS_SERVICE_TOKEN_FILE": "/tokens/nats",
	}
	getenv := func(name string) string { return values[name] }
	settings, err := Load(getenv)
	require.NoError(t, err)
	require.Nil(t, loginOptions(settings, metrics.New(), slog.New(slog.DiscardHandler)).Programs, "programs sign in without the settings")

	values[programProjectsSetting], values[agentAccountsSetting] = exampleProjects, exampleAgents
	settings, err = Load(getenv)
	require.NoError(t, err)
	programs := loginOptions(settings, metrics.New(), slog.New(slog.DiscardHandler)).Programs
	require.NotNil(t, programs)
	require.Equal(t, []string{"example-project", "other-example"}, programs.GoogleProjects)
	require.Len(t, programs.AgentAccounts, 2)

	delete(values, agentAccountsSetting)
	_, err = Load(getenv)
	require.ErrorContains(t, err, agentAccountsSetting)
}

func TestAWrongSettingOfTheProgramsStopsTheStart(t *testing.T) {
	t.Parallel()
	both := []string{programProjectsSetting, agentAccountsSetting}
	for _, row := range []struct {
		name, projects, accounts string
		withoutCut               bool
		names                    []string
	}{
		{name: "no accounts of agents", projects: exampleProjects, names: both},
		{name: "no project", accounts: exampleAgents, names: both},
		{name: "no cut", projects: exampleProjects, accounts: exampleAgents, withoutCut: true, names: append([]string{config.NATSServerNamesVariable}, both...)},
		{name: "a project that is no id", projects: "example-project Example_Project", accounts: exampleAgents, names: []string{programProjectsSetting, "Example_Project"}},
		{name: "an account of no form", projects: exampleProjects, accounts: exampleAgents + " example-agents/agent-session", names: []string{agentAccountsSetting, "example-agents/agent-session"}},
		{name: "a role of AWS", projects: exampleProjects, accounts: "arn:aws:iam::111122223333:role/agents", names: []string{agentAccountsSetting, "arn:aws:iam::111122223333:role/agents"}},
		{name: "accounts parted by a comma", projects: exampleProjects, accounts: "system:serviceaccount:a:agent,system:serviceaccount:b:agent", names: []string{agentAccountsSetting}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			programs, err := loadPrograms(programSettings(row.projects, row.accounts), !row.withoutCut)
			require.Nil(t, programs)
			for _, name := range row.names {
				require.ErrorContains(t, err, name)
			}
		})
	}
}
