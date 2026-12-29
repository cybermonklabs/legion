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

func checkDigests(path string, rows []replayRow) error {
	for at, row := range rows {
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
		if row.VersionMade && (generated || row.ReplayedMarkdown != "") && row.VersionMarkdown != row.ReplayedMarkdown {
			return fmt.Errorf("%s, row %d (%s %s %s): version_markdown is not its replayed_markdown, the whole rendering of the read state plus the write's updates:\n  %s", path, at+1, row.Shape, row.Edit, row.Room, differenceIn(row.ReplayedMarkdown, row.VersionMarkdown))
		}
	}
	return nil
}

// Temporary parses consume the generator differently; seeded and browser IDs are not renamed.
func mintedNames(rows []replayRow, raw []string, compared []bool) map[string]map[string]string {
	shapes := map[string]map[string]string{}
	for at, line := range raw {
		if !compared[at] {
			continue
		}
		names := shapes[rows[at].Shape]
		if names == nil {
			names = map[string]string{}
			shapes[rows[at].Shape] = names
		}
		for _, id := range mintedID.FindAllString(line, -1) {
			if _, named := names[id]; !named {
				names[id] = fmt.Sprintf("edmint-#%d", len(names)+1)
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
	return mintedID.ReplaceAllStringFunc(text, func(id string) string { return names[id] })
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

func replayCompare(w io.Writer, basePath, headPath string) error {
	base, baseRaw, err := readReplay(basePath)
	if err != nil {
		return err
	}
	head, headRaw, err := readReplay(headPath)
	if err != nil {
		return err
	}
	if err := checkDigests(basePath, base); err != nil {
		return err
	}
	if err := checkDigests(headPath, head); err != nil {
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
	for at, row := range head {
		if len(row.Broken) > 0 {
			return fmt.Errorf("row %d of %d, the head's %s %s %s broke the rule %s", at+1, len(head), row.Shape, row.Edit, row.Room, strings.Join(row.Broken, " and the rule "))
		}
	}
	baseCompared, headCompared := make([]bool, len(base)), make([]bool, len(head))
	endedLost, endedTyped := 0, 0
	for _, key := range baseOrder {
		rows, heads := baseSequences[key], headSequences[key]
		last := base[rows[len(rows)-1]]
		for index, at := range rows {
			for _, broken := range base[at].Broken {
				if !slices.Contains([]string{"lost", "refused", "typed"}, broken) || index != len(rows)-1 {
					return fmt.Errorf("the base's %s %s %s carries unapproved or nonterminal broken rule %q", base[at].Shape, base[at].Edit, base[at].Room, broken)
				}
			}
		}
		if len(heads) < len(rows) || (len(heads) > len(rows) && len(last.Broken) == 0) {
			return fmt.Errorf("the replay wrote %d rows at the base and %d at the head, and the sequence %s %s holds %d at the base and %d at the head", len(base), len(head), last.Shape, last.Room, len(rows), len(heads))
		}
		switch {
		case slices.Contains(last.Broken, "lost") || slices.Contains(last.Broken, "refused"):
			endedLost++
		case slices.Contains(last.Broken, "typed"):
			endedTyped++
		}
		for index, at := range rows {
			baseCompared[at], headCompared[heads[index]] = true, true
		}
	}
	baseNames, headNames := mintedNames(base, baseRaw, baseCompared), mintedNames(head, headRaw, headCompared)
	refusedColumns := []string{"version_made", "version_markdown", "version_token_json", "document_token", "tasks_done", "tasks_total", "tasks_version", "blocks", "tuples"}
	for _, key := range baseOrder {
		for index, at := range baseSequences[key] {
			headAt := headSequences[key][index]
			refused := slices.Contains(base[at].Broken, "refused") && !base[at].VersionMade
			if refused && head[headAt].OutcomeChanged && !head[headAt].VersionMade {
				return fmt.Errorf("row %d of %d, the head's %s %s %s made no version of a change the base refused as lost", headAt+1, len(head), head[headAt].Shape, head[headAt].Edit, head[headAt].Room)
			}
			baseRow := columnsOf(base[at], baseNames[base[at].Shape])
			headRow := columnsOf(head[headAt], headNames[head[headAt].Shape])
			for column := range baseRow {
				name, baseValue, headValue := baseRow[column].Name, baseRow[column].Value, headRow[column].Value
				if refused && slices.Contains(refusedColumns, name) {
					continue
				}
				if name == "lost_ops" && (slices.Contains(base[at].Broken, "lost") || slices.Contains(base[at].Broken, "refused")) {
					continue
				}
				if name == "broken" && len(base[at].Broken) > 0 {
					continue
				}
				if refused && name == "error" {
					baseValue, headValue = operationRefusals(baseValue), operationRefusals(headValue)
				}
				if baseValue == headValue {
					continue
				}
				return fmt.Errorf("row %d of %d, the base's %s %s %s and the head's %s %s %s, differ in %s:\n  %s", at+1, len(base), base[at].Shape, base[at].Edit, base[at].Room, head[headAt].Shape, head[headAt].Edit, head[headAt].Room, name, differenceIn(baseValue, headValue))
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
	_, err = fmt.Fprintf(w, "replay-compare: %d rows at the base and %d at the head, equal column by column after the rename of %d shape-scoped minted ids at the base and %d at the head; %d seeded ids kept their bytes; the base ended %d sequences at a write it reported or refused as lost and %d at a write that did not keep a browser's typed words in their block, compared as far as that write\n", len(base), len(head), countNames(baseNames), countNames(headNames), len(seededNames(baseRaw)), endedLost, endedTyped)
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
	if err := set.Parse(args); err != nil {
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if set.NArg() != 2 {
		return fmt.Errorf("%w: replay-compare takes the base's file and the head's, and got %d arguments", errUsage, set.NArg())
	}
	return replayCompare(stdout, set.Arg(0), set.Arg(1))
}
