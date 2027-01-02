package toolspec

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/statements"
)

const (
	standingCommandsPath = "packages/envoy/internal/dispatch/toolspec/testdata/standing_commands.txt"
	standingCommandsSum  = "5d68ddf3b8482af5e156df4424d2a70f62ba9f766313381af5725dd012eb2058"
)

var commandWords = statements.Words{
	Thing:    "command",
	Says:     "which job it does: write that as the first sentence of its description, in packages/contracts/src/dispatch-tools or dispatch-route-tools",
	Same:     "do the same job",
	Until:    "`until: { ends: \"<end>\", deletedBy: \"<issue>\" }` in its declaration",
	Replaces: "`replaces: \"<command>\"`",
	Nearest:  "`nearest: { name: \"<command>\", why: \"<why>\" }` in its declaration",
}

var helpSentence = regexp.MustCompile(`(?s)^(.*?[.!?])(?:[\s\v\p{Z}\x{feff}]|$)`)

func firstSentence(description string) string {
	if cut := helpSentence.FindStringSubmatch(description); cut != nil {
		return cut[1]
	}
	return description
}

func commandRefusals(tools []DispatchTool, standing string) []string {
	set := statements.Set{Words: commandWords, Standing: statements.Lines(standing)}
	for _, tool := range tools {
		statement := statements.Statement{Name: tool.Name, Says: strings.TrimSpace(firstSentence(tool.Description)), Replaces: tool.Replaces}
		if tool.Nearest != nil {
			statement.Nearest, statement.Why = tool.Nearest.Name, tool.Nearest.Why
		}
		if tool.Until != nil {
			statement.Temporary, statement.Until, statement.DeletedBy = true, tool.Until.Ends, tool.Until.DeletedBy
		}
		set.Stated = append(set.Stated, statement)
		set.Exist = append(set.Exist, tool.Name)
	}
	return set.Refusals()
}

func standingCommandsRefusal(standing []byte) string {
	return statements.StandingRefusal(standingCommandsPath, standingCommandsSum, standing, commandWords)
}

func TestEveryCommandStatesItsJob(t *testing.T) {
	t.Parallel()
	standing, err := os.ReadFile("testdata/standing_commands.txt")
	if err != nil {
		t.Fatal(err)
	}
	if problem := standingCommandsRefusal(standing); problem != "" {
		t.Error(problem)
	}
	const planted = "dispatch_planted_control"
	if standingCommandsRefusal(append(slices.Clone(standing), planted+"\n"...)) == "" {
		t.Errorf("control, a command added to %s: no refusal", standingCommandsPath)
	}
	for _, problem := range commandRefusals(DispatchTools, string(standing)) {
		t.Errorf("%s. After a change of the declaration, run `bun run gen:go` in packages/contracts: this test reads the Go that it writes", problem)
	}

	added := DispatchTool{Name: planted, Description: "Do what no other command does."}
	problems := commandRefusals(append(slices.Clone(DispatchTools), added), string(standing))
	if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, planted+" is a new command") }) {
		t.Errorf("control, a new command that names no nearest one: %q, want it refused", problems)
	}
}

func TestACommandIsRefused(t *testing.T) {
	t.Parallel()
	follow := DispatchTool{Name: "dispatch_follow", Description: "Follow a thread. You get each reply."}
	ending := follow
	ending.Until = &ToolEnd{Ends: "no session follows with it", DeletedBy: "ABC-1"}
	endless := follow
	endless.Until = &ToolEnd{Ends: "no session follows with it"}
	nearest := &ToolNearest{Name: "dispatch_follow", Why: "it sends each new reply, and a pin sends nothing"}
	const pins = "Pin a thread. It sends nothing."

	for _, row := range []struct {
		name  string
		old   DispatchTool
		added DispatchTool
		want  string
	}{
		{"a whole statement", follow, DispatchTool{Description: pins, Nearest: nearest}, ""},
		{"an empty description", follow, DispatchTool{Nearest: nearest}, "dispatch_pin does not say which job it does"},
		{"a blank description", follow, DispatchTool{Description: " \n", Nearest: nearest}, "dispatch_pin does not say which job it does"},
		{"the first sentence of another command", follow, DispatchTool{Description: "Follow a thread. It sends nothing.", Nearest: nearest}, "dispatch_follow and dispatch_pin do the same job"},
		{"no nearest command", follow, DispatchTool{Description: pins}, "dispatch_pin is a new command"},
		{"a nearest command with no reason", follow, DispatchTool{Description: pins, Nearest: &ToolNearest{Name: "dispatch_follow"}}, "dispatch_pin does not say why dispatch_follow cannot do it"},
		{"a nearest command that does not exist", follow, DispatchTool{Description: pins, Nearest: &ToolNearest{Name: "dispatch_gone", Why: "it was small"}}, "dispatch_pin names dispatch_gone as the nearest command"},
		{"a replaced command that does not exist", follow, DispatchTool{Description: pins, Replaces: "dispatch_gone"}, "dispatch_pin names dispatch_gone as the command that it replaces"},
		{"a replaced command with no end", follow, DispatchTool{Description: pins, Replaces: "dispatch_follow"}, "dispatch_pin replaces dispatch_follow, which has no end"},
		{"an end with no issue", endless, DispatchTool{Description: pins, Replaces: "dispatch_follow"}, "dispatch_follow is temporary"},
		{"the sentence of the temporary command that it replaces", ending, DispatchTool{Description: follow.Description, Replaces: "dispatch_follow"}, ""},
	} {
		row.added.Name = "dispatch_pin"
		got := commandRefusals([]DispatchTool{row.old, row.added}, "dispatch_follow\n")
		if len(got) != min(1, len(row.want)) || !strings.Contains(strings.Join(got, ""), row.want) {
			t.Errorf("%s: %q, want %q", row.name, got, row.want)
		}
	}
}

func TestTheStatementOfACommandIsTheSentenceThatTheHelpPrints(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ description, want string }{
		{"Read it. Then go.", "Read it."},
		{"Read it.", "Read it."},
		{"Use v1.2 of .dispatch/spec now! Then go.", "Use v1.2 of .dispatch/spec now!"},
		{"Is it read?\nThen go.", "Is it read?"},
		{"One line\nand one more.\n\nThen go.", "One line\nand one more."},
		{"Read it.\u00a0Then go.", "Read it."},
		{"Read it.\ufeffThen go.", "Read it."},
		{"Read it.\u0085Then go.", "Read it.\u0085Then go."},
		{"Read it", "Read it"},
		{"", ""},
	} {
		if got := firstSentence(row.description); got != row.want {
			t.Errorf("the first sentence of %q: %q, want %q", row.description, got, row.want)
		}
	}
}
