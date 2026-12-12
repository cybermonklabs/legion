package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// The private adapter runs in the issue pod, never in Actions. train-lines reduces the train's
// Dispatch comments to the public file a version 23 reading reads; reading-report turns a public
// reading summary into the full report, its ACME keys mapped back to the deployment's keys, with
// the consumer's concurrent CI changes and the train lines left out of the public file, and posts
// it to the consumer's issue when asked.

// The train's line forms, as ci-reading.py version 23 reads a comment's first line.
var (
	trainEntryLine    = regexp.MustCompile(`^(READY|STACKED)\s+#?(\d+)\s+([0-9a-f]{40})\b`)
	trainWithdrawLine = regexp.MustCompile(`^WITHDRAWN?\b:?\s*(?:(\d+)\b|[^#\n]*?#(\d+))`)
	trainWord         = regexp.MustCompile(`^\s*(READY|STACKED|WITHDRAW)`)
	trainNoHead       = regexp.MustCompile(`^\s*(READY|STACKED)\s+#?(\d+)`)
	commentTime       = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}`)
)

// leftOutLine is a train comment the public file leaves out, recorded privately with its link.
type leftOutLine struct {
	Comment string `json:"comment"`
	Reason  string `json:"reason"`
}

// reduceTrainComments writes each train line of the comments of the train issue in the only
// public forms, in the comments' order, and names each comment that begins as a train line but
// does not reduce. A comment that begins READY, STACKED or WITHDRAW and names no pull request
// refuses the whole file: version 23 counts such comments on its report's line 10 over every
// comment of the issue, and no public line form carries one, so the reduced reading would print a
// different number from the full read.
func reduceTrainComments(raw []byte, issue string) ([]byte, []leftOutLine, error) {
	var comments []struct {
		ID        string `json:"id"`
		Body      string `json:"body"`
		CreatedAt string `json:"created_at"`
	}
	if err := json.Unmarshal(raw, &comments); err != nil {
		return nil, nil, fmt.Errorf("the comments are no JSON list: %w", err)
	}
	var out strings.Builder
	var left []leftOutLine
	var noPR []string
	for _, c := range comments {
		link := "dispatch://" + issue + "/comment/" + c.ID
		first, _, _ := strings.Cut(c.Body, "\n")
		first = strings.TrimSpace(first)
		kind, number, head := "", "", ""
		if m := trainEntryLine.FindStringSubmatch(first); m != nil {
			kind, number, head = m[1], m[2], " "+m[3]
		} else if m := trainWithdrawLine.FindStringSubmatch(first); m != nil {
			kind, number = "WITHDRAW", m[1]+m[2]
		} else if m := trainNoHead.FindStringSubmatch(c.Body); m != nil {
			// A pull request with no full head SHA keeps its line, without a SHA: version 23 counts it
			// as one that names a pull request but no full head.
			kind, number = m[1], m[2]
		} else if trainWord.MatchString(c.Body) {
			noPR = append(noPR, link)
			continue
		} else {
			continue
		}
		n, err := strconv.ParseInt(number, 10, 64)
		switch {
		case err != nil || n < 1:
			left = append(left, leftOutLine{link, "its pull request number is not a positive number"})
		case !commentTime.MatchString(c.CreatedAt):
			left = append(left, leftOutLine{link, "it has no creation time"})
		default:
			fmt.Fprintf(&out, "%s #%d%s %sZ\n", kind, n, head, c.CreatedAt[:19])
		}
	}
	if len(noPR) > 0 {
		return nil, left, fmt.Errorf("no reduced file: %d train comments begin READY, STACKED or WITHDRAW and name no pull request, which version 23 counts on its report's line 10 and no public line carries: %s", len(noPR), strings.Join(noPR, ", "))
	}
	content := []byte(out.String())
	if len(content) == 0 {
		return nil, left, fmt.Errorf("the comments hold no train line")
	}
	if err := scanTrainLines(content); err != nil {
		return nil, left, err
	}
	return content, left, nil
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

func trainLinesCommand(args []string) (int, error) {
	flags := flag.NewFlagSet("train-lines", flag.ContinueOnError)
	issue := flags.String("issue", "", "the train's issue key, which names each left-out comment's link")
	comments := flags.String("comments", "", "the train issue's comments, as `dispatch api --path /api/v1/issues/<issue>/comments` answers")
	output := flags.String("output", "", "new public file of reduced train lines")
	leftOut := flags.String("left-out", "", "new private JSON file naming each comment left out, with its link")
	if err := flags.Parse(args); err != nil {
		return 2, err
	}
	if flags.NArg() != 0 || *issue == "" || *comments == "" || *output == "" || *leftOut == "" {
		return 2, fmt.Errorf("train-lines needs --issue, --comments, --output and --left-out")
	}
	raw, err := os.ReadFile(*comments)
	if err != nil {
		return 1, err
	}
	content, left, err := reduceTrainComments(raw, *issue)
	if err != nil {
		return 1, err
	}
	if left == nil {
		left = []leftOutLine{}
	}
	record, err := json.MarshalIndent(left, "", "  ")
	if err != nil {
		return 1, err
	}
	if err := errors.Join(writeNew(*output, content), writeNew(*leftOut, append(record, '\n'))); err != nil {
		return 1, err
	}
	fmt.Printf("%d train lines written, %d comments left out\n", strings.Count(string(content), "\n"), len(left))
	return 0, nil
}

// concurrentChange is one line of the consumer's list: `#<pull request> <issue key>`.
var concurrentChange = regexp.MustCompile(`^#([1-9][0-9]*) ([A-Z][A-Z0-9]*-[1-9][0-9]*)$`)

// readingReport is the full private report of a public reading summary: the copy's printed lines
// with its ACME keys mapped back, then the consumer's concurrent CI changes, each checked to have
// merged into main inside the window, and the train lines left out of the public file.
func readingReport(summary readingSummary, concurrent []byte, leftOut []leftOutLine, back map[string]string) ([]string, error) {
	pin, ok := readingPins[summary.Profile]
	if !ok || pin != summary.Reader {
		return nil, fmt.Errorf("the summary's reader is not one this provider pins")
	}
	var lines []string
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
	if summary.TrainLines != nil {
		lines = append(lines, "", "## Train lines left out of the public reading", "")
		if len(leftOut) == 0 {
			lines = append(lines, "- none")
		}
		for _, l := range leftOut {
			lines = append(lines, "- "+l.Comment+": "+l.Reason)
		}
	}
	return lines, nil
}

func readingReportCommand(ctx context.Context, args []string) (int, error) {
	flags := flag.NewFlagSet("reading-report", flag.ContinueOnError)
	summaryPath := flags.String("summary", "", "the public reading.json of the reading")
	keysPath := flags.String("keys", "", "the keys.json a recording of the reader wrote: each ACME key and the key it stands for")
	concurrentPath := flags.String("concurrent", "", "the consumer's concurrent CI changes, one `#<pull request> <issue key>` a line")
	leftOutPath := flags.String("left-out", "", "train-lines' private record of the comments left out (version 23 with train lines)")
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
	var left []leftOutLine
	switch {
	case summary.TrainLines != nil && *leftOutPath == "":
		return 2, fmt.Errorf("a reading with train lines needs --left-out")
	case summary.TrainLines == nil && *leftOutPath != "":
		return 2, fmt.Errorf("the reading read no train lines, so --left-out does not apply")
	case *leftOutPath != "":
		b, err := os.ReadFile(*leftOutPath)
		if err != nil {
			return 1, err
		}
		if err := decodeStrict(b, &left); err != nil {
			return 1, fmt.Errorf("left-out: %w", err)
		}
	}
	lines, err := readingReport(summary, concurrent, left, back)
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
