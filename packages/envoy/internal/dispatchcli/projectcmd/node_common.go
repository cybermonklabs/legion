package projectcmd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchclient"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type nodeKind string

const (
	requirementNode nodeKind = "requirement"
	checkNode       nodeKind = "check"
)

type nodeAct int

const (
	createNode nodeAct = iota
	updateNode
	deleteNode
)

const (
	firstCheckPrefix = "check-"
	newRequirement   = "op:1"
	nodeUUID         = `[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}`
	nodeIssueHelp    = "The issue: a Dispatch key, or owner/repo#N for a tracked GitHub issue or linked pull request. LEGION_ISSUE when absent."
	nodeAnswerHelp   = "The answer gives the node's address, state and revision. A session's write starts proposed and waits for a person to accept it in the issue's Conversation tab; a session's change of a settled node makes it proposed again. A stale --revision is refused with 409 NODE_CHANGED, and so is a change of words or a field a person wrote when the write names no --revision. A done or canceled issue takes no write."
	nodeSourceHelp   = "an ask a person answered (dispatch://KEY/ask/<id>), a comment or message a person wrote, an agent's comment or message a person replied to (dispatch://KEY/comment/<id>, dispatch://KEY/message/<id>), or a constraint (dispatch://constraint/<uuid>)"
	nodeRevisionHelp = "The node's revision, as dispatch read KEY --view conversation or the last write of the node printed it. Dispatch refuses the write with 409 NODE_CHANGED when the node changed since."
	nodeAuthority    = "Uses the caller's Dispatch credential. A session's write is proposed until a person accepts it in the issue's Conversation tab."
	nodeOutput       = "The address, state and revision of each node the write names."
)

var (
	nodeItemAddress   = regexp.MustCompile(`^dispatch://([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)/(ask|comment|message)/(` + nodeUUID + `)$`)
	nodeStoredAddress = regexp.MustCompile(`^dispatch://([a-z]+)/(` + nodeUUID + `)$`)
	nodeIssueKey      = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)
	nodeExternalIssue = regexp.MustCompile(`^([^/\s]+)/([^/\s#]+)#([1-9][0-9]*)$`)
	nodeIssueNumber   = regexp.MustCompile(`^[1-9][0-9]*$`)
	nodeFields        = []string{"nodes", "/nodes/-/address", "/nodes/-/state", "/nodes/-/revision"}
)

var nodeSources = map[nodeKind]string{
	requirementNode: "dispatch://KEY/ask/<id>, dispatch://KEY/comment/<id>, dispatch://KEY/message/<id> or dispatch://constraint/<uuid>",
	checkNode:       "dispatch://KEY/ask/<id>, dispatch://KEY/comment/<id>, dispatch://KEY/message/<id>, dispatch://constraint/<uuid> or dispatch://requirement/<uuid>",
}

var nodeNextSteps = map[string]string{
	"NODE_NEEDS_SOURCE":         "Ask the person with dispatch ask create, and write the node --under their answer once they reply",
	"NEGATIVE_CONTROL_REQUIRED": "Give --negative-control: the change to the code or data that must make the check fail",
	"NODE_CHANGED":              "The node changed: read it again with `dispatch read KEY --view conversation` and name its revision",
	"NODE_GONE":                 "The node is deleted: write a new one",
	"DELETE_NOT_PERMITTED":      "A session deletes only a proposal it wrote that a person never accepted: ask a person to reject this one in the issue's Conversation tab",
	"REQUIREMENT_HAS_CHECKS":    "Delete the checks it names first, or give each another requirement with dispatch check update <check> --serves <other requirement>, adding --under <other requirement> when the check stands under this one",
	"ISSUE_CLOSED":              "The issue is done or canceled and takes no requirement or check: write them on an open issue",
	"INFORMED_BY_UNREADABLE":    "Drop that --informed-by, or name an ask, comment, message or constraint of this issue that dispatch read REF shows you",
}

type checkField struct {
	name    string
	usage   string
	values  []string
	text    bool
	boolean bool
}

var checkFields = []checkField{
	{name: "negative_control", usage: "The change to the code or data that must make the check fail", text: true},
	{name: "when", usage: "When the check must pass; before_merge when absent", values: []string{"before_merge", "after_merge", "default_branch"}},
	{name: "surface", usage: "Where the check looks", values: []string{"browser", "cli", "api"}},
	{name: "run", usage: "The command or steps that run the check"},
	{name: "ci_check", usage: "The CI job whose result proves the check"},
	{name: "ci_repo", usage: "The owner/repo whose pull requests the check applies to"},
	{name: "branches", usage: "The branches whose pull requests the check applies to"},
	{name: "subject", usage: "What the check looks at: the code, or the live deploy for production and graph", values: []string{"code", "production", "graph"}},
	{name: "procedure", usage: "What decides the check: a program runs a test; a query or an agent decides one with no test", values: []string{"program", "query", "agent"}},
	{name: "program", usage: "For a production or graph check: the program, as dispatch deploy names it, whose live deploy the check reads"},
	{name: "runner", usage: "The test runner, such as go or bun"},
	{name: "selector", usage: "The test the runner runs"},
	{name: "job", usage: "The CI job that runs the test"},
	{name: "time_limit", usage: "How long a result of the check counts, as a Go duration such as 720h; with none, a result does not expire"},
	{name: "statement", usage: "Only for a check in a change request of The Spec: the statement field that request gives the check"},
	{name: "base", usage: "Only for a check in a change request of The Spec: the version of The Spec the change was written against"},
	{name: "removes", usage: "Only for a check in a change request of The Spec: the removes field that request gives the check", boolean: true},
}

func (f checkField) flag(prefix string) string { return prefix + strings.ReplaceAll(f.name, "_", "-") }

type nodeOperation struct {
	Op         string            `json:"op"`
	Kind       string            `json:"kind,omitempty"`
	Node       string            `json:"node,omitempty"`
	Text       string            `json:"text,omitempty"`
	Under      string            `json:"under,omitempty"`
	Serves     []string          `json:"serves,omitempty"`
	InformedBy []string          `json:"informed_by,omitempty"`
	Fields     map[string]string `json:"fields,omitempty"`
	Revision   string            `json:"revision,omitempty"`
}

type nodeOperations struct {
	Actor *issues.Actor   `json:"actor"`
	Ops   []nodeOperation `json:"ops"`
}

type nodeWritten struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}

type nodesWritten struct {
	Nodes []nodeWritten `json:"nodes"`
}

type nodeArgs struct {
	issue      string
	kind       nodeKind
	first      bool
	node       string
	act        nodeAct
	text       *string
	under      *string
	serves     []string
	informedBy []string
	fields     map[string]string
	revision   *string
}

func (a nodeArgs) textFlag(field string) string {
	if a.first {
		return "--" + firstCheckPrefix + strings.ReplaceAll(field, "_", "-")
	}
	return "--" + strings.ReplaceAll(field, "_", "-")
}

type nodeLeaf struct {
	kind nodeKind
	act  nodeAct
}

func addNodeIssueFlag(cmd *cobra.Command) {
	cmd.Flags().String("issue", "", nodeIssueHelp)
}

func addNodeTextFlags(cmd *cobra.Command, prefix, usage string, details map[string]clikit.FlagDetails) {
	name := prefix + "text"
	cmd.Flags().String(name, "", usage)
	cmd.Flags().String(name+"-file", "", "Read --"+name+" from FILE, or - for stdin")
	cmd.MarkFlagsMutuallyExclusive(name, name+"-file")
	details[name] = clikit.FlagDetails{FileForm: "--" + name + "-file"}
}

func addCheckFieldFlags(cmd *cobra.Command, prefix string, details map[string]clikit.FlagDetails) {
	for _, field := range checkFields {
		name := field.flag(prefix)
		switch {
		case field.boolean:
			cmd.Flags().Bool(name, false, field.usage)
		case field.text:
			cmd.Flags().String(name, "", field.usage)
			cmd.Flags().String(name+"-file", "", "Read --"+name+" from FILE, or - for stdin")
			cmd.MarkFlagsMutuallyExclusive(name, name+"-file")
			details[name] = clikit.FlagDetails{FileForm: "--" + name + "-file"}
		default:
			cmd.Flags().String(name, "", field.usage)
			if field.values != nil {
				details[name] = clikit.FlagDetails{Values: field.values}
			}
		}
	}
}

func addNodeRevisionFlag(cmd *cobra.Command) {
	cmd.Flags().String("revision", "", nodeRevisionHelp)
}

func refusedNodeFlags(cmd *cobra.Command, owner string, names ...string) map[string]string {
	refused := map[string]string{}
	for _, name := range names {
		if cmd.Flags().Lookup(name) == nil {
			refused[name] = owner
		}
	}
	return refused
}

func checkFieldFlagNames(prefix string) []string {
	var names []string
	for _, field := range checkFields {
		names = append(names, field.flag(prefix))
		if field.text {
			names = append(names, field.flag(prefix)+"-file")
		}
	}
	return names
}

func nodeDeclaration(description, input, errorsText string, examples []string, details map[string]clikit.FlagDetails) clikit.Declaration {
	d := clikit.Declaration{
		Kind: clikit.Resource, Source: "dispatch", Description: description + " " + nodeAnswerHelp,
		Flags: details, Input: input, Output: nodeOutput, Fields: nodeFields, Errors: errorsText,
		Authority: nodeAuthority, Marks: clikit.Marks{Writes: true},
	}
	for _, example := range examples {
		d.Examples = append(d.Examples, clikit.Example{Command: example, Class: "fake"})
	}
	return d
}

func nodeArgument(kind nodeKind, verb string) []clikit.Argument {
	return []clikit.Argument{{Name: "NODE", Binding: "node", Required: true, Description: fmt.Sprintf("The dispatch://%s/<uuid> to %s", kind, verb)}}
}

func runNodeLeaf(ctx context.Context, x dispatchcli.Exec, leaf nodeLeaf, operands []string) error {
	cmd := x.Command()
	if err := oneStdinRead(cmd); err != nil {
		return err
	}
	var problems []string
	own := nodeArgs{kind: leaf.kind, act: leaf.act}
	if len(operands) > 0 {
		own.node = operands[0]
	}
	if err := readNodeArgs(x, &own, "", &problems); err != nil {
		return err
	}
	var first *nodeArgs
	if leaf.kind == requirementNode && leaf.act == createNode && firstCheckGiven(cmd) {
		first = &nodeArgs{kind: checkNode, first: true, act: createNode, serves: []string{newRequirement}}
		if err := readNodeArgs(x, first, firstCheckPrefix, &problems); err != nil {
			return err
		}
	}
	issue, explicit, problem := nodeIssue(ctx, x)
	var found []string
	if problem != "" {
		found = append(found, problem)
	}
	if explicit {
		found = append(found, nodeIssueConflict(issue, own)...)
	}
	own.issue = cmp.Or(issue, "KEY")
	found = append(found, problems...)
	found = append(found, nodeProblems(own)...)
	if first != nil {
		found = append(found, nodeProblems(*first)...)
	}
	if len(found) > 0 {
		return clikit.Usage(found...)
	}
	if x.DryRun() {
		return printNodeDryRun(x, issue, own, first)
	}
	ops := nodeOps(own)
	if first != nil {
		ops = append(ops, nodeOps(*first)...)
	}
	key := issue
	if strings.Contains(issue, "#") {
		resolved, err := resolveNodeIssue(ctx, x, issue)
		if err != nil {
			return err
		}
		key = resolved
	}
	actor, err := dispatchcli.Actor(ctx, x)
	if err != nil {
		return err
	}
	var written nodesWritten
	answer, err := x.Step(ctx, "apply-node-operation", dispatchcli.StepInput{
		Path: map[string]string{"key": key},
		Body: nodeOperations{Actor: actor, Ops: ops},
	}, &written)
	if err != nil {
		return withNodeNextStep(err, issue, leaf.kind, first != nil)
	}
	return printNodesWritten(x, leaf.kind, issue, answer, written)
}

func oneStdinRead(cmd *cobra.Command) error {
	var readers []string
	flags := cmd.Flags()
	sorted := flags.SortFlags
	flags.SortFlags = false
	flags.Visit(func(flag *pflag.Flag) {
		if strings.HasSuffix(flag.Name, "-file") && stdinName(flag.Value.String()) {
			readers = append(readers, "--"+flag.Name+" "+flag.Value.String())
		}
	})
	flags.SortFlags = sorted
	if len(readers) > 1 {
		return clikit.Usage(fmt.Sprintf("%s and %s both read stdin; only one flag can", readers[0], readers[1]))
	}
	return nil
}

func stdinName(path string) bool {
	switch path {
	case "-", "/dev/stdin", "/dev/fd/0", "/proc/self/fd/0":
		return true
	}
	return false
}

func firstCheckGiven(cmd *cobra.Command) bool {
	for _, name := range append([]string{firstCheckPrefix + "text", firstCheckPrefix + "text-file"}, checkFieldFlagNames(firstCheckPrefix)...) {
		if cmd.Flags().Changed(name) {
			return true
		}
	}
	return false
}

func readNodeArgs(x dispatchcli.Exec, a *nodeArgs, prefix string, problems *[]string) error {
	flags := x.Command().Flags()
	changed := func(name string) bool { return flags.Lookup(name) != nil && flags.Changed(name) }
	value := func(name string) string {
		v, _ := flags.GetString(name)
		return v
	}
	text := func(name string) (*string, error) {
		if !changed(name) && !changed(name+"-file") {
			return nil, nil
		}
		read, err := x.ReadText(name, value(name), value(name+"-file"))
		if err != nil {
			return nil, err
		}
		if read == "" {
			used := name
			if changed(name + "-file") {
				used += "-file"
			}
			*problems = append(*problems, fmt.Sprintf("--%s gives no text: give the words", used))
		}
		return &read, nil
	}
	plain := func(name string) *string {
		if !changed(name) {
			return nil
		}
		v := value(name)
		if strings.TrimSpace(v) == "" {
			*problems = append(*problems, fmt.Sprintf("--%s is empty: give a value, or leave the flag out", name))
		}
		return &v
	}
	var err error
	if a.text, err = text(prefix + "text"); err != nil {
		return err
	}
	if prefix == "" {
		a.under = plain("under")
		a.revision = plain("revision")
		if a.revision != nil {
			trimmed := strings.TrimSpace(*a.revision)
			a.revision = &trimmed
		}
		if changed("serves") {
			a.serves, _ = flags.GetStringArray("serves")
		}
		if changed("informed-by") {
			a.informedBy, _ = flags.GetStringArray("informed-by")
		}
		for name, list := range map[string][]string{"serves": a.serves, "informed-by": a.informedBy} {
			if slices.ContainsFunc(list, func(s string) bool { return strings.TrimSpace(s) == "" }) {
				*problems = append(*problems, fmt.Sprintf("--%s is empty: give an address", name))
			}
		}
	}
	if a.kind != checkNode {
		return nil
	}
	for _, field := range checkFields {
		name := field.flag(prefix)
		var got *string
		switch {
		case field.boolean:
			if changed(name) {
				on, _ := flags.GetBool(name)
				v := strconv.FormatBool(on)
				got = &v
			}
		case field.text:
			if got, err = text(name); err != nil {
				return err
			}
		default:
			got = plain(name)
			if got != nil && field.values != nil && *got != "" && !slices.Contains(field.values, *got) {
				*problems = append(*problems, fmt.Sprintf("--%s must be one of %s, got %q", name, strings.Join(field.values, ", "), *got))
			}
		}
		if got != nil {
			if a.fields == nil {
				a.fields = map[string]string{}
			}
			a.fields[field.name] = *got
		}
	}
	return nil
}

func nodeIssue(ctx context.Context, x dispatchcli.Exec) (issue string, explicit bool, problem string) {
	if flags := x.Command().Flags(); flags.Changed("issue") {
		given, _ := flags.GetString("issue")
		if strings.TrimSpace(given) == "" {
			return "", true, "issue is required; supply issue or set LEGION_ISSUE"
		}
		return canonicalNodeIssue(given), true, ""
	}
	legion := x.Getenv("LEGION_ISSUE")
	switch {
	case legion == "":
		return "", false, "issue is required; supply issue or set LEGION_ISSUE"
	case nodeIssueKey.MatchString(legion) || nodeExternalIssue.MatchString(legion):
		return canonicalNodeIssue(legion), false, ""
	case !nodeIssueNumber.MatchString(legion):
		return "", false, "LEGION_ISSUE must be a native issue key (e.g. LEGION-3), an external owner/repo#n reference, or a bare positive issue number"
	}
	repo, found := x.CwdRepo(ctx)
	owner, name, ok := strings.Cut(repo, "/")
	if !found || !ok {
		return "", false, "issue is required; LEGION_ISSUE needs a GitHub repository in cwd"
	}
	return canonicalNodeRepo(owner, name) + "#" + legion, false, ""
}

func canonicalNodeIssue(value string) string {
	m := nodeExternalIssue.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return value
	}
	return canonicalNodeRepo(m[1], m[2]) + "#" + m[3]
}

func canonicalNodeRepo(owner, repo string) string {
	return strings.ToLower(strings.TrimSpace(owner)) + "/" + strings.TrimSuffix(strings.ToLower(strings.TrimSpace(repo)), ".git")
}

func resolveNodeIssue(ctx context.Context, x dispatchcli.Exec, ref string) (string, error) {
	var page dispatchwire.Page[issues.IssueAddress]
	if _, err := x.Step(ctx, "resolve-issue", dispatchcli.StepInput{Query: url.Values{"ref": {ref}}}, &page); err != nil {
		return "", err
	}
	var keys []string
	for _, item := range page.Items {
		if item.Key != "" {
			keys = append(keys, item.Key)
		}
	}
	slices.Sort(keys)
	switch {
	case len(keys) == 0:
		return "", clikit.Failure(clikit.Problem{Code: "ISSUE_NOT_FOUND", Status: 404, Title: "No issue is linked to the reference", Applied: clikit.AppliedNo,
			Detail: "no Dispatch issue is linked to " + ref})
	case len(keys) > 1:
		return "", clikit.Failure(clikit.Problem{Code: "AMBIGUOUS_ISSUE_REF", Status: 400, Title: "The reference names several issues", Applied: clikit.AppliedNo,
			Detail: fmt.Sprintf("external issue reference %q is linked to multiple Dispatch issues: %s", ref, strings.Join(keys, ", "))})
	}
	return keys[0], nil
}

func storedNodeAddress(ref string, kinds ...nodeKind) (string, bool) {
	m := nodeStoredAddress.FindStringSubmatch(strings.TrimSpace(ref))
	if m == nil || !slices.Contains(kinds, nodeKind(m[1])) {
		return "", false
	}
	return "dispatch://" + m[1] + "/" + strings.ToLower(m[2]), true
}

func sourceNodeAddress(ref string, kind nodeKind) (string, bool) {
	if m := nodeItemAddress.FindStringSubmatch(strings.TrimSpace(ref)); m != nil {
		return "dispatch://" + m[1] + "/" + m[2] + "/" + strings.ToLower(m[3]), true
	}
	if kind == checkNode {
		return storedNodeAddress(ref, "constraint", requirementNode)
	}
	return storedNodeAddress(ref, "constraint")
}

func nodeAddressProblems(a nodeArgs) []string {
	var problems []string
	if a.act != createNode {
		if _, ok := storedNodeAddress(a.node, a.kind); !ok {
			problems = append(problems, fmt.Sprintf("NODE must be a dispatch://%s/<uuid>, got %q", a.kind, a.node))
		}
	}
	if a.under != nil && *a.under != "" {
		if _, ok := sourceNodeAddress(*a.under, a.kind); !ok {
			problems = append(problems, fmt.Sprintf("--under must be one of %s, got %q", nodeSources[a.kind], *a.under))
		}
	}
	for _, served := range a.serves {
		if a.first && served == newRequirement || strings.TrimSpace(served) == "" {
			continue
		}
		if _, ok := storedNodeAddress(served, requirementNode); !ok {
			problems = append(problems, fmt.Sprintf("--serves must be a dispatch://requirement/<uuid>, got %q", served))
		}
	}
	for _, informed := range a.informedBy {
		if strings.TrimSpace(informed) == "" {
			continue
		}
		if _, ok := sourceNodeAddress(informed, requirementNode); !ok {
			problems = append(problems, fmt.Sprintf("--informed-by must be one of %s, got %q", nodeSources[requirementNode], informed))
		}
	}
	return problems
}

func nodeProblems(a nodeArgs) []string {
	problems := nodeAddressProblems(a)
	if len(problems) > 0 {
		return problems
	}
	var serves []string
	for _, served := range a.serves {
		address, _ := storedNodeAddress(served, requirementNode)
		serves = append(serves, address)
	}
	if a.under != nil {
		if parent, _ := sourceNodeAddress(*a.under, a.kind); strings.HasPrefix(parent, "dispatch://requirement/") && !slices.Contains(serves, parent) {
			if a.act == createNode || a.serves != nil {
				problems = append(problems, fmt.Sprintf("--serves must name %s, the requirement --under names", parent))
			}
		}
	}
	if len(slices.Compact(slices.Sorted(slices.Values(serves)))) != len(serves) {
		problems = append(problems, "--serves names a requirement twice")
	}
	switch a.act {
	case createNode:
		if a.text == nil {
			problems = append(problems, a.textFlag("text")+" is required to create")
		}
		if a.kind == requirementNode && a.under == nil {
			problems = append(problems, "--under is required to create: name the source the requirement stands under")
		}
		if a.kind == checkNode && len(serves) == 0 {
			problems = append(problems, "--serves is required to create: name each requirement the check proves")
		}
		when, set := a.fields["when"]
		if !set {
			when = "before_merge"
		}
		if _, control := a.fields["negative_control"]; a.kind == checkNode && when == "before_merge" && !control {
			problems = append(problems, fmt.Sprintf("%s is required for a before_merge check: name the change that must make the check fail", a.textFlag("negative_control")))
		}
	case updateNode:
		if a.text == nil && a.under == nil && a.serves == nil && a.informedBy == nil && len(a.fields) == 0 {
			problems = append(problems, fmt.Sprintf("NODE needs an edit (--text, --under, --informed-by or a field) or dispatch %s delete NODE", nodeNoun(a.kind)))
		} else if a.informedBy != nil && (a.revision == nil || *a.revision == "") {
			problems = append(problems, fmt.Sprintf("--informed-by replaces the whole list, so it needs --revision: `dispatch read %s --view conversation` prints the node's revision beside its present list", a.issue))
		}
	}
	return problems
}

func nodeNoun(kind nodeKind) string {
	if kind == requirementNode {
		return "statement"
	}
	return "check"
}

func nodeIssueConflict(issue string, a nodeArgs) []string {
	if a.under == nil || !nodeIssueKey.MatchString(issue) {
		return nil
	}
	m := nodeItemAddress.FindStringSubmatch(strings.TrimSpace(*a.under))
	if m == nil || m[1] == issue {
		return nil
	}
	return []string{fmt.Sprintf("issue %s and under %s name two issues; give --issue %s, or name a source of %s", issue, *a.under, m[1], issue)}
}

func nodeOps(a nodeArgs) []nodeOperation {
	var under string
	if a.under != nil {
		under, _ = sourceNodeAddress(*a.under, a.kind)
	}
	var serves []string
	for _, served := range a.serves {
		if address, ok := storedNodeAddress(served, requirementNode); ok {
			served = address
		}
		serves = append(serves, served)
	}
	var informed []string
	for _, source := range a.informedBy {
		if address, ok := sourceNodeAddress(source, requirementNode); ok {
			source = address
		}
		informed = append(informed, source)
	}
	var text string
	if a.text != nil {
		text = *a.text
	}
	if a.act == createNode {
		return []nodeOperation{{Op: "create", Kind: string(a.kind), Text: text, Under: under, Serves: serves, InformedBy: informed, Fields: a.fields}}
	}
	address, _ := storedNodeAddress(a.node, a.kind)
	var ops []nodeOperation
	if a.act == deleteNode {
		ops = append(ops, nodeOperation{Op: "delete", Node: address})
	} else {
		if serves != nil || informed != nil || len(a.fields) > 0 {
			ops = append(ops, nodeOperation{Op: "set", Node: address, Serves: serves, InformedBy: informed, Fields: a.fields})
		}
		if under != "" {
			ops = append(ops, nodeOperation{Op: "move", Node: address, Under: under})
		}
		if a.text != nil {
			ops = append(ops, nodeOperation{Op: "text", Node: address, Text: text})
		}
	}
	if a.revision != nil && len(ops) > 0 {
		ops[0].Revision = *a.revision
	}
	return ops
}

type nodeDryField struct {
	name  string
	value any
}

func printNodeDryRun(x dispatchcli.Exec, issue string, own nodeArgs, first *nodeArgs) error {
	fields := []nodeDryField{{"issue", issue}}
	fields = append(fields, nodeDryFields(x, own, "")...)
	if first != nil {
		fields = append(fields, nodeDryFields(x, *first, "check_")...)
	}
	var b bytes.Buffer
	b.WriteString("{")
	for i, field := range fields {
		var value bytes.Buffer
		encoder := json.NewEncoder(&value)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("  ", "  ")
		if err := encoder.Encode(field.value); err != nil {
			return err
		}
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, "\n  %q: %s", field.name, bytes.TrimSpace(value.Bytes()))
	}
	b.WriteString("\n}")
	return x.Print(clikit.Resource, b.Bytes(), b.String()+"\n")
}

func nodeDryFields(x dispatchcli.Exec, a nodeArgs, prefix string) []nodeDryField {
	var fields []nodeDryField
	add := func(name string, value any) { fields = append(fields, nodeDryField{prefix + name, value}) }
	if a.kind == checkNode && !a.first && a.serves != nil {
		add("serves", a.serves)
	}
	if a.under != nil {
		add("under", *a.under)
	}
	if a.informedBy != nil {
		add("informed_by", a.informedBy)
	}
	if a.text != nil {
		add("text", *a.text)
	}
	for _, field := range checkFields {
		value, set := a.fields[field.name]
		switch {
		case !set:
		case field.boolean:
			on, _ := x.Command().Flags().GetBool(field.flag(strings.ReplaceAll(prefix, "_", "-")))
			add(field.name, on)
		default:
			add(field.name, value)
		}
	}
	if a.node != "" {
		add("node", a.node)
	}
	if a.revision != nil {
		add("revision", *a.revision)
	}
	if a.act == deleteNode {
		add("delete", true)
	}
	return fields
}

func withNodeNextStep(err error, issue string, kind nodeKind, firstCheck bool) error {
	var refused *dispatchclient.Error
	if !errors.As(err, &refused) || !refused.Sent {
		return err
	}
	step, ok := nodeNextSteps[refused.Problem.Code]
	if !ok {
		return err
	}
	if refused.Problem.Code == "NEGATIVE_CONTROL_REQUIRED" && kind == requirementNode && firstCheck {
		step = strings.Replace(step, "--negative-control", "--check-negative-control", 1)
	}
	step = strings.Replace(step, "dispatch read KEY", "dispatch read "+issue, 1)
	if refused.Problem.Hint != "" {
		refused.Problem.Hint += "\n"
	}
	refused.Problem.Hint += step
	return err
}

func printNodesWritten(x dispatchcli.Exec, kind nodeKind, key string, answer dispatchclient.Answer, written nodesWritten) error {
	var order []string
	last := map[string]nodeWritten{}
	for _, node := range written.Nodes {
		if _, seen := last[node.Address]; !seen {
			order = append(order, node.Address)
		}
		last[node.Address] = node
	}
	if len(order) == 0 {
		return clikit.Failure(clikit.Problem{Code: "NO_NODE_ANSWERED", Title: "Dispatch answered no node", Applied: clikit.AppliedYes,
			Detail: fmt.Sprintf("Dispatch answered no %s for the write", kind)})
	}
	var lines []string
	for _, address := range order {
		node := last[address]
		lines = append(lines, node.Address, nodeStateLine(node.State, key), "Revision: "+node.Revision)
	}
	return x.Print(clikit.Resource, answer.Body, recipients.Append(strings.Join(lines, "\n"), answer.Body)+"\n")
}

func nodeStateLine(state, key string) string {
	if state == "proposed" {
		return "State: proposed. It waits for a person to accept it in the Conversation tab of " + key + "."
	}
	return "State: " + state + "."
}
