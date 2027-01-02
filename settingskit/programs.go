package envoylogin

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
)

const (
	programProjectsVariable = "ENVOY_LOGIN_PROGRAM_GOOGLE_PROJECTS"
	agentAccountsVariable   = "ENVOY_LOGIN_PROGRAM_AGENT_ACCOUNTS"
)

func loadPrograms(getenv func(string) string, cuts bool) (*natscallout.Programs, error) {
	projects, accounts := strings.Fields(getenv(programProjectsVariable)), strings.Fields(getenv(agentAccountsVariable))
	switch {
	case len(projects) == 0 && len(accounts) == 0:
		return nil, nil
	case len(accounts) == 0:
		return nil, fmt.Errorf("%s is set and %s is not: name the accounts that agents' pods run as, or each agent could sign in as a program", programProjectsVariable, agentAccountsVariable)
	case len(projects) == 0:
		return nil, fmt.Errorf("%s is set and %s is not: name the Google Cloud projects whose service accounts may sign in as programs, or unset both", agentAccountsVariable, programProjectsVariable)
	case !cuts:
		return nil, fmt.Errorf("%s and %s are set and %s is not: without the cut the login cannot tell which pods have ended, and a program of an ended pod could sign in", programProjectsVariable, agentAccountsVariable, config.NATSServerNamesVariable)
	}
	for _, project := range projects {
		if !google.IsProjectID(project) {
			return nil, fmt.Errorf("%s entry %q is no id of a Google Cloud project", programProjectsVariable, project)
		}
	}
	programs := &natscallout.Programs{GoogleProjects: projects}
	for _, text := range accounts {
		account, err := boot.ParseAccount(agentAccountsVariable, text, text)
		if err != nil {
			return nil, fmt.Errorf("%s entry %q: %w", agentAccountsVariable, text, err)
		}
		programs.AgentAccounts = append(programs.AgentAccounts, account)
	}
	return programs, nil
}
