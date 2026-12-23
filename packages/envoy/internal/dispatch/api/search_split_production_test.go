package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/tabwriter"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchSplitSubjectsRead(t *testing.T, passOver string) string {
	t.Helper()
	words := []string{}
	for word := range strings.SplitSeq(passOver, ",") {
		if word = strings.TrimSpace(word); word != "" {
			words = append(words, word)
		}
	}
	return `-- The subjects of search's split, the production form of subjects.sql (TestSearchReadSplitScript,
-- search_split_test.go): the same read, each name of the database written with its schema, and the
-- words passed over (` + searchSplitPassOverEnv + `) written in. Run it as one read of the read
-- login's command, with -A and -t so that psql prints the JSON alone:
--   psql -X -q -w -v ON_ERROR_STOP=1 -A -t --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "$CONNINFO" < subjects-read.sql > subjects.json
` + searchSplitSubjectsQuery(searchSplitLiteral(t, words, "")+"::text[]")
}

type searchSplitJoinedFile struct {
	File   string `json:"file"`
	Plan   string `json:"plan"`
	Side   string `json:"side"`
	Word   string `json:"word,omitempty"`
	Lexeme string `json:"lexeme,omitempty"`
	Run    int    `json:"run,omitempty"`
	Extra  bool   `json:"extra"`
}

func searchSplitJoinedRuns(t *testing.T, subjects searchSplitSubjects, runs int, settings []string,
	statements map[string]map[string]searchSplitSQL) []searchSplitExplain {
	t.Helper()
	words := subjects.words()
	values := map[string][]string{}
	for _, word := range words {
		for _, side := range searchSplitSides {
			_, values[side+" "+word.class] = searchSplitBound(t, subjects, word, subjects.oneProject(), searchSplitMeaning, side)
		}
	}
	joined := func(kind searchSplitPlanKind, file string, word searchSplitWord, side string, run int) searchSplitExplain {
		return searchSplitExplain{kind: kind, file: filepath.Join("joined", file), word: word, side: side, run: run,
			name: searchSplitPrepared(side, searchShapeMeaningJoined, false), sql: statements[side][searchShapeMeaningJoined].ranked,
			settings: settings, values: values[side+" "+word.class]}
	}
	var list []searchSplitExplain
	if _, shape := meaningStatementFor(searchKinds(0).statements(), subjects.Project, subjects.Filled, false); shape != searchShapeMeaningJoined {
		for _, word := range words {
			for run := 1; run <= runs; run++ {
				for _, side := range searchSplitSides {
					list = append(list, joined(searchSplitPlanCustom,
						fmt.Sprintf("%s-project-meaning-joined-%s-%d.json", word.class, side, run), word, side, run))
				}
			}
		}
	}
	for _, word := range words {
		for _, side := range searchSplitSides {
			list = append(list, joined(searchSplitPlanPlain,
				fmt.Sprintf("%s-project-meaning-joined-%s-plain.json", word.class, side), word, side, 0))
		}
	}
	for _, side := range searchSplitSides {
		generic := joined(searchSplitPlanGeneric, fmt.Sprintf("project-meaning-joined-%s-generic.json", side), searchSplitWord{}, side, 0)
		generic.settings = searchMeaningScan
		list = append(list, generic)
	}
	return list
}

func writeSearchSplitRead(t *testing.T, connection *pgxpool.Conn, out string, explains []searchSplitExplain,
	types map[string][]string) {
	t.Helper()
	dir := filepath.Join(out, searchSplitReadDir)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatalf("empty %s: %v", dir, err)
	}
	for _, made := range []string{dir, filepath.Join(out, "joined")} {
		if err := os.MkdirAll(made, 0o755); err != nil {
			t.Fatalf("make %s: %v", made, err)
		}
	}
	width := max(3, len(strconv.Itoa(len(explains))))
	checked := map[string]bool{}
	var list strings.Builder
	for index, explain := range explains {
		generic := explain.kind == searchSplitPlanGeneric
		text := explain.sql
		if !generic {
			text = searchSplitWrittenIn(t, text, types[explain.name], explain.values)
		}
		if !checked[text] {
			checked[text] = true
			if generic {
				if err := connection.Conn().PgConn().Exec(context.Background(), "explain (generic_plan) "+text).Close(); err != nil {
					t.Fatalf("%s: explain (generic_plan) of %s: %v", explain.file, explain.name, err)
				}
			} else if left := statementTypes(t, connection, text); len(left) != 0 {
				t.Fatalf("%s: %s with its values written in still takes %d parameters", explain.file, explain.name, len(left))
			}
		}
		var file strings.Builder
		file.WriteString("set local search_path = public;\n")
		for _, setting := range explain.settings {
			file.WriteString(setting + ";\n")
		}
		fmt.Fprintf(&file, "explain (%s) %s;\n", explain.kind.options, text)
		name := filepath.Join(searchSplitReadDir, fmt.Sprintf("%0*d-%s.sql", width, index+1, strings.TrimSuffix(filepath.Base(explain.file), ".json")))
		writeSearchSplitFile(t, filepath.Join(out, name), file.String())
		fmt.Fprintf(&list, "%s\t%s\t%s\n", name, explain.file, explain.kind.part)
	}
	writeSearchSplitFile(t, filepath.Join(dir, "list.tsv"), list.String())
}

func searchSplitValues(literals []string, vector string) []string {
	values := slices.Clone(literals)
	for index, literal := range values {
		if literal == searchSplitVectorVariable {
			values[index] = store.QuoteLiteral(vector)
		}
	}
	return values
}

var searchSplitParameter = regexp.MustCompile(`\$[0-9]+`)

func searchSplitWrittenIn(t *testing.T, statement string, types, values []string) string {
	t.Helper()
	if len(types) != len(values) {
		t.Fatalf("the statement takes %d parameters and %d values were given", len(types), len(values))
	}
	var written strings.Builder
	for span := range sqlSpans(statement) {
		if span.kind != sqlCodeSpan {
			written.WriteString(span.text)
			continue
		}
		last := 0
		for _, at := range searchSplitParameter.FindAllStringIndex(span.text, -1) {
			if at[0] > 0 && identifierByte(span.text[at[0]-1]) {
				continue
			}
			number, err := strconv.Atoi(span.text[at[0]+1 : at[1]])
			if err != nil || number < 1 || number > len(values) {
				t.Fatalf("the statement names the parameter %s; it takes %d", span.text[at[0]:at[1]], len(values))
			}
			written.WriteString(span.text[last:at[0]])
			fmt.Fprintf(&written, "(%s::%s)", values[number-1], types[number-1])
			last = at[1]
		}
		written.WriteString(span.text[last:])
	}
	return written.String()
}

func reportSearchSplitJoined(t *testing.T, in string, manifest searchSplitManifest) {
	t.Helper()
	if len(manifest.Joined) == 0 {
		t.Log("split.json names no plan of the joined statement beside the split")
		return
	}
	type group struct{ side, word string }
	summaries := map[searchSplitJoinedFile]searchSplitSummary{}
	states := map[searchSplitJoinedFile]string{}
	var groups []group
	var report strings.Builder
	fmt.Fprintf(&report, "the joined meaning statement in the one-project form (project %s), beside the split: judged by no rule of D8\n", manifest.Subjects.Project)
	table := tabwriter.NewWriter(&report, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "  side\tword\tplan\trun\ttop node\ttotal cost\texecution ms\tshared buffers\tfile")
	for _, file := range manifest.Joined {
		word, run := "-", "-"
		if file.Word != "" {
			word = fmt.Sprintf("%s %q", file.Word, file.Lexeme)
			if key := (group{file.Side, file.Word}); !slices.Contains(groups, key) {
				groups = append(groups, key)
			}
		}
		if file.Run > 0 {
			run = strconv.Itoa(file.Run)
		}
		source := file.File
		if !file.Extra {
			source += " (the split's own run)"
		}
		summary, state := readSearchSplitSummary(t, filepath.Join(in, file.File))
		summaries[file], states[file] = summary, state
		if state != "" {
			label, refusal, _ := strings.Cut(state, ": ")
			fmt.Fprintf(table, "  %s\t%s\t%s\t%s\t%s\t-\t-\t-\t%s\t%s\n", file.Side, word, file.Plan, run, label, source, refusal)
			continue
		}
		milliseconds, buffers := "-", "-"
		if summary.analyzed {
			milliseconds, buffers = fmt.Sprintf("%.3f", summary.milliseconds), summary.blocks.String()
		}
		fmt.Fprintf(table, "  %s\t%s\t%s\t%s\t%s\t%.2f\t%s\t%s\t%s\n",
			file.Side, word, file.Plan, run, summary.node, summary.cost, milliseconds, buffers, source)
	}
	if err := table.Flush(); err != nil {
		t.Fatalf("print the joined statement's plans: %v", err)
	}
	planOf := func(side, word, plan string) string {
		for _, file := range manifest.Joined {
			if file.Side == side && file.Word == word && file.Plan == plan {
				if state := states[file]; state != "" {
					return state
				}
				return fmt.Sprintf("%s, cost %.2f", summaries[file].node, summaries[file].cost)
			}
		}
		return "not in split.json"
	}
	for _, key := range groups {
		var milliseconds, buffers []float64
		nodes, cut := map[string]bool{}, 0
		for _, file := range manifest.Joined {
			if file.Side != key.side || file.Word != key.word || file.Plan != searchSplitPlanCustom.name {
				continue
			}
			if strings.HasPrefix(states[file], "cut") {
				cut++
			}
			if summary := summaries[file]; states[file] == "" {
				milliseconds, buffers = append(milliseconds, summary.milliseconds), append(buffers, summary.blocks.reads())
				nodes[fmt.Sprintf("%s, cost %.2f", summary.node, summary.cost)] = true
			}
		}
		custom := "of no run"
		if len(milliseconds) > 0 {
			medianTime, _ := searchSplitMiddle(milliseconds)
			medianBuffers, _ := searchSplitMiddle(buffers)
			custom = fmt.Sprintf("%s, median %.3f ms and %.0f shared buffers over %d runs",
				strings.Join(slices.Sorted(maps.Keys(nodes)), " or "), medianTime, medianBuffers, len(milliseconds))
		}
		if cut > 0 {
			custom += fmt.Sprintf(" (%d runs cut by the 30 s bound)", cut)
		}
		fmt.Fprintf(&report, "  %s's side, %s word: custom plan %s; explained without ANALYZE: %s; generic plan: %s\n",
			key.side, key.word, custom, planOf(key.side, key.word, searchSplitPlanPlain.name), planOf(key.side, "", searchSplitPlanGeneric.name))
	}
	t.Log(report.String())
}

type searchSplitSummary struct {
	node               string
	cost, milliseconds float64
	blocks             searchSplitBlocks
	analyzed           bool
}

func readSearchSplitSummary(t *testing.T, path string) (searchSplitSummary, string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Errorf("read %s: %v", path, err)
		return searchSplitSummary{}, "unreadable"
	}
	if len(raw) == 0 {
		if refused, err := os.ReadFile(path + ".refused"); err == nil {
			return searchSplitSummary{}, "cut: " + strings.Join(strings.Fields(string(refused)), " ")
		}
		return searchSplitSummary{}, "not run"
	}
	var plans []struct {
		Plan struct {
			NodeType         string  `json:"Node Type"`
			TotalCost        float64 `json:"Total Cost"`
			SharedHitBlocks  float64 `json:"Shared Hit Blocks"`
			SharedReadBlocks float64 `json:"Shared Read Blocks"`
		} `json:"Plan"`
		ExecutionTime *float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Errorf("%s holds no one plan (%d plans, %v):\n%.400s", path, len(plans), err, raw)
		return searchSplitSummary{}, "no plan"
	}
	plan := plans[0]
	summary := searchSplitSummary{node: plan.Plan.NodeType, cost: plan.Plan.TotalCost,
		blocks: searchSplitBlocks{plan.Plan.SharedHitBlocks, plan.Plan.SharedReadBlocks}, analyzed: plan.ExecutionTime != nil}
	if summary.analyzed {
		summary.milliseconds = *plan.ExecutionTime
	}
	return summary, ""
}
