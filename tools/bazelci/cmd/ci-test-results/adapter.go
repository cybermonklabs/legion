package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
)

// The private adapter runs in the issue pod, never in Actions. train-lines reduces the train's
// Dispatch comments to the public file a version 23 reading reads; reading-report turns a public
// reading summary into the full report, its markers and ACME keys mapped back, with the
// consumer's concurrent CI changes, and attaches it to the consumer's issue when asked, with a
// comment that links it and fits Dispatch's bounds.

//go:embed train-classify.py
var trainClassify []byte

// trainResult is what the pinned version 23 copy's own train_lines reads in one comment, as
// train-classify.py reports it.
type trainResult struct {
	ID     string  `json:"id"`
	Result string  `json:"result"`
	Kind   string  `json:"kind"`
	PR     string  `json:"pr"`
	Head   *string `json:"head"`
	Time   *string `json:"time"`
	Error  string  `json:"error"`
}

// classifyTrainComments reads each comment with the pinned version 23 copy's own classification:
// train-classify.py imports the copy, checked against its pin first, and runs its train_lines over
// one comment at a time with the pod's Python, so v23's own patterns, stripping and integer
// conversion decide, and none of them is mirrored here.
func classifyTrainComments(ctx context.Context, raw []byte) ([]trainResult, error) {
	pin, source := readingPins["ci-reading-v23"], readingSources["ci-reading-v23"]
	if digest := fmt.Sprintf("%x", sha256.Sum256(source)); digest != pin.SHA256 {
		return nil, fmt.Errorf("the embedded version 23 copy has sha256 %s, not its pin %s", digest, pin.SHA256)
	}
	dir, err := os.MkdirTemp("", "train-classify-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	copied, driver := filepath.Join(dir, pin.Filename), filepath.Join(dir, "train-classify.py")
	if err := errors.Join(os.WriteFile(copied, source, 0o600), os.WriteFile(driver, trainClassify, 0o600)); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "python3", "-I", "-B", driver, copied)
	cmd.Stdin = bytes.NewReader(raw)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("version 23's train classification: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var results []trainResult
	if err := decodeStrict(out, &results); err != nil {
		return nil, fmt.Errorf("version 23's train classification: %w", err)
	}
	return results, nil
}

// publicLine is the one public line that stands for what version 23 read in a comment: its entry
// or withdraw line, or the SHA-less form of a pull request with no full head SHA, which v23 counts
// as such. reason names why no public line can stand for a train comment; neither is set for a
// comment that is no train comment.
func (r trainResult) publicLine() (line, reason string) {
	switch r.Result {
	case "none":
		return "", ""
	case "no_pr":
		return "", "it begins READY, STACKED or WITHDRAW and names no pull request, which version 23 counts on its report's line 10"
	case "error":
		return "", "version 23 cannot read it: " + r.Error
	case "line", "no_head":
		line = r.Kind + " #" + r.PR
		if r.Head != nil {
			line += " " + *r.Head
		}
		if r.Time != nil {
			line += " " + *r.Time
		}
		entry := r.Result == "line" && r.Kind != "WITHDRAW"
		if entry == (r.Head != nil) && trainLine.MatchString(line) {
			return line, ""
		}
		return "", fmt.Sprintf("version 23 reads it as %s %q, which no public line form carries", r.Result, line)
	}
	return "", fmt.Sprintf("train-classify.py gave the result %q", r.Result)
}

// reduceTrainComments writes, in the comments' order, the public line that stands for each train
// comment as version 23 reads it. A train comment no public line can stand for refuses the whole
// file, named with its link: a comment that begins READY, STACKED or WITHDRAW and names no pull
// request (v23 counts those on its report's line 10 over every comment of the issue), one whose
// pull request or time no public form can write, and one v23 cannot read. So the reduced reading
// prints every number the full read prints.
func reduceTrainComments(ctx context.Context, raw []byte, issue string) ([]byte, error) {
	results, err := classifyTrainComments(ctx, raw)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	var refused []string
	for _, r := range results {
		line, reason := r.publicLine()
		if reason != "" {
			refused = append(refused, fmt.Sprintf("dispatch://%s/comment/%s (%s)", issue, r.ID, reason))
		} else if line != "" {
			out.WriteString(line + "\n")
		}
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("no reduced file: %d train comments have no public line for what version 23 reads in them: %s", len(refused), strings.Join(refused, "; "))
	}
	content := []byte(out.String())
	if len(content) == 0 {
		return nil, fmt.Errorf("the comments hold no train line")
	}
	if err := scanTrainLines(content); err != nil {
		return nil, err
	}
	return content, nil
}

// writeNew writes a file that must not exist yet.
func writeNew(name string, data []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func trainLinesCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("train-lines", flag.ContinueOnError)
	issue := flags.String("issue", "", "the train's issue key, which names each refused comment's link")
	comments := flags.String("comments", "", "the train issue's comments, as `dispatch api --path /api/v1/issues/<issue>/comments` answers")
	output := flags.String("output", "", "new public file of reduced train lines")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *issue == "" || *comments == "" || *output == "" {
		return 2, fmt.Errorf("train-lines needs --issue, --comments and --output")
	}
	raw, err := os.ReadFile(*comments)
	if err != nil {
		return 1, err
	}
	content, err := reduceTrainComments(ctx, raw, *issue)
	if err != nil {
		return 1, err
	}
	if err := writeNew(*output, content); err != nil {
		return 1, err
	}
	fmt.Printf("%d train lines written\n", strings.Count(string(content), "\n"))
	return 0, nil
}

// concurrentChange is one line of the consumer's list: `#<pull request> <issue key>`.
var concurrentChange = regexp.MustCompile(`^#([1-9][0-9]*) ([A-Z][A-Z0-9]*-[1-9][0-9]*)$`)

// readingReport is the full private report of a public reading summary: the copy's printed lines
// with its markers and ACME keys mapped back, then the consumer's concurrent CI changes, each
// checked to have merged into main inside the window.
func readingReport(summary readingSummary, concurrent []byte, back map[string]string) ([]string, error) {
	pin, ok := readingPins[summary.Profile]
	if !ok || pin != summary.Reader {
		return nil, fmt.Errorf("the summary's reader is not one this provider pins")
	}
	var lines []string
	if label := qualificationLabel(summary); label != "" {
		lines = append(lines, label, "")
	}
	for _, l := range summary.Report {
		lines = append(lines, mapKeysBack(l, back))
	}
	if summary.State != "complete" {
		lines = append(lines, "", fmt.Sprintf("The reading is %s (exit %d):", summary.State, summary.ExitCode), "")
		for _, l := range summary.Stderr {
			lines = append(lines, "    "+mapKeysBack(l, back))
		}
		if len(strings.TrimSpace(string(concurrent))) > 0 {
			return nil, fmt.Errorf("the reading is %s, so it has no window to check concurrent CI changes against", summary.State)
		}
		return lines, nil
	}
	merged := make(map[int64]string, len(summary.Merges))
	for _, m := range summary.Merges {
		merged[m.Number] = m.MergedAt
	}
	lines = append(lines, "", "## Concurrent CI changes", "",
		fmt.Sprintf("The consumer names these; each merged into `main` in [%s, %s), as the window's merges read:", summary.WindowStart, summary.WindowEnd), "")
	named := 0
	for i, l := range strings.Split(string(concurrent), "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		m := concurrentChange.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("concurrent CI changes line %d is not `#<pull request> <issue key>`", i+1)
		}
		n, _ := strconv.ParseInt(m[1], 10, 64)
		at, ok := merged[n]
		if !ok {
			return nil, fmt.Errorf("concurrent CI change #%d did not merge into main in the window", n)
		}
		lines = append(lines, fmt.Sprintf("- #%d dispatch://%s, merged %s", n, m[2], at))
		named++
	}
	if named == 0 {
		lines = append(lines, "- none named")
	}
	return lines, nil
}

// qualificationLabel names a summary that diagnose or record wrote in the issue pod, from the
// summary's own fields, so its report is not read as a proof's: only those modes set the frozen
// clock, and only diagnose the recording it replayed. A proof summary sets neither.
func qualificationLabel(s readingSummary) string {
	switch {
	case s.Recording != nil:
		label := fmt.Sprintf("Pod qualification: a replay of the recorded gh session sha256 %s (%d bytes) under the frozen clock %s", s.Recording.SHA256, s.Recording.Bytes, s.Clock)
		if s.Differential != "" {
			label += ", differential against the Dispatch version: " + s.Differential
		} else {
			label += ", with no differential against the Dispatch version"
		}
		return label + ". It is no Actions proof and no consumer reading."
	case s.Clock != "":
		return fmt.Sprintf("Pod qualification: a live recording of the Dispatch version under the frozen clock %s. It is no Actions proof and no consumer reading.", s.Clock)
	}
	return ""
}

// commentBlockUnits is the most UTF-16 units Dispatch takes in one block of a comment's body (a
// paragraph, a list, a table, a heading). It refuses a comment with a longer block, as it refused a
// seven-day reading's whole report: "CAP_EXCEEDED: body block 34 (text) is 184711 characters over
// the 32000-character block limit (216711/32000)".
const commentBlockUnits = 32000

// commentBlocks is the most blocks Dispatch takes in one comment's body. It refuses more: "body
// is 2 blocks over the 32768-block limit (32770/32768)".
const commentBlocks = 32768

// commentRows is how many rows of a table, and how many items of a list (at any depth), the
// comment carries; the attached report holds them all. Dispatch reads a body that weighs more than
// 65,536 elements as no markdown and cuts it at its blank lines into "(text)" blocks, as in that
// refusal: it weighed the report at 91,393 elements, 76,870 of them in its table of 1,670 rows.
// Cut to 100 rows, that report's comment is 77,411 units, weighs 12,390 elements by Dispatch's own
// count, and its longest block is 15,877 units.
const commentRows = 100

// What makes a line a heading, and --post-issue an issue key.
var (
	heading      = regexp.MustCompile(`^#{1,6} `)
	postIssueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[1-9][0-9]*$`)
)

// commonMark reads a body's blocks as Dispatch's own parser (internal/dispatch/pmdoc) reads those a
// reading's report holds: goldmark v1.8.6, the version Dispatch builds with, with its CommonMark
// block parsers and GFM tables. Dispatch's typed directives, footnotes and front matter are not
// read here; a reading's report writes none of them.
var commonMark = goldmark.New(goldmark.WithExtensions(extension.Table))

// markdownBlock is one top-level block of a body, body[from:to], and the node goldmark read it as:
// nil for a block cut at blank lines.
type markdownBlock struct {
	from, to int
	node     ast.Node
}

// blockStarts cuts body as Dispatch's itemblocks.Split cuts a body it parses: each top-level block
// from the start of the line where goldmark opened it (a paragraph where its first line's text
// starts) to the next block's line, less the blanks and line ends that close it. It reports false
// where a start is unknown or out of order or a block holds no text, where Split cuts at blank
// lines instead.
func blockStarts(body string) ([]markdownBlock, bool) {
	var blocks []markdownBlock
	for n := commonMark.Parser().Parse(text.NewReader([]byte(body))).FirstChild(); n != nil; n = n.NextSibling() {
		start := n.Pos()
		if _, paragraph := n.(*ast.Paragraph); paragraph || start < 0 {
			if n.Lines().Len() == 0 {
				return nil, false
			}
			start = n.Lines().At(0).Start
		}
		start = strings.LastIndexAny(body[:start], "\r\n") + 1
		if k := len(blocks); k > 0 && start <= blocks[k-1].from {
			return nil, false
		}
		blocks = append(blocks, markdownBlock{from: start, node: n})
	}
	for i := range blocks {
		end := len(body)
		if i+1 < len(blocks) {
			end = blocks[i+1].from
		}
		blocks[i].to = blocks[i].from + len(strings.TrimRight(body[blocks[i].from:end], " \t\r\n"))
		if blocks[i].to == blocks[i].from {
			return nil, false
		}
	}
	return blocks, true
}

// blankLineBlocks cuts body as itemblocks.Split cuts a body Dispatch cannot parse, one past its
// element bound among them: at each line of only spaces and tabs.
func blankLineBlocks(body string) []markdownBlock {
	var blocks []markdownBlock
	from, to := -1, 0
	for start := 0; start < len(body); {
		end := strings.IndexAny(body[start:], "\r\n")
		if end < 0 {
			end = len(body)
		} else {
			end += start
		}
		if strings.Trim(body[start:end], " \t") == "" {
			if from >= 0 {
				blocks = append(blocks, markdownBlock{from: from, to: to})
			}
			from = -1
		} else {
			if from < 0 {
				from = start
			}
			to = end
		}
		start = end + 1
		if end+1 < len(body) && body[end] == '\r' && body[end+1] == '\n' {
			start++
		}
	}
	if from >= 0 {
		blocks = append(blocks, markdownBlock{from: from, to: to})
	}
	return blocks
}

// cutBlock is report[from:end], a block goldmark read as node, as the comment carries it: whole,
// or, for a table or a list of more than commentRows rows or items, cut at the line of its first
// row or item past them, then a line that says how many it shows of how many the report holds and
// links the report at ref. Either keeps the report's lines as they are, less the blank ones that
// end the block.
func cutBlock(report string, from, end int, node ast.Node, ref string) []string {
	var starts []int
	what := ""
	switch node.(type) {
	case *extast.Table:
		what = "table shows the first %d of its %d rows"
		for row := node.FirstChild(); row != nil; row = row.NextSibling() {
			if _, ok := row.(*extast.TableRow); ok {
				starts = append(starts, row.Pos())
			}
		}
	case *ast.List:
		what = "list shows the first %d of its %d items"
		_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			if _, ok := n.(*ast.ListItem); ok && entering {
				starts = append(starts, n.Pos())
			}
			return ast.WalkContinue, nil
		})
	}
	if len(starts) <= commentRows || starts[commentRows] < 0 {
		return []string{untilLastLine(report[from:end])}
	}
	cut := strings.LastIndexAny(report[:starts[commentRows]], "\r\n") + 1
	shown := 0
	for _, s := range starts {
		if s >= 0 && s < cut {
			shown++
		}
	}
	return []string{untilLastLine(report[from:cut]),
		fmt.Sprintf("This "+what+"; the report holds them all: %s.", shown, len(starts), ref)}
}

// untilLastLine is s less the blank lines that end it, its last line that is not blank kept whole.
func untilLastLine(s string) string {
	t := strings.TrimRight(s, " \t\r\n")
	if end := strings.IndexAny(s[len(t):], "\r\n"); end >= 0 {
		return s[:len(t)+end]
	}
	return s
}

// utf16Units is s's length as Dispatch counts it, in UTF-16 code units.
func utf16Units(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// checkComment refuses body where Dispatch would refuse it for its blocks: more than commentBlocks
// of them, or one past commentBlockUnits. Dispatch cuts a body it parses at its block starts, and
// one it cannot parse, as one past its element bound, at its blank lines, so body is held to both.
func checkComment(body string) error {
	starts, parsed := blockStarts(body)
	cuts := []struct {
		name   string
		blocks []markdownBlock
	}{{"block starts", starts}, {"blank lines", blankLineBlocks(body)}}
	if !parsed {
		cuts = cuts[1:]
	}
	for _, cut := range cuts {
		if n := len(cut.blocks); n > commentBlocks {
			return fmt.Errorf("the comment cut at its %s is %d blocks, past Dispatch's %d-block bound; nothing is posted", cut.name, n, commentBlocks)
		}
		under := "the report's start"
		for i, b := range cut.blocks {
			block := body[b.from:b.to]
			for _, l := range strings.Split(block, "\n") {
				if heading.MatchString(l) {
					under = fmt.Sprintf("%q", l)
				}
			}
			if units := utf16Units(block); units > commentBlockUnits {
				first, _, _ := strings.Cut(block, "\n")
				opening := []rune(first)
				if len(opening) > 60 {
					opening = append(opening[:60], '…')
				}
				return fmt.Errorf("the comment's block %d, cut at its %s, under %s, opening %q, is %d UTF-16 units, past Dispatch's %d-unit block bound; nothing is posted", i+1, cut.name, under, string(opening), units, commentBlockUnits)
			}
		}
	}
	return nil
}

// readingComment is the comment that stands for a reading's report on the consumer's issue: a line
// that links the whole report at ref, then the report's blocks, each table and list longer than
// commentRows cut by cutBlock. It refuses a comment checkComment refuses, so nothing Dispatch would
// refuse for its blocks is ever posted.
func readingComment(report []string, ref string) (string, error) {
	whole := strings.Join(report, "\n")
	blocks, parsed := blockStarts(whole)
	if !parsed {
		blocks = blankLineBlocks(whole)
	}
	parts := []string{"The whole report, as `ci-test-results reading-report` wrote it: " + ref + ". Each table and list cut below says how many rows the report holds."}
	for i, b := range blocks {
		from, end := b.from, len(whole)
		if i == 0 {
			from = 0
		}
		if i+1 < len(blocks) {
			end = blocks[i+1].from
		}
		parts = append(parts, cutBlock(whole, from, end, b.node, ref)...)
	}
	body := strings.Join(parts, "\n\n") + "\n"
	if err := checkComment(body); err != nil {
		return "", err
	}
	return body, nil
}

// readingArtifactName names the report's artifact after the reading's Actions run, read from the
// invocation.json that inventoried the summary's exact bytes, so an artifact never carries another
// reading's run. A pod qualification ran in no Actions run: its artifact is named after the
// summary's digest instead.
func readingArtifactName(invocationRaw, summaryRaw []byte) (string, error) {
	var inv struct {
		RunID string         `json:"run_id"`
		Files []fileIdentity `json:"files"`
	}
	if err := json.Unmarshal(invocationRaw, &inv); err != nil {
		return "", fmt.Errorf("invocation: %w", err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(summaryRaw))
	if !slices.Contains(inv.Files, fileIdentity{Kind: "reading-summary", Member: "reading.json", SHA256: digest, Bytes: int64(len(summaryRaw))}) {
		return "", fmt.Errorf("the invocation inventories no reading.json of the summary's sha256 %s and %d bytes", digest, len(summaryRaw))
	}
	if inv.RunID == "" {
		return "ci-reading-pod-" + digest[:12] + ".txt", nil
	}
	run, err := strconv.ParseUint(inv.RunID, 10, 64)
	if err != nil || run == 0 {
		return "", fmt.Errorf("the invocation's run_id %q is no Actions run", inv.RunID)
	}
	return fmt.Sprintf("ci-reading-%d.txt", run), nil
}

// heldReport is the slug of the issue's artifact named name and the sha256 of its latest version,
// as `dispatch api` lists the issue's artifacts; found is false where the issue holds none so named.
func heldReport(ctx context.Context, issue, name string) (slug, digest string, found bool, err error) {
	list := exec.CommandContext(ctx, "dispatch", "api", "--path", "/api/v1/issues/"+issue+"/artifacts")
	list.Stderr = os.Stderr
	out, err := list.Output()
	if err != nil {
		return "", "", false, fmt.Errorf("dispatch api --path /api/v1/issues/%s/artifacts: %w; nothing is posted", issue, err)
	}
	var artifacts []struct {
		Name     string `json:"name"`
		Slug     string `json:"slug"`
		Versions []struct {
			Number int    `json:"number"`
			SHA256 string `json:"sha256"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(out, &artifacts); err != nil {
		return "", "", false, fmt.Errorf("the artifacts of %s: %w; nothing is posted", issue, err)
	}
	for _, a := range artifacts {
		if a.Name != name {
			continue
		}
		latest := 0
		for _, v := range a.Versions {
			if v.Number > latest {
				latest, digest = v.Number, v.SHA256
			}
		}
		return a.Slug, digest, true, nil
	}
	return "", "", false, nil
}

// writeReport writes report to output, which must not exist yet or must hold report already, as
// the one a run that stopped after writing it left.
func writeReport(output string, report []byte) error {
	err := writeNew(output, report)
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	if held, readErr := os.ReadFile(output); readErr == nil && bytes.Equal(held, report) {
		return nil
	}
	return err
}

// postReading attaches the report to the issue as the file name and posts the comment that links
// it, once that comment passes checkComment. A file the issue already holds under name with the
// report's text is the one an earlier run attached, and is linked as it stands, so a run that
// stopped after its upload can run again; one that holds other text refuses the post. Dispatch
// names a new upload in its answer, whose slug differs from the expected one only where that one
// is taken; the comment is then built and checked again with the reference the answer names.
func postReading(ctx context.Context, issue, name, output string, lines []string, report []byte) error {
	// Dispatch spells an artifact's slug as its name with each run of characters other than a
	// lower-case letter or a digit written as one dash, so of this name only the "." changes.
	ref := "dispatch://" + issue + "/artifact/" + strings.ReplaceAll(name, ".", "-")
	body, err := readingComment(lines, ref)
	if err != nil {
		return err
	}
	relink := func(named string) (err error) {
		if named != ref {
			ref = named
			body, err = readingComment(lines, named)
		}
		return err
	}
	slug, held, found, err := heldReport(ctx, issue, name)
	if err != nil {
		return err
	}
	if found {
		if digest := fmt.Sprintf("%x", sha256.Sum256(report)); held != digest {
			return fmt.Errorf("%s already holds %s with sha256 %s, not the report's %s; nothing is posted", issue, name, held, digest)
		}
		if err := relink("dispatch://" + issue + "/artifact/" + slug); err != nil {
			return err
		}
		fmt.Printf("%s already holds %s with the report's text: %s\n", issue, name, ref)
	}
	if err := writeReport(output, report); err != nil {
		return err
	}
	if !found {
		var answer bytes.Buffer
		upload := exec.CommandContext(ctx, "dispatch", "artifact", "--issue", issue, "--name", name, "--path", output)
		upload.Stdout, upload.Stderr = io.MultiWriter(os.Stdout, &answer), os.Stderr
		if err := upload.Run(); err != nil {
			return fmt.Errorf("dispatch artifact --issue %s --name %s: %w; no comment is posted", issue, name, err)
		}
		named := regexp.MustCompile(`dispatch://` + regexp.QuoteMeta(issue) + `/artifact/[a-z0-9]+(-[a-z0-9]+)*`).FindString(answer.String())
		if named == "" {
			return fmt.Errorf("dispatch artifact's answer names no dispatch://%s/artifact/ reference for %s; no comment is posted", issue, name)
		}
		if err := relink(named); err != nil {
			return err
		}
	}
	comment := exec.CommandContext(ctx, "dispatch", "comment", "--issue", issue, "--body-file", "-")
	comment.Stdin = strings.NewReader(body)
	comment.Stdout, comment.Stderr = os.Stdout, os.Stderr
	if err := comment.Run(); err != nil {
		return fmt.Errorf("dispatch comment --issue %s: %w; the report is attached as %s", issue, err, ref)
	}
	return nil
}

func readingReportCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("reading-report", flag.ContinueOnError)
	summaryPath := flags.String("summary", "", "the public reading.json of the reading")
	keysPath := flags.String("keys", "", "the keys.json a recording of the reader wrote: each citation marker and ACME key, and what it stands for")
	concurrentPath := flags.String("concurrent", "", "the consumer's concurrent CI changes, one `#<pull request> <issue key>` a line")
	output := flags.String("output", "", "new file for the full private report; with --post-issue, one that holds that report already is taken as it is")
	post := flags.String("post-issue", "", "the consumer's issue key: attach the report there as a .txt file, then post a comment that links it")
	invocationPath := flags.String("invocation", "", "with --post-issue, the invocation.json of the run that wrote the summary, whose run names the attached file")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *summaryPath == "" || *keysPath == "" || *concurrentPath == "" || *output == "" {
		return 2, fmt.Errorf("reading-report needs --summary, --keys, --concurrent and --output")
	}
	if (*post == "") != (*invocationPath == "") {
		return 2, fmt.Errorf("reading-report takes --post-issue and --invocation together")
	}
	if *post != "" && !postIssueKey.MatchString(*post) {
		return 2, fmt.Errorf("--post-issue %q is no issue key", *post)
	}
	raw, err := os.ReadFile(*summaryPath)
	if err != nil {
		return 1, err
	}
	var summary readingSummary
	if err := decodeStrict(raw, &summary); err != nil {
		return 1, fmt.Errorf("summary: %w", err)
	}
	back, err := readKeys(*keysPath)
	if err != nil {
		return 1, err
	}
	concurrent, err := os.ReadFile(*concurrentPath)
	if err != nil {
		return 1, err
	}
	lines, err := readingReport(summary, concurrent, back)
	if err != nil {
		return 1, err
	}
	report := []byte(strings.Join(lines, "\n") + "\n")
	if *post == "" {
		if err := writeNew(*output, report); err != nil {
			return 1, err
		}
		return 0, nil
	}
	invocationRaw, err := os.ReadFile(*invocationPath)
	if err != nil {
		return 1, err
	}
	name, err := readingArtifactName(invocationRaw, raw)
	if err != nil {
		return 1, err
	}
	if err := postReading(ctx, *post, name, *output, lines, report); err != nil {
		return 1, err
	}
	return 0, nil
}
