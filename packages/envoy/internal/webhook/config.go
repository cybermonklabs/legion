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

// VerificationAppEnvVar names the Apps allowed to post Dispatch verification.
const VerificationAppEnvVar = contracts.VerificationAppEnvVar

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
	GitHub *GitHubWebhook
	Slack  *SlackWebhook
	// BodyBudget is the bytes of webhook body the listener holds at once across every route
	// (bodybudget.BodyBudget), from BodyBudgetEnvVar: positive whole bytes, bodybudget.DefaultBodyBudget
	// when unset or blank.
	BodyBudget int64
}

// GitHubWebhook holds GitHub-specific webhook configuration.
type GitHubWebhook struct {
	Secret         string
	MentionTrigger string
	// VerdictAppID is the verdict App's id, trimmed, from ENVOY_VERDICT_APP_ID or, while that is
	// unset or blank, its former name ENVOY_REVIEWER_APP_ID (envconf.Renamed): a `tester` or
	// `architect` run counts only from that App (contracts.ReviewerVerdictDecision), and its own
	// check suites are left out of the CI record. It is never empty: the github provider refuses a
	// start that sets neither.
	VerdictAppID string
	// MergeWindowAppID is the merge window's App id, trimmed, from ENVOY_MERGE_WINDOW_APP_ID: the
	// App that posts the `merge-window` and `Legion merge order` check runs, Dispatch's own App.
	// A window run of that App, when the listener writes it first, is marked as the window's own
	// (cistore.WithMergeWindowApp), and while a head's settlement waits on its verify answer it
	// takes no claim away. Empty where the variable is unset or blank, where the listener marks no
	// run. Only the listener may first mark a run; every writer preserves the stored mark for the
	// same CheckRunID, including an absent mark. A run first found by Dispatch stays ordinary.
	// The merge window's App is also the one App whose webhook may deliver a `status` the listener
	// publishes a copy of on GitHub's lane (WithStatusApp); empty, it publishes no status's copy.
	// A value that is not a GitHub App id refuses the start.
	MergeWindowAppID string
	// MergeBotAppID is the merge bot's App id, trimmed, from ENVOY_MERGE_BOT_APP_ID: the App that
	// posts the `merge-bot` check run. Such a run of that App, when the listener writes it first,
	// is marked the merge bot's own in the CI record (cistore.WithMergeBotApp), and re-arms no
	// settlement: the run passes only after the head's group passed. Empty where the variable is
	// unset or blank, where the listener marks no run. Every writer preserves the stored mark for
	// the same CheckRunID, as for MergeWindowAppID. A value that is not a GitHub App id refuses the
	// start.
	MergeBotAppID string
	// VerificationAppIDs lists the Apps allowed to post Dispatch verification.
	// Unset or blank makes new runs ordinary CI. A malformed ID refuses startup.
	// A later write of the same run preserves its stored mark regardless of this setting.
	VerificationAppIDs []string
	// RepositoryRenames is each repository GitHub renamed, as ENVOY_GITHUB_REPOSITORY_RENAMES
	// configures it: the listener publishes a copy of every envelope of the current repository
	// under the former name, so a session that subscribed before the rename keeps hearing about
	// it. The pair is one-way — a current name is published under its former name, never the
	// other way round — and the zero value configures none.
	RepositoryRenames ghrename.Renames
	// CILane is CILaneEnvVar set to "on": the listener creates the CI events stream and each
	// consumer its row declares when the hub lacks them, and the route stores each workflow_job and
	// workflow_run delivery there, after the GitHub lane's publish (WithCILane). Unset or blank, the
	// route takes workflow_job as any other event it does not record and publishes workflow_run on
	// the GitHub lane alone; any other value refuses the start.
	CILane bool
	// CICopies is CICopiesEnvVar set to "on": the route publishes the copy of each CI delivery on
	// GitHub's lane, GitHub's body whole on notifications.github.<owner>.<repo>.ci.<event>.<action>
	// (WithCICopies). Unset or blank, it publishes none, and each delivery publishes only its other
	// envelopes; any other value refuses the start. It is turned on only once every durable consumer
	// that covers the copies has a running reader, since a durable nobody reads holds them.
	CICopies bool
	// Bodies is BodiesEnvVar set to "on": each envelope of a non-CI kind the route publishes carries
	// GitHub's event and its body as GitHub sent it (github_event, github_body), or the marker of a
	// body too large for one message (github_body_omitted), beside its capped payload (WithBodies).
	// Unset or blank, the envelopes carry neither; any other value refuses the start.
	Bodies bool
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

// providers is every webhook provider ENVOY_WEBHOOKS takes. LoadWebhookConfig refuses any other
// name, so a provider is an entry here and nowhere else.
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
	// The verdict App's id, from ENVOY_VERDICT_APP_ID or, while that is unset or blank, its former
	// name ENVOY_REVIEWER_APP_ID. A value of ENVOY_VERDICT_APP_ID that is not a GitHub App's id
	// would match no App, so no verdict would be recorded and no suite left out without a word: it
	// refuses the start. A value of ENVOY_REVIEWER_APP_ID that is no App id is named at WARN and
	// matches no App: a running deployment may hold a value under that name that is no App id, and
	// refusing it would stop that listener at the upgrade.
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
	// The merge window's and the merge bot's App ids. A value that is not a GitHub App's id would
	// match no App, so every such run would take a waiting claim away without a word: it refuses
	// the start.
	mergeWindowAppID := strings.TrimSpace(os.Getenv(MergeWindowAppEnvVar))
	if mergeWindowAppID != "" && !contracts.IsGithubAppID(mergeWindowAppID) {
		return fmt.Errorf("%s %q is not a GitHub App id: a whole number above 0, with no leading zero", MergeWindowAppEnvVar, mergeWindowAppID)
	}
	mergeBotAppID := strings.TrimSpace(os.Getenv(MergeBotAppEnvVar))
	if mergeBotAppID != "" && !contracts.IsGithubAppID(mergeBotAppID) {
		return fmt.Errorf("%s %q is not a GitHub App id: a whole number above 0, with no leading zero", MergeBotAppEnvVar, mergeBotAppID)
	}
	verificationAppIDs, err := contracts.ParseVerificationAppIDs(os.Getenv(VerificationAppEnvVar))
	if err != nil {
		return err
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
		Secret:             strings.TrimSpace(os.Getenv("ENVOY_GITHUB_WEBHOOK_SECRET")),
		MentionTrigger:     trigger,
		VerdictAppID:       verdictAppID,
		MergeWindowAppID:   mergeWindowAppID,
		MergeBotAppID:      mergeBotAppID,
		VerificationAppIDs: verificationAppIDs,
		RepositoryRenames:  renames,
		CILane:             ciLane,
		CICopies:           ciCopies,
		Bodies:             bodies,
	}
	return nil
}

// onOrUnset reads the switch name: true for "on", false where it is unset or blank, and an error
// for any other value, which refuses the start.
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

// loadSlack reads the slack provider's configuration, its required variable already checked.
func loadSlack(cfg *WebhookConfig) error {
	cfg.Slack = &SlackWebhook{Secret: strings.TrimSpace(os.Getenv("ENVOY_SLACK_SIGNING_SECRET"))}
	return nil
}

// parseBodyBudget reads BodyBudgetEnvVar: unset or blank is bodybudget.DefaultBodyBudget, and otherwise a
// positive whole number of bytes. 0, a negative number or a word is refused naming the variable
// and the value, and the listener does not start: an operator who wrote a value meant a budget.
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
