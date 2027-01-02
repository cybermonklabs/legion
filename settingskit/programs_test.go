package envoylogin

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
)

const (
	exampleProjects = "example-project other-example"
	exampleAgents   = "system:serviceaccount:example-agents:agent-session\n agent-vm@example-project.iam.gserviceaccount.com"
)

func programSettings(projects, accounts string) func(string) string {
	return func(name string) string {
		return map[string]string{programProjectsVariable: projects, agentAccountsVariable: accounts}[name]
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

func TestAWrongSettingOfTheProgramsStopsTheStart(t *testing.T) {
	t.Parallel()
	both := []string{programProjectsVariable, agentAccountsVariable}
	for _, row := range []struct {
		name, projects, accounts string
		withoutCut               bool
		names                    []string
	}{
		{name: "no accounts of agents", projects: exampleProjects, names: both},
		{name: "no project", accounts: exampleAgents, names: both},
		{name: "no cut", projects: exampleProjects, accounts: exampleAgents, withoutCut: true, names: append([]string{config.NATSServerNamesVariable}, both...)},
		{name: "a project that is no id", projects: "example-project Example_Project", accounts: exampleAgents, names: []string{programProjectsVariable, "Example_Project"}},
		{name: "an account of no form", projects: exampleProjects, accounts: exampleAgents + " example-agents/agent-session", names: []string{agentAccountsVariable, "example-agents/agent-session"}},
		{name: "a role of AWS", projects: exampleProjects, accounts: "arn:aws:iam::111122223333:role/agents", names: []string{agentAccountsVariable, "arn:aws:iam::111122223333:role/agents"}},
		{name: "accounts parted by a comma", projects: exampleProjects, accounts: "system:serviceaccount:a:agent,system:serviceaccount:b:agent", names: []string{agentAccountsVariable}},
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
