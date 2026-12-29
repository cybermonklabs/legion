package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type replayRow struct {
	Shape            string          `json:"shape"`
	Edit             string          `json:"edit"`
	Room             string          `json:"room"`
	Error            string          `json:"error"`
	VersionMade      bool            `json:"version_made"`
	VersionMarkdown  string          `json:"version_markdown"`
	ReplayedMarkdown string          `json:"replayed_markdown"`
	VersionTokenJSON string          `json:"version_token_json"`
	DocumentToken    string          `json:"document_token"`
	OutcomeChanged   bool            `json:"outcome_changed"`
	OutcomeToken     string          `json:"outcome_token"`
	OutcomeTokenJSON string          `json:"outcome_token_json"`
	ReadBack         json.RawMessage `json:"read_back"`
	TasksDone        *int            `json:"tasks_done"`
	TasksTotal       *int            `json:"tasks_total"`
	TasksVersion     *int            `json:"tasks_version"`
	LostOps          json.RawMessage `json:"lost_ops"`
	Blocks           json.RawMessage `json:"blocks"`
	Tuples           json.RawMessage `json:"tuples"`
	Broken           []string        `json:"broken"`

	ReplayedTokenJSON string `json:"replayed_token_json"`
}

func countColumn(count *int) string {
	if count == nil {
		return "null"
	}
	return strconv.Itoa(*count)
}

var (
	mintedID = regexp.MustCompile(`edmint-[0-9]{8}`)
	seededID = regexp.MustCompile(`seed-[0-9]{8}`)
)

func digestOf(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func readReplay(path string) ([]replayRow, []string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = file.Close() }()
	var rows []replayRow
	var raw []string
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for lineNumber := 1; lines.Scan(); lineNumber++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		var row replayRow
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&row); err != nil {
			return nil, nil, fmt.Errorf("%s, line %d: %w", path, lineNumber, err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return nil, nil, fmt.Errorf("%s, line %d: trailing data after the replay row", path, lineNumber)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			return nil, nil, fmt.Errorf("%s, line %d: %w", path, lineNumber, err)
		}
		rowType := reflect.TypeFor[replayRow]()
		for index := range rowType.NumField() {
			name := rowType.Field(index).Tag.Get("json")
			if _, present := fields[name]; !present {
				return nil, nil, fmt.Errorf("%s, line %d: missing replay column %s", path, lineNumber, name)
			}
		}
		rows = append(rows, row)
		raw = append(raw, line)
	}
	if err := lines.Err(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return rows, raw, nil
}

func checkDigests(path string, rows []replayRow, compared, storedExempt []bool) error {
	for at, row := range rows {
		if !compared[at] {
			continue
		}
		stored := storedExempt[at]
		for _, pair := range []struct{ digest, bytes, of string }{
			{row.DocumentToken, row.VersionTokenJSON, "document_token over version_token_json"},
			{row.OutcomeToken, row.OutcomeTokenJSON, "outcome_token over outcome_token_json"},
		} {
			if pair.digest == "" {
				continue
			}
			if pair.bytes == "" {
				return fmt.Errorf("%s, row %d (%s %s %s): %s names a digest and no bytes", path, at+1, row.Shape, row.Edit, row.Room, pair.of)
			}
			if want := digestOf(pair.bytes); pair.digest != want {
				return fmt.Errorf("%s, row %d (%s %s %s): %s is %s, and its bytes digest to %s", path, at+1, row.Shape, row.Edit, row.Room, pair.of, pair.digest, want)
			}
		}
		generated := strings.HasPrefix(row.Shape, "generated/") || strings.HasPrefix(row.Shape, "regression/")
		if !stored && row.VersionMade && (generated || row.ReplayedMarkdown != "") && row.VersionMarkdown != row.ReplayedMarkdown {
			return fmt.Errorf("%s, row %d (%s %s %s): version_markdown is not its replayed_markdown, the whole rendering of the read state plus the write's updates:\n  %s", path, at+1, row.Shape, row.Edit, row.Room, differenceIn(row.ReplayedMarkdown, row.VersionMarkdown))
		}
		if !stored && row.VersionMade && row.ReplayedTokenJSON != "" && row.VersionTokenJSON != row.ReplayedTokenJSON {
			return fmt.Errorf("%s, row %d (%s %s %s): version_token_json is not its replayed_token_json, the read state plus the write's updates", path, at+1, row.Shape, row.Edit, row.Room)
		}
		if !stored && row.OutcomeToken != "" && row.ReplayedTokenJSON != "" && row.OutcomeTokenJSON != row.ReplayedTokenJSON {
			return fmt.Errorf("%s, row %d (%s %s %s): outcome_token_json is not its replayed_token_json, the read state plus the write's updates", path, at+1, row.Shape, row.Edit, row.Room)
		}
	}
	return nil
}

func mintedNames(rows []replayRow, compared [][]column) map[string]map[string]string {
	shapes := map[string]map[string]string{}
	for at, values := range compared {
		if len(values) == 0 {
			continue
		}
		names := shapes[rows[at].Shape]
		if names == nil {
			names = map[string]string{}
			shapes[rows[at].Shape] = names
		}
		for _, value := range values {
			for _, id := range mintedID.FindAllString(value.Value, -1) {
				if _, named := names[id]; !named {
					names[id] = fmt.Sprintf("edmint-#%d", len(names)+1)
				}
			}
		}
	}
	return shapes
}

func sequencesOf(rows []replayRow) ([]string, map[string][]int) {
	var order []string
	members := map[string][]int{}
	for at, row := range rows {
		key := row.Shape + "\x00" + row.Room
		if _, seen := members[key]; !seen {
			order = append(order, key)
		}
		members[key] = append(members[key], at)
	}
	return order, members
}

func rename(names map[string]string, text string) string {
	return mintedID.ReplaceAllStringFunc(text, func(id string) string {
		if name, held := names[id]; held {
			return name
		}
		return id
	})
}

type column struct {
	Name  string
	Value string
}

func columnsOf(row replayRow, names map[string]string) []column {
	renamed := func(text string) string { return rename(names, text) }
	digest := func(held, text string) string {
		if held == "" {
			return ""
		}
		return digestOf(renamed(text))
	}
	renamedJSON := func(raw json.RawMessage) string {
		text := renamed(string(raw))
		if compacted := new(bytes.Buffer); json.Compact(compacted, []byte(text)) == nil {
			return compacted.String()
		}
		return text
	}
	return []column{
		{"shape", row.Shape},
		{"edit", row.Edit},
		{"room", row.Room},
		{"error", renamed(row.Error)},
		{"version_made", strconv.FormatBool(row.VersionMade)},
		{"version_markdown", renamed(row.VersionMarkdown)},
		{"replayed_markdown", renamed(row.ReplayedMarkdown)},
		{"replayed_token_json", renamed(row.ReplayedTokenJSON)},
		{"version_token_json", renamed(row.VersionTokenJSON)},
		{"document_token", digest(row.DocumentToken, row.VersionTokenJSON)},
		{"outcome_changed", strconv.FormatBool(row.OutcomeChanged)},
		{"outcome_token", digest(row.OutcomeToken, row.OutcomeTokenJSON)},
		{"outcome_token_json", renamed(row.OutcomeTokenJSON)},
		{"read_back", renamedJSON(row.ReadBack)},
		{"tasks_done", countColumn(row.TasksDone)},
		{"tasks_total", countColumn(row.TasksTotal)},
		{"tasks_version", countColumn(row.TasksVersion)},
		{"lost_ops", renamedJSON(row.LostOps)},
		{"blocks", renamedJSON(row.Blocks)},
		{"tuples", renamedJSON(row.Tuples)},
		{"broken", strings.Join(row.Broken, "\x00")},
	}
}

func comparedColumns(base, row replayRow, names map[string]string, equalBreaks bool) []column {
	refused := slices.Contains(base.Broken, "refused") && !base.VersionMade
	stored := slices.Contains(base.Broken, "stored")
	if equalBreaks && stored {
		return columnsOf(row, names)
	}
	if refused {
		row.Error = operationRefusals(row.Error)
	}
	values := columnsOf(row, names)
	return slices.DeleteFunc(values, func(value column) bool {
		switch value.Name {
		case "version_made":
			return refused && !stored
		case "version_markdown", "version_token_json", "document_token", "tasks_done", "tasks_total", "tasks_version", "blocks", "tuples":
			return refused || stored
		case "lost_ops":
			return slices.Contains(base.Broken, "lost") || slices.Contains(base.Broken, "refused")
		case "broken":
			return len(base.Broken) > 0 && !equalBreaks
		}
		return false
	})
}

func differenceIn(base, head string) string {
	at := 0
	for at < len(base) && at < len(head) && base[at] == head[at] {
		at++
	}
	window := func(text string) string {
		from, to := max(at-40, 0), min(at+40, len(text))
		return fmt.Sprintf("%q", text[from:to])
	}
	return fmt.Sprintf("they first differ at byte %d, where the base reads %s and the head reads %s", at, window(base), window(head))
}

func replayCompare(w io.Writer, basePath, headPath string, allowEqualBreaks bool) error {
	base, baseRaw, err := readReplay(basePath)
	if err != nil {
		return err
	}
	head, _, err := readReplay(headPath)
	if err != nil {
		return err
	}
	if len(base) == 0 || len(head) == 0 {
		return fmt.Errorf("the replay wrote %d rows at the base and %d at the head, and an empty file is no evidence", len(base), len(head))
	}
	baseOrder, baseSequences := sequencesOf(base)
	headOrder, headSequences := sequencesOf(head)
	if !slices.Equal(baseOrder, headOrder) {
		return fmt.Errorf("the replay wrote %d rows at the base and %d at the head, in sequences that differ", len(base), len(head))
	}
	baseCompared, headCompared := make([]bool, len(base)), make([]bool, len(head))
	baseStoredExempt, headStoredExempt := make([]bool, len(base)), make([]bool, len(head))
	baseValues, headValues := make([][]column, len(base)), make([][]column, len(head))
	equalBreaks := make([]bool, len(base))
	endedLost, endedTyped := 0, 0
	for _, key := range baseOrder {
		rows, heads := baseSequences[key], headSequences[key]
		last := base[rows[len(rows)-1]]
		for index, at := range rows {
			for _, broken := range base[at].Broken {
				if !slices.Contains([]string{"lost", "refused", "typed", "stored"}, broken) || (broken != "lost" && index != len(rows)-1) {
					return fmt.Errorf("the base's %s %s %s carries unapproved or nonterminal broken rule %q", base[at].Shape, base[at].Edit, base[at].Room, broken)
				}
			}
		}
		terminal := slices.Contains(last.Broken, "refused") || slices.Contains(last.Broken, "typed") || slices.Contains(last.Broken, "stored")
		if len(heads) < len(rows) || (len(heads) > len(rows) && !terminal) {
			return fmt.Errorf("the replay wrote %d rows at the base and %d at the head, and the sequence %s %s holds %d at the base and %d at the head", len(base), len(head), last.Shape, last.Room, len(rows), len(heads))
		}
		switch {
		case slices.Contains(last.Broken, "refused"):
			endedLost++
		case slices.Contains(last.Broken, "typed") || slices.Contains(last.Broken, "stored"):
			endedTyped++
		}
		for index, at := range rows {
			headAt := heads[index]
			baseCompared[at], headCompared[headAt] = true, true
			equalBreaks[at] = allowEqualBreaks && len(base[at].Broken) > 0 && slices.Equal(base[at].Broken, head[headAt].Broken)
			baseStoredExempt[at] = slices.Contains(base[at].Broken, "stored")
			headStoredExempt[headAt] = equalBreaks[at] && baseStoredExempt[at]
			baseValues[at] = comparedColumns(base[at], base[at], nil, equalBreaks[at])
			headValues[headAt] = comparedColumns(base[at], head[headAt], nil, equalBreaks[at])
		}
	}
	if err := checkDigests(basePath, base, baseCompared, baseStoredExempt); err != nil {
		return err
	}
	if err := checkDigests(headPath, head, headCompared, headStoredExempt); err != nil {
		return err
	}
	baseNames, headNames := mintedNames(base, baseValues), mintedNames(head, headValues)
	for _, key := range baseOrder {
		for index, at := range baseSequences[key] {
			headAt := headSequences[key][index]
			if allowEqualBreaks && (slices.Contains(base[at].Broken, "stored") || slices.Contains(head[headAt].Broken, "stored")) && !equalBreaks[at] {
				return fmt.Errorf("row %d, the stored-state break of %s %s %s is not shared exactly by the base and head", at+1, base[at].Shape, base[at].Edit, base[at].Room)
			}
			if len(head[headAt].Broken) > 0 && !equalBreaks[at] {
				return fmt.Errorf("row %d of %d, the head's %s %s %s broke the rule %s", headAt+1, len(head), head[headAt].Shape, head[headAt].Edit, head[headAt].Room, strings.Join(head[headAt].Broken, " and the rule "))
			}
			refused := slices.Contains(base[at].Broken, "refused") && !base[at].VersionMade
			if refused && !equalBreaks[at] && head[headAt].OutcomeChanged && !head[headAt].VersionMade {
				return fmt.Errorf("row %d of %d, the head's %s %s %s made no version of a change the base refused as lost", headAt+1, len(head), head[headAt].Shape, head[headAt].Edit, head[headAt].Room)
			}
			baseRow := comparedColumns(base[at], base[at], baseNames[base[at].Shape], equalBreaks[at])
			headRow := comparedColumns(base[at], head[headAt], headNames[head[headAt].Shape], equalBreaks[at])
			for column := range baseRow {
				name, baseValue, headValue := baseRow[column].Name, baseRow[column].Value, headRow[column].Value
				if baseValue == headValue {
					continue
				}
				return fmt.Errorf("row %d of %d, the base's %s %s %s and the head's %s %s %s, differ in %s:\n  %s", at+1, len(base), base[at].Shape, base[at].Edit, base[at].Room, head[headAt].Shape, head[headAt].Edit, head[headAt].Room, name, differenceIn(baseValue, headValue))
			}
			if equalBreaks[at] {
				row := base[at]
				if _, err := fmt.Fprintf(w, "replay-compare: equal broken rules %s: %s %s %s\n", strings.Join(row.Broken, " and "), row.Shape, row.Edit, row.Room); err != nil {
					return err
				}
			}
		}
	}
	countNames := func(shapes map[string]map[string]string) int {
		count := 0
		for _, names := range shapes {
			count += len(names)
		}
		return count
	}
	_, err = fmt.Fprintf(w, "replay-compare: %d rows at the base and %d at the head, equal column by column after the rename of %d shape-scoped minted ids at the base and %d at the head; %d seeded ids kept their bytes; the base ended %d sequences at a write it refused as lost and %d at a write that did not keep a browser's typed words in their block or stored read state, compared as far as that write\n", len(base), len(head), countNames(baseNames), countNames(headNames), len(seededNames(baseRaw)), endedLost, endedTyped)
	return err
}

func operationRefusals(refusals string) string {
	var kept []string
	for _, line := range strings.Split(refusals, "\n") {
		if strings.HasPrefix(line, "operation ") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func seededNames(raw []string) map[string]bool {
	names := map[string]bool{}
	for _, line := range raw {
		for _, id := range seededID.FindAllString(line, -1) {
			names[id] = true
		}
	}
	return names
}

func replayCompareMain(stdout, stderr io.Writer, args []string) error {
	set := flag.NewFlagSet("verdict replay-compare", flag.ContinueOnError)
	set.SetOutput(stderr)
	allowEqualBreaks := set.Bool("allow-equal-breaks", false, "accept and name equal broken rules for parts before P4")
	if err := set.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if set.NArg() != 2 {
		return fmt.Errorf("%w: replay-compare takes the base's file and the head's, and got %d arguments", errUsage, set.NArg())
	}
	return replayCompare(stdout, set.Arg(0), set.Arg(1), *allowEqualBreaks)
}
