package askcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/asks"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/pictures"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

const comparisonWait = 11 * time.Second

var (
	urgencies    = []string{"low", "med", "high", "blocking"}
	notMadeWords = map[string]string{
		"time":       "the comparison had no result in time",
		"unread":     "the command could not read the result of the comparison",
		"search":     "the search for earlier questions failed",
		"model":      "the model that compares the questions failed",
		"private":    "the project is private",
		"off":        "the comparison is switched off on this Dispatch server",
		"unrecorded": "the server could not keep a record of the comparison",
	}
)

func addAskCreate(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "create", Short: "Ask a person a question on an issue or a project document.", Args: cobra.NoArgs}
	f := cmd.Flags()
	f.String("issue", "", "Issue key or owner/repo#n; defaults to LEGION_ISSUE")
	f.String("artifact", "", "Ask on a document instead: PROJECT/artifact/SLUG, KEY/artifact/SLUG or its dispatch:// address")
	f.String("ref", "", "An address the question is about; added as a Ref: line unless the question holds it")
	f.String("question", "", "The question")
	f.String("question-file", "", "Read the question from FILE, or - for stdin")
	f.StringArray("option", nil, "An answer to choose: LABEL or 'LABEL: DESCRIPTION'; repeat for more")
	f.String("options-json", "", "The answers to choose, as a JSON list of {label, description}")
	f.String("options-json-file", "", "Read --options-json from FILE, or - for stdin")
	f.Bool("clear-options", false, "Give the ask no answers to choose")
	f.Bool("multiple", false, "Let the person choose more than one answer")
	f.String("urgency", "", "low, med, high or blocking")
	f.String("anchor-json", "", "The passage of the document the ask is about, as JSON")
	f.String("anchor-json-file", "", "Read --anchor-json from FILE, or - for stdin")
	f.StringArray(pictures.Flag, nil, "A picture to attach; repeat for more")
	f.String("under", "", "The dispatch:// address of the node of the issue's conversation the ask stands under")
	f.String("after", "", "With --under, the dispatch:// address of the node right above the ask")
	f.String("responds-to", "", "The dispatch:// address of the earlier ask or comment the ask responds to")
	f.Bool("force", false, "Ask although a person may already have answered this")
	f.String("refusal", "", "With --force, the comparison id that the refusal named")
	cmd.MarkFlagsMutuallyExclusive("question", "question-file")
	cmd.MarkFlagsMutuallyExclusive("options-json", "options-json-file")
	cmd.MarkFlagsMutuallyExclusive("anchor-json", "anchor-json-file")
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_ask", Run: runAskCreate, Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Ask a person a question on an issue or a project document. Dispatch first compares the question with the questions people already answered; when one may settle it, nothing is asked and the command names the answers. --force --refusal ID asks anyway. Each --image is uploaded to the owner before the ask.",
		Input:       noStdin,
		Flags: map[string]clikit.FlagDetails{
			"question": {FileForm: "--question-file"}, "options-json": {FileForm: "--options-json-file"},
			"anchor-json": {FileForm: "--anchor-json-file"}, "urgency": {Values: urgencies},
		},
		Output:    "The line `Asked <id> on <owner> (urgency <u>): <question>`, whether the question was compared, the related items, the follow line and the advice of the write; then the Recipients line.",
		Errors:    "Exit 2 names a missing or invalid flag or --image before any request. Exit 1 gives ASK_ALREADY_ANSWERED with the answers that may settle the question, or Dispatch's refusal.",
		Authority: authority,
		Examples: []clikit.Example{
			{Command: "dispatch ask create --issue DSP-1 --question 'Which release window?' --option 'Friday: after the freeze' --option Monday", Class: "fake"},
		},
		Marks: clikit.Marks{Writes: true},
	}})
}

type createInput struct {
	body     asks.Create
	question string
	owner    owner
	force    bool
}

func readCreate(x dispatchcli.Exec) (createInput, error) {
	var in createInput
	var problems []string
	if v, ok := flagValue(x, "question"); ok && strings.TrimSpace(v) == "/dev/stdin" {
		problems = append(problems, "--question /dev/stdin would send that path as the question: read the question from stdin with --question-file -")
	}
	question, given, err := textFlag(x, "question")
	switch {
	case err != nil:
		problems = append(problems, problemsOf(err)...)
	case !given:
		problems = append(problems, "--question or --question-file is required")
	case strings.TrimSpace(question) == "" && len(problems) == 0:
		problems = append(problems, "the question is empty: write it with --question or --question-file")
	}
	in.question = question
	in.body.Question = question
	if ref, ok := flagValue(x, "ref"); ok && ref != "" && !strings.Contains(question, ref) {
		in.body.Question = question + "\n\nRef: " + ref
	}
	options, problem := optionsOf(x)
	problems = append(problems, problem...)
	in.body.Options = options
	if f := x.Command().Flags().Lookup("multiple"); f != nil && f.Changed {
		multiple := f.Value.String() == "true"
		in.body.Multiple = &multiple
	}
	if urgency, ok := flagValue(x, "urgency"); ok {
		if !slices.Contains(urgencies, urgency) {
			problems = append(problems, fmt.Sprintf("--urgency must be low, med, high or blocking, not %q", urgency))
		}
		in.body.Urgency = urgency
	}
	artifact, _ := flagValue(x, "artifact")
	if text, given, err := textFlag(x, "anchor-json"); err != nil {
		problems = append(problems, problemsOf(err)...)
	} else if given {
		var anchor posts.AnchorInput
		if err := json.Unmarshal([]byte(text), &anchor); err != nil {
			problems = append(problems, "--anchor-json is not a JSON anchor: "+err.Error())
		}
		in.body.Anchor = &anchor
		if artifact == "" {
			artifact = anchor.Artifact
		}
	}
	o, problem := ownerOf(x, artifact)
	problems = append(problems, problem...)
	in.owner = o
	in.body.Under, in.body.After, in.body.RespondsTo = optional(x, "under"), optional(x, "after"), optional(x, "responds-to")
	in.force, _ = x.Command().Flags().GetBool("force")
	if refusal, ok := flagValue(x, "refusal"); ok {
		if !in.force {
			problems = append(problems, "--refusal applies only with --force")
		}
		in.body.Comparison = refusal
	}
	if len(problems) > 0 {
		return in, clikit.Usage(problems...)
	}
	return in, nil
}

func optionsOf(x dispatchcli.Exec) ([]asks.Option, []string) {
	flags := x.Command().Flags()
	items, _ := flags.GetStringArray("option")
	text, fromJSON, err := textFlag(x, "options-json")
	if err != nil {
		return nil, problemsOf(err)
	}
	clear, _ := flags.GetBool("clear-options")
	var set []string
	for _, s := range []struct {
		name string
		on   bool
	}{{"--options-json", fromJSON}, {"--option", len(items) > 0}, {"--clear-options", clear}} {
		if s.on {
			set = append(set, s.name)
		}
	}
	if len(set) > 1 {
		return nil, []string{set[0] + " and " + set[1] + " both set options"}
	}
	var options []asks.Option
	var problems []string
	if fromJSON {
		if err := json.Unmarshal([]byte(text), &options); err != nil {
			return nil, []string{"--options-json is not a JSON list of options: " + err.Error()}
		}
	}
	for _, item := range items {
		label, description, _ := strings.Cut(item, ":")
		option := asks.Option{Label: strings.TrimSpace(label), Description: strings.TrimSpace(description)}
		if option.Label == "" {
			problems = append(problems, fmt.Sprintf("--option %q needs a label before any ':'", item))
		}
		options = append(options, option)
	}
	return options, problems
}

func runAskCreate(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	in, err := readCreate(x)
	if err != nil {
		return err
	}
	pics, err := pictures.Read(x)
	if err != nil {
		return err
	}
	actor, err := identity(ctx, x)
	if err != nil {
		return err
	}
	in.body.Actor = actor
	if in.force {
		in.body.Force = true
	}
	if x.DryRun() {
		return printDryRun(x, in.body)
	}
	p, err := resolvePlace(ctx, x, in.owner)
	if err != nil {
		return err
	}
	if in.body.Anchor != nil && p.document != "" {
		in.body.Anchor.Artifact = p.document
	}
	compareStep, createStep, path, pictureOwner := "compare-issue-ask", "create-issue-ask", map[string]string{"key": p.key}, pictures.Issue(p.key)
	if p.key == "" {
		compareStep, createStep, path, pictureOwner = "compare-document-ask", "create-document-ask", map[string]string{"id": p.document}, pictures.Project(p.project)
	}
	body := in.body
	notMade := ""
	if !in.force {
		compare := in.body
		compare.Comparison = newUUID()
		var verdict asks.Verdict
		wait, cancel := context.WithTimeout(ctx, comparisonWait)
		_, err := x.Step(wait, compareStep, dispatchcli.StepInput{Path: path, Query: asks.CreateQuery{DryRun: true}.Values(), Body: compare}, &verdict)
		cancel()
		switch {
		case err == nil && verdict.Outcome == "refused":
			return refusedAsk(verdict)
		case err == nil:
			body.Comparison = compare.Comparison
			if verdict.Outcome == "not_made" {
				notMade = verdict.Reason
			}
		case olderBuild(err):
		default:
			body.Comparison, body.Unread, notMade = compare.Comparison, true, "unread"
		}
	}
	body.Question, err = pictures.Post(ctx, x, body.Question, pics, pictureOwner, actor)
	if err != nil {
		return err
	}
	var created asks.Created
	answer, err := x.Step(ctx, createStep, dispatchcli.StepInput{Path: path, Body: body}, &created)
	if err != nil {
		return err
	}
	if err := refuseUnplaced(created, body); err != nil {
		return err
	}
	if created.IssueKey != nil && *created.IssueKey != "" {
		p = place{key: *created.IssueKey}
	}
	topic := p.topic()
	line := "Asked " + created.ID + " on " + topic.Label
	if created.Under != nil && *created.Under != "" {
		line += " under " + *created.Under
	}
	line += " (urgency " + created.Urgency + ")"
	if created.WaitingOnPerson != "" {
		line += ", waiting on " + created.WaitingOnPerson
	}
	line += ": " + created.Question
	x.Written(line)
	project := p.projectKey()
	checked := advice.ComparedByMeaning(ctx, x, advice.Written{Step: "search-related", Project: project, Issue: p.key, Document: p.document, Text: created.Question}, created.Advice)
	lines := append([]string{line}, notComparedLines(created.Comparison, body, notMade)...)
	var suggestions *advice.Suggestions
	if checked != nil {
		suggestions = checked.Suggestions
	}
	lines = append(lines, advice.RelatedCheckLines(suggestions, advice.Check{Project: project, Text: in.question, Link: x.Link, Answers: previousAnswers(ctx, x, suggestions)})...)
	lines = append(lines, advice.DecisionSupportLine)
	if p.key != "" {
		lines = append(lines, advice.DeclinedAskLines(created.Advice, p.key, x.Link)...)
	}
	lines = append(lines, followLine(ctx, x, p))
	lines = append(lines, advice.OtherLines(func() ([]string, error) {
		runs := p.key != "" && advice.LegionRunsPostedIssue(ctx, x, "read-advice-issue", advice.Post{Tool: "dispatch_ask", Issue: p.key}, created.Advice)
		return advice.Lines("dispatch_ask", topic.Label, created.Advice, advice.Options{LegionRunsIssue: runs}), nil
	})...)
	return x.Print(clikit.Resource, answer.Body, recipients.Append(strings.Join(lines, "\n"), answer.Body))
}

func printDryRun(x dispatchcli.Exec, body any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(body); err != nil {
		return err
	}
	out := bytes.TrimRight(b.Bytes(), "\n")
	return x.Print(clikit.Composite, out, string(out))
}

func olderBuild(err error) bool {
	if remote, ok := answered(err, 400); ok {
		return strings.Contains(remote.Problem.Detail, "dry_run")
	}
	_, missing := answered(err, 404)
	_, notAllowed := answered(err, 405)
	return missing || notAllowed
}

func refusedAsk(v asks.Verdict) error {
	lines := []string{"Not asked: a person may already have answered this. No question was created and nobody was notified.", ""}
	for i, m := range v.Matches {
		owner := "A project document"
		if m.IssueKey != nil && *m.IssueKey != "" {
			owner = *m.IssueKey
		}
		at := m.AnsweredAt
		if len(at) > 10 {
			at = at[:10]
		}
		head := fmt.Sprintf("%d. %s, answered by %s on %s.", i+1, owner, actorActText(m.AnsweredBy.User, m.AnsweredBy.Act), at)
		if m.OtherPerson && v.WouldGoTo != "" {
			head += " Your question would go to " + v.WouldGoTo + "."
		}
		lines = append(lines, head, "   Question: "+quoted(m.Question))
		if len(m.Chosen) > 0 {
			lines = append(lines, "   Chosen: "+quoted(strings.Join(m.Chosen, ", ")))
		}
		if m.Written != nil && *m.Written != "" {
			lines = append(lines, "   Answer: "+quoted(*m.Written))
		}
		lines = append(lines, "   "+m.Href, "")
	}
	lines = append(lines,
		"If an answer above settles your question, act on it. It allows only what it names.",
		"Ask again if it is about another thing, if your case needs an approval of its own, or",
		"if something newer changes it. Say in the question what is different, and run the same",
		"command with --force --refusal "+short(v.ID))
	return clikit.Failure(clikit.Problem{Code: "ASK_ALREADY_ANSWERED", Applied: clikit.AppliedNo, Detail: strings.Join(lines, "\n")})
}

func quoted(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.FieldsFunc(text, func(r rune) bool {
		return r == '\n' || r == '\r' || r == '\v' || r == '\f' || r == '\u0085' || r == '\u2028' || r == '\u2029'
	})
	return strings.Join(lines, "\n   | ")
}

func notComparedLines(tied *asks.Tied, body asks.Create, heard string) []string {
	reason := heard
	if tied != nil {
		reason = ""
		if tied.Outcome == "not_made" {
			reason = tied.Reason
		}
	}
	words := reason
	if w, ok := notMadeWords[reason]; ok {
		words = w
	}
	if body.Comparison == "" && !body.Force {
		words = "this Dispatch server does not compare questions yet"
	}
	if words == "" {
		return nil
	}
	return []string{"Not compared with earlier answers: " + words + "."}
}

func refuseUnplaced(created asks.Created, body asks.Create) error {
	if created.Under != nil && *created.Under != "" {
		return nil
	}
	where, field := "", ""
	switch {
	case body.Under != nil:
		where, field = "under "+*body.Under, "under"
	case body.RespondsTo != nil:
		where, field = "beside "+*body.RespondsTo, "responds_to"
	default:
		return nil
	}
	return clikit.Failure(clikit.Problem{Code: "ASK_UNPLACED", Applied: clikit.AppliedYes, Detail: fmt.Sprintf("Dispatch opened ask %s without its place %s: this Dispatch server predates %s and wrote it at the top of the issue; upgrade the server", created.ID, where, field)})
}

func previousAnswers(ctx context.Context, x dispatchcli.Exec, s *advice.Suggestions) map[string][]string {
	if s == nil {
		return nil
	}
	answers := map[string][]string{}
	for _, hit := range s.Related {
		if hit.Kind != "ask" || hit.Ask == nil || hit.Ask.State != "answered" {
			continue
		}
		var read asks.Read
		if _, err := x.Step(ctx, "read-ask", dispatchcli.StepInput{Path: map[string]string{"id": hit.ID}}, &read); err != nil || read.Ask.Answer == nil {
			continue
		}
		a := read.Ask.Answer
		chosen, text := "none", "none"
		if len(a.Selected) > 0 {
			chosen = strings.Join(a.Selected, ", ")
		}
		if a.Text != nil && *a.Text != "" {
			text = strings.ReplaceAll(strings.ReplaceAll(*a.Text, "\r\n", "\n"), "\n", "\n    ")
		}
		answers[hit.ID] = []string{
			"  Answered by " + actorActText(a.User, a.Act) + " at " + a.At + " · options chosen: " + chosen,
			"  Answer text: " + text,
		}
	}
	return answers
}
