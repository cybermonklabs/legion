package checkinreport_test

import (
	"encoding/json"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/checkinreport"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

func randomReport(r *rand.Rand) (checkinreport.Report, map[string]string) {
	report := checkinreport.Report{
		Overall: randomText(r), Finished: randomText(r), Doing: randomText(r), FromYou: randomText(r),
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
	lines := []string{or(words(report.Overall), "-"), "Finished: " + or(words(report.Finished), "nothing new"),
		"Doing: " + or(words(report.Doing), "nothing")}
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
	lines = append(lines, "From you: "+or(words(report.FromYou), "nothing"))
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
	fields := []string{report.Overall, report.Finished, report.Doing, report.FromYou}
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
			Overall: text, Finished: text, Doing: text, FromYou: text,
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
			Overall: overall, Finished: finished, Doing: doing, FromYou: fromYou,
			Blocked: []checkinreport.Blocked{{What: task, Cause: cause}, {Cause: cause}},
			Tasks:   []checkinreport.TaskLine{{Task: task, Line: line}},
		}, map[string]string{task: line})
	})
}

type answer struct {
	Report checkinreport.Report `json:"report"`
	Stray  []string             `json:"stray"`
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
		names := map[string]string{}
		for _, task := range real.Report.Tasks {
			names[task.Task] = "Name of " + task.Task
		}
		requireReadsBack(t, real.Report, names)
		clean := checkinreport.Clean(real.Report)
		for i, pair := range [][2]string{
			{real.Report.Overall, clean.Overall}, {real.Report.Finished, clean.Finished}, {real.Report.Doing, clean.Doing},
			{real.Report.FromYou, clean.FromYou},
		} {
			saysNothing := i > 0 && pair[1] == "" && checkinreport.Empty(pair[0])
			if strings.Join(strings.Fields(pair[0]), " ") != pair[1] && !saysNothing {
				t.Errorf("%s: field %d changed beyond its spaces: %q became %q", file, i, pair[0], pair[1])
			}
		}
		lines := 0
		for _, task := range real.Report.Tasks {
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
		Overall: "On time.", Finished: "The export.", Doing: "The mailer.", FromYou: "nothing",
		Blocked: []checkinreport.Blocked{{What: "mailer", Cause: "The provider."}, {What: "Billing", Cause: "Finance."}},
		Tasks:   []checkinreport.TaskLine{{Task: "export", Line: "Works."}, {Task: "mailer", Line: "Waits."}},
	}
	text := checkinreport.Text("ACME-1", report, map[string]string{"export": "Export", "mailer": "Mailer"})
	reworded := strings.NewReplacer(
		"**Finished:**", "**Done since the last time:**", "**Doing:**", "**Now:**", "**Blocked:**", "**Stuck:**",
		"**From you:**", "**Asked of you:**", "[Export]", "[Another name]", "dispatch://ACME-1/", "dispatch://ACME-9/",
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
	} {
		if got, err := checkinreport.Parse(text); !errors.Is(err, checkinreport.ErrNotAReport) {
			t.Errorf("Parse(%q) = %#v, %v; want ErrNotAReport", text, got, err)
		}
	}
}

func TestCleanKeepsOneLineForEachTaskAndNoBlockThatSaysNothing(t *testing.T) {
	t.Parallel()
	got := checkinreport.Clean(checkinreport.Report{
		Overall: " -\n", Finished: "a\n\n b", Doing: "-", FromYou: "Nothing.",
		Blocked: []checkinreport.Blocked{{Cause: "nothing"}, {Cause: "- "}, {What: "impl-a", Cause: "none"}, {Cause: "The review."}},
		Tasks: []checkinreport.TaskLine{
			{Task: "impl-a", Line: "Half."}, {Task: "review", Line: " "}, {Task: "", Line: "No task."},
			{Task: "impl-b", Line: "Started."}, {Task: "impl-a", Line: "Tests green."},
		},
	})
	want := checkinreport.Report{
		Overall: "", Finished: "a b", Doing: "", FromYou: "",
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
			report := checkinreport.Clean(checkinreport.Report{Overall: "On time.", Finished: finished, Doing: said, FromYou: said})
			if report.Finished != "" || report.Doing != "" || report.FromYou != "" {
				t.Fatalf("%q and %q clean to %#v", finished, said, report)
			}
			want := "On time.\n\n**Finished:** nothing new\n\n**Doing:** nothing\n\n**Blocked:** nothing\n\n**From you:** nothing"
			if text := checkinreport.Text("ACME-1", report, nil); text != want {
				t.Fatalf("%q and %q write\n%s", finished, said, text)
			}
		}
	}
	kept := checkinreport.Report{Overall: "On time.", Finished: "nothing to show yet", Doing: "nothing now", FromYou: "nothing now; a merge by 3 Jan"}
	if got := checkinreport.Clean(kept); !reflect.DeepEqual(got.Finished+got.Doing+got.FromYou, kept.Finished+kept.Doing+kept.FromYou) {
		t.Fatalf("words beyond nothing became %#v", got)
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
		text := checkinreport.Text("ACME-1", checkinreport.Report{Overall: "On time.", Finished: field}, nil)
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
