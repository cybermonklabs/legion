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
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// replayRow is one line of the files the TestAgentEditsStoreTheBasesVersions tests write to
// AGENT_EDIT_REPLAY_DIR, or of the file TestGeneratedAgentEditsStoreTheBasesVersions writes to
// AGENT_EDIT_GENERATED_REPLAY_OUT: one edit, what it stored and what it answered. The two trees
// write the same columns, and the compare compares them all but replayed_markdown, which it reads
// at the head alone (internal/dispatch/docs/edit_replay_test.go,
// internal/dispatch/docs/edit_replay_generated_test.go).
//
//   - shape, edit, room: the corpus shape, the edit kind and warm or cold;
//   - error: the refusal the edit answered, or the empty string where it answered none;
//   - version_made, version_markdown: whether the edit wrote a version, and its markdown;
//   - replayed_markdown: where the generated replay's write changed the document, the state the
//     write read plus its own updates, rendered whole after the version's ask strip; the compare
//     holds the head's version_markdown to it at a write the base reported or refused as lost and
//     made no version of;
//   - version_token_json: the version's TokenJSON bytes;
//   - document_token: the version's own document_token, the digest it stored;
//   - outcome_changed, outcome_token: what ApplyOps answered;
//   - outcome_token_json: the post-edit tree's TokenJSON bytes, for every successful outcome,
//     whether or not a version was written;
//   - read_back: the edit's read-back, whatever JSON it is;
//   - tasks_done, tasks_total, tasks_version: the issue's task progress after the edit, which the
//     version a primary document's edit writes stores (RecordTaskProgress), null for a document
//     that is no issue's primary one;
//   - lost_ops, blocks, tuples: the operations the edit's write reported lost, the document's
//     document_blocks rows and the graph_tuples rows its edits wrote, whatever JSON each is, null
//     where the replay reads none;
//   - broken: the rules of the generated replay's sequence the row's tree broke ("lost", a write
//     that reported an operation lost though no other writer touched its blocks; "refused", a
//     write refused as lost; "typed", a phrase a browser typed between the write's operations
//     that the committed document does not keep in the block it was typed into, or the words of a
//     typed paragraph outside a paragraph of their own), null where it broke none or the replay
//     judges no rule.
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

// readReplay reads a replay's rows and the raw lines they came from, which the rename reads for
// the order the ids first appear in: one file's, or, for a directory, those of every .jsonl file
// it holds, in name order, as one file.
func readReplay(path string) ([]replayRow, []string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !info.IsDir() {
		return readReplayFile(path)
	}
	files, err := filepath.Glob(filepath.Join(path, "*.jsonl"))
	if err != nil {
		return nil, nil, err
	}
	if len(files) == 0 {
		return nil, nil, fmt.Errorf("%s holds no replay file", path)
	}
	var rows []replayRow
	var raw []string
	for _, file := range files {
		fileRows, fileRaw, err := readReplayFile(file)
		if err != nil {
			return nil, nil, err
		}
		rows, raw = append(rows, fileRows...), append(raw, fileRaw...)
	}
	return rows, raw, nil
}

func readReplayFile(path string) ([]replayRow, []string, error) {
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
// and the outcome's token to the post-edit tree's TokenJSON. A version whose TokenJSON the row
// carries stored a document_token, so a version row without one fails; an outcome may answer no
// token.
func checkDigests(path string, rows []replayRow) error {
	for at, row := range rows {
		if row.VersionTokenJSON != "" && row.DocumentToken == "" {
			return fmt.Errorf("%s, row %d (%s %s %s): the version stored no document_token", path, at+1, row.Shape, row.Edit, row.Room)
		}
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

// mintedNames names each minted id in order of first appearance within its shape, leaving out the
// rows the compare does not compare (compared), whose ids the trees need not mint alike.
// The generator resets its counter for each shape, so equal numeric ids in two shapes
// have no relationship. Within one shape the rename remains a bijection across the rows it names.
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
	}
}

// differenceIn is where two column values first differ, as a window of each around that byte.
func differenceIn(base, head string) string {
	return differenceOf("the base", base, "the head", head)
}

// differenceOf is where two values, each read under its name, first differ, as a window of each
// around that byte.
func differenceOf(firstName, first, secondName, second string) string {
	at := 0
	for at < len(first) && at < len(second) && first[at] == second[at] {
		at++
	}
	window := func(text string) string {
		from, to := max(at-40, 0), min(at+40, len(text))
		return fmt.Sprintf("%q", text[from:to])
	}
	return fmt.Sprintf("they first differ at byte %d, where %s reads %s and %s reads %s", at, firstName, window(first), secondName, window(second))
}

// replayCompare checks each tree's digests, renames each tree's minted ids and compares the two
// files sequence by sequence (a shape and a room), row by row and column by column. A head row
// that broke a rule of the generated replay fails it. A sequence the base ended at a write that
// broke a rule is compared only as far as that write, where the head's longer sequence is left to
// the rules; at a write the base reported as lost or refused as lost, the base's lost_ops is its
// defect, and where it made no version of that write, so are its missing version, its index rows,
// its task progress and its refusal of the version: the compare skips them and holds the head to
// have made a version of the change, holds that version's markdown to the whole render of what
// the write read and wrote (replayed_markdown), and holds the version to a stored document_token
// (checkDigests).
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
			return fmt.Errorf("row %d of %d, the head's %s %s %s broke the rule %s",
				at+1, len(head), row.Shape, row.Edit, row.Room, strings.Join(row.Broken, " and the rule "))
		}
	}
	baseCompared, headCompared := make([]bool, len(base)), make([]bool, len(head))
	endedLost, endedTyped := 0, 0
	for _, key := range baseOrder {
		rows, heads := baseSequences[key], headSequences[key]
		last := base[rows[len(rows)-1]]
		if len(heads) < len(rows) || (len(heads) > len(rows) && len(last.Broken) == 0) {
			return fmt.Errorf("the replay wrote %d rows at the base and %d at the head, and the sequence %s %s holds %d at the base and %d at the head",
				len(base), len(head), last.Shape, last.Room, len(rows), len(heads))
		}
		switch {
		case slices.Contains(last.Broken, "lost") || slices.Contains(last.Broken, "refused"):
			endedLost++
		case len(last.Broken) > 0:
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
			lost := slices.Contains(base[at].Broken, "lost") || slices.Contains(base[at].Broken, "refused")
			unversioned := lost && !base[at].VersionMade
			if unversioned && head[headAt].OutcomeChanged && !head[headAt].VersionMade {
				return fmt.Errorf("row %d of %d, the head's %s %s %s made no version of a change the base reported or refused as lost and made no version of",
					headAt+1, len(head), head[headAt].Shape, head[headAt].Edit, head[headAt].Room)
			}
			if unversioned && head[headAt].VersionMade && head[headAt].VersionMarkdown != head[headAt].ReplayedMarkdown {
				return fmt.Errorf("row %d of %d, the head's %s %s %s stored a version that is not the whole render of what the write read and wrote, where the base made none:\n  %s",
					headAt+1, len(head), head[headAt].Shape, head[headAt].Edit, head[headAt].Room,
					differenceOf("the whole render", head[headAt].ReplayedMarkdown, "the version", head[headAt].VersionMarkdown))
			}
			baseRow := columnsOf(base[at], baseNames[base[at].Shape])
			headRow := columnsOf(head[headAt], headNames[head[headAt].Shape])
			for column := range baseRow {
				name, baseValue, headValue := baseRow[column].Name, baseRow[column].Value, headRow[column].Value
				if unversioned && slices.Contains(refusedColumns, name) {
					continue
				}
				if name == "lost_ops" && lost {
					continue
				}
				if unversioned && name == "error" {
					baseValue, headValue = operationRefusals(baseValue), operationRefusals(headValue)
				}
				if baseValue == headValue {
					continue
				}
				return fmt.Errorf("row %d of %d, the base's %s %s %s and the head's %s %s %s, differ in %s:\n  %s",
					at+1, len(base),
					base[at].Shape, base[at].Edit, base[at].Room,
					head[headAt].Shape, head[headAt].Edit, head[headAt].Room,
					name, differenceIn(baseValue, headValue))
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
	_, err = fmt.Fprintf(w, "replay-compare: %d rows at the base and %d at the head, equal column by column after the rename of %d shape-scoped minted ids at the base and %d at the head; %d seeded ids kept their bytes; the base ended %d sequences at a write it reported or refused as lost and %d at a write that did not keep a browser's typed words in their block, compared as far as that write\n",
		len(base), len(head), countNames(baseNames), countNames(headNames), len(seededNames(baseRaw)), endedLost, endedTyped)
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
		return fmt.Errorf("%w: replay-compare takes the base's file or directory and the head's, and got %d arguments", errUsage, set.NArg())
	}
	return replayCompare(os.Stdout, set.Arg(0), set.Arg(1))
}

var equalityCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

type equalityInput struct {
	Kind       string            `json:"kind"`
	BlobID     string            `json:"blob_id,omitempty"`
	BlobData   json.RawMessage   `json:"blob_data,omitempty"`
	Test       string            `json:"test,omitempty"`
	Case       string            `json:"case,omitempty"`
	Shape      string            `json:"shape,omitempty"`
	Method     string            `json:"method,omitempty"`
	Args       []json.RawMessage `json:"args,omitempty"`
	UpdateBlob string            `json:"update_blob,omitempty"`
	Text       []equalityText    `json:"text,omitempty"`
	LayoutBlob string            `json:"layout_blob,omitempty"`
	NextBlob   string            `json:"next_blob,omitempty"`
	Future     bool              `json:"future,omitempty"`
	Source     string            `json:"source,omitempty"`
	Count      int               `json:"count,omitempty"`
}

type equalityText struct {
	Path    []int    `json:"path"`
	Strings [][]byte `json:"strings"`
}

type equalityOutput struct {
	Test           string          `json:"test"`
	Case           string          `json:"case"`
	Shape          string          `json:"shape"`
	Method         string          `json:"method"`
	InputDigest    string          `json:"input_digest"`
	Source         string          `json:"source"`
	Implementation string          `json:"implementation"`
	Output         json.RawMessage `json:"output"`
	Decision       json.RawMessage `json:"decision"`
}

var equalityNames = []string{
	"TestTheStreamedTokenEqualsTokenJSON", "TestBlockReadsEqualTheWholeRead",
	"TestTheLocatorsAnswerWhatTheWholeTreeAnswers", "TestTheSubstitutedLocatorsAnswerWhatTheWholeTreeAnswers",
	"TestMarkTreeRangeEqualsTheReadBackAfterMarkRange", "TestTouchedBlockParseEqualsTheWholeParse",
	"TestPathCopyOperationsEqualTheWholeOperations", "TestTheStreamedAnchorQuotesEqualFindMarks",
	"TestTheIndexedIdsAreTheRenderedOffsets", "TestSpliceEqualsTheWholeRender",
	"TestLayoutReadBackPaddingIsTheParsersCount", "TestTouchedBlockReadBackVerdictEqualsTheWholeVerdict",
	"TestTheBlocksDecideReadBackAsTheWholeDocument", "TestTheBlocksMentionsEqualTheWholeScan",
	"TestTheBlocksSinceEqualsDocumentSince",
}

func equalityLines(path string, consume func([]byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 64*1024), 128*1024*1024)
	line := 0
	for lines.Scan() {
		line++
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			return fmt.Errorf("%s line %d: empty artifact row", path, line)
		}
		if err := consume(lines.Bytes()); err != nil {
			return fmt.Errorf("%s line %d: %w", path, line, err)
		}
	}
	return lines.Err()
}

func equalityKey(test, name string) string { return test + "\x00" + name }

func equalityInputDigest(input equalityInput) string {
	encoded, _ := json.Marshal(input)
	return digestOf(string(encoded))
}

func equalityReferencedBlobs(input equalityInput) []string {
	blobs := []string{input.UpdateBlob, input.LayoutBlob, input.NextBlob}
	for _, raw := range input.Args {
		var one string
		if json.Unmarshal(raw, &one) == nil && strings.HasPrefix(one, "sha256:") {
			blobs = append(blobs, one)
			continue
		}
		var many []string
		if json.Unmarshal(raw, &many) == nil {
			for _, item := range many {
				if strings.HasPrefix(item, "sha256:") {
					blobs = append(blobs, item)
				}
			}
		}
	}
	return blobs
}

func equalityDecodeJSON(line []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

func readEqualityInputs(path string) (map[string]equalityInput, error) {
	return readEqualityInputsUsing(path, equalityDecodeJSON)
}

func readEqualityInputsUsing(path string, decode func([]byte, any) error) (map[string]equalityInput, error) {
	inputs := map[string]equalityInput{}
	blobs := map[string]bool{}
	counts, completed := map[string]int{}, map[string]bool{}
	source := ""
	err := equalityLines(path, func(line []byte) error {
		var input equalityInput
		if err := decode(line, &input); err != nil {
			return err
		}
		if !equalityCommit.MatchString(input.Source) {
			return fmt.Errorf("frozen row has no 40-character source")
		}
		if source == "" {
			source = input.Source
		}
		if source != input.Source {
			return fmt.Errorf("mixed frozen-input sources")
		}
		if input.Kind == "blob" {
			if input.BlobID == "" || digestOf(string(input.BlobData)) != input.BlobID || blobs[input.BlobID] {
				return fmt.Errorf("corrupt or duplicate frozen blob %s", input.BlobID)
			}
			blobs[input.BlobID] = true
			return nil
		}
		if !slices.Contains(equalityNames, input.Test) {
			return fmt.Errorf("unknown equality test %q", input.Test)
		}
		if completed[input.Test] {
			return fmt.Errorf("case or duplicate completion after %s completed", input.Test)
		}
		if input.Kind == "complete" {
			if input.Count == 0 || input.Count != counts[input.Test] {
				return fmt.Errorf("%s completion has %d cases, read %d", input.Test, input.Count, counts[input.Test])
			}
			completed[input.Test] = true
			return nil
		}
		if input.Kind != "case" || input.Case == "" || input.Shape == "" || input.Method == "" || len(input.Args) == 0 {
			return fmt.Errorf("incomplete frozen case %s", input.Case)
		}
		for _, blob := range equalityReferencedBlobs(input) {
			if blob != "" && !blobs[blob] {
				return fmt.Errorf("case %s references missing blob %s", input.Case, blob)
			}
		}
		key := equalityKey(input.Test, input.Case)
		if _, duplicate := inputs[key]; duplicate {
			return fmt.Errorf("duplicate case %s %s", input.Test, input.Case)
		}
		inputs[key] = input
		counts[input.Test]++
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(inputs) == 0 {
		return nil, fmt.Errorf("empty equality corpus is no evidence")
	}
	for _, name := range equalityNames {
		if !completed[name] {
			return nil, fmt.Errorf("missing completed frozen test %s", name)
		}
	}
	return inputs, nil
}

func readEqualityOutput(path, source, implementation string, inputs map[string]equalityInput) (map[string]equalityOutput, error) {
	return readEqualityOutputUsing(path, source, implementation, inputs, equalityDecodeJSON)
}

func readEqualityOutputUsing(path, source, implementation string, inputs map[string]equalityInput, decode func([]byte, any) error) (map[string]equalityOutput, error) {
	rows := map[string]equalityOutput{}
	err := equalityLines(path, func(line []byte) error {
		var row equalityOutput
		if err := decode(line, &row); err != nil {
			return err
		}
		key := equalityKey(row.Test, row.Case)
		frozen, found := inputs[key]
		if !found {
			return fmt.Errorf("extra case %s %s", row.Test, row.Case)
		}
		if _, duplicate := rows[key]; duplicate {
			return fmt.Errorf("duplicate case %s %s", row.Test, row.Case)
		}
		if row.Shape != frozen.Shape || row.Method != frozen.Method || row.InputDigest != equalityInputDigest(frozen) {
			return fmt.Errorf("different fixture inputs for %s %s", row.Test, row.Case)
		}
		if row.Source != source || row.Implementation != implementation {
			return fmt.Errorf("wrong source/provenance for %s %s: %s %s", row.Test, row.Case, row.Source, row.Implementation)
		}
		if len(row.Output) == 0 || string(row.Output) == "null" || !json.Valid(row.Output) || len(row.Decision) == 0 || !json.Valid(row.Decision) {
			return fmt.Errorf("absent output for %s %s", row.Test, row.Case)
		}
		if strings.Contains(row.Method, "Token") {
			var answer []json.RawMessage
			if err := json.Unmarshal(row.Output, &answer); err != nil {
				return err
			}
			if len(answer) < 3 {
				return fmt.Errorf("token result has no encoded content")
			}
			var token, content string
			if json.Unmarshal(answer[0], &token) != nil || json.Unmarshal(answer[len(answer)-1], &content) != nil {
				return fmt.Errorf("token result is not token and encoded content")
			}
			if token != "" && (content == "" || digestOf(content) != token) {
				return fmt.Errorf("token differs from encoded content for %s", row.Case)
			}
		}
		rows[key] = row
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(rows) != len(inputs) {
		return nil, fmt.Errorf("missing equality cases: captured %d of %d frozen cases", len(rows), len(inputs))
	}
	return rows, nil
}

func equalityCompare(w io.Writer, inputPath, basePath, headPath, baseSource, headSource string) error {
	if !equalityCommit.MatchString(baseSource) || !equalityCommit.MatchString(headSource) || headSource == baseSource {
		return fmt.Errorf("equality requires a 40-character reference source and a distinct 40-character candidate source, got %q and %q", baseSource, headSource)
	}
	inputs, err := readEqualityInputs(inputPath)
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if input.Source != headSource {
			return fmt.Errorf("frozen inputs came from %s, not candidate %s", input.Source, headSource)
		}
	}
	base, err := readEqualityOutput(basePath, baseSource, "whole-production-reference", inputs)
	if err != nil {
		return err
	}
	head, err := readEqualityOutput(headPath, headSource, "incremental-production", inputs)
	if err != nil {
		return err
	}
	shapes, err := equalityCompareOutputs(inputs, base, head)
	if err != nil {
		return err
	}
	for _, test := range equalityNames {
		if _, err := fmt.Fprintf(w, "%s: shapes=%d; R=%s whole-production-reference; candidate=%s incremental-production\n", test, len(shapes[test]), baseSource, headSource); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "equality-compare: %d frozen cases equal in full semantic output; R is measured production reference, not independent incremental parity; candidate own-whole assertions and stored-version replay remain separate\n", len(inputs))
	return err
}

func equalityCompareOutputs(inputs map[string]equalityInput, base, head map[string]equalityOutput) (map[string]map[string]bool, error) {
	keys := make([]string, 0, len(inputs))
	for key := range inputs {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	shapes := map[string]map[string]bool{}
	for _, key := range keys {
		before, after := base[key], head[key]
		if string(before.Output) != string(after.Output) {
			return nil, fmt.Errorf("%s %s (%s %s) differs in complete semantic output: %s", before.Test, before.Case, before.Shape, before.Method, differenceIn(string(before.Output), string(after.Output)))
		}
		if shapes[before.Test] == nil {
			shapes[before.Test] = map[string]bool{}
		}
		shapes[before.Test][before.Shape] = true
	}
	return shapes, nil
}

func equalityCompareMain(args []string) error {
	var baseSource, headSource string
	set, err := flagsOf("equality-compare", args, func(set *flag.FlagSet) {
		set.StringVar(&baseSource, "base-source", "", "reference source")
		set.StringVar(&headSource, "head-source", "", "candidate source")
	})
	if err != nil {
		return err
	}
	if set.NArg() != 3 {
		return fmt.Errorf("%w: equality-compare takes frozen inputs, R output and candidate output", errUsage)
	}
	return equalityCompare(os.Stdout, set.Arg(0), set.Arg(1), set.Arg(2), baseSource, headSource)
}
