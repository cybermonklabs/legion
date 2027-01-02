package askcmd

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	advicewire "github.com/sjawhar/envoy/dispatchwire/advice"
	"github.com/sjawhar/envoy/dispatchwire/asks"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
	"github.com/sjawhar/envoy/internal/dispatchcli/pictures"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
	"github.com/sjawhar/envoy/internal/dispatchcli/recipients"
	"github.com/spf13/cobra"
)

const maxMentions = 10

type mentionEntry struct{ flag, value string }

type mentionFlag struct {
	entries *[]mentionEntry
	flag    string
}

func (m mentionFlag) String() string { return "" }
func (m mentionFlag) Type() string   { return "stringArray" }
func (m mentionFlag) Set(value string) error {
	*m.entries = append(*m.entries, mentionEntry{m.flag, value})
	return nil
}

var prefixed = map[string]struct{ prefix, names, value string }{
	"mention-role":   {"role:", "a role's name", "<name>"},
	"mention-person": {"person:", "a person's login", "<login>"},
}

func addAskReply(r dispatchcli.Registrar, group *cobra.Command) {
	cmd := &cobra.Command{Use: "reply ID", Short: "Reply in the thread of an ask.", Args: func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return clikit.Usage("Give one ID: the ask's whole id, at least its first 8 characters, or its dispatch://KEY/ask/<id> address.")
		}
		return nil
	}}
	var entries []mentionEntry
	f := cmd.Flags()
	f.String("issue", "", "The ask's issue: a key or owner/repo#n; defaults to LEGION_ISSUE")
	f.String("artifact", "", "The ask's project document: PROJECT/artifact/SLUG or its dispatch:// address")
	f.String("body", "", "The reply")
	f.String("body-file", "", "Read the reply from FILE, or - for stdin")
	f.Var(mentionFlag{&entries, "mention"}, "mention", "A role:<name>, session:<id> or person:<login> target; repeat for more")
	f.Var(mentionFlag{&entries, "mention-role"}, "mention-role", "A role's name, without role:; repeat for more, and mix with --mention to set the order")
	f.Var(mentionFlag{&entries, "mention-person"}, "mention-person", "A person's lowercase email login, without person:; repeat for more")
	f.String("turn", "", "Whose turn the ask is after the reply: agent or human")
	f.StringArray(pictures.Flag, nil, "A picture to attach; repeat for more")
	cmd.MarkFlagsMutuallyExclusive("body", "body-file")
	r.Add(group, cmd, dispatchcli.Command{Tool: "dispatch_comment", Run: func(ctx context.Context, x dispatchcli.Exec, args []string) error {
		return runAskReply(ctx, x, args, entries)
	}, Guards: replyGuards(), Declaration: clikit.Declaration{
		Kind: clikit.Resource, Source: source,
		Description: "Reply in the thread of an ask on its issue or project document. A short ID is looked up among the open asks of --issue or --artifact. The reply hands the ask to the person unless --turn agent keeps it with the agent.",
		Arguments:   []clikit.Argument{{Name: "ID", Binding: "reply_to_ask", Description: "The ask's whole id, at least its first 8 characters, or its dispatch://KEY/ask/<id> address.", Required: true}},
		Input:       noStdin,
		Flags:       map[string]clikit.FlagDetails{"body": {FileForm: "--body-file"}, "turn": {Values: []string{"agent", "human"}}},
		Output:      "The line `Replied on ask <id> (comment <id>; ask now waiting on <who>)`, the follow line and the advice of the write; then the Recipients line.",
		Errors:      "Exit 2 names a missing or invalid flag, mention or ID before any request. Exit 1 gives POST_ID_START_UNRESOLVED for a short ID that names no open ask or several, or Dispatch's refusal.",
		Authority:   authority,
		Examples: []clikit.Example{
			{Command: "dispatch ask reply 01234567-0000-4000-8000-000000000001 --issue DSP-1 --body 'The replica check is still running.' --turn agent", Class: "fake"},
		},
		Marks: clikit.Marks{Writes: true},
	}})
}

func replyGuards() map[string]dispatchcli.Guard {
	pass := func(context.Context, dispatchcli.Exec, dispatchcli.StepInput) error { return nil }
	return map[string]dispatchcli.Guard{"create-document-comment": pass, "reply-direct-comment": pass}
}

func mentionsOf(entries []mentionEntry) ([]posts.Mention, []string) {
	var mentions []posts.Mention
	var problems []string
	seen := map[string]bool{}
	for _, e := range entries {
		target := e.value
		if p, ok := prefixed[e.flag]; ok {
			value := strings.TrimSpace(e.value)
			switch {
			case value == "":
				problems = append(problems, fmt.Sprintf("--%s needs %s, not an empty value", e.flag, p.names))
				continue
			case strings.HasPrefix(value, p.prefix):
				problems = append(problems, fmt.Sprintf("--%s takes %s alone, so --%s %s would send %s%s: write --%s %s, or --mention %s", e.flag, p.names, e.flag, value, p.prefix, value, e.flag, strings.TrimPrefix(value, p.prefix), value))
				continue
			}
			target = p.prefix + value
		}
		kind, name, _ := strings.Cut(target, ":")
		if name == "" || (kind != "role" && kind != "session" && kind != "person") {
			problems = append(problems, "mention target must be role:<name>, session:<id>, or person:<login>")
			continue
		}
		if seen[target] {
			problems = append(problems, "mentions must not repeat a target")
			continue
		}
		seen[target] = true
		mentions = append(mentions, posts.Mention{Target: target})
	}
	delivered := 0
	for _, m := range mentions {
		if !strings.HasPrefix(m.Target, "person:") {
			delivered++
		}
	}
	if delivered > maxMentions {
		problems = append(problems, fmt.Sprintf("mentions allow at most %d targets", maxMentions))
	}
	return mentions, problems
}

func askID(value string) (string, string, owner, []string) {
	if strings.HasPrefix(value, "dispatch://") {
		ref, ok := postref.Parse(value)
		if !ok || ref.Kind != postref.Ask {
			return "", "", owner{}, []string{"ID must be an ask's id or its dispatch://KEY/ask/<id> address"}
		}
		if ref.Issue != "" {
			return ref.ID, ref.Block, owner{issue: docref.Ref{Kind: docref.Issue, Issue: ref.Issue}}, nil
		}
		document, err := docref.Parse(ref.Project + "/artifact/" + ref.Document)
		if err != nil {
			return "", "", owner{}, []string{"ID must be an ask's id or its dispatch:// address"}
		}
		return ref.ID, ref.Block, owner{document: document}, nil
	}
	if whole, ok := postref.Whole(value); ok {
		return whole, "", owner{}, nil
	}
	if err := postref.CheckStart(postref.Ask, value); err != nil {
		return "", "", owner{}, []string{"ask ids are uuids. Write the whole id, or at least its first 8 characters."}
	}
	return strings.ToLower(value), "", owner{}, nil
}

func runAskReply(ctx context.Context, x dispatchcli.Exec, args []string, entries []mentionEntry) error {
	var problems []string
	body, given, err := textFlag(x, "body")
	switch {
	case err != nil:
		problems = append(problems, problemsOf(err)...)
	case !given:
		problems = append(problems, "--body or --body-file is required")
	}
	mentions, problem := mentionsOf(entries)
	problems = append(problems, problem...)
	turn := optional(x, "turn")
	if turn != nil && *turn != "agent" && *turn != "human" {
		problems = append(problems, fmt.Sprintf("--turn must be agent or human, not %q", *turn))
	}
	id, block, o, problem := askID(args[0])
	problems = append(problems, problem...)
	if len(problem) == 0 && o.issue.Kind == "" && o.document.Kind == "" {
		artifact, _ := flagValue(x, "artifact")
		var named []string
		o, named = ownerOf(x, artifact)
		problems = append(problems, named...)
	}
	if len(problems) > 0 {
		return clikit.Usage(problems...)
	}
	pics, err := pictures.Read(x)
	if err != nil {
		return err
	}
	actor, err := identity(ctx, x)
	if err != nil {
		return err
	}
	post := posts.CommentPost{Actor: actor}
	post.Body, post.AskID, post.Turn, post.Mentions = body, &id, turn, mentions
	if block != "" {
		post.ReplyToBlock = &block
	}
	if x.DryRun() {
		return printDryRun(x, post)
	}
	p, err := resolvePlace(ctx, x, o)
	if err != nil {
		return err
	}
	if _, whole := postref.Whole(id); !whole {
		if id, err = askOfStart(ctx, x, p, id); err != nil {
			return err
		}
		post.AskID = &id
	}
	pictureOwner, step, path := pictures.Issue(p.key), "create-issue-comment", map[string]string{"key": p.key}
	if p.key == "" {
		pictureOwner, step, path = pictures.Project(p.project), "create-document-comment", map[string]string{"id": p.document}
	}
	if post.Body, err = pictures.Post(ctx, x, post.Body, pics, pictureOwner, actor); err != nil {
		return err
	}
	var replied asks.Replied
	answer, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path, Body: post}, &replied)
	if err != nil {
		return err
	}
	state := ""
	if replied.AskWaitingOn != nil && *replied.AskWaitingOn != "" {
		state = "; ask now waiting on " + *replied.AskWaitingOn
	}
	line := "Replied on ask " + id + " (comment " + replied.ID + state + ")."
	x.Written(line)
	lines := []string{line + " " + followLine(ctx, x, p)}
	ownAsk := replied.Advice != nil && slices.ContainsFunc(replied.Advice.YourOpenAsks, func(a advicewire.AdviceAsk) bool { return a.ID == id })
	lines = append(lines, advice.OtherLines(func() ([]string, error) {
		runs := p.key != "" && advice.LegionRunsPostedIssue(ctx, x, "read-advice-issue", advice.Post{Tool: "dispatch_comment", Issue: p.key, AskReply: true}, replied.Advice)
		return advice.Lines("dispatch_comment", p.topic().Label, replied.Advice, advice.Options{AskReply: true, ReplyToOwnAsk: ownAsk, LegionRunsIssue: runs}), nil
	})...)
	return x.Print(clikit.Resource, answer.Body, recipients.Append(strings.Join(lines, "\n"), answer.Body))
}

func askOfStart(ctx context.Context, x dispatchcli.Exec, p place, start string) (string, error) {
	var open []asks.Listed
	ownerName := "this issue"
	if p.key != "" {
		var read asks.IssueOpenAsks
		in := dispatchcli.StepInput{Path: map[string]string{"key": p.key}, Query: issues.IssueReadV2Query{Include: []string{"open_asks"}}.Values()}
		if _, err := x.Step(ctx, "read-issue", in, &read); err != nil {
			return "", err
		}
		open = read.OpenAsks
	} else {
		ownerName = "this document"
		var page dispatchwire.Page[asks.Listed]
		in := dispatchcli.StepInput{Path: map[string]string{"id": p.document}, Query: asks.ListQuery{State: "open"}.Values()}
		if _, err := x.Step(ctx, "list-document-ask", in, &page); err != nil {
			return "", err
		}
		open = page.Items
	}
	ids := make([]string, len(open))
	for i, a := range open {
		ids[i] = a.ID
	}
	return postref.Match(postref.Ask, start, ownerName, ids)
}
