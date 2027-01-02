package issuecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/sjawhar/envoy/internal/dispatchcli/subscribe"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
	"github.com/spf13/cobra"
)

const statedReason = "reason posted as a comment in the same write"

type issueUpdated = issues.Updated[advice.Advice]

type issueBefore struct {
	status string
	parent *string
}

func runIssueUpdate(ctx context.Context, x dispatchcli.Exec, args []string) error {
	cmd := x.Command()
	if err := refuseRetiredBlockedBy(cmd, true); err != nil {
		return err
	}
	ref, err := issueOperand("issue update", args)
	if err != nil {
		return err
	}
	if cmd.Flags().Changed("needs") || cmd.Flags().Changed("remove-needs") {
		return runNeedsChange(ctx, x, cmd, ref)
	}
	a, err := updateInput(x, cmd)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return updateDryRun(ctx, x, ref, a)
	}
	key, err := resolveIssue(ctx, x, ref)
	if err != nil {
		return err
	}
	if a.ended {
		return endedClose(ctx, x, key, a)
	}
	return ordinaryUpdate(ctx, x, key, a)
}

func updateInput(x dispatchcli.Exec, cmd *cobra.Command) (updateArgs, error) {
	flags := cmd.Flags()
	var a updateArgs
	var problems []string
	if problem := stdinOnce(cmd, "reason-file", "title-file", "components-json-file"); problem != "" {
		return a, clikit.Usage(problem)
	}
	if flags.Changed("status") {
		status, _ := flags.GetString("status")
		if !slices.Contains(issueStatuses, status) {
			problems = append(problems, fmt.Sprintf("--status %q is not a status: give one of %s", status, strings.Join(issueStatuses, ", ")))
		}
		a.status = &status
	}
	if flags.Changed("reason") || flags.Changed("reason-file") {
		reason, err := readText(x, cmd, "reason")
		if err != nil {
			return a, err
		}
		a.reason = &reason
	}
	a.foldedInto = optionalString(cmd, "folded-into")
	a.ended, _ = flags.GetBool("ended")
	a.includeChildren, _ = flags.GetBool("include-children")
	a.unlinkChildren, _ = flags.GetBool("unlink-children")
	if flags.Changed("title") || flags.Changed("title-file") {
		title, err := readText(x, cmd, "title")
		if err != nil {
			return a, err
		}
		if title == "" || units16(title) > contracts.IssueTitleMax {
			problems = append(problems, fmt.Sprintf("--title holds %d UTF-16 units; give 1 to 1,000", units16(title)))
		}
		a.title = &title
	}
	if flags.Changed("label") || flags.Changed("clear-labels") {
		a.labels = nonNilList(arrayFlag(cmd, "label"))
	}
	if flags.Changed("labels-add") || flags.Changed("clear-labels-add") {
		added := arrayFlag(cmd, "labels-add")
		problems = append(problems, labelList("labels-add", added)...)
		a.labelsAdd = nonNilList(added)
	}
	if flags.Changed("priority") {
		priority, _ := flags.GetInt("priority")
		if priority < 0 || priority > 3 {
			problems = append(problems, fmt.Sprintf("--priority is %d; give 0 (P0, highest) to 3 (P3, lowest)", priority))
		}
		a.priority = issues.Keep(priority)
	} else if flags.Changed("clear-priority") {
		a.priority = issues.Cleared[int]()
	}
	if flags.Changed("assignee") {
		assignee, _ := flags.GetString("assignee")
		a.assignee = issues.Keep(assignee)
	} else if flags.Changed("clear-assignee") {
		a.assignee = issues.Cleared[string]()
	}
	if flags.Changed("external-link") || flags.Changed("clear-external-links") {
		var links []string
		for _, link := range arrayFlag(cmd, "external-link") {
			if !slices.Contains(links, link) {
				links = append(links, link)
			}
		}
		if hasBlank(links) {
			problems = append(problems, "--external-link needs a value that is not empty")
		}
		a.externalLinks = nonNilList(links)
	}
	if a.removeExternalLink = optionalString(cmd, "remove-external-link"); a.removeExternalLink != nil && *a.removeExternalLink == "" {
		problems = append(problems, "--remove-external-link needs a value that is not empty")
	}
	a.route = optionalString(cmd, "route")
	a.parent = clearableFlag(cmd, "parent", "clear-parent")
	if flags.Changed("advance") || flags.Changed("clear-advances") {
		advances := arrayFlag(cmd, "advance")
		problems = append(problems, keyList("advance", advances, contracts.MaxIssueAdvances)...)
		a.advances = nonNilList(advances)
	}
	if flags.Changed("advances-revision") {
		revision, _ := flags.GetInt64("advances-revision")
		a.advancesRevision = &revision
	}
	if flags.Changed("expected-sequence") {
		sequence, _ := flags.GetInt64("expected-sequence")
		if sequence < 1 {
			problems = append(problems, fmt.Sprintf("--expected-sequence is %d; give the issue's last_seq, 1 or more", sequence))
		}
		a.expectedSequence = &sequence
	}
	if flags.Changed("components-json") || flags.Changed("components-json-file") {
		components, err := componentsInput(x, cmd)
		if err != nil {
			return a, err
		}
		a.components = components
	}
	a.repo = optionalString(cmd, "repo")
	a.dueDate = clearableFlag(cmd, "due-date", "clear-due-date")
	a.before = optionalString(cmd, "before")
	a.after = optionalString(cmd, "after")
	if len(problems) > 0 {
		return a, clikit.Usage(problems...)
	}
	if problem := issueUpdateProblem(a); problem != "" {
		return a, clikit.Usage(problem)
	}
	if problem := closingReasonProblem(a); problem != "" {
		return a, clikit.Usage(problem)
	}
	return a, nil
}

func clearableFlag(cmd *cobra.Command, name, clear string) issues.Clearable[string] {
	if cmd.Flags().Changed(name) {
		value, _ := cmd.Flags().GetString(name)
		if value == "" {
			return issues.Cleared[string]()
		}
		return issues.Keep(value)
	}
	if cmd.Flags().Changed(clear) {
		return issues.Cleared[string]()
	}
	return issues.Clearable[string]{}
}

func readIssueQuery(children bool) url.Values {
	query := issues.IssueReadV2Query{Exclude: []string{"artifacts"}}
	if children {
		query.Include = []string{"children"}
	}
	return query.Values()
}

func ordinaryUpdate(ctx context.Context, x dispatchcli.Exec, key string, a updateArgs) error {
	var before issues.UpdateBasis
	if _, err := x.Step(ctx, "read-issue", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: readIssueQuery(len(a.options()) > 0)}, &before); err != nil {
		return err
	}
	if a.advances != nil && !before.AdvancesRevision.Set {
		return unsent(fmt.Sprintf("Dispatch read %s without its advances: this Dispatch server predates priorities, so nothing was sent; upgrade the server", key))
	}
	if a.dueDate.Set && !before.DueDate.Set {
		return unsent(fmt.Sprintf("Dispatch read %s without its due date: this Dispatch server predates due dates, so nothing was sent; upgrade the server", key))
	}
	var remaining *[]issues.IssueExternalLink
	if a.removeExternalLink != nil {
		kept := slices.DeleteFunc(slices.Clone(before.ExternalLinks), func(link issues.IssueExternalLink) bool { return link.URL == *a.removeExternalLink })
		if len(kept) == len(before.ExternalLinks) {
			return clikit.Failure(clikit.Problem{Code: "EXTERNAL_LINK_NOT_LINKED", Detail: fmt.Sprintf("%s is not linked from %s. Nothing was sent.", *a.removeExternalLink, key), Applied: clikit.AppliedNo})
		}
		remaining = &kept
	}
	fence := a.expectedSequence
	if fence == nil && a.removeExternalLink != nil {
		if before.LastSeq < 1 {
			return clikit.Failure(clikit.Problem{Code: "ISSUE_SEQUENCE_MISSING", Applied: clikit.AppliedNo,
				Detail: fmt.Sprintf("Dispatch read %s without a valid last_seq. Nothing was sent. Upgrade the server or use --expected-sequence from your own read.", key)})
		}
		fence = &before.LastSeq
	}
	if a.labels != nil {
		if problems := labelProblems(*a.labels, exemptOwn(ownRepoLabel(before.Labels, before.ExternalLinks))); len(problems) > 0 {
			return clikit.Usage(problems...)
		}
	}
	issuesBefore := map[string]issueBefore{key: {status: before.Status, parent: before.Parent}}
	if options := a.options(); len(options) > 0 {
		if before.Children != nil {
			for _, child := range *before.Children {
				issuesBefore[child.Key] = issueBefore{status: child.Status, parent: &key}
			}
		}
		if a.includeChildren {
			rows, err := projectIssues(ctx, x, before.Project)
			if err != nil {
				return err
			}
			for _, row := range rows {
				issuesBefore[row.Key] = issueBefore{status: row.Status, parent: row.Parent}
			}
		}
	}
	linked := make([]string, 0, len(before.ExternalLinks))
	for _, link := range before.ExternalLinks {
		linked = append(linked, link.URL)
	}
	var newLinks []string
	if a.externalLinks != nil {
		for _, link := range *a.externalLinks {
			if !slices.Contains(linked, link) {
				newLinks = append(newLinks, link)
			}
		}
	}
	sent := remaining
	if sent == nil && a.externalLinks != nil {
		links := []issues.IssueExternalLink{}
		if len(*a.externalLinks) > 0 {
			links = append(slices.Clone(before.ExternalLinks), linksOf(newLinks)...)
		}
		sent = &links
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	fold := a.foldedInto != nil
	fields := issues.UpdateInput{
		Title: a.title, Labels: a.labels, LabelsAdd: a.labelsAdd, Priority: a.priority, Assignee: a.assignee, Route: a.route,
		ExternalLinks: sent, Parent: a.parent, Advances: a.advances, Components: a.components, DueDate: a.dueDate,
	}
	if a.advances != nil {
		fields.AdvancesRevision = a.advancesRevision
	}
	if a.repo != nil {
		fields.Repo = issues.Keep(*a.repo)
		if *a.repo == "" {
			fields.Repo = issues.Cleared[string]()
		}
	}
	if a.before != nil || a.after != nil {
		fields.Rank = &issues.Rank{Before: a.before, After: a.after}
	}
	if fold {
		fields.Status, fields.FoldedInto, fields.FoldReason = a.status, a.foldedInto, a.reason
	}
	writesFields := fold || len(a.patchFields()) > 0
	stateWrite := a.status != nil && !fold
	var after *issueUpdated
	var bodies [][]byte
	if writesFields {
		fields.ExpectedSeq, fields.Actor = fence, actor
		updated := new(issueUpdated)
		answer, err := x.Step(ctx, "update-issue", dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: fields}, updated)
		if err != nil {
			return updateRefusal(err, key, a, newLinks)
		}
		if err := refuseUnsaved("updated", key, a.repo, a.dueDate, updated.Repo, updated.DueDate); err != nil {
			return err
		}
		after, bodies = updated, append(bodies, answer.Body)
	}
	var state *issues.StateChanged
	if stateWrite {
		change := issues.StateInput{State: *a.status, ExpectedSeq: fence, IncludeChildren: a.includeChildren, UnlinkChildren: a.unlinkChildren, Actor: actor}
		if a.done() {
			change.Reason = a.reason
		}
		if after != nil {
			change.ExpectedSeq = nil
			if fence != nil {
				change.ExpectedSeq = after.LastSeq
			}
		}
		state = new(issues.StateChanged)
		answer, err := x.Step(ctx, "set-state", dispatchcli.StepInput{Path: map[string]string{"key": key}, Body: change}, state)
		if err != nil {
			return err
		}
		bodies = append(bodies, answer.Body)
	}
	named := key
	if after != nil && after.Key != "" {
		named = after.Key
	}
	suffix := subscribe.NotSubscribed(ctx, x, subscribe.IssueTopic(named))
	namedLine := func(status string) string {
		var changes []string
		if stateWrite {
			if a.done() {
				changes = append(changes, statedReason)
			}
			changes = append(changes, fmt.Sprintf("status %s -> %s", before.Status, status))
		}
		if after != nil {
			changes = append(changes, fieldChanges(before, *after, a, newLinks)...)
		}
		return fmt.Sprintf("%s: %s%s", named, strings.Join(changes, "; "), suffix)
	}
	var lines []string
	if state != nil {
		lines = stateLines(key, namedLine, state.Issue.Status, issuesBefore, state.Changed)
	} else {
		lines = []string{namedLine("")}
	}
	if after != nil {
		lines = append(lines, advice.Lines("dispatch_issue_update", named, after.Advice, advice.Options{SetsStatus: a.status != nil})...)
	}
	return x.Print(clikit.Resource, bodies[len(bodies)-1], recipients.Append(strings.Join(lines, "\n"), bodies...))
}

func fieldChanges(before issues.UpdateBasis, after issueUpdated, a updateArgs, newLinks []string) []string {
	var changes []string
	if a.foldedInto != nil {
		changes = append(changes, fmt.Sprintf("status %s -> %s", before.Status, after.Status), "folded into dispatch://"+*a.foldedInto)
	}
	if a.title != nil {
		changes = append(changes, fmt.Sprintf("title %q", after.Title))
	}
	if a.labels != nil || a.labelsAdd != nil {
		switch {
		case len(after.Labels) > 0:
			changes = append(changes, "labels "+strings.Join(after.Labels, ", "))
		case a.labels == nil:
			changes = append(changes, "labels none")
		default:
			changes = append(changes, "labels cleared")
		}
	}
	if a.priority.Set {
		changes = append(changes, cleared(after.Priority, "priority cleared", func(p int) string { return fmt.Sprintf("priority -> P%d", p) }))
	}
	if a.assignee.Set {
		changes = append(changes, cleared(after.Assignee.Value, "assignee cleared", func(s string) string { return "assignee -> " + s }))
	}
	if a.before != nil || a.after != nil {
		var places []string
		if a.after != nil {
			places = append(places, "after "+*a.after)
		}
		if a.before != nil {
			places = append(places, "before "+*a.before)
		}
		changes = append(changes, "rank -> "+strings.Join(places, ", "))
	}
	count := fmt.Sprintf("(%d links)", len(after.ExternalLinks))
	if len(after.ExternalLinks) == 1 {
		count = "(1 link)"
	}
	if a.externalLinks != nil {
		switch {
		case len(*a.externalLinks) == 0:
			changes = append(changes, "external links cleared")
		case len(newLinks) == 0:
			changes = append(changes, fmt.Sprintf("already linked %s %s", strings.Join(*a.externalLinks, ", "), count))
		default:
			changes = append(changes, fmt.Sprintf("linked %s %s", strings.Join(newLinks, ", "), count))
		}
	}
	if a.removeExternalLink != nil {
		changes = append(changes, fmt.Sprintf("unlinked %s %s", *a.removeExternalLink, count))
	}
	if a.route != nil {
		changes = append(changes, cleared(after.Route, "route cleared", func(s string) string { return "route " + s }))
	}
	if a.parent.Set {
		changes = append(changes, cleared(after.Parent, "parent cleared", func(s string) string { return "parent -> " + s }))
	}
	if a.advances != nil {
		var stated []string
		for _, advance := range after.Advances {
			if !advance.Inherited {
				stated = append(stated, advance.ID)
			}
		}
		if len(stated) == 0 {
			changes = append(changes, "advances cleared")
		} else {
			changes = append(changes, "advances "+strings.Join(stated, ", "))
		}
	}
	if a.components != nil {
		changes = append(changes, componentsChange(a.components, after.Components))
	}
	if a.repo != nil {
		resolved := "none"
		if after.ResolvedRepo != nil {
			resolved = *after.ResolvedRepo
		}
		changes = append(changes, cleared(after.Repo.Value, "repo cleared (resolves to "+resolved+")", func(s string) string { return "repo -> " + s }))
	}
	if a.dueDate.Set {
		changes = append(changes, cleared(after.DueDate.Value, "due date cleared", func(s string) string { return "due date -> " + s }))
	}
	return changes
}

func cleared[T any](value *T, none string, set func(T) string) string {
	if value == nil {
		return none
	}
	return set(*value)
}

func componentsChange(input []byte, after issues.Components) string {
	var sent issues.Components
	_ = json.Unmarshal(input, &sent)
	switch sent.Mode {
	case "explicit":
		return "components -> explicit [" + strings.Join(after.IDs, ", ") + "]"
	case "none":
		reason := ""
		if after.Reason != nil {
			reason = *after.Reason
		} else if sent.Reason != nil {
			reason = *sent.Reason
		}
		return "components -> none (" + reason + ")"
	case "inherit":
		return "components -> inherit"
	}
	return "components -> " + sent.Mode
}

func stateLines(named string, namedLine func(string) string, status string, before map[string]issueBefore, changed []issues.StateChange) []string {
	change := func(entry issues.StateChange) string {
		was, known := before[entry.Key]
		if entry.Key != named && entry.Parent == nil && known && was.parent != nil && *was.parent == named {
			return "unlinked from " + named
		}
		if !known {
			return "status -> " + entry.Status
		}
		return fmt.Sprintf("status %s -> %s", was.status, entry.Status)
	}
	var lines []string
	seen := false
	for _, entry := range changed {
		if entry.Key == named {
			lines, seen = append(lines, namedLine(entry.Status)), true
			continue
		}
		lines = append(lines, entry.Key+": "+change(entry))
	}
	if !seen {
		lines = append(lines, namedLine(status))
	}
	return lines
}

func projectIssues(ctx context.Context, x dispatchcli.Exec, project string) ([]issues.IssueRow, error) {
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[issues.IssueRow], error) {
		var page dispatchwire.Page[issues.IssueRow]
		_, err := x.Step(ctx, "list-issue", dispatchcli.StepInput{Query: issues.ListPageQuery{Project: project, Limit: limit, Offset: offset}.Values()}, &page)
		return wholelist.Page[issues.IssueRow]{Items: page.Items, Total: &page.Total}, err
	}
	return wholelist.Read(ctx, read, func(row issues.IssueRow) string { return row.Key }, wholelist.KeptChanging)
}

func linksOf(urls []string) []issues.IssueExternalLink {
	links := make([]issues.IssueExternalLink, 0, len(urls))
	for _, link := range urls {
		links = append(links, issues.IssueExternalLink{URL: link})
	}
	return links
}

func updateRefusal(err error, key string, a updateArgs, newLinks []string) error {
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) {
		return err
	}
	if a.foldedInto != nil && a.expectedSequence != nil && remote.Outcome == dispatchclient.Unknown {
		return withClause(err, fmt.Sprintf("the fold may already have taken effect. To recover the answer, repeat the same fold with --expected-sequence %d", *a.expectedSequence))
	}
	var taken, revision string
	if remote.Problem.Status == 500 && len(newLinks) > 0 {
		taken = fmt.Sprintf("one of %s may already be linked from another issue (a URL links exactly one issue)", strings.Join(newLinks, ", "))
	}
	if remote.Problem.Status == 409 && remote.Problem.Code == "ADVANCES_REVISION" {
		held := "<the revision named above>"
		message := remote.Problem.Detail
		if message == "" {
			message = remote.Problem.Error
		}
		if match := trailingNumber.FindStringSubmatch(message); match != nil {
			held = match[1]
		}
		revision = fmt.Sprintf("read the issue with dispatch read %s, then send the whole set you mean with --advances-revision %s", key, held)
	}
	return withClause(err, taken, revision)
}

var trailingNumber = regexp.MustCompile(`(\d+)\D*$`)

func withClause(err error, clauses ...string) error {
	var remote *dispatchclient.Error
	if !errors.As(err, &remote) {
		return err
	}
	var kept []string
	for _, clause := range clauses {
		if clause != "" {
			kept = append(kept, clause)
		}
	}
	if len(kept) == 0 {
		return err
	}
	suffix := strings.Join(kept, "; ")
	copied := *remote
	detail := copied.Problem.Detail
	if detail == "" {
		detail = copied.Problem.Error
	}
	if strings.HasSuffix(detail, ".") || strings.HasSuffix(detail, "!") || strings.HasSuffix(detail, "?") {
		first := []rune(suffix)
		first[0] = unicode.ToUpper(first[0])
		detail += " " + string(first)
	} else {
		detail += "; " + suffix
	}
	copied.Problem.Detail = detail
	return &copied
}

func unsent(detail string) error {
	return clikit.Failure(clikit.Problem{Code: "SERVER_TOO_OLD", Detail: detail, Applied: clikit.AppliedNo})
}
