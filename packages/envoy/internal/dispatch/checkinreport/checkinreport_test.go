package checkinreport_test

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var hostile = []string{
	"", " ", "-", "--", "nothing", "none.", "?", "a: b", ": ", "Finished:", "**Finished:** x", "Blocked: nothing",
	"🚀 emoji 👩🏽‍💻 and flags 🇫🇷", "שלום עולם مرحبا بالعالم", "\u202eright to left override\u202c", "zero\u200bwidth\u200djoin",
	"\ufeffbyte order mark", "e\u0301 combining", "```go\nfunc main() {}\n```", "~~~\nfence\n~~~", "`code` and ``double``",
	"[a link](https://example.com/x)", "<https://example.com/y>", "see https://example.com/z.", "www.example.com", "mail a@example.com",
	"![image](https://example.com/i.png)", "[ref]: https://example.com/def", "[ref]", "[^note]", "[^note]: text",
	"<b>bold</b> <script>alert(1)</script>", "<!-- comment -->", "&amp; &lt; &#35; &#0;", "# heading", "## heading ##",
	"> quote", ">> nested", "- item", "* item", "+ item", "1. item", "1) item", "- [ ] task", "---", "***", "___", "===",
	"| a | b |\n|---|---|\n| 1 | 2 |", "**bold** __bold__ *em* _em_ ~~struck~~", "snake_case_name and *a* b*", "\\", "back\\slash\\",
	"trailing two spaces  ", "line one\nline two", "crlf\r\nline", "cr\ronly", "sep\u2028line\u2029para\u0085next",
	"tab\there", "nul\x00byte", "del\x7fchar", "bell\x07", "bad \xff\xfe utf8", ":::ask\nWill it ship?\n:::", "{% raw %}",
	"@alice and @role:reviewer", "dispatch://ACME-1/tasks/default/impl-a", "ACME-1 and ACME-2/spec", "[[wiki]]", "$$x^2$$",
	"    indented code", "\tindented with a tab", "term\n: definition", "a\\\nb", "*", "_", "`", "~", "[", "]", "(", ")",
	"!", "<", ">", "&", "#", "|", ":", "\"", "'", "%", "%20", "1.", "-1", "+", "=", "<br>", "</p>", "<x a='1'>",
	"[PR 12](https://example.com/o/r/pull/12)", "see [the plan](dispatch://ACME-1/documents/plan).", "([a](https://example.com/a))",
	"x[a](https://example.com/b)", "[a](https://example.com/c)y", "[a](https://example.com/d)[b](https://example.com/d)",
	"[](https://example.com/e)", "[ ](https://example.com/f)", "[ a ](https://example.com/f)", "[a](ftp://example.com/g)",
	"[a](https://example.com/h i)", "[a](https://example.com/(j))", "[a](https://example.com/?k=1&amp;l=2)",
	"[a](https://example.com/?k=1&l=2)", "[a](dispatch://ACME-1/tasks/default/impl-a)", "[https://example.com/m](https://example.com/m)",
	"[www.example.com](http://www.example.com)", "[mail a@example.com](https://example.com/n)", "[a *b* `c` \\ <d>](https://example.com/p)",
	"![a](https://example.com/q)", "https://example.com/r [a](https://example.com/r)", "[a](https://example.com/s)https://example.com/s",
	"[a](https://example.com/s) https://example.com/s", "[a](HTTPS://example.com/t)", "[a](https://example.com/u \"title\")",
	"[a](<https://example.com/v>)", "[a](https://example.com/w)!", "[a](https://example.com/x_y_*z*)", "[[a](https://example.com/z)]",
}

var taskIDs = []string{"impl-a", "IMPL-A", "review", "a b", "ü-task", "a/b", "%", "x:y", "(x)", "-", "", "t_1", "🚀"}

func randomText(r *rand.Rand) string {
	if r.IntN(12) == 0 {
		var b strings.Builder
		for b.Len() < 4000 {
			b.WriteString(hostile[r.IntN(len(hostile))])
			b.WriteString(string(rune(r.IntN(0x3000))))
		}
		return b.String()
	}
	parts := make([]string, r.IntN(4))
	for i := range parts {
		switch r.IntN(3) {
		case 0:
			runes := make([]rune, r.IntN(8))
			for j := range runes {
				runes[j] = rune(r.IntN(0x10ffff))
			}
			parts[i] = string(runes)
		default:
			parts[i] = hostile[r.IntN(len(hostile))]
		}
	}
	return strings.Join(parts, []string{"", " ", "\n", "\n\n"}[r.IntN(4)])
}

func randomItems(r *rand.Rand) []string {
	items := make([]string, r.IntN(4))
	for i := range items {
		items[i] = randomText(r)
	}
	return items
}

func randomReport(r *rand.Rand) (checkinreport.Report, map[string]string) {
	report := checkinreport.Report{
		Overall: randomText(r), Finished: randomItems(r), Doing: randomItems(r), FromYou: randomItems(r),
	}
	names := map[string]string{}
	for range r.IntN(4) {
		names[taskIDs[r.IntN(len(taskIDs))]] = randomText(r)
	}
	for range r.IntN(4) {
		what := randomText(r)
		if r.IntN(2) == 0 {
			what = taskIDs[r.IntN(len(taskIDs))]
		}
		report.Blocked = append(report.Blocked, checkinreport.Blocked{What: what, Cause: randomText(r)})
	}
	for range r.IntN(5) {
		report.Tasks = append(report.Tasks, checkinreport.TaskLine{Task: taskIDs[r.IntN(len(taskIDs))], Line: randomText(r)})
	}
	return report, names
}

func requireReadsBack(t *testing.T, report checkinreport.Report, names map[string]string) string {
	t.Helper()
	text := checkinreport.Text("ACME-1", report, names)
	back, err := checkinreport.Parse(text)
	if err != nil {
		t.Fatalf("read back %#v from\n%s\n: %v", report, text, err)
	}
	want := checkinreport.Clean(report)
	if !reflect.DeepEqual(back, want) {
		t.Fatalf("the text\n%s\nreads back as\n%#v\nnot\n%#v", text, back, want)
	}
	if again := checkinreport.Clean(want); !reflect.DeepEqual(again, want) {
		t.Fatalf("Clean changes its own answer %#v to %#v", want, again)
	}
	if same := checkinreport.Text("ACME-1", want, names); same != text {
		t.Fatalf("the clean report writes another text:\n%s\nnot\n%s", same, text)
	}
	parsed, err := pmdoc.Parse(text)
	if err != nil {
		t.Fatalf("parse %s: %v", text, err)
	}
	requirePlain(t, parsed, text, want, names)
	requirePlain(t, pmdoc.ReadForDisplay(text, pmdoc.DisplayBody), text, want, names)
	return text
}

func shownLines(report checkinreport.Report, names map[string]string) []string {
	or := func(text, shown string) string {
		if text == "" {
			return shown
		}
		return text
	}
	name := func(id string) string { return or(checkinreport.Field(names[id]), id) }
	words := checkinreport.Words
	listed := func(label string, items []string, none string) []string {
		switch len(items) {
		case 0:
			return []string{label + " " + none}
		case 1:
			return []string{label + " " + words(items[0])}
		}
		lines := []string{label}
		for _, item := range items {
			lines = append(lines, words(item))
		}
		return lines
	}
	lines := []string{or(words(report.Overall), "-")}
	lines = append(lines, listed("Finished:", report.Finished, "nothing new")...)
	lines = append(lines, listed("Doing:", report.Doing, "nothing")...)
	if len(report.Blocked) == 0 {
		lines = append(lines, "Blocked: nothing")
	} else {
		lines = append(lines, "Blocked:")
	}
	for _, b := range report.Blocked {
		switch _, task := names[b.What]; {
		case b.What == "":
			lines = append(lines, words(b.Cause))
		case task:
			lines = append(lines, name(b.What)+": "+or(words(b.Cause), "-"))
		default:
			lines = append(lines, b.What+": "+or(words(b.Cause), "-"))
		}
	}
	lines = append(lines, listed("From you:", report.FromYou, "nothing")...)
	if len(report.Tasks) > 0 {
		lines = append(lines, "Tasks:")
	}
	for _, task := range report.Tasks {
		lines = append(lines, name(task.Task)+": "+words(task.Line))
	}
	return lines
}

func linesOf(doc *pmdoc.Node) []string {
	var lines []string
	var words func(*pmdoc.Node) string
	words = func(n *pmdoc.Node) string {
		var b strings.Builder
		b.WriteString(n.Text)
		for _, child := range n.Children {
			b.WriteString(words(child))
		}
		return b.String()
	}
	for _, block := range doc.Children {
		if block.Type != "bullet_list" {
			lines = append(lines, words(block))
			continue
		}
		for _, item := range block.Children {
			lines = append(lines, words(item))
		}
	}
	return lines
}

func requirePlain(t *testing.T, doc *pmdoc.Node, text string, report checkinreport.Report, names map[string]string) {
	t.Helper()
	if got, want := linesOf(doc), shownLines(report, names); !reflect.DeepEqual(got, want) {
		t.Fatalf("the text\n%s\nshows\n%q\nnot\n%q", text, got, want)
	}
	fields := append(append(append([]string{report.Overall}, report.Finished...), report.Doing...), report.FromYou...)
	for _, b := range report.Blocked {
		fields = append(fields, b.Cause)
	}
	for _, task := range report.Tasks {
		fields = append(fields, task.Line)
	}
	written := strings.Join(fields, "\n")
	strongs, taskLinks := 0, 0
	var walk func(*pmdoc.Node)
	walk = func(n *pmdoc.Node) {
		switch n.Type {
		case "doc", "paragraph", "bullet_list", "list_item", "text":
		default:
			t.Fatalf("a field of %#v made a %s in\n%s", report, n.Type, text)
		}
		inStrong, inTask := false, ""
		for _, child := range n.Children {
			strong, task := false, ""
			for _, mark := range child.Marks {
				switch attrs, _ := mark.Attrs.Core.(pmdoc.LinkAttrs); mark.Type {
				case "strong":
					strong = true
				case "link":
					href, _ := attrs.Href.Get()
					if strings.HasPrefix(href, "dispatch://ACME-1/tasks/default/") {
						task = href
					} else if href != child.Text && href != "http://"+child.Text && href != "mailto:"+child.Text &&
						!strings.Contains(written, "["+child.Text+"]("+href+")") {
						t.Fatalf("a field of %#v links %q to %q in\n%s", report, child.Text, href, text)
					}
				default:
					t.Fatalf("a field of %#v made a %s mark in\n%s", report, mark.Type, text)
				}
			}
			if strong && !inStrong {
				strongs++
			}
			if task != "" && task != inTask {
				taskLinks++
			}
			inStrong, inTask = strong, task
			walk(child)
		}
	}
	walk(doc)
	wantStrongs, wantLinks := 4, len(report.Tasks)
	if len(report.Tasks) > 0 {
		wantStrongs++
	}
	for _, b := range report.Blocked {
		if _, task := names[b.What]; task && b.What != "" {
			wantLinks++
		} else if b.What != "" {
			wantStrongs++
		}
	}
	if strongs != wantStrongs || taskLinks != wantLinks {
		t.Fatalf("%d bold runs and %d task links, want %d and %d, in\n%s", strongs, taskLinks, wantStrongs, wantLinks, text)
	}
}

func TestEveryReportOfArbitraryFieldsReadsBackAsItsCleanForm(t *testing.T) {
	t.Parallel()
	seed := rand.Uint64()
	t.Logf("seed %d", seed)
	r := rand.New(rand.NewPCG(seed, 1))
	for range 3000 {
		report, names := randomReport(r)
		requireReadsBack(t, report, names)
	}
}

func TestEachHostileTextReadsBackInEachField(t *testing.T) {
	t.Parallel()
	for _, text := range append(hostile, strings.Repeat("🚀a*_`[<\n", 500), strings.Repeat("x", 4000)) {
		names := map[string]string{"impl-a": text}
		requireReadsBack(t, checkinreport.Report{
			Overall: text, Finished: []string{text}, Doing: []string{text, text}, FromYou: []string{text, text},
			Blocked: []checkinreport.Blocked{{What: text, Cause: text}, {What: "impl-a", Cause: text}, {Cause: text}},
			Tasks:   []checkinreport.TaskLine{{Task: "impl-a", Line: text}, {Task: text, Line: text}},
		}, names)
	}
}

func FuzzTextReadsBack(f *testing.F) {
	for _, text := range hostile {
		f.Add(text, text, text, text, text, text, "impl-a")
	}
	f.Fuzz(func(t *testing.T, overall, finished, doing, cause, fromYou, line, task string) {
		requireReadsBack(t, checkinreport.Report{
			Overall: overall, Finished: []string{finished}, Doing: []string{doing, finished}, FromYou: []string{fromYou, fromYou},
			Blocked: []checkinreport.Blocked{{What: task, Cause: cause}, {Cause: cause}},
			Tasks:   []checkinreport.TaskLine{{Task: task, Line: line}},
		}, map[string]string{task: line})
	})
}

// answer is a trial's answer as the trial recorded it, when Finished, Doing and From you were one
// text each.
type answer struct {
	Report struct {
		checkinreport.Report
		Finished string `json:"finished"`
		Doing    string `json:"doing"`
		FromYou  string `json:"from_you"`
	} `json:"report"`
	Stray []string `json:"stray"`
}

func TestEveryRealAnswerReadsBackWithItsWordsUnchanged(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("testdata/answers/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("read the real answers: %v, %d files", err, len(files))
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var real answer
		if err := json.Unmarshal(data, &real); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		report := real.Report.Report
		report.Finished, report.Doing = []string{real.Report.Finished}, []string{real.Report.Doing}
		report.FromYou = []string{real.Report.FromYou}
		names := map[string]string{}
		for _, task := range report.Tasks {
			names[task.Task] = "Name of " + task.Task
		}
		requireReadsBack(t, report, names)
		clean := checkinreport.Clean(report)
		one := func(items []string) string {
			if len(items) > 1 {
				t.Errorf("%s: one text became %d items: %q", file, len(items), items)
			}
			return strings.Join(items, "")
		}
		for i, pair := range [][2]string{
			{report.Overall, clean.Overall}, {real.Report.Finished, one(clean.Finished)}, {real.Report.Doing, one(clean.Doing)},
			{real.Report.FromYou, one(clean.FromYou)},
		} {
			saysNothing := i > 0 && pair[1] == "" && checkinreport.Empty(pair[0])
			if strings.Join(strings.Fields(pair[0]), " ") != pair[1] && !saysNothing {
				t.Errorf("%s: field %d changed beyond its spaces: %q became %q", file, i, pair[0], pair[1])
			}
		}
		lines := 0
		for _, task := range report.Tasks {
			if strings.TrimSpace(task.Line) != "" {
				lines++
			}
		}
		if len(clean.Tasks) != lines {
			t.Errorf("%s: %d task lines became %d", file, lines, len(clean.Tasks))
		}
	}
}

func TestParseReadsThePartsByTheirOrderNotByTheirWords(t *testing.T) {
	t.Parallel()
	report := checkinreport.Report{
		Overall: "On time.", Finished: []string{"The export."}, Doing: []string{"The mailer.", "Its tests."}, FromYou: []string{"nothing"},
		Blocked: []checkinreport.Blocked{{What: "mailer", Cause: "The provider."}, {What: "Billing", Cause: "Finance."}},
		Tasks:   []checkinreport.TaskLine{{Task: "export", Line: "Works."}, {Task: "mailer", Line: "Waits."}},
	}
	text := checkinreport.Text("ACME-1", report, map[string]string{"export": "Export", "mailer": "Mailer"})
	reworded := strings.NewReplacer(
		"**Finished:**", "**Done since the last time:**", "**Doing:**", "**Now:**", "**Blocked:**", "**Stuck:**",
		"**From you:**", "**Asked of you:**", "**Tasks:**", "**Lines:**", "[Export]", "[Another name]", "dispatch://ACME-1/", "dispatch://ACME-9/",
	).Replace(text)
	if reworded == text {
		t.Fatal("the test changed no words")
	}
	got, err := checkinreport.Parse(reworded)
	if err != nil {
		t.Fatalf("read %s: %v", reworded, err)
	}
	if want := checkinreport.Clean(report); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestParseRefusesATextThatTextDidNotWrite(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"", "On it.", "On time.\n\n**Finished:** x\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z\n\n- impl-a: no link",
		"On time.\n\n**Finished:** x\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z\n\n- [a](https://example.com): a link elsewhere",
		"On time.\n\nFinished: x\n\nDoing: y\n\nBlocked: nothing\n\nFrom you: z",
		"On time.\n\n**Finished:** `code`\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z",
		"On time.\n\n**Finished:** x **and** y\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z",
		"**On time.**\n\n**Finished:** x\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z",
		"On time.\n\n**Finished:** x\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z\n\n# More",
		"On time.\n\n**Finished:** [a](ftp://example.com)\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z",
		"On time.\n\n**Finished:** [a](https://example.com/(b))\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z",
		"On time.\n\n**Finished:** x\n\n- y\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z",
		"On time.\n\n**Finished:**\n\n- x\n\n  more\n\n**Doing:** y\n\n**Blocked:** nothing\n\n**From you:** z",
		"On time.\n\n**Finished:** x\n\n**Doing:** y\n\n- z\n\n**Blocked:** nothing\n\n**From you:** z",
	} {
		if got, err := checkinreport.Parse(text); !errors.Is(err, checkinreport.ErrNotAReport) {
			t.Errorf("Parse(%q) = %#v, %v; want ErrNotAReport", text, got, err)
		}
	}
}

// Words that Text did not write, before, between or after the parts of a report, make the text
// no report, since Parse would lose them.
func TestParseRefusesWordsBeforeBetweenOrAfterTheParts(t *testing.T) {
	t.Parallel()
	for _, report := range []checkinreport.Report{
		{Overall: "On time."},
		{
			Overall: "On time.", Finished: []string{"The export."}, Doing: []string{"The mailer.", "Its tests."},
			Blocked: []checkinreport.Blocked{{What: "export", Cause: "The provider."}}, FromYou: []string{"Choose a provider.", "Pay."},
			Tasks: []checkinreport.TaskLine{{Task: "export", Line: "Waits."}},
		},
	} {
		parts := strings.Split(checkinreport.Text("ACME-1", report, map[string]string{"export": "Export"}), "\n\n")
		if got, err := checkinreport.Parse(strings.Join(parts, "\n\n")); err != nil || !reflect.DeepEqual(got, checkinreport.Clean(report)) {
			t.Fatalf("the text that Text wrote reads back as %#v, %v; want %#v", got, err, checkinreport.Clean(report))
		}
		for at := range len(parts) + 1 {
			for _, words := range []string{"Separate work is blocked.", "**Note:** Separate work is blocked.", "**Tasks:** The next task is now blocked."} {
				text := strings.Join(slices.Concat(parts[:at], []string{words}, parts[at:]), "\n\n")
				if got, err := checkinreport.Parse(text); !errors.Is(err, checkinreport.ErrNotAReport) {
					t.Errorf("Parse(%q) = %#v, %v; want ErrNotAReport", text, got, err)
				}
			}
		}
	}
}

func TestCleanKeepsOneLineForEachTaskAndNoBlockThatSaysNothing(t *testing.T) {
	t.Parallel()
	got := checkinreport.Clean(checkinreport.Report{
		Overall: " -\n", Finished: []string{"a\n\n b", " ", "nothing new", "c"}, Doing: []string{"-", ""}, FromYou: []string{"Nothing."},
		Blocked: []checkinreport.Blocked{{Cause: "nothing"}, {Cause: "- "}, {What: "impl-a", Cause: "none"}, {Cause: "The review."}},
		Tasks: []checkinreport.TaskLine{
			{Task: "impl-a", Line: "Half."}, {Task: "review", Line: " "}, {Task: "", Line: "No task."},
			{Task: "impl-b", Line: "Started."}, {Task: "impl-a", Line: "Tests green."},
		},
	})
	want := checkinreport.Report{
		Overall: "", Finished: []string{"a b", "c"}, Doing: []string{}, FromYou: []string{},
		Blocked: []checkinreport.Blocked{{What: "impl-a", Cause: "none"}, {Cause: "The review."}},
		Tasks:   []checkinreport.TaskLine{{Task: "impl-a", Line: "Half. Tests green."}, {Task: "impl-b", Line: "Started."}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestAFieldThatSaysNothingShowsTheWordsOfAnEmptyOne(t *testing.T) {
	t.Parallel()
	for _, said := range []string{"", "-", "none", "Nothing.", "n/a", "*nothing*"} {
		for _, finished := range []string{said, "Nothing new.", "nothing new"} {
			report := checkinreport.Clean(checkinreport.Report{Overall: "On time.", Finished: []string{finished}, Doing: []string{said, said}, FromYou: []string{said}})
			if len(report.Finished) != 0 || len(report.Doing) != 0 || len(report.FromYou) != 0 {
				t.Fatalf("%q and %q clean to %#v", finished, said, report)
			}
			want := "On time.\n\n**Finished:** nothing new\n\n**Doing:** nothing\n\n**Blocked:** nothing\n\n**From you:** nothing"
			if text := checkinreport.Text("ACME-1", report, nil); text != want {
				t.Fatalf("%q and %q write\n%s", finished, said, text)
			}
		}
	}
	kept := checkinreport.Report{Overall: "On time.", Finished: []string{"nothing to show yet"}, Doing: []string{"nothing now"}, FromYou: []string{"nothing now; a merge by 3 Jan"}}
	if got := checkinreport.Clean(kept); !reflect.DeepEqual([]any{got.Finished, got.Doing, got.FromYou}, []any{kept.Finished, kept.Doing, kept.FromYou}) {
		t.Fatalf("words beyond nothing became %#v", got)
	}
}

func TestTwoItemsOrMoreStandAsAListUnderTheirLabelAndOneStandsAfterIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		finished, doing []string
		want            string
	}{
		{nil, []string{}, "**Finished:** nothing new\n\n**Doing:** nothing"},
		{[]string{"The export."}, []string{" ", "The mailer."}, "**Finished:** The export.\n\n**Doing:** The mailer."},
		{[]string{"The export.", "nothing", "- The import."}, []string{"The mailer.", "Its tests."},
			"**Finished:**\n\n- The export.\n- \\- The import.\n\n**Doing:**\n\n- The mailer.\n- Its tests."},
	} {
		report := checkinreport.Report{Overall: "On time.", Finished: c.finished, Doing: c.doing}
		text := checkinreport.Text("ACME-1", report, nil)
		if want := "On time.\n\n" + c.want + "\n\n**Blocked:** nothing\n\n**From you:** nothing"; text != want {
			t.Errorf("%q and %q write\n%s\nnot\n%s", c.finished, c.doing, text, want)
		}
		if back, err := checkinreport.Parse(text); err != nil || !reflect.DeepEqual(back, checkinreport.Clean(report)) {
			t.Errorf("%q and %q read back as %#v, %v", c.finished, c.doing, back, err)
		}
	}
}

func TestTheTaskLinesStandUnderTheirLabelApartFromAListOfFromYou(t *testing.T) {
	t.Parallel()
	report := checkinreport.Report{
		Overall: "On time.", FromYou: []string{"Choose the storage.", "Review the form."},
		Tasks: []checkinreport.TaskLine{{Task: "export", Line: "Works."}},
	}
	text := checkinreport.Text("ACME-1", report, map[string]string{"export": "Export"})
	want := "On time.\n\n**Finished:** nothing new\n\n**Doing:** nothing\n\n**Blocked:** nothing\n\n**From you:**\n\n" +
		"- Choose the storage.\n- Review the form.\n\n**Tasks:**\n\n- [Export](dispatch://ACME-1/tasks/default/export): Works."
	if text != want {
		t.Fatalf("the report writes\n%s\nnot\n%s", text, want)
	}
	if back, err := checkinreport.Parse(text); err != nil || !reflect.DeepEqual(back, checkinreport.Clean(report)) {
		t.Fatalf("it reads back as %#v, %v", back, err)
	}
}

func TestEmptySaysWhatTheFormPrototypeCallsEmpty(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]bool{
		"": true, "  ": true, "-": true, "N/A": true, "*TBD*": true, "`none`": true, "Nothing.": true, "'unknown'": true,
		"same!": true, "x": true, "...": true, "??": true, "nothing now": false, "no": false, "done": false,
		"Waits for the review.": false, "none of it": false, "—": false,
	} {
		if got := checkinreport.Empty(text); got != want {
			t.Errorf("Empty(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestALinkThatStandsAloneIsALinkAndEveryOtherStaysText(t *testing.T) {
	t.Parallel()
	type linked struct{ words, href string }
	for field, want := range map[string][]linked{
		"[PR 12](https://example.com/o/r/pull/12) merged":           {{"PR 12", "https://example.com/o/r/pull/12"}},
		"see ([the plan](dispatch://ACME-1/documents/plan)).":       {{"the plan", "dispatch://ACME-1/documents/plan"}},
		"[a](https://example.com/?k=1&l=2) and [b](http://e.com)!":  {{"a", "https://example.com/?k=1&l=2"}, {"b", "http://e.com"}},
		"x[a](https://example.com/b)":                               nil,
		"[a](https://example.com/c)y":                               nil,
		"[](https://example.com/e) [ ](https://example.com/f)":      nil,
		"[a](ftp://example.com/g) [a](HTTPS://example.com/g)":       nil,
		"[a](https://example.com/(j)) [a](https://example.com/h\\)": nil,
		"[a](https://example.com/?k=1&amp;l=2)":                     nil,
		"[a](dispatch://ACME-1/tasks/default/impl-a)":               nil,
		"![a](https://example.com/q) [a](<https://example.com/q>)":  nil,
		"[a](https://example.com/u \"title\")":                      nil,
	} {
		text := checkinreport.Text("ACME-1", checkinreport.Report{Overall: "On time.", Finished: []string{field}}, nil)
		doc, err := pmdoc.Parse(text)
		if err != nil {
			t.Fatalf("parse %s: %v", text, err)
		}
		var got []linked
		var walk func(*pmdoc.Node)
		walk = func(n *pmdoc.Node) {
			for _, mark := range n.Marks {
				attrs, _ := mark.Attrs.Core.(pmdoc.LinkAttrs)
				if href, _ := attrs.Href.Get(); mark.Type == "link" && href != n.Text {
					got = append(got, linked{n.Text, href})
				}
			}
			for _, child := range n.Children {
				walk(child)
			}
		}
		walk(doc)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q writes\n%s\nwith the links %q, want %q", field, text, got, want)
		}
	}
}

func TestWordsIsALineWithoutItsLinks(t *testing.T) {
	t.Parallel()
	line := "On time: [PR 12](https://example.com/p/12) merged,\n x[b](https://example.com/b) not."
	if got, want := checkinreport.Words(line), "On time: PR 12 merged, x[b](https://example.com/b) not."; got != want {
		t.Fatalf("Words(%q) = %q, want %q", line, got, want)
	}
	report := checkinreport.Report{Overall: line}
	doc, err := pmdoc.Parse(checkinreport.Text("ACME-1", report, nil))
	if err != nil {
		t.Fatal(err)
	}
	if shown := linesOf(doc)[0]; shown != checkinreport.Words(line) {
		t.Fatalf("the page shows %q, Words says %q", shown, checkinreport.Words(line))
	}
}

func TestReaderItemsMatchTheInboxPane(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/from-you-needs-reader.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name        string            `json:"name"`
		Item        string            `json:"item"`
		Asks        map[string]string `json:"asks"`
		NeedsReader bool              `json:"needs_reader"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			report := checkinreport.Report{FromYou: []string{test.Item}}
			items := report.ReaderItems(text.Origins{})
			if got := items.NeedsReader(test.Asks); got != test.NeedsReader {
				t.Errorf("from %q with states %v, needs reader = %v, want %v (linked questions %v)",
					test.Item, test.Asks, got, test.NeedsReader, items)
			}
		})
	}
}
