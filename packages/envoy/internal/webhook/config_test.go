package webhook

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/ghrename"
)

func clearEnvoyEnvironment(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "ENVOY_") {
			fixtureenv.Unset(t, name)
		}
	}
}

func TestLoadWebhookConfig(t *testing.T) {
	cases := []struct {
		name             string
		env              map[string]string
		wantGitHub       bool
		wantSlack        bool
		wantVerdictAppID string
		wantErr          bool
		wantErrText      string
	}{
		{name: "empty ENVOY_WEBHOOKS", env: map[string]string{"ENVOY_WEBHOOKS": ""}},
		{name: "unset ENVOY_WEBHOOKS", env: map[string]string{}},
		{
			name:        "github enabled without a verdict app ID → error",
			env:         map[string]string{"ENVOY_WEBHOOKS": "github", "ENVOY_GITHUB_WEBHOOK_SECRET": "s"},
			wantErr:     true,
			wantErrText: "ENVOY_VERDICT_APP_ID required when github enabled",
		},
		{
			name:             "github enabled with secret and verdict app ID",
			env:              map[string]string{"ENVOY_WEBHOOKS": "github", "ENVOY_GITHUB_WEBHOOK_SECRET": "s", "ENVOY_VERDICT_APP_ID": "5341240"},
			wantGitHub:       true,
			wantVerdictAppID: "5341240",
		},
		{
			name: "github verdict app ID is trimmed",
			env: map[string]string{
				"ENVOY_WEBHOOKS":              "github",
				"ENVOY_GITHUB_WEBHOOK_SECRET": "s",
				"ENVOY_VERDICT_APP_ID":        " 12345 ",
			},
			wantGitHub:       true,
			wantVerdictAppID: "12345",
		},
		{
			name:    "github enabled without secret → error",
			env:     map[string]string{"ENVOY_WEBHOOKS": "github"},
			wantErr: true,
		},
		{
			name:      "slack enabled with secret",
			env:       map[string]string{"ENVOY_WEBHOOKS": "slack", "ENVOY_SLACK_SIGNING_SECRET": "s"},
			wantSlack: true,
		},
		{
			name:    "slack enabled without secret → error",
			env:     map[string]string{"ENVOY_WEBHOOKS": "slack"},
			wantErr: true,
		},
		{
			name: "ghostwispr, which ENVOY_WEBHOOKS does not take, beside a secret for it → error naming it",
			env: map[string]string{
				"ENVOY_WEBHOOKS":                  "github,slack,ghostwispr",
				"ENVOY_GITHUB_WEBHOOK_SECRET":     "s",
				"ENVOY_SLACK_SIGNING_SECRET":      "s",
				"ENVOY_VERDICT_APP_ID":            "5341240",
				"ENVOY_GHOSTWISPR_SIGNING_SECRET": "s",
			},
			wantErr:     true,
			wantErrText: `unknown webhook provider "ghostwispr" in ENVOY_WEBHOOKS`,
		},
		{
			name: "whitespace trimming",
			env: map[string]string{
				"ENVOY_WEBHOOKS":              " github , slack ",
				"ENVOY_GITHUB_WEBHOOK_SECRET": "s",
				"ENVOY_SLACK_SIGNING_SECRET":  "s",
				"ENVOY_VERDICT_APP_ID":        "5341240",
			},
			wantGitHub: true, wantSlack: true, wantVerdictAppID: "5341240",
		},
		{
			name:    "unknown provider → error",
			env:     map[string]string{"ENVOY_WEBHOOKS": "unknown"},
			wantErr: true,
		},
		{
			name:    "github with whitespace-only secret → error",
			env:     map[string]string{"ENVOY_WEBHOOKS": "github", "ENVOY_GITHUB_WEBHOOK_SECRET": "  "},
			wantErr: true,
		},
		{
			name:    "slack with whitespace-only secret → error",
			env:     map[string]string{"ENVOY_WEBHOOKS": "slack", "ENVOY_SLACK_SIGNING_SECRET": "  \t "},
			wantErr: true,
		},
		{
			name:        "github with whitespace-only verdict app ID → error",
			env:         map[string]string{"ENVOY_WEBHOOKS": "github", "ENVOY_GITHUB_WEBHOOK_SECRET": "s", "ENVOY_VERDICT_APP_ID": "  "},
			wantErr:     true,
			wantErrText: "ENVOY_VERDICT_APP_ID required when github enabled",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnvoyEnvironment(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			cfg, err := LoadWebhookConfig()
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if !strings.Contains(err.Error(), tc.wantErrText) {
					t.Fatalf("error %q, want one holding %q", err, tc.wantErrText)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if (cfg.GitHub != nil) != tc.wantGitHub {
				t.Errorf("GitHub enabled = %v, want %v", cfg.GitHub != nil, tc.wantGitHub)
			}
			if (cfg.Slack != nil) != tc.wantSlack {
				t.Errorf("Slack enabled = %v, want %v", cfg.Slack != nil, tc.wantSlack)
			}
			if cfg.GitHub != nil && cfg.GitHub.VerdictAppID != tc.wantVerdictAppID {
				t.Errorf("GitHub.VerdictAppID = %q, want %q", cfg.GitHub.VerdictAppID, tc.wantVerdictAppID)
			}
		})
	}
}

func TestLoadWebhookConfigReadsTheVerdictAppID(t *testing.T) {
	for _, tc := range []struct {
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
		value, want, err string
		former           string
		unsetCurrent     bool
||||||| 31582146
		value, want, err string
=======
		value, former, want, err string
		wantWarnings             int
>>>>>>> f18118e6
	}{
		{value: "", want: "5341243"},
		{value: "  ", want: "5341243"},
		{value: " 5341240 ", want: "5341240"},
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
		{former: "5341243", want: "5341243", unsetCurrent: true},
		{former: "app123", want: "app123", unsetCurrent: true},
||||||| 31582146
=======
		{former: "app123", want: "app123", wantWarnings: 1},
>>>>>>> f18118e6
		{value: "not-a-number", err: `ENVOY_VERDICT_APP_ID "not-a-number" is not a GitHub App id`},
		{value: "05341240", err: `ENVOY_VERDICT_APP_ID "05341240" is not a GitHub App id`},
		{value: "0", err: `ENVOY_VERDICT_APP_ID "0" is not a GitHub App id`},
		{value: "-5341240", err: `ENVOY_VERDICT_APP_ID "-5341240" is not a GitHub App id`},
		{value: "5341240.0", err: `ENVOY_VERDICT_APP_ID "5341240.0" is not a GitHub App id`},
	} {
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
		t.Run(fmt.Sprintf("current=%q former=%q unset=%t", tc.value, tc.former, tc.unsetCurrent), func(t *testing.T) {
||||||| 31582146
		t.Run(fmt.Sprintf("%q", tc.value), func(t *testing.T) {
=======
		t.Run(fmt.Sprintf("current=%q former=%q", tc.value, tc.former), func(t *testing.T) {
>>>>>>> f18118e6
			clearEnvoyEnvironment(t)
			t.Setenv("ENVOY_WEBHOOKS", "github")
			t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
			former := tc.former
			if former == "" {
				former = "5341243"
			}
			t.Setenv("ENVOY_REVIEWER_APP_ID", former)
			if !tc.unsetCurrent {
				t.Setenv("ENVOY_VERDICT_APP_ID", tc.value)
			}
||||||| 31582146
			t.Setenv("ENVOY_REVIEWER_APP_ID", "5341243")
			t.Setenv("ENVOY_VERDICT_APP_ID", tc.value)
=======
			former := tc.former
			if former == "" {
				former = "5341243"
			}
			t.Setenv("ENVOY_REVIEWER_APP_ID", former)
			t.Setenv("ENVOY_VERDICT_APP_ID", tc.value)
			logged := captureLog(t)
>>>>>>> f18118e6
			cfg, err := LoadWebhookConfig()
			warnings := linesStarting(logged.String(), "WARN ENVOY_REVIEWER_APP_ID ")
			if len(warnings) != tc.wantWarnings {
				t.Errorf("warnings naming ENVOY_REVIEWER_APP_ID = %q; want %d", warnings, tc.wantWarnings)
			}
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("LoadWebhookConfig() error = %v, want one holding %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadWebhookConfig() error = %v, want none", err)
			}
			if cfg.GitHub.VerdictAppID != tc.want {
				t.Fatalf("GitHub.VerdictAppID = %q, want %q", cfg.GitHub.VerdictAppID, tc.want)
			}
		})
	}
}

func TestLoadWebhookConfigReadsTheWindowAndBotAppIDs(t *testing.T) {
	for _, setting := range []struct {
		variable string
		read     func(*GitHubWebhook) string
	}{
		{MergeWindowAppEnvVar, func(github *GitHubWebhook) string { return github.MergeWindowAppID }},
		{MergeBotAppEnvVar, func(github *GitHubWebhook) string { return github.MergeBotAppID }},
	} {
		for _, tc := range []struct {
			value, want, err string
			unset            bool
		}{
			{unset: true, want: ""},
			{value: "", want: ""},
			{value: "  ", want: ""},
			{value: " 5341305 ", want: "5341305"},
			{value: "not-a-number", err: setting.variable + ` "not-a-number" is not a GitHub App id`},
			{value: "05341305", err: setting.variable + ` "05341305" is not a GitHub App id`},
			{value: "0", err: setting.variable + ` "0" is not a GitHub App id`},
			{value: "-5341305", err: setting.variable + ` "-5341305" is not a GitHub App id`},
		} {
			name := fmt.Sprintf("%s %q", setting.variable, tc.value)
			if tc.unset {
				name = setting.variable + " unset"
			}
			t.Run(name, func(t *testing.T) {
				clearEnvoyEnvironment(t)
				t.Setenv("ENVOY_WEBHOOKS", "github")
				t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
				t.Setenv("ENVOY_VERDICT_APP_ID", "5341240")
				if !tc.unset {
					t.Setenv(setting.variable, tc.value)
				}
				cfg, err := LoadWebhookConfig()
				if tc.err != "" {
					if err == nil || !strings.Contains(err.Error(), tc.err) {
						t.Fatalf("LoadWebhookConfig() error = %v, want one holding %q", err, tc.err)
					}
					return
				}
				if err != nil {
					t.Fatalf("LoadWebhookConfig() error = %v, want none", err)
				}
				if got := setting.read(cfg.GitHub); got != tc.want {
					t.Fatalf("the App id read from %s = %q, want %q", setting.variable, got, tc.want)
				}
			})
		}
	}
}

func TestLoadWebhookConfigReadsTheCILaneSwitch(t *testing.T) {
	for _, tc := range []struct {
		value, err string
		unset, on  bool
	}{
		{unset: true},
		{value: ""},
		{value: "  "},
		{value: "on", on: true},
		{value: " on ", on: true},
		{value: "off", err: `ENVOY_CI_LANE "off" is neither on nor unset`},
		{value: "true", err: `ENVOY_CI_LANE "true" is neither on nor unset`},
	} {
		name := fmt.Sprintf("%q", tc.value)
		if tc.unset {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			clearEnvoyEnvironment(t)
			t.Setenv("ENVOY_WEBHOOKS", "github")
			t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
			t.Setenv("ENVOY_VERDICT_APP_ID", "5341240")
			if !tc.unset {
				t.Setenv(CILaneEnvVar, tc.value)
			}
			cfg, err := LoadWebhookConfig()
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("LoadWebhookConfig() error = %v, want one holding %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadWebhookConfig() error = %v, want none", err)
			}
			if cfg.GitHub.CILane != tc.on {
				t.Fatalf("GitHub.CILane = %t, want %t", cfg.GitHub.CILane, tc.on)
			}
		})
	}
}

func TestLoadWebhookConfigReadsTheBodiesSwitch(t *testing.T) {
	for _, tc := range []struct {
		value, err string
		unset, on  bool
	}{
		{unset: true},
		{value: ""},
		{value: "on", on: true},
		{value: "yes", err: `ENVOY_GITHUB_BODIES "yes" is neither on nor unset`},
	} {
		name := fmt.Sprintf("%q", tc.value)
		if tc.unset {
			name = "unset"
		}
		t.Run(name, func(t *testing.T) {
			clearEnvoyEnvironment(t)
			t.Setenv("ENVOY_WEBHOOKS", "github")
			t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
			t.Setenv("ENVOY_VERDICT_APP_ID", "5341240")
			if !tc.unset {
				t.Setenv(BodiesEnvVar, tc.value)
			}
			cfg, err := LoadWebhookConfig()
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("LoadWebhookConfig() error = %v, want one holding %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadWebhookConfig() error = %v, want none", err)
			}
			if cfg.GitHub.Bodies != tc.on {
				t.Fatalf("GitHub.Bodies = %t, want %t", cfg.GitHub.Bodies, tc.on)
			}
		})
	}
}

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// ENVOY_REVIEWER_APP_ID, the verdict App's former name, is read while ENVOY_VERDICT_APP_ID is unset,
// and ENVOY_VERDICT_APP_ID wins where both are set. A former value that is no GitHub App id starts
// the listener, matching no App, with a warning naming it; a value of ENVOY_VERDICT_APP_ID that is
// no App id refuses the start (TestLoadWebhookConfigReadsTheVerdictAppID).
func TestOldVerdictAppSettingIsRead(t *testing.T) {
	for _, tc := range []struct {
		name, former, current, want, warning string
	}{
		{name: "the former name alone", former: "5341243", want: "5341243"},
		{name: "the former name alone, no App id", former: "app123", want: "app123",
			warning: `WARN ENVOY_REVIEWER_APP_ID "app123" is not a GitHub App id`},
		{name: "both names", former: "5341243", current: "5341240", want: "5341240"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearEnvoyEnvironment(t)
			t.Setenv("ENVOY_WEBHOOKS", "github")
			t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
			t.Setenv("ENVOY_REVIEWER_APP_ID", tc.former)
			if tc.current != "" {
				t.Setenv("ENVOY_VERDICT_APP_ID", tc.current)
			}
			logged := captureLog(t)
			cfg, err := LoadWebhookConfig()
			if err != nil {
				t.Fatalf("LoadWebhookConfig() error = %v, want none", err)
			}
			if cfg.GitHub.VerdictAppID != tc.want {
				t.Fatalf("GitHub.VerdictAppID = %q, want %q", cfg.GitHub.VerdictAppID, tc.want)
			}
			if tc.warning != "" && !strings.Contains(logged.String(), tc.warning) {
				t.Fatalf("the start logged %q, want a line holding %q", logged.String(), tc.warning)
			}
		})
	}
}

// TestLoadWebhookConfigRepositoryRenames covers ENVOY_GITHUB_REPOSITORY_RENAMES, which the github
// branch reads: the pairs it holds reach the config, and a value ghrename.Parse refuses refuses
// the listener's start with a line naming the variable, since that line is all an operator gets.
=======
// TestLoadWebhookConfigRepositoryRenames covers ENVOY_GITHUB_REPOSITORY_RENAMES, which the github
// branch reads: the pairs it holds reach the config, and a value ghrename.Parse refuses refuses
// the listener's start with a line naming the variable, since that line is all an operator gets.
>>>>>>> f18118e6
func TestLoadWebhookConfigRepositoryRenames(t *testing.T) {
	cases := []struct {
		name    string
		renames string
		want    []ghrename.Rename
		wantErr bool
	}{
		{name: "unset", renames: ""},
		{
			name:    "two pairs",
			renames: "sjawhar/legion=cybermonklabs/legion, acme/old=acme/new",
			want: []ghrename.Rename{
				{Former: "sjawhar/legion", Current: "cybermonklabs/legion"},
				{Former: "acme/old", Current: "acme/new"},
			},
		},
		{name: "an entry that is no = pair → error", renames: "sjawhar/legion", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearEnvoyEnvironment(t)
			t.Setenv("ENVOY_WEBHOOKS", "github")
			t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
			t.Setenv("ENVOY_VERDICT_APP_ID", "5341240")
			t.Setenv("ENVOY_GITHUB_REPOSITORY_RENAMES", tc.renames)

			cfg, err := LoadWebhookConfig()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ENVOY_GITHUB_REPOSITORY_RENAMES=%q loaded %+v, want a refusal", tc.renames, cfg.GitHub.RepositoryRenames.Pairs())
				}
				if !strings.Contains(err.Error(), "ENVOY_GITHUB_REPOSITORY_RENAMES") {
					t.Errorf("ENVOY_GITHUB_REPOSITORY_RENAMES=%q was refused with %q, want a refusal naming the variable", tc.renames, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			renames := cfg.GitHub.RepositoryRenames
			if renames.IsZero() != (len(tc.want) == 0) {
				t.Errorf("GitHub.RepositoryRenames.IsZero() = %v, want %v", renames.IsZero(), len(tc.want) == 0)
			}
			pairs := renames.Pairs()
			if len(pairs) != len(tc.want) {
				t.Fatalf("GitHub.RepositoryRenames.Pairs() = %v, want %v", pairs, tc.want)
			}
			for i, want := range tc.want {
				if pairs[i] != want {
					t.Errorf("GitHub.RepositoryRenames.Pairs()[%d] = %+v, want %+v", i, pairs[i], want)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoadWebhookConfigReadsTheBodyBudget(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		set         bool
		want        int64
		refused     bool
	}{
		{name: "unset", want: bodybudget.DefaultBodyBudget},
		{name: "blank", value: " \t", set: true, want: bodybudget.DefaultBodyBudget},
		{name: "a whole number of bytes", value: " 1048576 ", set: true, want: 1 << 20},
		{name: "zero", value: "0", set: true, refused: true},
		{name: "negative", value: "-1", set: true, refused: true},
		{name: "a unit", value: "64MiB", set: true, refused: true},
		{name: "a fraction", value: "1.5", set: true, refused: true},
	} {
		for _, webhooks := range []string{"", "slack"} {
			t.Run(tc.name+", ENVOY_WEBHOOKS="+webhooks, func(t *testing.T) {
				clearEnvoyEnvironment(t)
				t.Setenv("ENVOY_WEBHOOKS", webhooks)
				t.Setenv("ENVOY_SLACK_SIGNING_SECRET", "s")
				if tc.set {
					t.Setenv(BodyBudgetEnvVar, tc.value)
				}
				cfg, err := LoadWebhookConfig()
				if tc.refused {
					want := "invalid " + BodyBudgetEnvVar + ` "` + strings.TrimSpace(tc.value) + `"`
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("err = %v, want one containing %s", err, want)
					}
					return
				}
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if cfg.BodyBudget != tc.want {
					t.Fatalf("BodyBudget = %d, want %d", cfg.BodyBudget, tc.want)
				}
			})
		}
	}
}
