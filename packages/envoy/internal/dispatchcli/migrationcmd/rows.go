package migrationcmd

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
)

const (
	messageNote         = "Runs as today until INFRA-9373 release 1 serves every production replica."
	envoyCredentialNote = "Runs as today until the Bash envoy is gone."
	deliveryRankNote    = "It has no new form: only Legion's daemon asks this, through the route itself."
	specSourceNote      = "It has no new form: INFRA-10507 deletes it with its table and writes its refusal."
	startStateNote      = "It has no new form: dispatch read KEY prints why the issue waits."
)

func form(words string) string {
	if words == "" {
		return "dispatch"
	}
	return "dispatch " + words
}

func forms(words []string) []string {
	out := make([]string, 0, len(words))
	for _, w := range words {
		out = append(out, form(w))
	}
	return out
}

func retired(old string, new ...string) clikit.MigrationRow {
	return clikit.MigrationRow{Old: form(old), Class: clikit.MigrationRetired, New: forms(new)}
}

func split(old string, new ...string) clikit.MigrationRow {
	return clikit.MigrationRow{Old: form(old), Class: clikit.MigrationSplit, New: forms(new)}
}

func unchanged(old string) clikit.MigrationRow {
	return clikit.MigrationRow{Old: form(old), Class: clikit.MigrationUnchanged}
}

func noted(row clikit.MigrationRow, note string) clikit.MigrationRow {
	row.Note = note
	return row
}

var commandRows = []clikit.MigrationRow{
	retired("issue", "issue create"),
	retired("issue-update", "issue update KEY"),
	retired("issue blocker add", "issue update KEY --needs KEY2"),
	retired("issue blocker remove", "issue update KEY --remove-needs KEY2"),
	split("claim", "issue claim KEY", "issue release KEY"),
	retired("ask", "ask create"),
	retired("edit-ask", "ask update ID"),
	retired("resolve-ask", "ask resolve ID"),
	retired("answer", "ask answer ID"),
	retired("resolve-comment", "comment resolve ID"),
	retired("reopen-comment", "comment reopen ID"),
	split("follow", "ask follow ID", "comment follow ID"),
	split("unfollow", "ask unfollow ID", "comment unfollow ID"),
	retired("followers", "follower list --comment ID", "follower list --issue KEY"),
	split("comment", "comment create", "comment reply ID", "ask reply ID"),
	retired("suggest", "comment suggest"),
	retired("accept-suggestion", "comment accept ID"),
	retired("reject-suggestion", "comment reject ID"),
	retired("edit-comment", "comment update ID"),
	retired("delete-comment", "comment delete ID"),
	noted(split("message", "comment create", "comment reply ID"), messageNote),
	noted(retired("edit-message", "comment update ID"), messageNote),
	noted(retired("delete-message", "comment delete ID"), messageNote),
	noted(split("send-to-agent", "comment create --session ID --delivery MODE", "comment reply ID --delivery MODE"), messageNote+" MODE is btw, aside or steer."),
	retired("doc-edit", "artifact edit REF"),
	noted(retired("doc-read", "read REF", "read REF@vN", "read KEY/spec"), "With an issue or with no target, the refusal names dispatch read KEY/spec."),
	noted(retired("doc-read REF", "read REF", "read KEY/spec"), "With an issue key as REF, the refusal names dispatch read KEY/spec."),
	noted(retired("spec-form", "artifact check REF", "artifact check REF@vN", "artifact check KEY"), "dispatch artifact check KEY checks the spec and the Verification document together."),
	retired("request-approval", "approval-request create"),
	retired("plan-approve", "artifact approve KEY/plan@vN"),
	noted(retired("parent-approve", "artifact approve KEY/spec@vN KEY/artifact/verification-md@vN"), "Give --divides and --carries."),
	retired("review", "artifact review REF@vN"),
	split("result", "result record", "result retract ID"),
	retired("deploy", "deploy record"),
	retired("deploys", "deploy list"),
	retired("merge-bot-shadow", "merge-bot shadow view --repo R --day D"),
	retired("merge-bot-staging", "merge-bot staging list --repo R --day D"),
	retired("results", "result list"),
	retired("artifact", "artifact upload"),
	retired("artifact-delete", "artifact delete REF"),
	retired("artifact-restore", "artifact restore REF"),
	retired("artifact-rename", "artifact update REF --name NAME"),
	retired("read --issue KEY", "read KEY"),
	retired("read --project KEY", "read KEY"),
	retired("read --artifact SLUG", "read KEY/artifact/SLUG"),
	retired("read --issue KEY --artifact SLUG", "read KEY/artifact/SLUG"),
	retired("read --project KEY --artifact SLUG", "read KEY/artifact/SLUG"),
	retired("read --ref REF", "read REF"),
	retired("read --message ID", "read ID"),
	retired("read --comment ID", "read ID"),
	unchanged("read REF"),
	unchanged("search --query TEXT"),
	unchanged("search WORDS"),
	unchanged("related --project KEY"),
	split("config", "setting list", "setting view SETTING", "setting set SETTING VALUE", "setting delete SETTING"),
	retired("next-issue", "issue list --project KEY --ready"),
	noted(retired("delivery-rank", "issue list --sort delivery_rank --key KEY"), "Give --key once for each issue key, at most 250 different keys."),
	noted(retired("delivery-rank --project KEY"), deliveryRankNote),
	retired("issues", "issue list"),
	retired("project", "project create"),
	retired("projects", "project list"),
	retired("priorities", "priority list"),
	retired("architecture-sync", "architecture sync"),
	retired("architecture-source", "architecture source list --project KEY"),
	noted(retired("spec-source"), specSourceNote),
	retired("open-asks", "ask list [--project KEY]"),
	retired("answers", "answer list"),
	retired("whoami", "auth view"),
	retired("limits", "limit list"),
	unchanged("api --path PATH"),
	retired("handoff-write", "handoff record"),
	retired("handoff-read", "read KEY/handoff/PHASE", "read KEY/handoff/PHASE@vN"),
	retired("steps", "step list"),
	retired("plans", "issue list --project KEY --status done --plans"),
	retired("inbox", "inbox view"),
	retired("lens", "api --path /api/v2/issues/KEY/lenses --method POST"),
	retired("finding", "api --path /api/v2/issues/KEY/nodes/NODE/findings --method POST"),
	retired("risk", "api --path /api/v2/issues/KEY/risks --method POST"),
	retired("constraint", "api --path /api/v2/issues/KEY/constraints --method POST"),
	retired("constraints", "api --path /api/v2/issues/KEY/constraints"),
	retired("pointer", "api --path /api/v2/issues/KEY/nodes/NODE/pointers --method POST"),
	split("requirement", "statement create --issue KEY --under REF", "statement update NODE", "statement delete NODE"),
	split("check", "check create --issue KEY --serves REF...", "check update NODE", "check delete NODE"),
	retired("lenses", "api --path /api/v2/lenses?on=NODE"),
	retired("state", "api --path /api/v2/issues/KEY/nodes/NODE/state --method PUT"),
	noted(retired("settle", "api --path /api/v2/issues/KEY/nodes/NODE/state --method PUT"), "The body sets the state settled."),
	retired("proposed", "api --path /api/v2/issues/KEY/nodes?state=proposed"),
	retired("premortem-convert", "api --path /api/v1/issues/KEY/artifacts/SLUG/premortem-convert --method POST"),
	retired("proxy", "proxy serve -- COMMAND"),
	retired("login", "auth login"),
	noted(retired("envoy-credential", "envoy-request sign --method M --url U [--session S]"), envoyCredentialNote),
	noted(retired("start-state"), startStateNote),
	retired("result --project KEY", "result record --project KEY"),
	unchanged(""),
	unchanged("--help"),
}

var milestoneRows = []clikit.MigrationRow{
	split("milestone", "milestone list --issue KEY", "milestone set ID --issue KEY", "milestone close ID", "milestone reopen ID", "milestone update ID --due-date DAY", "milestone delete ID"),
	unchanged("milestone list --issue KEY"),
	retired("milestone set --id ID", "milestone set ID --issue KEY"),
	retired("milestone done --id ID", "milestone close ID"),
	retired("milestone reopen --id ID", "milestone reopen ID"),
	retired("milestone due --id ID", "milestone update ID --due-date DAY"),
	retired("milestone remove --id ID", "milestone delete ID"),
}

const (
	includeParentNote = "Dispatch ignores include_parent in status-change requests. Reopening an issue moves its closed ancestors in listed projects to in_progress, so send the status change without it."
	needsNote         = "Give the flag once for each key: no flag replaces the whole list."
)

var flagRows = []clikit.MigrationRow{
	retired("issue --blocked-by KEY2", "issue create --needs KEY2"),
	noted(retired("issue --clear-blocked-by", "issue update KEY --remove-needs KEY2"), needsNote),
	noted(retired("issue-update --blocked-by KEY2", "issue update KEY --needs KEY2", "issue update KEY --remove-needs KEY2"), needsNote),
	noted(retired("issue-update --clear-blocked-by", "issue update KEY --remove-needs KEY2"), needsNote),
	noted(retired("issue-update --include-parent", "issue update KEY"), includeParentNote),
	noted(retired("issue-update --no-include-parent", "issue update KEY"), includeParentNote),
	retired("claim --release", "issue release KEY"),
	retired("follow --ask ID", "ask follow ID"),
	retired("follow --comment ID", "comment follow ID"),
	retired("unfollow --ask ID", "ask unfollow ID"),
	retired("unfollow --comment ID", "comment unfollow ID"),
	retired("followers --comment ID", "follower list --comment ID"),
	retired("followers --issue KEY", "follower list --issue KEY"),
	retired("comment --reply-to ID", "comment reply ID"),
	retired("comment --reply-to-ask ID", "ask reply ID"),
	noted(retired("message --in-reply-to ID", "comment reply ID"), messageNote),
	noted(retired("send-to-agent --in-reply-to ID", "comment reply ID --delivery MODE"), messageNote+" MODE is btw, aside or steer."),
	retired("plan-approve --artifact SLUG", "artifact approve KEY/artifact/SLUG@vN"),
	retired("result --retract ID", "result retract ID"),
	retired("results --no-reads", "result list --reads=false"),
	retired("issues --updated-since TIME", "issue list --updated-from TIME"),
	retired("plans --since TIME", "issue list --project KEY --status done --plans --closed-since TIME"),
	retired("plans --until TIME", "issue list --project KEY --status done --plans --closed-until TIME"),
	retired("config list", "setting list"),
	retired("config get SETTING", "setting view SETTING"),
	retired("config set SETTING VALUE", "setting set SETTING VALUE"),
	retired("config unset SETTING", "setting delete SETTING"),
	retired("config set default-assignee VALUE", "project update KEY --default-assignee VALUE"),
	retired("config unset default-assignee", "project update KEY --default-assignee VALUE"),
	retired("config set default-repository VALUE", "project update KEY --default-repository VALUE"),
	retired("config unset default-repository", "project update KEY --default-repository VALUE"),
	retired("config set proven-sessions VALUE", "project update KEY --proven-sessions VALUE"),
	retired("config unset proven-sessions", "project update KEY --proven-sessions VALUE"),
	retired("requirement --node NODE", "statement update NODE"),
	retired("requirement --node NODE --delete", "statement delete NODE"),
	retired("check --node NODE", "check update NODE"),
	retired("check --node NODE --delete", "check delete NODE"),
}

type twinGroup struct {
	old    string
	forms  []string
	inline [][2]string
	item   map[string][]string
	note   string
}

func placeholder(flag string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimPrefix(flag, "--"), "-", "_"))
}

func withFlag(base, words string) string {
	if flag := strings.Fields(words)[0]; slices.Contains(strings.Fields(base), flag) {
		return base
	}
	return base + " " + words
}

func (g twinGroup) rows() []clikit.MigrationRow {
	var rows []clikit.MigrationRow
	for _, pair := range g.inline {
		words := pair[1]
		if words == "" {
			words = pair[0] + " " + placeholder(pair[0])
		}
		var new []string
		for _, base := range g.forms {
			new = append(new, withFlag(base, words))
		}
		rows = append(rows, retired(g.old+" "+pair[0]+"-file PATH", new...))
	}
	for _, flag := range slices.Sorted(maps.Keys(g.item)) {
		row := retired(g.old+" "+flag+"-file PATH", g.item[flag]...)
		if len(row.New) == 0 {
			row.Note = g.note
		}
		rows = append(rows, row)
	}
	return rows
}

func inline(flags ...string) [][2]string {
	out := make([][2]string, 0, len(flags))
	for _, f := range flags {
		out = append(out, [2]string{f, ""})
	}
	return out
}

func items(forms []string, flags ...string) map[string][]string {
	out := map[string][]string{}
	for _, f := range flags {
		out[f] = forms
	}
	return out
}

func merge(maps ...map[string][]string) map[string][]string {
	out := map[string][]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

var twinGroups = []twinGroup{
	{old: "issue", forms: []string{"issue create"}, inline: inline("--project", "--parent", "--external", "--assignee", "--repo", "--due-date")},
	{old: "issue-update", forms: []string{"issue update KEY"}, inline: inline("--status", "--folded-into", "--assignee", "--remove-external-link", "--route", "--parent", "--repo", "--due-date", "--before", "--after"), item: items([]string{"issue update KEY"}, "--issue")},
	{old: "issue blocker add", item: items([]string{"issue update KEY --needs KEY2"}, "--issue")},
	{old: "issue blocker remove", item: items([]string{"issue update KEY --remove-needs KEY2"}, "--issue")},
	{old: "claim", item: items([]string{"issue claim KEY", "issue release KEY"}, "--issue")},
	{old: "ask", forms: []string{"ask create"}, inline: append(inline("--issue"), [2]string{"--project", "--artifact PROJECT/artifact/SLUG"}, [2]string{"--artifact", "--artifact REF"}, [2]string{"--ref", ""}, [2]string{"--under", ""}, [2]string{"--after", ""}, [2]string{"--responds-to", ""}, [2]string{"--urgency", ""})},
	{old: "edit-ask", forms: []string{"ask update ID"}, inline: inline("--urgency"), item: items([]string{"ask update ID"}, "--ask")},
	{old: "resolve-ask", forms: []string{"ask resolve ID"}, inline: inline("--kind"), item: items([]string{"ask resolve ID"}, "--ask")},
	{old: "answer", forms: []string{"ask answer ID"}, inline: inline("--edited-at"), item: items([]string{"ask answer ID"}, "--ask")},
	{old: "resolve-comment", item: items([]string{"comment resolve ID"}, "--comment")},
	{old: "reopen-comment", item: items([]string{"comment reopen ID"}, "--comment")},
	{old: "follow", item: map[string][]string{"--ask": {"ask follow ID"}, "--comment": {"comment follow ID"}}},
	{old: "unfollow", item: map[string][]string{"--ask": {"ask unfollow ID"}, "--comment": {"comment unfollow ID"}}},
	{old: "followers", item: map[string][]string{"--comment": {"follower list --comment ID"}, "--issue": {"follower list --issue KEY"}}},
	{old: "comment", forms: []string{"comment create"}, inline: append(inline("--issue"), [2]string{"--project", "--artifact PROJECT/artifact/SLUG"}, [2]string{"--artifact", "--artifact REF"}, [2]string{"--under", ""}, [2]string{"--after", ""}, [2]string{"--responds-to", ""}), item: map[string][]string{"--ref": {"comment create --issue KEY", "comment create --artifact REF"}, "--reply-to": {"comment reply ID"}, "--reply-to-ask": {"ask reply ID"}, "--turn": {"ask reply ID --turn TURN"}}},
	{old: "suggest", forms: []string{"comment suggest"}, inline: [][2]string{{"--issue", "--artifact KEY"}, {"--project", "--artifact PROJECT/artifact/SLUG"}, {"--artifact", "--artifact REF"}, {"--ref", "--artifact REF"}}},
	{old: "accept-suggestion", item: items([]string{"comment accept ID"}, "--comment")},
	{old: "reject-suggestion", item: items([]string{"comment reject ID"}, "--comment")},
	{old: "edit-comment", item: items([]string{"comment update ID"}, "--comment")},
	{old: "delete-comment", item: items([]string{"comment delete ID"}, "--comment")},
	{old: "message", forms: []string{"comment create"}, inline: inline("--issue"), item: items([]string{"comment reply ID"}, "--in-reply-to")},
	{old: "edit-message", item: items([]string{"comment update ID"}, "--message")},
	{old: "delete-message", item: items([]string{"comment delete ID"}, "--message")},
	{old: "send-to-agent", forms: []string{"comment create --session ID --delivery MODE"}, inline: inline("--session", "--delivery"), item: items([]string{"comment reply ID --delivery MODE"}, "--in-reply-to")},
	{old: "doc-edit", item: items([]string{"artifact edit REF"}, "--issue", "--project", "--artifact", "--ref")},
	{old: "spec-form", forms: []string{"artifact check KEY"}, inline: inline("--root"), item: items([]string{"artifact check REF", "artifact check REF@vN", "artifact check KEY"}, "--issue", "--project", "--artifact", "--ref")},
	{old: "request-approval", forms: []string{"approval-request create"}, inline: [][2]string{{"--issue", "--artifact KEY/spec"}, {"--project", "--artifact PROJECT/artifact/SLUG"}, {"--artifact", "--artifact REF"}}},
	{old: "plan-approve", item: merge(items([]string{"artifact approve KEY/plan@vN"}, "--issue"), items([]string{"artifact approve KEY/artifact/SLUG@vN"}, "--artifact"))},
	{old: "parent-approve", item: items([]string{"artifact approve KEY/spec@vN KEY/artifact/verification-md@vN"}, "--issue")},
	{old: "review", forms: []string{"artifact review REF@vN"}, inline: inline("--verdict"), item: items([]string{"artifact review REF@vN"}, "--issue", "--artifact")},
	{old: "result", forms: []string{"result record"}, inline: inline("--issue", "--project", "--check", "--role", "--verdict", "--commit", "--carried-from", "--surface", "--run"), item: items([]string{"result retract ID"}, "--retract")},
	{old: "deploy", forms: []string{"deploy record"}, inline: inline("--repo", "--program", "--commit", "--deployed-at", "--url")},
	{old: "deploys", forms: []string{"deploy list"}, inline: inline("--repo")},
	{old: "merge-bot-shadow", forms: []string{"merge-bot shadow view --repo R --day D"}, inline: inline("--repo", "--day")},
	{old: "merge-bot-staging", forms: []string{"merge-bot staging list --repo R --day D"}, inline: inline("--repo", "--day")},
	{old: "results", forms: []string{"result list"}, inline: inline("--issue", "--project", "--commit", "--check", "--at", "--as-of")},
	{old: "artifact", forms: []string{"artifact upload"}, inline: inline("--issue", "--project", "--name")},
	{old: "artifact-delete", item: items([]string{"artifact delete REF"}, "--issue", "--project", "--artifact")},
	{old: "artifact-restore", item: items([]string{"artifact restore REF"}, "--issue", "--project", "--artifact")},
	{old: "artifact-rename", forms: []string{"artifact update REF --name NAME"}, inline: inline("--name"), item: items([]string{"artifact update REF --name NAME"}, "--issue", "--project", "--artifact")},
	{old: "read", forms: []string{"read REF"}, inline: inline("--view", "--as-of"), item: items([]string{"read REF"}, "--issue", "--project", "--artifact", "--ref", "--message", "--comment")},
	{old: "search", forms: []string{"search --query TEXT"}, inline: inline("--project", "--as-of")},
	{old: "related", forms: []string{"related --project KEY"}, inline: inline("--project")},
	{old: "next-issue", forms: []string{"issue list --project KEY --ready"}, inline: inline("--project")},
	{old: "delivery-rank", item: items(nil, "--project"), note: deliveryRankNote},
	{old: "issues", forms: []string{"issue list"}, inline: append(inline("--project", "--status", "--parent", "--label"), [2]string{"--updated-since", "--updated-from UPDATED_FROM"}, [2]string{"--route-status", ""})},
	{old: "project", forms: []string{"project create"}, inline: inline("--key", "--name", "--default-assignee")},
	{old: "architecture-sync", forms: []string{"architecture sync"}, inline: inline("--project", "--repo")},
	{old: "architecture-source", forms: []string{"architecture source list --project KEY"}, inline: inline("--project"), item: items([]string{"architecture source list --project KEY"}, "--action")},
	{old: "spec-source", item: items(nil, "--action", "--project"), note: specSourceNote},
	{old: "open-asks", forms: []string{"ask list"}, inline: inline("--project", "--as-of")},
	{old: "answers", forms: []string{"answer list"}, inline: inline("--as-of")},
	{old: "api", forms: []string{"api --path PATH"}, inline: inline("--path", "--method")},
	{old: "handoff-write", forms: []string{"handoff record"}, inline: inline("--issue", "--phase")},
	{old: "steps", forms: []string{"step list"}, inline: inline("--issue")},
	{old: "plans", forms: []string{"issue list --project KEY --status done --plans"}, inline: [][2]string{{"--project", ""}, {"--since", "--closed-since CLOSED_SINCE"}, {"--until", "--closed-until CLOSED_UNTIL"}}},
	{old: "inbox", forms: []string{"inbox view"}, inline: inline("--as-of")},
	{old: "requirement", forms: []string{"statement create --issue KEY --under REF"}, inline: inline("--issue", "--under", "--check-when", "--check-surface", "--check-run", "--check-ci-check", "--check-ci-repo", "--check-branches", "--check-subject", "--check-procedure", "--check-program", "--check-runner", "--check-selector", "--check-job", "--check-time-limit", "--check-statement", "--check-base"), item: items([]string{"statement update NODE", "statement delete NODE"}, "--node", "--revision")},
	{old: "check", forms: []string{"check create --issue KEY --serves REF..."}, inline: inline("--issue", "--under", "--when", "--surface", "--run", "--ci-check", "--ci-repo", "--branches", "--subject", "--procedure", "--program", "--runner", "--selector", "--job", "--time-limit", "--statement", "--base"), item: items([]string{"check update NODE", "check delete NODE"}, "--node", "--revision")},
}

func twinRows() []clikit.MigrationRow {
	var rows []clikit.MigrationRow
	for _, g := range twinGroups {
		rows = append(rows, g.rows()...)
	}
	return rows
}

// MigrationRows returns the rows of the dispatch migration table that this group gives: one row
// for each form of today's dispatch but the launcher's six, the rows of dispatch milestone, the rows
// of the flags that retire or change their name, and one row for each -file twin that retires.
func MigrationRows() []clikit.MigrationRow {
	rows := slices.Concat(commandRows, milestoneRows, flagRows, twinRows())
	for i := range rows {
		rows[i].New = slices.Clone(rows[i].New)
	}
	return rows
}
