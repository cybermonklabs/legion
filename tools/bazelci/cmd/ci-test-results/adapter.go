package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The private adapter runs in the issue pod, never in Actions. train-lines reduces the train's
// Dispatch comments to the public file a version 23 or 26 reading reads, by version 23's own
// train_lines, which reads each comment as version 26's does; reading-report turns a public
// reading summary into the full report, its markers and ACME keys mapped back, with the
// consumer's concurrent CI changes, and posts it to the consumer's issue when asked.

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

func readingReportCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("reading-report", flag.ContinueOnError)
	summaryPath := flags.String("summary", "", "the public reading.json of the reading")
	keysPath := flags.String("keys", "", "the keys.json a recording of the reader wrote: each citation marker and ACME key, and what it stands for")
	concurrentPath := flags.String("concurrent", "", "the consumer's concurrent CI changes, one `#<pull request> <issue key>` a line")
	output := flags.String("output", "", "new file for the full private report")
	post := flags.String("post-issue", "", "the consumer's issue key: post the report there as a comment")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *summaryPath == "" || *keysPath == "" || *concurrentPath == "" || *output == "" {
		return 2, fmt.Errorf("reading-report needs --summary, --keys, --concurrent and --output")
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
	if err := writeNew(*output, []byte(strings.Join(lines, "\n")+"\n")); err != nil {
		return 1, err
	}
	if *post == "" {
		return 0, nil
	}
	cmd := exec.CommandContext(ctx, "dispatch", "comment", "--issue", *post, "--body-file", *output)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return 1, fmt.Errorf("dispatch comment --issue %s: %w", *post, err)
	}
	return 0, nil
}
