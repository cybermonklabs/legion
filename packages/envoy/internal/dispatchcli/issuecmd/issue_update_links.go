package issuecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
	"github.com/spf13/cobra"
)

type needsChange struct {
	flag, member, tool string
	changed, unchanged string
	keys               []string
	added              bool
	otherFlag          string
}

func needsChangeOf(cmd *cobra.Command) needsChange {
	if cmd.Flags().Changed("needs") {
		return needsChange{flag: "--needs", member: "needs_add", tool: "dispatch_issue_blocker_add", changed: "added", unchanged: "already blocked by", keys: arrayFlag(cmd, "needs"), added: true, otherFlag: "--remove-needs"}
	}
	return needsChange{flag: "--remove-needs", member: "needs_remove", tool: "dispatch_issue_blocker_remove", changed: "removed", unchanged: "not blocked by", keys: arrayFlag(cmd, "remove-needs"), otherFlag: "--needs"}
}

func runNeedsChange(ctx context.Context, x dispatchcli.Exec, cmd *cobra.Command, ref string) error {
	change := needsChangeOf(cmd)
	var others []string
	for _, name := range updateFieldFlags {
		if cmd.Flags().Changed(name) {
			others = append(others, "--"+name)
		}
	}
	if cmd.Flags().Changed(strings.TrimPrefix(change.otherFlag, "--")) {
		others = append([]string{change.otherFlag}, others...)
	}
	if len(others) > 0 {
		return clikit.Usage(fmt.Sprintf("%s goes alone: it changes only the blocked-by links it names, so send %s in a call of its own", change.flag, strings.Join(others, ", ")))
	}
	var keys []string
	for _, key := range change.keys {
		if !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	if problems := keyList(strings.TrimPrefix(change.flag, "--"), keys, contracts.MaxIssueBlockers); len(problems) > 0 {
		return clikit.Usage(problems...)
	}
	body := issues.UpdateInput{}
	if change.added {
		body.NeedsAdd = &keys
	} else {
		body.NeedsRemove = &keys
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return printDryRun(x, map[string]any{"issue": ref, change.member: keys})
	}
	key, err := resolveIssue(ctx, x, ref)
	if err != nil {
		return err
	}
	body.Actor = actor
	var after issueUpdated
	answer, err := x.Step(ctx, "update-issue", dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: body}, &after)
	if err != nil {
		return err
	}
	if after.NeedsChange == nil {
		return clikit.Failure(clikit.Problem{Code: "SERVER_TOO_OLD", Applied: clikit.AppliedYes, Detail: fmt.Sprintf(
			"Dispatch answered %s without needs_change: this Dispatch server is older than dispatch issue update %s and did not take %s, so the links of %s did not change; upgrade the server",
			after.Key, change.flag, change.member, after.Key)})
	}
	links := after.BlockedBy
	if after.Needs != nil {
		links = *after.Needs
	}
	moved := after.NeedsChange.Removed
	if change.added {
		moved = after.NeedsChange.Added
	}
	var unchanged []string
	for _, key := range keys {
		if !slices.Contains(moved, key) {
			unchanged = append(unchanged, key)
		}
	}
	slices.Sort(unchanged)
	parts := []string{"blocked by " + listOrNone(links), change.changed + " " + listOrNone(moved)}
	if len(unchanged) > 0 {
		parts = append(parts, change.unchanged+" "+strings.Join(unchanged, ", "))
	}
	lines := []string{fmt.Sprintf("%s: %s%s", after.Key, strings.Join(parts, "; "), subscribe.NotSubscribed(ctx, x, subscribe.IssueTopic(after.Key)))}
	lines = append(lines, advice.Lines(change.tool, after.Key, after.Advice, advice.Options{})...)
	return x.Print(clikit.Resource, answer.Body, recipients.Append(strings.Join(lines, "\n"), answer.Body))
}

var updateFieldFlags = []string{
	"status", "reason", "reason-file", "folded-into", "ended", "include-children", "unlink-children", "title", "title-file",
	"label", "clear-labels", "labels-add", "clear-labels-add", "priority", "clear-priority", "assignee", "clear-assignee",
	"external-link", "clear-external-links", "remove-external-link", "route", "parent", "clear-parent", "advance",
	"clear-advances", "advances-revision", "expected-sequence", "components-json", "components-json-file", "repo",
	"due-date", "clear-due-date", "before", "after",
}

func listOrNone(keys []string) string {
	if len(keys) == 0 {
		return "none"
	}
	return strings.Join(keys, ", ")
}

var githubIssueURL = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/issues/[0-9]+$`)

var ownLabelForm = regexp.MustCompile(`^repo:[^/]+/[^/]+$`)

func repoLabelKey(label string) string {
	var out strings.Builder
	for _, r := range label {
		if r == '\u0130' {
			out.WriteRune('i')
		} else {
			out.WriteString(strings.ToLower(string(r)))
		}
	}
	return out.String()
}

func labelKey(label string) string { return repoLabelKey(strings.TrimSpace(label)) }

func ownRepoLabel(labels []string, links []issues.IssueExternalLink) string {
	linked := map[string]bool{}
	for _, link := range links {
		if match := githubIssueURL.FindStringSubmatch(link.URL); match != nil {
			linked[repoLabelKey("repo:"+match[1])] = true
		}
	}
	for _, label := range labels {
		if key := repoLabelKey(label); linked[key] {
			return key
		}
	}
	return ""
}

func exemptOwn(own string) func(string) bool {
	return func(key string) bool { return own != "" && key == own }
}

func labelProblems(labels []string, exempt func(string) bool) []string {
	var problems []string
	others := 0
	for i, label := range labels {
		if exempt(labelKey(label)) {
			continue
		}
		others++
		text := strings.TrimSpace(label)
		item := fmt.Sprintf("--label[%d]", i)
		switch n := units16(text); {
		case text == "":
			problems = append(problems, item+" must not be blank")
		case n > contracts.IssueLabelMax:
			problems = append(problems, fmt.Sprintf("%s is %d characters over the %d-character limit (%d/%d)", item, n-contracts.IssueLabelMax, contracts.IssueLabelMax, n, contracts.IssueLabelMax))
		}
	}
	if others > contracts.MaxIssueLabels {
		problems = append(problems, fmt.Sprintf("--label has %d items; the limit is %d", others, contracts.MaxIssueLabels))
	}
	return problems
}

func updateDryRun(ctx context.Context, x dispatchcli.Exec, ref string, a updateArgs) error {
	if a.labels != nil && len(labelProblems(*a.labels, func(string) bool { return false })) > 0 {
		var read issues.UpdateBasis
		key, err := resolveIssue(ctx, x, ref)
		if err == nil {
			_, err = x.Step(ctx, "read-issue", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: issues.IssueReadV2Query{Exclude: []string{"artifacts"}}.Values()}, &read)
		}
		if err == nil {
			if problems := labelProblems(*a.labels, exemptOwn(ownRepoLabel(read.Labels, read.ExternalLinks))); len(problems) > 0 {
				return clikit.Usage(problems...)
			}
		} else {
			unread := func(then string) string {
				return fmt.Sprintf("the dry run could not read %s: %s %s", ref, endedSentence(err.Error()), then)
			}
			canBeOwn := func(key string) bool { return ownLabelForm.MatchString(key) }
			if certain := labelProblems(*a.labels, canBeOwn); len(certain) > 0 {
				return clikit.Usage(append(certain, unread("It checked no repo:owner/name label, since the issue's own is exempt from the limits."))...)
			}
			fits := ""
			for _, label := range *a.labels {
				if own := labelKey(label); canBeOwn(own) && len(labelProblems(*a.labels, exemptOwn(own))) == 0 {
					fits = own
					break
				}
			}
			if fits == "" {
				return clikit.Usage(unread("The call refuses these labels, since it exempts one repo: label at most."))
			}
			x.Warn("dispatch: warning: " + unread(fmt.Sprintf("The call refuses these labels unless %s is the issue's own repository label.", fits)))
		}
	}
	return printDryRun(x, dryRunArgs(ref, a))
}

func endedSentence(text string) string {
	if strings.HasSuffix(text, ".") || strings.HasSuffix(text, "!") || strings.HasSuffix(text, "?") {
		return text
	}
	return text + "."
}

func dryRunArgs(ref string, a updateArgs) map[string]any {
	args := map[string]any{"issue": ref}
	set := func(name string, present bool, value any) {
		if present {
			args[name] = value
		}
	}
	set("status", a.status != nil, a.status)
	set("reason", a.reason != nil, a.reason)
	set("folded_into", a.foldedInto != nil, a.foldedInto)
	set("ended", a.ended, true)
	set("include_children", a.includeChildren, true)
	set("unlink_children", a.unlinkChildren, true)
	set("title", a.title != nil, a.title)
	set("labels", a.labels != nil, a.labels)
	set("labels_add", a.labelsAdd != nil, a.labelsAdd)
	set("priority", a.priority.Set, a.priority)
	set("assignee", a.assignee.Set, a.assignee)
	set("external_links", a.externalLinks != nil, a.externalLinks)
	set("remove_external_link", a.removeExternalLink != nil, a.removeExternalLink)
	set("route", a.route != nil, a.route)
	set("parent", a.parent.Set, a.parent)
	set("advances", a.advances != nil, a.advances)
	set("advances_revision", a.advancesRevision != nil, a.advancesRevision)
	set("expected_sequence", a.expectedSequence != nil, a.expectedSequence)
	set("components", a.components != nil, json.RawMessage(a.components))
	set("repo", a.repo != nil, a.repo)
	set("due_date", a.dueDate.Set, a.dueDate)
	set("before", a.before != nil, a.before)
	set("after", a.after != nil, a.after)
	return args
}
