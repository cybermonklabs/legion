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

// clearEnvoyEnvironment unsets, for the rest of the test, every ENVOY_ variable the test process
// holds, so a row's result depends on the variables the row sets and not on the shell that runs
// the test. Every variable LoadWebhookConfig reads starts with ENVOY_, so this clears each of
// them, and any the loader starts reading under that prefix. fixtureenv.Unset puts the shell's
// values back when the test ends.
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
		// wantErrText, when set, is text the error must hold.
		wantErrText string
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

// ENVOY_VERDICT_APP_ID is a GitHub App's id, which GitHub's JSON gives as a whole number above 0
// and the listener compares as written (contracts.ReviewerVerdictDecision,
// contracts.VerdictAppsOwnSuite): any other non-blank value would match no App, so the listener
// refuses to start and names the variable. Unset or blank reads ENVOY_REVIEWER_APP_ID in its place
// (envconf.Renamed), and the value is trimmed. The setting keeps this rule beside the one that
// leaves out every suite whose App cannot hold a head (contracts.GithubSuiteCanHold), which needs
// no setting.
func TestLoadWebhookConfigReadsTheVerdictAppID(t *testing.T) {
	for _, tc := range []struct {
		value, want, err string
	}{
		{value: "", want: "5341243"},
		{value: "  ", want: "5341243"},
		{value: " 5341240 ", want: "5341240"},
		{value: "not-a-number", err: `ENVOY_VERDICT_APP_ID "not-a-number" is not a GitHub App id`},
		{value: "05341240", err: `ENVOY_VERDICT_APP_ID "05341240" is not a GitHub App id`},
		{value: "0", err: `ENVOY_VERDICT_APP_ID "0" is not a GitHub App id`},
		{value: "-5341240", err: `ENVOY_VERDICT_APP_ID "-5341240" is not a GitHub App id`},
		{value: "5341240.0", err: `ENVOY_VERDICT_APP_ID "5341240.0" is not a GitHub App id`},
	} {
		t.Run(fmt.Sprintf("%q", tc.value), func(t *testing.T) {
			clearEnvoyEnvironment(t)
			t.Setenv("ENVOY_WEBHOOKS", "github")
			t.Setenv("ENVOY_GITHUB_WEBHOOK_SECRET", "s")
			t.Setenv("ENVOY_REVIEWER_APP_ID", "5341243")
			t.Setenv("ENVOY_VERDICT_APP_ID", tc.value)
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
			if cfg.GitHub.VerdictAppID != tc.want {
				t.Fatalf("GitHub.VerdictAppID = %q, want %q", cfg.GitHub.VerdictAppID, tc.want)
			}
		})
	}
}

// ENVOY_MERGE_WINDOW_APP_ID names the merge window's App, whose merge-window check run only the
// listener may first mark as the window's own (cistore.WithMergeWindowApp), and
// ENVOY_MERGE_BOT_APP_ID the merge bot's, whose merge-bot check run it marks the same way
// (cistore.WithMergeBotApp), each comparing the id as written. Unset or blank names none, so the
// listener marks no such run. Every writer preserves the stored mark for the same CheckRunID,
// including an absent mark. A run first found by Dispatch stays ordinary. The value is trimmed; a
// value that is no GitHub App id would match no App, so the listener refuses to start and names
// the variable.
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

// ENVOY_CI_LANE turns the GitHub route's CI lane on: "on" stores each workflow_job and
// workflow_run delivery on the lane, unset or blank leaves the route without it, and any other
// value refuses the start naming the variable and the value, since an operator who wrote one meant
// a setting.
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

// ENVOY_GITHUB_BODIES has the GitHub route publish GitHub's body on each non-CI envelope: "on"
// does, unset or blank leaves the envelopes as they were, and any other value refuses the start.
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
func TestLoadWebhookConfigRepositoryRenames(t *testing.T) {
	cases := []struct {
		name    string
		renames string
		want    []ghrename.Rename
		wantErr bool
	}{
		{name: "unset", renames: ""},
		{
			name:    "one pair",
			renames: "sjawhar/legion=cybermonklabs/legion",
			want:    []ghrename.Rename{{Former: "sjawhar/legion", Current: "cybermonklabs/legion"}},
		},
		{
			name:    "two pairs",
			renames: "sjawhar/legion=cybermonklabs/legion, acme/old=acme/new",
			want: []ghrename.Rename{
				{Former: "sjawhar/legion", Current: "cybermonklabs/legion"},
				{Former: "acme/old", Current: "acme/new"},
			},
		},
		{name: "an entry that is no = pair → error", renames: "sjawhar/legion", wantErr: true},
		{name: "an entry with two = → error", renames: "a/b=c/d=e/f", wantErr: true},
		{name: "a side that is no owner/name → error", renames: "legion=cybermonklabs/legion", wantErr: true},
		{name: "a pair whose sides are one repository → error", renames: "sjawhar/legion=SJAWHAR/legion", wantErr: true},
		{
			name:    "a repository named in two pairs → error",
			renames: "sjawhar/legion=cybermonklabs/legion,sjawhar/legion=acme/new",
			wantErr: true,
		},
		{
			name:    "a chain of two pairs → error",
			renames: "sjawhar/legion=cybermonklabs/legion,cybermonklabs/legion=acme/new",
			wantErr: true,
		},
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

// ENVOY_WEBHOOK_BODY_BUDGET sizes the listener's one webhook body budget: unset or blank is the
// default, a positive whole number of bytes is that budget, and anything else refuses the start
// with an error naming the variable and the value, with or without a webhook route enabled.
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
	if got, want := DescribeBodyBudget(bodybudget.DefaultBodyBudget), "listener webhook body budget: 67108864 bytes (64.0 MiB) held at once across every webhook route"; got != want {
		t.Fatalf("start line %q, want %q", got, want)
	}
}
