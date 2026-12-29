package webhook

import (
	"slices"
	"strings"
	"testing"
)

// The listener reads ENVOY_VERIFICATION_APP_ID into GitHubWebhook.VerificationAppIDs, in order, and
// refuses a malformed entry naming the setting (INFRA-4843 t-v-record-mark).
func TestTheConfigReadsTheVerificationApps(t *testing.T) {
	for _, row := range []struct {
		name, value string
		want        []string
		invalid     bool
	}{
		{name: "unset"},
		{name: "blank", value: "  "},
		{name: "one", value: " 5341305 ", want: []string{"5341305"}},
		{name: "cutover", value: "5341305, 5341240 ", want: []string{"5341305", "5341240"}},
		{name: "malformed", value: "5341305,05341240", invalid: true},
		{name: "empty entry", value: "5341305,", invalid: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clearEnvoyEnvironment(t)
			t.Setenv("ENVOY_WEBHOOKS", "github")
			t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
			t.Setenv("ENVOY_VERDICT_APP_ID", "5341240")
			if row.name != "unset" {
				t.Setenv(VerificationAppEnvVar, row.value)
			}
			cfg, err := LoadWebhookConfig()
			if row.invalid {
				if err == nil || !strings.Contains(err.Error(), VerificationAppEnvVar) {
					t.Fatalf("LoadWebhookConfig() error = %v, want a verification App ID error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := cfg.GitHub.VerificationAppIDs; !slices.Equal(got, row.want) {
				t.Fatalf("verification App IDs = %v, want %v", got, row.want)
			}
		})
	}
}
