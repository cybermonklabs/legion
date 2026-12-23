package webhook

import (
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/ghrename"
)

// BodyBudgetEnvVar sets the listener's webhook body budget (WebhookConfig.BodyBudget).
const BodyBudgetEnvVar = "ENVOY_WEBHOOK_BODY_BUDGET"

// MergeWindowAppEnvVar names the merge window's App (GitHubWebhook.MergeWindowAppID).
const MergeWindowAppEnvVar = "ENVOY_MERGE_WINDOW_APP_ID"

// MergeBotAppEnvVar names the merge bot's App (GitHubWebhook.MergeBotAppID).
const MergeBotAppEnvVar = "ENVOY_MERGE_BOT_APP_ID"

// CILaneEnvVar turns the GitHub route's CI lane on (GitHubWebhook.CILane).
const CILaneEnvVar = "ENVOY_CI_LANE"

// CICopiesEnvVar turns on the GitHub route's copies of CI deliveries on GitHub's lane
// (GitHubWebhook.CICopies).
const CICopiesEnvVar = "ENVOY_GITHUB_CI_COPIES"

// BodiesEnvVar turns on GitHub's body on each non-CI envelope the GitHub route publishes
// (GitHubWebhook.Bodies).
const BodiesEnvVar = "ENVOY_GITHUB_BODIES"

// WebhookConfig holds parsed configuration for enabled webhook providers.
// Nil pointer = provider not enabled.
type WebhookConfig struct {
	GitHub     *GitHubWebhook
	Slack      *SlackWebhook
	BodyBudget int64
}

// GitHubWebhook holds GitHub-specific webhook configuration.
type GitHubWebhook struct {
	Secret            string
	MentionTrigger    string
	VerdictAppID      string
	MergeWindowAppID  string
	MergeBotAppID     string
	RepositoryRenames ghrename.Renames
	CILane            bool
	CICopies          bool
	Bodies            bool
}

// SlackWebhook holds Slack-specific webhook configuration.
type SlackWebhook struct {
	Secret string
}

// Provider is one webhook provider ENVOY_WEBHOOKS can name: its name, the variables a start that
// names it must set, each to a value that is not blank, and how its configuration is read. A
// requirement one of two variables meets is its load's own (loadGitHub's verdict App).
type Provider struct {
	Name     string
	Required []string
	load     func(cfg *WebhookConfig) error
}

var providers = []Provider{
	{Name: "github", Required: []string{"ENVOY_GITHUB_WEBHOOK_SECRET"}, load: loadGitHub},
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

func loadGitHub(cfg *WebhookConfig) error {
	trigger := strings.TrimSpace(os.Getenv("ENVOY_GITHUB_MENTION_TRIGGER"))
	if trigger == "" {
		trigger = "@legion"
	}
	renames, err := ghrename.Parse(os.Getenv("ENVOY_GITHUB_REPOSITORY_RENAMES"))
	if err != nil {
		return fmt.Errorf("ENVOY_GITHUB_REPOSITORY_RENAMES: %w", err)
	}
	name := envconf.Renamed(os.LookupEnv, "ENVOY_VERDICT_APP_ID", "ENVOY_REVIEWER_APP_ID")
	verdictAppID := strings.TrimSpace(os.Getenv(name))
	if verdictAppID == "" {
		return fmt.Errorf("ENVOY_VERDICT_APP_ID required when github enabled (ENVOY_REVIEWER_APP_ID is read while it is unset)")
	}
	if !contracts.IsGithubAppID(verdictAppID) {
		if name == "ENVOY_VERDICT_APP_ID" {
			return fmt.Errorf("%s %q is not a GitHub App id: a whole number above 0, with no leading zero", name, verdictAppID)
		}
		log.Printf("WARN %s %q is not a GitHub App id: it matches no App, so the listener records no verdict check run and leaves no App's check suites out; set ENVOY_VERDICT_APP_ID to the verdict App's id", name, verdictAppID)
	}
	mergeWindowAppID := strings.TrimSpace(os.Getenv(MergeWindowAppEnvVar))
	if mergeWindowAppID != "" && !contracts.IsGithubAppID(mergeWindowAppID) {
		return fmt.Errorf("%s %q is not a GitHub App id: a whole number above 0, with no leading zero", MergeWindowAppEnvVar, mergeWindowAppID)
	}
	mergeBotAppID := strings.TrimSpace(os.Getenv(MergeBotAppEnvVar))
	if mergeBotAppID != "" && !contracts.IsGithubAppID(mergeBotAppID) {
		return fmt.Errorf("%s %q is not a GitHub App id: a whole number above 0, with no leading zero", MergeBotAppEnvVar, mergeBotAppID)
	}
	ciLane, err := onOrUnset(CILaneEnvVar)
	if err != nil {
		return err
	}
	ciCopies, err := onOrUnset(CICopiesEnvVar)
	if err != nil {
		return err
	}
	bodies, err := onOrUnset(BodiesEnvVar)
	if err != nil {
		return err
	}
	cfg.GitHub = &GitHubWebhook{
		Secret:            strings.TrimSpace(os.Getenv("ENVOY_GITHUB_WEBHOOK_SECRET")),
		MentionTrigger:    trigger,
		VerdictAppID:      verdictAppID,
		MergeWindowAppID:  mergeWindowAppID,
		MergeBotAppID:     mergeBotAppID,
		RepositoryRenames: renames,
		CILane:            ciLane,
		CICopies:          ciCopies,
		Bodies:            bodies,
	}
	return nil
}

func onOrUnset(name string) (bool, error) {
	switch value := strings.TrimSpace(os.Getenv(name)); value {
	case "":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s %q is neither on nor unset", name, value)
	}
}

func loadSlack(cfg *WebhookConfig) error {
	cfg.Slack = &SlackWebhook{Secret: strings.TrimSpace(os.Getenv("ENVOY_SLACK_SIGNING_SECRET"))}
	return nil
}

func parseBodyBudget(raw string) (int64, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return bodybudget.DefaultBodyBudget, nil
	}
	budget, err := strconv.ParseInt(value, 10, 64)
	if err != nil || budget < 1 {
		return 0, fmt.Errorf("invalid %s %q: want a positive whole number of bytes, or unset for %d", BodyBudgetEnvVar, value, bodybudget.DefaultBodyBudget)
	}
	return budget, nil
}

// DescribeBodyBudget is the listener's start line for a body budget of limit bytes.
func DescribeBodyBudget(limit int64) string {
	return fmt.Sprintf("listener webhook body budget: %d bytes (%.1f MiB) held at once across every webhook route", limit, float64(limit)/(1<<20))
}
