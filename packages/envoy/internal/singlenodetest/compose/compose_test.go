package compose_test

import (
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/roleservice/server"
	"github.com/sjawhar/envoy/natscred"
)

const composePath = "../../../deploy/compose/single-node.compose.yml"

const roleAccount = "system:serviceaccount:envoy:role-service"

type composeFile struct {
	Services map[string]service `yaml:"services"`
}

type service struct {
	Image       string            `yaml:"image"`
	User        string            `yaml:"user"`
	Entrypoint  []string          `yaml:"entrypoint"`
	Command     []string          `yaml:"command"`
	Environment map[string]string `yaml:"environment"`
	Restart     string            `yaml:"restart"`
	Ports       []string          `yaml:"ports"`
	Volumes     []yaml.Node       `yaml:"volumes"`
	Healthcheck struct {
		Test []string `yaml:"test"`
	} `yaml:"healthcheck"`
	DependsOn map[string]struct {
		Condition string `yaml:"condition"`
	} `yaml:"depends_on"`
}

func (s service) mounts() []string {
	var mounts []string
	for _, node := range s.Volumes {
		if node.Kind == yaml.ScalarNode {
			mounts = append(mounts, node.Value)
		}
	}
	return mounts
}

func readCompose(t *testing.T, names ...string) composeFile {
	t.Helper()
	path := composePath
	if len(names) != 0 {
		path = "../../../deploy/compose/single-node." + names[0] + ".compose.yml"
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var compose composeFile
	require.NoError(t, yaml.Unmarshal(raw, &compose))
	return compose
}

func TestRoleServiceComposeStartsProductionRuntimeWithOwnIdentity(t *testing.T) {
	compose := readCompose(t)
	role, ok := compose.Services["role-service"]
	require.True(t, ok, "the setup has no production role service")
	require.Equal(t, compose.Services["listener"].Image, role.Image)
	require.Equal(t, compose.Services["listener"].User, role.User)
	require.NotEmpty(t, role.User)
	require.Equal(t, []string{"envoy-role-service"}, role.Entrypoint)
	require.Empty(t, role.Command)
	require.Empty(t, role.Ports, "role service must publish no host port")
	require.Equal(t, "unless-stopped", role.Restart)
	require.Equal(t, "service_completed_successfully", role.DependsOn["provision"].Condition)
	require.Equal(t, []string{"CMD", "curl", "-fsS", "-o", "/dev/null", "http://127.0.0.1:9040/readyz"}, role.Healthcheck.Test)

	var environment []string
	for name, value := range role.Environment {
		environment = append(environment, name+"="+value)
	}
	selected := readCompose(t, "named-only")
	for name, value := range selected.Services["role-service"].Environment {
		environment = append(environment, name+"="+value)
	}
	values, err := server.ReadSettings(environment)
	require.NoError(t, err, "production runtime refuses the rendered setup settings")
	require.Equal(t, ":9040", values.Listen)
	require.Equal(t, []string{"nats://nats:4222"}, values.NATSURLs)
	authority, err := url.Parse(values.GenerationObject)
	require.NoError(t, err)
	require.Equal(t, "postgres", authority.Scheme)
	require.Equal(t, "role_service", authority.User.Username())
	_, password := authority.User.Password()
	require.False(t, password)
	require.Equal(t, "/role_generation", authority.Path)
	require.Equal(t, "/run/envoy/database/pgpass", authority.Query().Get("passfile"))
	require.Equal(t, "/run/envoy/token/nats", role.Environment["NATS_SERVICE_TOKEN_FILE"])
	require.Equal(t, "false", role.Environment["ENVOY_ROLE_FIRST_USE_MOVES"])
	require.ElementsMatch(t, []string{
		"role-service-token:/run/envoy/token:ro",
		"role-service-database:/run/envoy/database:ro",
	}, role.mounts())
}

func TestRoleServiceComposeProjectAccessSelections(t *testing.T) {
	base := readCompose(t).Services["role-service"].Environment
	var environment []string
	for name, value := range base {
		environment = append(environment, name+"="+value)
	}
	_, err := server.ReadSettings(environment)
	require.ErrorContains(t, err, "ENVOY_ROLE_PROJECT_ACCESS")
	for _, row := range []struct {
		name string
		want map[string]string
	}{
		{"named-only", map[string]string{"ENVOY_ROLE_PROJECT_ACCESS_MODE": "named-only"}},
		{"dispatch", map[string]string{
			"ENVOY_ROLE_PROJECT_ACCESS_URL":        "http://dispatch:8766",
			"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy/token/dispatch",
		}},
		{"host-authority", map[string]string{
			"ENVOY_ROLE_PROJECT_ACCESS_URL":        "http://dispatch",
			"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE": "/run/envoy/token/dispatch",
			"ENVOY_ROLE_PROJECT_ACCESS_SOCKET":     "/run/envoy/project-authority/dispatch.sock",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			overlay := readCompose(t, row.name)
			got := overlay.Services["role-service"].Environment
			require.Equal(t, row.want, got)
			combined := slices.Clone(environment)
			for name, value := range got {
				combined = append(combined, name+"="+value)
			}
			values, err := server.ReadSettings(combined)
			require.NoError(t, err)
			require.Equal(t, row.want["ENVOY_ROLE_PROJECT_ACCESS_MODE"], values.ProjectAccessMode)
			require.Equal(t, row.want["ENVOY_ROLE_PROJECT_ACCESS_URL"], values.ProjectAccessURL)
			require.Equal(t, row.want["ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE"], values.ProjectAccessTokenFile)
			require.Equal(t, row.want["ENVOY_ROLE_PROJECT_ACCESS_SOCKET"], values.ProjectAccessSocket)
			require.Empty(t, values.ProjectAccessProxyURL)
		})
	}
}

func TestRoleServiceComposeCredentialVolumeHasOnlyItsThreeOwners(t *testing.T) {
	compose := readCompose(t)
	var tokenOwners []string
	for name, service := range compose.Services {
		for _, mount := range service.mounts() {
			if strings.HasPrefix(mount, "role-service-token:") {
				tokenOwners = append(tokenOwners, name)
			}
		}
	}
	require.ElementsMatch(t, []string{"init", "issuer", "role-service"}, tokenOwners)
	require.Contains(t, compose.Services["init"].Command, "--volume=/init/role-service-token")
	require.Contains(t, compose.Services["init"].mounts(), "role-service-token:/init/role-service-token")
	require.Contains(t, compose.Services["issuer"].mounts(), "role-service-token:/run/envoy/tokens/role-service")
	require.Contains(t, compose.Services["issuer"].Command,
		"--token=envoy-nats="+roleAccount+"=/run/envoy/tokens/role-service/nats")
	require.Equal(t, "envoy-nats", compose.Services["broker"].Environment["BROKER_NATS_K8S_AUDIENCE"])
}

func TestRoleServiceComposeCalloutProfilesRemainSeparate(t *testing.T) {
	compose := readCompose(t)
	raw := compose.Services["broker"].Environment["BROKER_NATS_SERVICES"]
	raw = strings.ReplaceAll(raw, "${ENVOY_MACHINE_ID:?set ENVOY_MACHINE_ID (this machine's name)}", "compose-test")
	raw = strings.ReplaceAll(raw, "${ENVOY_MACHINE_ID}", "compose-test")
	entries, err := config.ParseNATSServices(raw, boot.Settings{})
	require.NoError(t, err)
	var users []string
	for _, entry := range entries {
		if entry.Account.Address != roleAccount {
			continue
		}
		require.True(t, entry.AllProjects)
		require.Empty(t, entry.MachineID)
		require.Contains(t, []config.NATSServiceKind{config.NATSRoleRPC, config.NATSRoleStorage}, entry.Kind)
		users = append(users, entry.User())
	}
	slices.Sort(users)
	require.Equal(t, []string{natscred.RoleRPCUser, natscred.RoleStorageUser}, users)
}

func TestDefaultSessionPolicyReachesPublicProjectsWithoutPrivateGrants(t *testing.T) {
	compose := readCompose(t)
	environment := compose.Services["broker"].Environment
	identity, err := kubernetes.LoadConfig(func(name string) string { return environment[name] })
	require.NoError(t, err)
	require.Len(t, identity.Accounts, 1)
	account := identity.Accounts[0]
	require.Equal(t, "system:serviceaccount:envoy:sessions", account.Account)
	require.Empty(t, account.Person)
	require.Empty(t, account.Project)
	require.Empty(t, account.Session)
	require.True(t, account.Job.Listed(), "default sessions must use the existing personless public-job identity")
	require.Equal(t, exchange.ProjectScopePublic, account.Job.Scope())
	require.Empty(t, account.Job.Projects(), "default sessions received a private-project grant")
}
