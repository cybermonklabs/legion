package workloadsession_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/workloadsession"
)

func TestLoadConfigRefusesEachFaultOfTheSettings(t *testing.T) {
	t.Parallel()
	const (
		issuers = "actors=https://actors.example=https://envoy.example=/actor.example/space=/actor.example/uid"
		owner   = "system:serviceaccount:watch:watch"
	)
	settings := workloadsession.Settings{Issuers: "ISSUERS", Accounts: "ACCOUNTS", Owner: workloadsession.KubernetesOwner, OwnerForm: workloadsession.KubernetesOwnerForm}
	load := func(issuerValue, accounts string) (workloadsession.Config, error) {
		values := map[string]string{"ISSUERS": issuerValue, "ACCOUNTS": accounts}
		return workloadsession.LoadConfig(func(name string) string { return values[name] }, settings)
	}
	config, err := load(issuers, "oidc:actors:team-a=person:ada="+owner+" oidc:actors:team-b=project:EXAMPLE="+owner)
	if err != nil || !config.Enabled() || len(config.Accounts) != 2 {
		t.Fatalf("LoadConfig of one issuer and two accounts = %+v, %v", config, err)
	}
	if config, err := load("", ""); err != nil || config.Enabled() {
		t.Fatalf("LoadConfig of nothing = %+v, %v; want the path off", config, err)
	}
	for _, row := range []struct {
		name, issuers, accounts, names, setting string
	}{
		{"an issuer entry of one field", "actors", "", "ISSUERS entry 1", "ISSUERS"},
		{"accounts with no issuer", "", "oidc:actors:team-a=person:ada=" + owner, "ISSUERS", "ACCOUNTS"},
		{"an account of an unlisted issuer", issuers, "oidc:workers:team-a=person:ada=" + owner, "workers", "ACCOUNTS"},
		{"an account listed twice", issuers, "oidc:actors:team-a=person:ada=" + owner + " oidc:actors:team-a=person:bob=" + owner, "oidc:actors:team-a", "ACCOUNTS"},
		{"a principal of no form", issuers, "oidc:actors:team-a=ada=" + owner, `"ada"`, "ACCOUNTS"},
		{"a login that is not lowercase", issuers, "oidc:actors:team-a=person:Ada=" + owner, "person:Ada", "ACCOUNTS"},
		{"an owner of another form", issuers, "oidc:actors:team-a=person:ada=ada@example.com", "ada@example.com", "ACCOUNTS"},
		{"an entry of two fields", issuers, "oidc:actors:team-a=person:ada", "oidc:actors:team-a=person:ada", "ACCOUNTS"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := load(row.issuers, row.accounts)
			var refused *workloadsession.SettingError
			if !errors.As(err, &refused) || refused.Setting != row.setting || !strings.Contains(err.Error(), row.names) {
				t.Fatalf("LoadConfig = %v, want a refusal of %s that names %q", err, row.setting, row.names)
			}
		})
	}
}
