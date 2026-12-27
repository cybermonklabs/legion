package specform

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	workScale = 16
	workBound = 32
)

type workJudgment func(t *testing.T, n int) func() []Finding

type workRow struct {
	name  string
	rule  Rule
	n     int
	judge workJudgment
}

const workRaceShrink = 12

func workRows(race bool) []workRow {
	rows := workTable()
	if race {
		for index := range rows {
			rows[index].n = max(1, rows[index].n/workRaceShrink)
		}
	}
	return rows
}

func workTable() []workRow {
	context := planted("ada.lovelace@example.com")
	const id = "0195f3c2-7b1d-7c3e-9a4f-2b6d8e1f0a37"
	checked := func(kind Kind, before, unit, after string) workJudgment {
		return func(_ *testing.T, n int) func() []Finding {
			in := Input{Texts: []Text{{Node: "n", Kind: kind, Body: before + strings.Repeat(unit, n) + after, Where: where}}}
			return func() []Finding { return check(context, in) }
		}
	}
	extracted := func(markdown func(n int) string) workJudgment {
		return func(t *testing.T, n int) func() []Finding {
			document := markdown(n)
			return func() []Finding {
				read, err := ExtractDocument("spec.md", 1, document)
				if err != nil {
					t.Fatalf("read %d units: %v", n, err)
				}
				return check(context, Input{Texts: read.Texts, Proposed: read.Terms})
			}
		}
	}
	read := func(node string, kind Kind, markdown func(n int) string) workJudgment {
		return func(t *testing.T, n int) func() []Finding {
			document := markdown(n)
			reading := func() Extracted {
				kept, err := ExtractDocument("spec.md", 1, document)
				if err != nil {
					t.Fatalf("read %d units: %v", n, err)
				}
				return kept
			}
			kept, last, want := reading(), "", fmt.Sprintf("%s (%d)", node, n)
			if len(kept.Texts) > 0 {
				last = kept.Texts[len(kept.Texts)-1].Node
			}
			if kept.Counts[kind] != n || len(kept.Texts) != n || last != want {
				t.Fatalf("the reader keeps %d texts of %d units, %d of kind %s, the last of node %q, want %d under one node, the last %q",
					len(kept.Texts), n, kept.Counts[kind], kind, last, n, want)
			}
			return func() []Finding {
				reading()
				return nil
			}
		}
	}
	units := func(before, unit, after string) func(n int) string {
		return func(n int) string {
			var markdown strings.Builder
			markdown.WriteString(before)
			for index := range n {
				fmt.Fprintf(&markdown, unit, index+1)
			}
			markdown.WriteString(after)
			return markdown.String()
		}
	}
	shared := func(note, head, unit string) func(n int) string {
		return func(n int) string {
			return units("[^shared]: ", note, "\n\n")(n) + units(head, unit, "")(n)
		}
	}
	chain := func(n int) string {
		var markdown strings.Builder
		for index := 1; index <= n; index++ {
			fmt.Fprintf(&markdown, "[^%d]: Dispatch checks record %[1]d[^%d].\n\n", index, index+1)
		}
		return markdown.String()
	}
	noted := func(_ *testing.T, n int) func() []Finding {
		notes := make([]*Footnote, n)
		for index := range notes {
			notes[index] = &Footnote{Label: fmt.Sprint(index + 1), Body: "It."}
		}
		in := Input{Texts: []Text{{Node: "s", Kind: KindStatement, Body: "Dispatch keeps it.", Where: where, Notes: notes}}}
		return func() []Finding { return check(context, in) }
	}
	procedureCheck := func(run string) string {
		return fmt.Sprintf(":::check{#v run=%q}\nDispatch keeps each record.\n:::\n", run)
	}
	defined := func(terms func(n int) (proposed, list []Term)) workJudgment {
		return func(_ *testing.T, n int) func() []Finding {
			proposed, list := terms(n)
			in := Input{Proposed: proposed, List: list}
			return func() []Finding { return check(context, in) }
		}
	}
	const requirement, end = ":::requirement{#r}\nDispatch keeps", "\n:::\n"
	const statementUnit = ":::requirement{#s-%d}\nDispatch keeps record %[1]d[^shared].\n:::\n\n"
	return []workRow{
		{"many sentences on one line", ruleSentences, 270, checked(KindStatement, "", "Dispatch keeps it. ", "")},
		{"many short lines", ruleSentences, 280, checked(KindStatement, "", "Dispatch keeps it.\n", "")},
		{"one long sentence", ruleSentenceWords, 1_100, checked(KindStatement, "Dispatch keeps ", "word ", "it.")},
		{"many stops with no space after them", ruleStopNoSpace, 1_200, checked(KindClaim, "Dispatch reads ", "a.B ", "now.")},
		{"many stops with no space in one sentence, each in a word of its own", ruleStopNoSpace, 50,
			extracted(units(requirement, " a%d.B", end))},
		{"many addresses of a person in one sentence", rulePerson, 12, extracted(units(requirement, " a%d@example.com", end))},
		{"one word of many stops", "", 5_900, checked(KindClaim, "Dispatch reads ", ".", "A now.")},
		{"many semicolons", "ste100-semicolon", 4_100, checked(KindClaim, "Dispatch keeps it", ";", " and waits.")},
		{"many phrasal verbs", "ste100-phrasal-verb", 1_500, checked(KindClaim, "Legion will ", "spin up ", "the job.")},
		{"many marketing adjectives", "ste100-marketing-adjective", 1_500, checked(KindClaim, "Dispatch keeps a ", "seamless ", "log.")},
		{"many nominalizations", "ste100-nominalization", 1_700, checked(KindClaim, "Dispatch ", "performs a validation ", "of each upload.")},
		{"many synonyms of one verb", "ste100-synonym-rotation", 110, checked(KindClaim, "", "Check the config file. Then verify the output. ", "")},
		{"one list item that ends with and", "ste100-dangling-conjunction", 470, checked(KindClaim, "- Dispatch keeps ", "the record ", "and")},
		{"many references", ruleDispatchLink, 2_800, checked(KindName, "", "dispatch://ACME-1 ", "")},
		{"many keys", ruleDispatchLink, 2_000, checked(KindName, "", "ACME-1 ", "")},
		{"many ids", ruleDispatchLink, 340, checked(KindName, "", id+" ", "")},
		{"one reference before many closing brackets", ruleDispatchLink, 16_000, checked(KindName, "dispatch://ACME-1", ")", "")},
		{"many incidents", ruleIncident, 1_200, checked(KindName, "", "INC-1 ", "")},
		{"many numbers of a pull request", rulePullRequest, 2_900, checked(KindName, "", "#1 ", "")},
		{"many pull requests of a repository", rulePullRequest, 2_800, checked(KindName, "", "acme/widgets#1 ", "")},
		{"many addresses of a pull request", rulePullRequest, 420, checked(KindName, "", "github.com/acme/widgets/pull/1 ", "")},
		{"many email addresses", rulePerson, 670, checked(KindName, "", "ada@example.com ", "")},
		{"many handles", rulePerson, 2_000, checked(KindName, "", "@ada ", "")},
		{"many names of a person", rulePerson, 1_000, checked(KindName, "", "Ada Lovelace ", "")},
		{"many links", ruleDispatchLink, 2_000, extracted(units(requirement, " [it](dispatch://ACME-%d)", end))},
		{"many titles", ruleDispatchLink, 2_800, extracted(units(requirement, ` [it](https://example.com "ACME-%d")`, end))},
		{"many images", ruleDispatchLink, 2_000, extracted(units(requirement, " ![it](dispatch://ACME-%d)", end))},
		{"many terms", "ste100-semicolon", 120, extracted(units("# Terms\n\n", "- **term %d**: Dispatch keeps it; it waits.\n", ""))},
		{"many statements", "ste100-semicolon", 140, extracted(units("", ":::requirement{#s-%d}\nDispatch keeps it; it waits.\n:::\n\n", ""))},
		{"many purpose lines of one id", "", 1_400, read("x", KindPurpose, units("", "Purpose of x: Dispatch keeps record %d; it waits.\n\n", ""))},
		{"many footnotes", "ste100-semicolon", 1_400, extracted(units("", "[^%[1]d]: It; it.\n\n:::requirement{#s-%[1]d}\nIt[^%[1]d].\n:::\n\n", ""))},
		{"many statements that refer to one long footnote", "ste100-semicolon", 70,
			extracted(shared("Dispatch keeps record %d; it waits. ", "", statementUnit))},
		{"many term lines that refer to one long footnote", ruleDefinitionSentences, 50,
			extracted(shared("Dispatch keeps the record of answer %d for one year. ", "# Terms\n\n", "- **term %d**: One record of a claim[^shared].\n"))},
		{"many component rows that refer to one long footnote", "", 52,
			extracted(shared("Dispatch keeps the record of answer %d for one year. ", "| Id | Kind | Name | Purpose |\n| --- | --- | --- | --- |\n",
				"| `c%d` | component | Part %[1]d | It keeps one record[^shared]. |\n"))},
		{"many purpose lines that refer to one long footnote", "", 56,
			extracted(shared("Dispatch keeps the record of answer %d for one year. ", "", "Purpose of c%d: It keeps one record[^shared].\n\n"))},
		{"many statements that refer to one footnote of many links", ruleDispatchLink, 120,
			extracted(shared("[it](dispatch://ACME-%d) ", "", statementUnit))},
		{"many statements that refer to one chain of footnotes", ruleSentences, 750,
			extracted(func(n int) string {
				return chain(n) + units("", ":::requirement{#s-%d}\nDispatch keeps it[^1].\n:::\n\n", "")(n)
			})},
		{"many claims that refer to one long footnote of two verbs for one action", "ste100-synonym-rotation", 61,
			extracted(shared("Dispatch checks record %d and confirms it. ", "", ":::check{#c-%d}\nDispatch keeps record %[1]d[^shared].\n:::\n\n"))},
		{"one statement that refers to a chain of footnotes", ruleSentences, 140,
			extracted(func(n int) string { return ":::requirement{#s}\nDispatch keeps it[^1].\n:::\n\n" + chain(n) })},
		{"one statement that refers to many footnotes", ruleSentences, 1_000,
			extracted(func(n int) string {
				return units(":::requirement{#s}\nDispatch keeps it", "[^%d]", ".\n:::\n\n")(n) + units("", "[^%d]: It.\n\n", "")(n)
			})},
		{"one statement that refers to many footnotes, with no store", ruleSentences, 1_800, noted},
		{"one long procedure sentence", ruleSentenceWords, 4_000,
			extracted(func(n int) string { return procedureCheck("Run the test with " + strings.Repeat("word ", n) + "now.") })},
		{"one sentence of many spans of code", ruleInstructions, 1_000,
			extracted(func(n int) string { return procedureCheck("Run " + strings.Repeat("`x` and ", n) + "read the log.") })},
		{"one sentence of many instructions", ruleInstructions, 200,
			extracted(func(n int) string {
				return procedureCheck("Run the test, " + strings.Repeat("read the log, ", n) + "send the report.")
			})},
		{"one sentence of many instructions after a condition", ruleInstructions, 200,
			extracted(func(n int) string {
				return procedureCheck("Read the log before the run ends, " + strings.Repeat("read the log, ", n) + "send the report.")
			})},
		{"one sentence of many instructions after the condition that opens it", ruleInstructions, 200,
			extracted(func(n int) string {
				return procedureCheck("If the run fails, " + strings.Repeat("read the log, ", n) + "send the report.")
			})},
		{"many definitions of two sentences", ruleDefinitionSentences, 120,
			extracted(units("# Terms\n\n", "- **term %d**: Dispatch keeps it. It waits.\n", ""))},
		{"many definitions of one term", ruleTermSecondDefinition, 120,
			extracted(units("# Terms\n\n", "- **lease**: Dispatch keeps record %d.\n", ""))},
		{"many definitions of terms that the list holds", ruleTermSecondDefinition, 210, defined(func(n int) (proposed, list []Term) {
			for index := range n {
				name := fmt.Sprintf("term %d", index+1)
				proposed = append(proposed, Term{Name: name, Definition: "Dispatch keeps it.", Where: where})
				list = append(list, Term{Name: name, Definition: "Dispatch keeps it.", Where: "terms.md version 1 of ACME-1"})
			}
			return proposed, list
		})},
		{"many term lines outside Terms that name a defined term", ruleTermSecondDefinition, 570,
			extracted(units("# Terms\n\n- **lease**: Dispatch keeps it.\n\n# Notes\n\n", "- **lease**: Dispatch keeps record %d.\n", ""))},
		{"many names of terms outside the alphabet", ruleTermName, 120,
			extracted(units("# Terms\n\n", "- **termé %d**: Dispatch keeps it.\n", ""))},
		{"one name of a term of many characters outside the alphabet", ruleTermName, 6_400, defined(func(n int) (proposed, list []Term) {
			var name strings.Builder
			for index := range n {
				name.WriteRune(rune(0x20000 + index))
			}
			return []Term{{Name: name.String(), Definition: "Dispatch keeps it.", Where: where}}, nil
		})},
		{"many headings that read as Terms in another form", ruleTermsHeading, 1_100,
			extracted(units("", "## terms\n\nDispatch keeps record %d.\n\n", ""))},
	}
}

// workParts holds the rows of workTable, by name, that each of
// TestTheWorkOfAJudgmentGrowsInProportionToItsTextPart1 to Part5 runs. Bazel runs each part in a
// test process of its own (BUILD.bazel's COUNTED), since every wait of one process ends at one
// instant, its deadline less testwait's margin, and the counted children of the whole table, four
// at once, need longer than that. The parts hold about equal work at the slowest times measured,
// with the nine heaviest rows at most two to a part; a new row goes in the part with the least.
var workParts = [5][]string{
	{
		"many short lines",
		"one word of many stops",
		"many synonyms of one verb",
		"many addresses of a pull request",
		"many email addresses",
		"many handles",
		"many titles",
		"many purpose lines that refer to one long footnote",
		"one sentence of many instructions after a condition",
		"many definitions of terms that the list holds",
		"one name of a term of many characters outside the alphabet",
	},
	{
		"many stops with no space in one sentence, each in a word of its own",
		"many marketing adjectives",
		"many references",
		"many ids",
		"many terms",
		"many statements that refer to one footnote of many links",
		"many statements that refer to one chain of footnotes",
		"one statement that refers to a chain of footnotes",
		"many definitions of one term",
		"many term lines outside Terms that name a defined term",
	},
	{
		"one long sentence",
		"many semicolons",
		"one list item that ends with and",
		"many numbers of a pull request",
		"many footnotes",
		"many statements that refer to one long footnote",
		"one statement that refers to many footnotes",
		"one long procedure sentence",
		"one sentence of many spans of code",
		"one sentence of many instructions",
		"one sentence of many instructions after the condition that opens it",
	},
	{
		"many sentences on one line",
		"many stops with no space after them",
		"many phrasal verbs",
		"many keys",
		"many incidents",
		"many pull requests of a repository",
		"many names of a person",
		"many images",
		"many component rows that refer to one long footnote",
		"one statement that refers to many footnotes, with no store",
	},
	{
		"many addresses of a person in one sentence",
		"many nominalizations",
		"one reference before many closing brackets",
		"many links",
		"many statements",
		"many purpose lines of one id",
		"many term lines that refer to one long footnote",
		"many claims that refer to one long footnote of two verbs for one action",
		"many definitions of two sentences",
		"many names of terms outside the alphabet",
		"many headings that read as Terms in another form",
	},
}

func TestTheWorkOfAJudgmentGrowsInProportionToItsTextPart1(t *testing.T) {
	workGrowth(t, workParts[0])
}

func TestTheWorkOfAJudgmentGrowsInProportionToItsTextPart2(t *testing.T) {
	workGrowth(t, workParts[1])
}

func TestTheWorkOfAJudgmentGrowsInProportionToItsTextPart3(t *testing.T) {
	workGrowth(t, workParts[2])
}

func TestTheWorkOfAJudgmentGrowsInProportionToItsTextPart4(t *testing.T) {
	workGrowth(t, workParts[3])
}

func TestTheWorkOfAJudgmentGrowsInProportionToItsTextPart5(t *testing.T) {
	workGrowth(t, workParts[4])
}

func workGrowth(t *testing.T, names []string) {
	binary := countedBinary(t)
	for _, row := range workRows(raceEnabled) {
		if !slices.Contains(names, row.name) {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sizes := [2]int{row.n, workScale * row.n}
			var counts [2]countedJudgment
			for index, n := range sizes {
				found := row.judge(t, n)()
				if has := slices.ContainsFunc(found, func(finding Finding) bool { return finding.Rule == row.rule }); row.rule != "" && !has {
					t.Fatalf("the judgment of %d units finds no finding of %s, so this row reads nothing: %.300v", n, row.rule, found)
				} else if row.rule == "" && len(found) > 0 {
					t.Fatalf("the judgment of %d units finds %.300v, want none", n, found)
				}
				counts[index] = countedWork(t, binary, row.name, n, findingsAnswer(found))
			}
			if line, ok := workVerdict(sizes, counts); ok {
				t.Log(line)
			} else {
				t.Error(line)
			}
		})
	}
}

func TestEachRowOfTheWorkTableRunsInOnePart(t *testing.T) {
	rows := workTable()
	part := make(map[string]int, len(rows))
	for _, row := range rows {
		part[row.name] = 0
	}
	for index, names := range workParts {
		if len(names) == 0 {
			t.Errorf("part %d holds no row", index+1)
		}
		for _, name := range names {
			switch earlier, ok := part[name]; {
			case !ok:
				t.Errorf("part %d holds %q, which is no row of the work table", index+1, name)
			case earlier != 0:
				t.Errorf("%q is in part %d and in part %d, so it runs twice", name, earlier, index+1)
			default:
				part[name] = index + 1
			}
		}
	}
	for _, row := range rows {
		if part[row.name] == 0 {
			t.Errorf("%q is in no part, so no test runs it", row.name)
		}
	}
}

func workVerdict(sizes [2]int, counts [2]countedJudgment) (string, bool) {
	small, large := counts[0], counts[1]
	line := fmt.Sprintf("%d units: %d statements; %d units: %d statements", sizes[0], small.statements, sizes[1], large.statements)
	switch {
	case small.statements == 0 || large.statements == 0:
		return line + ": a count of none, so the counters see nothing of the judgment, and its growth says nothing", false
	case small.busiest*workScale*workScale >= countedWrap:
		return line + fmt.Sprintf(": the block %s ran %d times at %d units, and %d times that, the growth of a walk for each pair, "+
			"reaches 2^32, where its counter wraps, so the count at %d units can be a remainder", small.busiestBlock, small.busiest,
			sizes[0], workScale*workScale, sizes[1]), false
	case large.statements < small.statements:
		return line + ": the larger text's count is below the smaller's, which is a counter that wrapped, not a reading", false
	}
	growth := float64(large.statements) / float64(small.statements)
	line += fmt.Sprintf("; %.2f times (busiest block %d, then %d)", growth, small.busiest, large.busiest)
	if growth >= workBound {
		return line + fmt.Sprintf(", %d times or more: the work grows faster than the text", workBound), false
	}
	return line + fmt.Sprintf(", less than %d", workBound), true
}

func TestTheWorkVerdictFailsAWalkForEachPairACountOfNoneAndACounterThatWraps(t *testing.T) {
	sizes := [2]int{1_000, workScale * 1_000}
	linear := func(n int) countedJudgment {
		return countedJudgment{statements: uint64(400*n + 30_000), busiest: uint64(3 * n)}
	}
	pairs := func(n int) countedJudgment {
		judgment := linear(n)
		judgment.statements += uint64(n * n)
		judgment.busiest = uint64(n * n / 2)
		return judgment
	}
	for _, test := range []struct {
		name   string
		counts [2]countedJudgment
		pass   bool
	}{
		{"work in proportion to the text", [2]countedJudgment{linear(sizes[0]), linear(sizes[1])}, true},
		{"work for each pair of units", [2]countedJudgment{pairs(sizes[0]), pairs(sizes[1])}, false},
		{"a count of none", [2]countedJudgment{{}, linear(sizes[1])}, false},
		{"two counts of none", [2]countedJudgment{{}, {}}, false},
		{"a block whose counter can wrap", [2]countedJudgment{{statements: 1 << 28, busiest: countedWrap / (workScale * workScale)},
			{statements: 1 << 31}}, false},
		{"a larger count below the smaller", [2]countedJudgment{linear(sizes[1]), linear(sizes[0])}, false},
	} {
		line, pass := workVerdict(sizes, test.counts)
		if pass != test.pass {
			t.Errorf("%s: passed %t, want %t: %s", test.name, pass, test.pass, line)
		}
		t.Logf("%s: %s", test.name, line)
	}
}
