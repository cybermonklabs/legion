package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

type jobsOnlyHeads struct {
	Heads         int    `json:"heads_sent"`
	OnlyJobs      int    `json:"heads_with_only_a_job"`
	InWindow      int    `json:"of_these_in_the_merge_window"`
	OutsideWindow int    `json:"of_these_left_out_of_the_merge_window"`
	Why           string `json:"why"`
}

// countJobsOnlyHeads counts, from what was sent, the heads that got a job and nothing else. The
// record does not know such a head, so the merge window writes no view for it and still ends its
// wait. One in the window would therefore make the ended waits more than the views.
func countJobsOnlyHeads(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("heads", flag.ContinueOnError)
	windowPath := flags.String("window", "", "the merge window's repositories, one on a line")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *windowPath == "" || flags.NArg() == 0 {
		return errors.New("heads needs -window and the files of sent deliveries")
	}
	repositories, err := os.ReadFile(*windowPath)
	if err != nil {
		return err
	}
	result := jobsOnlyHeads{Why: "the record does not know a head by its jobs alone, so the merge window writes no view for it"}
	known := map[[2]string]bool{}
	for _, path := range flags.Args() {
		if err := readJSONL(path, func(b []byte) error {
			var line sentLine
			if err := json.Unmarshal(b, &line); err != nil {
				return err
			}
			if line.HeadSHA != "" && !line.BadSignature {
				head := [2]string{line.Repo, line.HeadSHA}
				known[head] = known[head] || line.Event != "workflow_job"
			}
			return nil
		}); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	window := strings.Fields(string(repositories))
	for head, more := range known {
		result.Heads++
		switch {
		case more:
		case slices.Contains(window, head[0]):
			result.OnlyJobs++
			result.InWindow++
		default:
			result.OnlyJobs++
			result.OutsideWindow++
		}
	}
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, string(body))
	if result.Heads == 0 {
		return errors.New("the sent files name no head")
	}
	if result.InWindow > 0 {
		return fmt.Errorf("%d heads of the merge window got only a job", result.InWindow)
	}
	return nil
}
