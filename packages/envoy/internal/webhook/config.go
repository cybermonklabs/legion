package webhook

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
)

// BodyBudgetEnvVar sets the listener's webhook body budget (WebhookConfig.BodyBudget).
const BodyBudgetEnvVar = "ENVOY_WEBHOOK_BODY_BUDGET"

// WebhookConfig holds parsed configuration for enabled webhook providers.
// Nil pointer = provider not enabled.
type WebhookConfig struct {
	GitHub *GitHubWebhook
	Slack  *SlackWebhook
	// BodyBudget is the bytes of webhook body the listener holds at once across every route
	// (BodyBudget), from BodyBudgetEnvVar: a positive whole number of bytes, DefaultBodyBudget
	// when unset or blank.
	BodyBudget int64
}

// GitHubWebhook holds GitHub-specific webhook configuration.
type GitHubWebhook struct {
	Secret         string
	MentionTrigger string
	ReviewerAppID  string
	// VerdictAppID is ENVOY_VERDICT_APP_ID, trimmed: the App whose own check suites the listener
	// leaves out of the CI record. It is optional; empty leaves no suite out.
	VerdictAppID string
	// RepositoryRenames is each repository GitHub renamed, as ENVOY_GITHUB_REPOSITORY_RENAMES
	// configures it: the listener publishes a copy of every envelope of the current repository
	// under the former name, so a session that subscribed before the rename keeps hearing about
	// it. The pair is one-way — a current name is published under its former name, never the
	// other way round — and the zero value configures none.
	RepositoryRenames ghrename.Renames
}

// SlackWebhook holds Slack-specific webhook configuration.
type SlackWebhook struct {
	Secret string
}

// Provider is one webhook provider ENVOY_WEBHOOKS can name: its name, the variables a start that
// names it must set, each to a value that is not blank, and how its configuration is read.
type Provider struct {
	Name     string
	Required []string
	load     func(cfg *WebhookConfig) error
}

// providers is every webhook provider ENVOY_WEBHOOKS takes. LoadWebhookConfig refuses any other
// name, so a provider is an entry here and nowhere else.
var providers = []Provider{
	{Name: "github", Required: []string{"ENVOY_GITHUB_WEBHOOK_SECRET", "ENVOY_REVIEWER_APP_ID"}, load: loadGitHub},
	{Name: "slack", Required: []string{"ENVOY_SLACK_SIGNING_SECRET"}, load: loadSlack},
}

// Providers is a copy of every webhook provider ENVOY_WEBHOOKS takes, in the order the table
// lists them.
func Providers() []Provider {
	return slices.Clone(providers)
}

// LoadWebhookConfig parses ENVOY_WEBHOOKS, validates each named provider's required variables
// and reads the body budget (parseBodyBudget).
func LoadWebhookConfig() (*WebhookConfig, error) {
	budget, err := parseBodyBudget(os.Getenv(BodyBudgetEnvVar))
	if err != nil {
		return nil, err
	}
	cfg := &WebhookConfig{BodyBudget: budget}
	raw := os.Getenv("ENVOY_WEBHOOKS")
	if raw == "" {
		return cfg, nil
	}

	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		i := slices.IndexFunc(providers, func(provider Provider) bool { return provider.Name == p })
		if i < 0 {
			return nil, fmt.Errorf("unknown webhook provider %q in ENVOY_WEBHOOKS", p)
		}
		for _, name := range providers[i].Required {
			if strings.TrimSpace(os.Getenv(name)) == "" {
				return nil, fmt.Errorf("%s required when %s enabled", name, p)
			}
		}
		if err := providers[i].load(cfg); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// loadGitHub reads the github provider's configuration, its required variables already checked.
func loadGitHub(cfg *WebhookConfig) error {
	trigger := strings.TrimSpace(os.Getenv("ENVOY_GITHUB_MENTION_TRIGGER"))
	if trigger == "" {
		trigger = "@legion"
	}
	renames, err := ghrename.Parse(os.Getenv("ENVOY_GITHUB_REPOSITORY_RENAMES"))
	if err != nil {
		return fmt.Errorf("ENVOY_GITHUB_REPOSITORY_RENAMES: %w", err)
	}
	// A verdict App id that is not a GitHub App's would match no suite and leave the filter off
	// without a word, so it refuses the start; unset or blank is no verdict App.
	verdictAppID := strings.TrimSpace(os.Getenv("ENVOY_VERDICT_APP_ID"))
	if verdictAppID != "" && !contracts.IsGithubAppID(verdictAppID) {
		return fmt.Errorf("ENVOY_VERDICT_APP_ID %q is not a GitHub App id: a whole number above 0, with no leading zero; leave it unset for no verdict App", verdictAppID)
	}
	cfg.GitHub = &GitHubWebhook{
		Secret:            strings.TrimSpace(os.Getenv("ENVOY_GITHUB_WEBHOOK_SECRET")),
		MentionTrigger:    trigger,
		ReviewerAppID:     strings.TrimSpace(os.Getenv("ENVOY_REVIEWER_APP_ID")),
		VerdictAppID:      verdictAppID,
		RepositoryRenames: renames,
	}
	return nil
}

// loadSlack reads the slack provider's configuration, its required variable already checked.
func loadSlack(cfg *WebhookConfig) error {
	cfg.Slack = &SlackWebhook{Secret: strings.TrimSpace(os.Getenv("ENVOY_SLACK_SIGNING_SECRET"))}
	return nil
}

// parseBodyBudget reads BodyBudgetEnvVar: unset or blank is DefaultBodyBudget, and otherwise a
// positive whole number of bytes. 0, a negative number or a word is refused naming the variable
// and the value, and the listener does not start: an operator who wrote a value meant a budget.
func parseBodyBudget(raw string) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return DefaultBodyBudget, nil
	}
	budget, err := strconv.ParseInt(value, 10, 64)
	if err != nil || budget < 1 {
		return 0, fmt.Errorf("invalid %s %q: want a positive whole number of bytes, or unset for %d", BodyBudgetEnvVar, value, DefaultBodyBudget)
	}
	return budget, nil
}

// DescribeBodyBudget is the listener's start line for a body budget of limit bytes.
func DescribeBodyBudget(limit int64) string {
	return fmt.Sprintf("listener webhook body budget: %d bytes (%.1f MiB) held at once across every webhook route", limit, float64(limit)/(1<<20))
}
