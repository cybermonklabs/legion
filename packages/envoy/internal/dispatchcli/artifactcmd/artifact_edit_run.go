package artifactcmd

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

const noTokenReturned = "This edit did not carry the document's token, so read the document again before an edit that needs one."

var editOpFields = []string{"op", "find", "with", "occurrence", "markdown", "after", "before", "into", "block", "index", "type", "attributes"}

var editAskOpener = regexp.MustCompile(`(?m)^:{3,}ask\{.*\n([\s\S]*)`)

type editArgs struct {
	ops          []json.RawMessage
	fields       []map[string]any
	edits        []advice.BlockEdit
	summary      *string
	precondition json.RawMessage
	deleteCount  *int64
}

func runEdit(ctx context.Context, x dispatchcli.Exec, args []string) error {
	in, err := editInput(x)
	if err != nil {
		return err
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return printRefInput(x, args[0], [2]string{"ops", "[" + strconv.Itoa(len(in.ops)) + " operations]"})
	}
	target, err := resolveWritten(ctx, x, "edit", args[0], docref.Steps{Artifact: "read-removed-artifact"}, docref.Options{})
	if err != nil {
		return err
	}
	deleteCount := in.deleteCount
	if deleteCount == nil {
		deleteCount = liveDeleteCount(ctx, x, target.ID)
	}
	var edited documents.ArtifactEditAnswer
	body := &documents.ArtifactEditInput[*issues.Actor]{Ops: in.ops, Summary: in.summary, Precondition: in.precondition, DeleteCount: deleteCount, Actor: actor}
	ctx = context.WithValue(ctx, editCheckKey{}, &editCheck{doc: advice.DecisionDocument{ID: target.ID, Name: target.Name, Issue: target.Issue}, edits: in.edits})
	reply, err := x.Step(ctx, "create-edit", dispatchcli.StepInput{Path: map[string]string{"id": target.ID}, Body: body}, &edited)
	if err != nil {
		return err
	}
	return printEdit(ctx, x, target, in, deleteCount, edited, reply.Body)
}

type editCheckKey struct{}

type editCheck struct {
	doc   advice.DecisionDocument
	edits []advice.BlockEdit
	ran   bool
	err   error
}

func guardEdit(ctx context.Context, x dispatchcli.Exec, _ dispatchcli.StepInput) error {
	check, ok := ctx.Value(editCheckKey{}).(*editCheck)
	if !ok {
		return clikit.Failure(clikit.Problem{Code: "GUARD_UNPREPARED", Detail: "dispatch artifact edit sent its edit without the state its guard checks.", Applied: clikit.AppliedNo})
	}
	if !check.ran {
		check.ran, check.err = true, advice.RefuseRemovingOpenDecisionBlocks(ctx, x, "artifact edit", check.doc, check.edits)
	}
	return check.err
}

func editInput(x dispatchcli.Exec) (editArgs, error) {
	cmd := x.Command()
	inline, _ := stringFlag(cmd, "ops-json")
	file, fromFile := stringFlag(cmd, "ops-json-file")
	if _, given := stringFlag(cmd, "ops-json"); !given && !fromFile {
		return editArgs{}, clikit.Usage("dispatch artifact edit REF needs --ops-json or --ops-json-file, the operations as a JSON array.")
	}
	text, err := x.ReadText("ops-json", inline, file)
	if err != nil {
		return editArgs{}, err
	}
	var in editArgs
	if err := json.Unmarshal([]byte(text), &in.ops); err != nil {
		var probe any
		if json.Unmarshal([]byte(text), &probe) != nil {
			return editArgs{}, clikit.Usage("--ops-json is not JSON: " + err.Error())
		}
		return editArgs{}, clikit.Usage("--ops-json must be a JSON array of operations.")
	}
	if in.ops == nil {
		return editArgs{}, clikit.Usage("--ops-json must be a JSON array of operations.")
	}
	var elements []any
	if err := json.Unmarshal([]byte(text), &elements); err != nil {
		return editArgs{}, clikit.Usage("--ops-json must be a JSON array of operations.")
	}
	var problems []string
	for i, element := range elements {
		fields, ok := element.(map[string]any)
		if !ok {
			problems = append(problems, fmt.Sprintf("--ops-json[%d] must be an object", i))
			continue
		}
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			switch {
			case name == "summary":
				problems = append(problems, fmt.Sprintf("unknown field %q in --ops-json[%d]; name it with its own flag, --summary", name, i))
			case !containsString(editOpFields, name):
				problems = append(problems, fmt.Sprintf("unknown field %q in --ops-json[%d]; allowed: %s", name, i, strings.Join(editOpFields, ", ")))
			}
		}
		in.fields = append(in.fields, fields)
		in.edits = append(in.edits, advice.BlockEdit{Op: fieldString(fields["op"]), Block: fieldString(fields["block"]), Type: fieldString(fields["type"])})
	}
	if len(problems) > 0 {
		return editArgs{}, clikit.Usage(problems...)
	}
	if s, sf := flagPair(cmd, "summary"); s != "" || sf != "" {
		summary, err := x.ReadText("summary", s, sf)
		if err != nil {
			return editArgs{}, err
		}
		in.summary = &summary
	}
	if p, pf := flagPair(cmd, "precondition-json"); p != "" || pf != "" {
		raw, err := x.ReadText("precondition-json", p, pf)
		if err != nil {
			return editArgs{}, err
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal([]byte(raw), &fields) != nil || fields == nil {
			return editArgs{}, clikit.Usage(`--precondition-json must be a JSON object such as {"document":"sha256:..."} or {"blocks":[{"id":"...","token":"sha256:..."}]}.`)
		}
		in.precondition = json.RawMessage(raw)
	}
	if cmd.Flags().Changed("delete-count") {
		count, err := cmd.Flags().GetInt64("delete-count")
		if err != nil {
			return editArgs{}, clikit.Usage("--delete-count: " + err.Error())
		}
		in.deleteCount = &count
	}
	return in, nil
}

func printEdit(ctx context.Context, x dispatchcli.Exec, target docref.Target, in editArgs, deleteCount *int64, edited documents.ArtifactEditAnswer, raw []byte) error {
	retyped := 0
	for _, edit := range in.edits {
		if edit.Op == "retype" {
			retyped++
		}
	}
	versionText := "no new version"
	if edited.Version != nil {
		versionText = fmt.Sprintf("version %d", edited.Version.Number)
	}
	retypedText := ""
	if retyped > 0 {
		retypedText = fmt.Sprintf("; retyped %d block%s", retyped, plural(retyped))
	}
	nothingChanged := edited.Changed != nil && !*edited.Changed
	applied := fmt.Sprintf("Applied %d ops%s (%s)", edited.Applied, retypedText, versionText)
	if nothingChanged {
		applied = fmt.Sprintf("Applied %d ops%s; nothing changed (%s)", edited.Applied, retypedText, versionText)
	}
	if n := len(edited.UnchangedOps); n > 0 {
		applied += fmt.Sprintf("; %s %s changed nothing", operations(n), joinInts(edited.UnchangedOps))
	}
	lost := edited.LostOps.Ops
	switch {
	case edited.LostOps.Present && lost == nil:
		applied += "; could not confirm this edit survived, because the live document is being reloaded or holds a tree too deep to read, or because Dispatch ran out of time to check \u2014 re-read it"
	case len(lost) > 0:
		applied += fmt.Sprintf("; %s carries text the live document no longer has: a concurrent change removed what %s %s wrote \u2014 re-read the document", versionText, operations(len(lost)), joinInts(lost))
	}
	owner := uploadOwner{issue: target.Issue}
	label := target.Issue
	if target.Issue == "" {
		owner.project, label = target.Project, target.Project+"/"+target.Slug
	}
	line := applied + notSubscribed(ctx, x, owner, documents.ArtifactRow{ArtifactAddress: documents.ArtifactAddress{ArtifactLookup: documents.ArtifactLookup{Slug: target.Slug}}})
	x.Written(line)
	var first *advice.Advice
	if len(edited.Advice) > 0 && string(edited.Advice) != "null" {
		first = new(advice.Advice)
		if json.Unmarshal(edited.Advice, first) != nil {
			first = nil
		}
	}
	compared := advice.ComparedByMeaning(ctx, x, advice.Written{Step: "related-ask", Project: target.Project, Issue: target.Issue, Document: target.ID, AskBlocks: true}, first)
	lines := []string{line}
	lines = append(lines, advice.DecisionBlockLines(compared, advice.Check{Project: target.Project, Text: editAskText(in.fields), Link: x.Link})...)
	if target.Issue != "" {
		lines = append(lines, advice.DeclinedAskLines(first, target.Issue, x.Link)...)
	}
	if n := len(edited.UnguardedBlocks); n > 0 {
		compare := "their tokens with the ones"
		if n == 1 {
			compare = "its token with the one"
		}
		lines = append(lines, fmt.Sprintf("Block guard: this edit rewrote in place %s; compare %s you read.", guardedBlockList(edited.UnguardedBlocks, "typed block"), compare))
	}
	if edited.Written != "" {
		lines = append(lines, edited.Written)
	}
	if edited.Token != nil {
		lines = append(lines, "Document token: "+*edited.Token)
	}
	if deleteCount != nil {
		lines = append(lines, fmt.Sprintf("Delete count: %d", *deleteCount))
	}
	if edited.Token == nil {
		lines = append(lines, noTokenReturned)
	}
	lines = append(lines, advice.OtherLines(func() ([]string, error) {
		return advice.Lines(editTool, label, first, advice.Options{Plan: target.Role == "plan"}), nil
	})...)
	fields := map[string]any{"artifact": target.ID, "applied": edited.Applied}
	if edited.Version != nil {
		fields["version"] = edited.Version.Number
	}
	if nothingChanged {
		fields["changed"] = false
	}
	if edited.LostOps.Present {
		fields["lost_ops"] = edited.LostOps
	}
	if len(edited.UnguardedBlocks) > 0 {
		fields["unguarded_blocks"] = edited.UnguardedBlocks
	}
	if edited.Token != nil {
		fields["token"] = *edited.Token
	}
	if compared != nil {
		fields["advice"] = compared
	}
	body, err := json.Marshal(writeDetails(target, target.Slug, fields))
	if err != nil {
		return err
	}
	return x.Print(clikit.Resource, body, recipients.Append(strings.Join(lines, "\n"), raw))
}

func editAskText(ops []map[string]any) string {
	for _, op := range ops {
		markdown, markdownOK := op["markdown"].(string)
		with, withOK := op["with"].(string)
		if !markdownOK && op["markdown"] != nil || !withOK && op["with"] != nil {
			continue
		}
		text := with
		if markdownOK {
			text = markdown
		}
		if m := editAskOpener.FindStringSubmatch(text); m != nil {
			return m[1]
		}
	}
	return ""
}

func guardedBlockList(blocks []documents.EditBlockGuard, kind string) string {
	count := "a " + kind
	if len(blocks) != 1 {
		count = fmt.Sprintf("%d %ss", len(blocks), kind)
	}
	named := make([]string, len(blocks))
	for i, block := range blocks {
		named[i] = fmt.Sprintf("%s (token %s)", block.ID, block.Token)
	}
	return count + " the guard did not name: " + strings.Join(named, ", ")
}

func flagPair(cmd *cobra.Command, name string) (string, string) {
	inline, _ := stringFlag(cmd, name)
	file, _ := stringFlag(cmd, name+"-file")
	return inline, file
}

func operations(n int) string {
	if n == 1 {
		return "operation"
	}
	return "operations"
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func joinInts(values []int) string {
	text := make([]string, len(values))
	for i, v := range values {
		text[i] = strconv.Itoa(v)
	}
	return strings.Join(text, ", ")
}

func fieldString(value any) string {
	text, _ := value.(string)
	return text
}

func containsString(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
