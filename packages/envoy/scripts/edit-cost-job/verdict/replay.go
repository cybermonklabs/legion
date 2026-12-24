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
	"regexp"
	"strconv"
	"strings"
)

// replayRow is one line of the file TestAgentEditsStoreTheBasesVersions writes to
// AGENT_EDIT_REPLAY_OUT: one edit, what it stored and what it answered. The two trees write the
// same columns, and the compare reads them all (internal/dispatch/docs/edit_replay_test.go).
//
//   - shape, edit, room: the corpus shape, the edit kind and warm or cold;
//   - error: the refusal the edit answered, or the empty string where it answered none;
//   - version_made, version_markdown: whether the edit wrote a version, and its markdown;
//   - version_token_json: the version's TokenJSON bytes;
//   - document_token: the version's own document_token, the digest it stored;
//   - outcome_changed, outcome_token: what ApplyOps answered;
//   - outcome_token_json: the post-edit tree's TokenJSON bytes, for every successful outcome,
//     whether or not a version was written;
//   - read_back: the edit's read-back, whatever JSON it is;
//   - tasks_done, tasks_total, tasks_version: the issue's task progress after the edit, which the
//     version a primary document's edit writes stores (RecordTaskProgress), null for a document
//     that is no issue's primary one.
type replayRow struct {
	Shape            string          `json:"shape"`
	Edit             string          `json:"edit"`
	Room             string          `json:"room"`
	Error            string          `json:"error"`
	VersionMade      bool            `json:"version_made"`
	VersionMarkdown  string          `json:"version_markdown"`
	VersionTokenJSON string          `json:"version_token_json"`
	DocumentToken    string          `json:"document_token"`
	OutcomeChanged   bool            `json:"outcome_changed"`
	OutcomeToken     string          `json:"outcome_token"`
	OutcomeTokenJSON string          `json:"outcome_token_json"`
	ReadBack         json.RawMessage `json:"read_back"`
	TasksDone        *int            `json:"tasks_done"`
	TasksTotal       *int            `json:"tasks_total"`
	TasksVersion     *int            `json:"tasks_version"`
}

// countColumn is a task count column as the compare reads it: the count, or "null" where the
// row holds none.
func countColumn(count *int) string {
	if count == nil {
		return "null"
	}
	return strconv.Itoa(*count)
}

// mintedID is an id the edits' generator minted, which a temporary parse consumes differently in
// the two trees, so the compare renames it. seededID, the ids the seed generator minted, and every
// other id - a stored one, a browser-made one - keep their bytes.
var (
	mintedID = regexp.MustCompile(`edmint-[0-9]{8}`)
	seededID = regexp.MustCompile(`seed-[0-9]{8}`)
)

// digestOf is the digest a token column holds for bytes.
func digestOf(bytes string) string {
	sum := sha256.Sum256([]byte(bytes))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// readReplay reads a replay file's rows and the raw lines they came from, which the rename reads
// for the order the ids first appear in.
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
	for lines.Scan() {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		var row replayRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, nil, fmt.Errorf("%s, line %d: %w", path, len(raw)+1, err)
		}
		rows = append(rows, row)
		raw = append(raw, line)
	}
	if err := lines.Err(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return rows, raw, nil
}

// checkDigests holds each digest a tree's file carries to the lowercase hex SHA-256 of its own
// bytes, as they stand before any rename: the version's document_token to the version's TokenJSON,
// and the outcome's token to the post-edit tree's TokenJSON.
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
				return fmt.Errorf("%s, row %d (%s %s %s): %s is %s, and its bytes digest to %s",
					path, at+1, row.Shape, row.Edit, row.Room, pair.of, pair.digest, want)
			}
		}
	}
	return nil
}

// mintedNames names each minted id in order of first appearance within its shape.
// The generator resets its counter for each shape, so equal numeric ids in two shapes
// have no relationship. Within one shape the rename remains a bijection across all rows.
func mintedNames(rows []replayRow, raw []string) map[string]map[string]string {
	shapes := map[string]map[string]string{}
	for at, line := range raw {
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

// rename writes each minted id of text as its name. A text holding no minted id comes back as it
// was, so a seeded, stored or browser-made id keeps its bytes.
func rename(names map[string]string, text string) string {
	return mintedID.ReplaceAllStringFunc(text, func(id string) string { return names[id] })
}

// column is one compared column of one row.
type column struct {
	Name  string
	Value string
}

// columnsOf is the row as the compare reads it, with every minted id renamed. The two token
// digests are read as the digests of the renamed bytes: a digest of the bytes as they stand
// differs between the trees wherever a minted id does, and checkDigests has already held each of
// them to its own bytes.
func columnsOf(row replayRow, names map[string]string) []column {
	renamed := func(text string) string { return rename(names, text) }
	digest := func(held, bytes string) string {
		if held == "" {
			return ""
		}
		return digestOf(renamed(bytes))
	}
	readBack := renamed(string(row.ReadBack))
	if compacted := new(bytes.Buffer); json.Compact(compacted, []byte(readBack)) == nil {
		readBack = compacted.String()
	}
	return []column{
		{"shape", row.Shape},
		{"edit", row.Edit},
		{"room", row.Room},
		{"error", renamed(row.Error)},
		{"version_made", strconv.FormatBool(row.VersionMade)},
		{"version_markdown", renamed(row.VersionMarkdown)},
		{"version_token_json", renamed(row.VersionTokenJSON)},
		{"document_token", digest(row.DocumentToken, row.VersionTokenJSON)},
		{"outcome_changed", strconv.FormatBool(row.OutcomeChanged)},
		{"outcome_token", digest(row.OutcomeToken, row.OutcomeTokenJSON)},
		{"outcome_token_json", renamed(row.OutcomeTokenJSON)},
		{"read_back", readBack},
		{"tasks_done", countColumn(row.TasksDone)},
		{"tasks_total", countColumn(row.TasksTotal)},
		{"tasks_version", countColumn(row.TasksVersion)},
	}
}

// differenceIn is where two column values first differ, as a window of each around that byte.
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

// replayCompare checks each tree's digests, renames each tree's minted ids and compares the two
// files row by row and column by column.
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
	baseNames, headNames := mintedNames(base, baseRaw), mintedNames(head, headRaw)
	for at := range min(len(base), len(head)) {
		baseRow := columnsOf(base[at], baseNames[base[at].Shape])
		headRow := columnsOf(head[at], headNames[head[at].Shape])
		for column := range baseRow {
			if baseRow[column].Value == headRow[column].Value {
				continue
			}
			return fmt.Errorf("row %d of %d, the base's %s %s %s and the head's %s %s %s, differ in %s:\n  %s",
				at+1, len(base),
				base[at].Shape, base[at].Edit, base[at].Room,
				head[at].Shape, head[at].Edit, head[at].Room,
				baseRow[column].Name, differenceIn(baseRow[column].Value, headRow[column].Value))
		}
	}
	if len(base) != len(head) {
		return fmt.Errorf("the replay wrote %d rows at the base and %d at the head, equal as far as the shorter runs", len(base), len(head))
	}
	countNames := func(shapes map[string]map[string]string) int {
		count := 0
		for _, names := range shapes {
			count += len(names)
		}
		return count
	}
	_, err = fmt.Fprintf(w, "replay-compare: %d rows, equal column by column after the rename of %d shape-scoped minted ids at the base and %d at the head; %d seeded ids kept their bytes\n",
		len(base), countNames(baseNames), countNames(headNames), len(seededNames(baseRaw)))
	return err
}

// seededNames lists the seeded ids a tree's file holds, which the rename leaves as they are; the
// compare prints their count, so a run in which the seed generator minted none shows.
func seededNames(raw []string) map[string]bool {
	names := map[string]bool{}
	for _, line := range raw {
		for _, id := range seededID.FindAllString(line, -1) {
			names[id] = true
		}
	}
	return names
}

func replayCompareMain(args []string) error {
	set, err := flagsOf("replay-compare", args, func(*flag.FlagSet) {})
	if err != nil {
		return err
	}
	if set.NArg() != 2 {
		return fmt.Errorf("%w: replay-compare takes the base's file and the head's, and got %d arguments", errUsage, set.NArg())
	}
	return replayCompare(os.Stdout, set.Arg(0), set.Arg(1))
}
