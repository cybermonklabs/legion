package askcmd

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/asks"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/advice"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
	"github.com/spf13/cobra"
)

const (
	wholeA  = "01234567-89ab-cdef-0123-456789abcdef"
	wholeB  = "fedcba98-89ab-cdef-0123-456789abcdef"
	session = "11111111-2222-3333-4444-555555555555"
	nobody  = `"write_recipients":{"known":true,"items":[],"event_ids":[]}`
)

var pngHead = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

type leaf struct {
	cmd *cobra.Command
	c   dispatchcli.Command
}

type recorder struct {
	root   *cobra.Command
	groups map[string]*cobra.Command
	leaves map[string]leaf
}

func (r *recorder) Add(parent, cmd *cobra.Command, c dispatchcli.Command) {
	parent.AddCommand(cmd)
	r.leaves[cmd.CommandPath()] = leaf{cmd, c}
}

func (r *recorder) Group(name, short string) *cobra.Command {
	if g, ok := r.groups[name]; ok {
		return g
	}
	g := &cobra.Command{Use: name, Short: short}
	r.root.AddCommand(g)
	r.groups[name] = g
	return g
}

func (r *recorder) Migrate(...clikit.MigrationRow) {}
func (r *recorder) Program() *clikit.Program       { return nil }
func (r *recorder) Root() *cobra.Command           { return r.root }
func (r *recorder) Frame() dispatchcli.Frame       { return nil }

func run(t *testing.T, x *cmdtest.Exec, path string, argv ...string) error {
	t.Helper()
	r := &recorder{root: &cobra.Command{Use: "dispatch"}, groups: map[string]*cobra.Command{}, leaves: map[string]leaf{}}
	Add(r)
	l, ok := r.leaves[path]
	if !ok {
		t.Fatalf("no leaf %q", path)
	}
	if err := l.cmd.ParseFlags(argv); err != nil {
		t.Fatalf("parse %v: %v", argv, err)
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	x.Cmd = l.cmd
	return l.c.Run(t.Context(), x, l.cmd.Flags().Args())
}

func refusalOf(t *testing.T, err error) (int, clikit.Problem) {
	t.Helper()
	var ce *clikit.CommandError
	if !errors.As(err, &ce) {
		t.Fatalf("error %v is no command error", err)
	}
	return ce.Exit, ce.Problem
}

func printed(t *testing.T, x *cmdtest.Exec) string {
	t.Helper()
	if len(x.Printed) != 1 {
		t.Fatalf("printed %d successes; want 1", len(x.Printed))
	}
	return x.Printed[0].Text
}

func reply(body string) cmdtest.Reply { return cmdtest.Reply{Status: 200, Body: []byte(body)} }

func uploaded(slug string) cmdtest.Reply {
	return reply(`{"artifact":{"id":"artifact-` + slug + `","slug":"` + slug + `","name":"` + slug + `","issue_key":"DSP-41"},"version":{"number":1}}`)
}

func unknownHost() error {
	return clikit.Failure(clikit.Problem{Code: "UNKNOWN_DISPATCH_HOST", Applied: clikit.AppliedNo, Detail: "DISPATCH_HOST names no Dispatch server"})
}

func TestAskCreateRefusesAQuestionThatIsOnlyDevStdinBeforeAnyRequestNamingQuestionFile(t *testing.T) {
	x := &cmdtest.Exec{}
	err := run(t, x, "dispatch ask create", "--issue", "DSP-41", "--question", "/dev/stdin")
	exit, p := refusalOf(t, err)
	if exit != 2 || len(x.Calls) != 0 || !strings.Contains(strings.Join(p.Problems, "\n"), "--question-file -") {
		t.Fatalf("exit %d problems %q steps %v; want exit 2 naming --question-file - before any request", exit, p.Problems, x.Names())
	}
}

func TestAskCreateComparesThenUploadsThePictureThenCreatesTheAskAndPrintsTheAskedLine(t *testing.T) {
	x := &cmdtest.Exec{Files: map[string][]byte{"/work/shot.png": pngHead}, Replies: map[string][]cmdtest.Reply{
		"compare-issue-ask":  {reply(`{"id":"cmp-1","outcome":"passed"}`)},
		"upload-issue-image": {uploaded("shot-png")},
		"create-issue-ask":   {reply(`{"id":"` + wholeA + `","issue_key":"DSP-41","question":"Which window?","urgency":"med","state":"open","comparison":{"id":"cmp-1","outcome":"passed"},` + nobody + `}`)},
	}}
	err := run(t, x, "dispatch ask create", "--issue", "DSP-41", "--question", "Which window?", "--option", "Friday: after the freeze", "--option", "Monday", "--urgency", "med", "--image", "/work/shot.png")
	if err != nil {
		t.Fatal(err)
	}
	if names := x.Names(); len(names) < 3 || !slices.Equal(names[:3], []string{"compare-issue-ask", "upload-issue-image", "create-issue-ask"}) {
		t.Fatalf("steps %v; want the comparison, then the upload, then the create", names)
	}
	compare, create := x.Calls[0].In, x.Calls[2].In
	if compare.Query.Get("dry_run") != "true" || compare.Path["key"] != "DSP-41" || create.Path["key"] != "DSP-41" {
		t.Fatalf("compare %+v create %+v", compare, create)
	}
	sent, made := compare.Body.(asks.Create), create.Body.(asks.Create)
	if sent.Comparison == "" || made.Comparison != sent.Comparison || made.Force || made.Unread {
		t.Fatalf("comparison %q then %+v; want the create to name the comparison it made", sent.Comparison, made)
	}
	wantOptions := []asks.Option{{Label: "Friday", Description: "after the freeze"}, {Label: "Monday"}}
	if sent.Question != "Which window?" || !reflect.DeepEqual(made.Options, wantOptions) || made.Urgency != "med" {
		t.Fatalf("compare %+v create %+v", sent, made)
	}
	if made.Question != "Which window?\n\n![shot.png](dispatch://DSP-41/artifact/shot-png@v1)" {
		t.Fatalf("created question %q; want the picture line after the question", made.Question)
	}
	line := "Asked " + wholeA + " on DSP-41 (urgency med): Which window?"
	if !slices.Equal(x.WrittenLines, []string{line}) {
		t.Fatalf("written %q; want %q", x.WrittenLines, line)
	}
	text := printed(t, x)
	for _, want := range []string{line + "\n", advice.DecisionSupportLine, followsAsk, "Recipients: nobody."} {
		if !strings.Contains(text, want) {
			t.Fatalf("text %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "Not compared") {
		t.Fatalf("text %q says a comparison that passed was not made", text)
	}
}

func TestAskCreateWithForceSendsNoComparisonAndNamesTheRefusal(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"create-issue-ask": {reply(`{"id":"` + wholeA + `","issue_key":"DSP-41","question":"Again?","urgency":"low","comparison":{"id":"abcd1234","outcome":"forced"},` + nobody + `}`)},
	}}
	if err := run(t, x, "dispatch ask create", "--issue", "DSP-41", "--question", "Again?", "--force", "--refusal", "abcd1234"); err != nil {
		t.Fatal(err)
	}
	if names := x.Names(); len(names) == 0 || names[0] != "create-issue-ask" || slices.Contains(names, "compare-issue-ask") {
		t.Fatalf("steps %v; want the create and no comparison", names)
	}
	if made := x.Calls[0].In.Body.(asks.Create); !made.Force || made.Comparison != "abcd1234" {
		t.Fatalf("create %+v; want force with the refusal's comparison", made)
	}
}

func TestAskCreateThatAPersonMayHaveAnsweredCreatesNothingAndNamesTheAnswers(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"compare-issue-ask": {reply(`{"id":"0123abcd-0000-4000-8000-000000000009","outcome":"refused","would_go_to":"carol@example.com","matches":[{"ask":"` + wholeB + `","issue_key":"DSP-7","href":"/issues/DSP-7#ask","question":"Which window?","chosen":["Friday"],"written":"After the freeze.","answered_at":"2026-12-30T10:00:00Z","answered_by":{"user":"bob@example.com"},"other_person":true}]}`)},
	}}
	err := run(t, x, "dispatch ask create", "--issue", "DSP-41", "--question", "Which window?")
	exit, p := refusalOf(t, err)
	want := "Not asked: a person may already have answered this. No question was created and nobody was notified.\n\n" +
		"1. DSP-7, answered by bob@example.com on 2026-12-30. Your question would go to carol@example.com.\n" +
		"   Question: Which window?\n   Chosen: Friday\n   Answer: After the freeze.\n   /issues/DSP-7#ask\n\n" +
		"If an answer above settles your question, act on it. It allows only what it names.\n" +
		"Ask again if it is about another thing, if your case needs an approval of its own, or\n" +
		"if something newer changes it. Say in the question what is different, and run the same\n" +
		"command with --force --refusal 0123abcd"
	if exit != 1 || p.Detail != want || !slices.Equal(x.Names(), []string{"compare-issue-ask"}) {
		t.Fatalf("exit %d steps %v detail\n%s\nwant\n%s", exit, x.Names(), p.Detail, want)
	}
}

func TestAskCreateSaysAComparisonThatWasNotMade(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"compare-issue-ask": {reply(`{"id":"cmp-2","outcome":"not_made","reason":"time"}`)},
		"create-issue-ask":  {reply(`{"id":"` + wholeA + `","issue_key":"DSP-41","question":"Q?","urgency":"med","comparison":{"id":"cmp-2","outcome":"not_made","reason":"time"},` + nobody + `}`)},
	}}
	if err := run(t, x, "dispatch ask create", "--issue", "DSP-41", "--question", "Q?"); err != nil {
		t.Fatal(err)
	}
	if text := printed(t, x); !strings.Contains(text, "\nNot compared with earlier answers: the comparison had no result in time.\n") {
		t.Fatalf("text %q", text)
	}
}

func TestAskCreateDryRunRefusesAnUnknownHostWithNoRequest(t *testing.T) {
	x := &cmdtest.Exec{Dry: true, SessionErr: unknownHost()}
	err := run(t, x, "dispatch ask create", "--issue", "DSP-41", "--question", "Q?")
	if _, p := refusalOf(t, err); p.Code != "UNKNOWN_DISPATCH_HOST" || len(x.Calls) != 0 || len(x.Printed) != 0 {
		t.Fatalf("problem %+v steps %v; want the identity refusal before the dry run", p, x.Names())
	}
}

func TestAskReplyLooksAStartUpAmongTheIssuesOpenAsksAndSendsTheMentionsInOrder(t *testing.T) {
	x := &cmdtest.Exec{Replies: map[string][]cmdtest.Reply{
		"read-issue":           {reply(`{"key":"DSP-41","open_asks":[{"id":"` + wholeA + `"},{"id":"` + wholeB + `"}]}`)},
		"create-issue-comment": {reply(`{"id":"` + wholeB + `","issue_key":"DSP-41","body":"Still running.","ask_id":"` + wholeA + `","ask_waiting_on":"agent",` + nobody + `}`)},
	}}
	err := run(t, x, "dispatch ask reply", "01234567", "--issue", "DSP-41", "--body", "Still running.", "--turn", "agent",
		"--mention-role", "legion-acme-controller", "--mention", "session:ses_01-AB", "--mention-person", "bob@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if names := x.Names(); len(names) < 2 || !slices.Equal(names[:2], []string{"read-issue", "create-issue-comment"}) {
		t.Fatalf("steps %v", names)
	}
	if x.Calls[0].In.Query.Get("include") != "open_asks" || x.Calls[1].In.Path["key"] != "DSP-41" {
		t.Fatalf("read %+v post %+v", x.Calls[0].In, x.Calls[1].In)
	}
	post := x.Calls[1].In.Body.(posts.CommentPost)
	wantMentions := []posts.Mention{{Target: "role:legion-acme-controller"}, {Target: "session:ses_01-AB"}, {Target: "person:bob@example.com"}}
	if post.AskID == nil || *post.AskID != wholeA || post.Turn == nil || *post.Turn != "agent" || post.Body != "Still running." || !reflect.DeepEqual(post.Mentions, wantMentions) {
		t.Fatalf("post %+v", post)
	}
	line := "Replied on ask " + wholeA + " (comment " + wholeB + "; ask now waiting on agent)."
	if !slices.Equal(x.WrittenLines, []string{line}) || !strings.HasPrefix(printed(t, x), line+" "+followsAsk) {
		t.Fatalf("written %q text %q", x.WrittenLines, printed(t, x))
	}
}

func TestAskReplyRefusesAnEmptyOrPrefixedRoleBeforeAnyRequest(t *testing.T) {
	x := &cmdtest.Exec{}
	err := run(t, x, "dispatch ask reply", wholeA, "--issue", "DSP-41", "--body", "x", "--mention-role", " ", "--mention-role", "role:legion-acme-controller")
	exit, p := refusalOf(t, err)
	want := []string{
		"--mention-role needs a role's name, not an empty value",
		"--mention-role takes a role's name alone, so --mention-role role:legion-acme-controller would send role:role:legion-acme-controller: write --mention-role legion-acme-controller, or --mention role:legion-acme-controller",
	}
	if exit != 2 || len(x.Calls) != 0 || !slices.Equal(p.Problems, want) {
		t.Fatalf("exit %d problems %q steps %v", exit, p.Problems, x.Names())
	}
}

func TestAskReplyDryRunRefusesAnUnknownHostWithNoRequest(t *testing.T) {
	x := &cmdtest.Exec{Dry: true, SessionErr: unknownHost()}
	err := run(t, x, "dispatch ask reply", wholeA, "--issue", "DSP-41", "--body", "x")
	if _, p := refusalOf(t, err); p.Code != "UNKNOWN_DISPATCH_HOST" || len(x.Calls) != 0 {
		t.Fatalf("problem %+v steps %v", p, x.Names())
	}
}

func TestAskListReadsTheSessionsOpenAsksAndGroupsThemByWhoseTurnItIs(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	x := &cmdtest.Exec{Now: now, Place: dispatchcli.Origin{SessionID: session}, Replies: map[string][]cmdtest.Reply{
		"list-open-ask": {reply(`{"items":[` +
			`{"id":"` + wholeA + `","ref":"dispatch://DSP-41/ask/` + wholeA + `","question":"Which window?","kind":"question","urgency":"med","created_at":"2027-01-02T10:59:00Z","priority":1,"issue":{"key":"DSP-41","title":"Release"},"document":null,"waiting_on":"human","waiting_on_person":"bob@example.com"},` +
			`{"id":"` + wholeB + `","ref":"dispatch://ACME/artifact/plan/ask/` + wholeB + `","question":"Ready?","kind":"question","urgency":"low","created_at":"2027-01-02T11:59:15Z","priority":null,"issue":null,"document":{"project":"ACME","slug":"plan","name":"Plan"},"waiting_on":"agent"}` +
			`],"total":2,"limit":200,"offset":0}`)},
	}}
	if err := run(t, x, "dispatch ask list"); err != nil {
		t.Fatal(err)
	}
	q := x.Calls[0].In.Query
	if !slices.Equal(x.Names(), []string{"list-open-ask"}) || q.Get("state") != "open" || q.Get("author_session") != session || q.Get("project") != "" {
		t.Fatalf("steps %v query %v", x.Names(), q)
	}
	want := "2 unanswered asks you authored on active issues and project documents.\n\n" +
		"Waiting on human (1):\n- 1h 1m · P1 · DSP-41: Release · asked of bob@example.com · Which window? · dispatch://DSP-41/ask/" + wholeA + "\n\n" +
		"Waiting on agent (1):\n- 45s · ACME / Plan · asked of nobody · Ready? · dispatch://ACME/artifact/plan/ask/" + wholeB
	if got := printed(t, x); got != want {
		t.Fatalf("text\n%s\nwant\n%s", got, want)
	}
}

func TestAskListOutsideASessionNeedsAProject(t *testing.T) {
	x := &cmdtest.Exec{}
	exit, _ := refusalOf(t, run(t, x, "dispatch ask list"))
	if exit != 2 || len(x.Calls) != 0 {
		t.Fatalf("exit %d steps %v", exit, x.Names())
	}
}
