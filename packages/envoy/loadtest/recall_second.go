package main

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/loadtest/recallsecond"
)

const (
	recallSecondUsage    = 2
	recallSecondDiffers  = 3
	recallSecondUnusable = 4
)

func runRecallSecond(args []string) error {
	fs := newCommandFlagSet("recall-second", "-evidence FILE -first-output FILE -exit CODE -out FILE",
		`Computes the verdict of one recall check a second time, from the evidence that the check wrote and
the words of its guide, and compares it with the check's own verdict. Run it where the evidence lies:
it writes only -out, which holds no id, project, value or text of the evidence. -out has the verdict
with its reason as a fixed code, one line for each kind, filter and form, and one row for each query;
the queries of a group in which one expects fewer than -small results are joined into one row.
The check's own verdict is the V line of -first-output where -exit is 0. Any other exit has none,
unless a P line gives a finished form as below the floor: that is a miss.
It exits 0 where the two verdicts are the same, whatever they are; 3 where they differ, in a form or
in the whole; and 4 where a line of the evidence cannot be used or a row is missing. With each of
these three codes -out is written. A check is a pass only where its own exit and this one are 0 and
the verdict in -out is pass.`)
	evidence := fs.String("evidence", "", "the check's evidence.jsonl (required)")
	output := fs.String("first-output", "", "the check's standard output (required)")
	exit := fs.Int("exit", -1, "the check's exit code (required)")
	out := fs.String("out", "", "the file to write the second verdict to, as JSON (required)")
	mean := fs.Float64("mean", 0.99, "the lowest mean recall of a form that meets the floor")
	low := fs.Float64("low", 0.94, "the lowest recall of one query that meets the floor")
	small := fs.Int("small", 20, "join the query rows of a group in which a query expects fewer results than this")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() != 0:
		return exitStatusError{recallSecondUsage, errors.New("recall-second takes no positional arguments")}
	case *evidence == "" || *output == "" || *out == "" || *exit < 0:
		return exitStatusError{recallSecondUsage, errors.New("recall-second needs -evidence, -first-output, -exit and -out")}
	case !(*mean > 0 && *mean <= 1 && *low > 0 && *low <= 1) || *small < 0:
		return exitStatusError{recallSecondUsage, errors.New("recall-second needs -mean and -low above 0 and at most 1, and -small of 0 or more")}
	}
	first, err := recallsecond.ReadFirst(*output, *exit)
	if err != nil {
		return err
	}
	report, err := recallsecond.Judge(*evidence, first, *exit, recallsecond.Limits{Mean: *mean, Lowest: *low, Small: *small})
	if report == nil {
		return err
	}
	if writeErr := writeIndentedJSON(*out, report); writeErr != nil {
		return writeErr
	}
	if err != nil {
		return exitStatusError{recallSecondUnusable, err}
	}
	if !report.Same {
		return exitStatusError{recallSecondDiffers, fmt.Errorf("the verdicts differ: the check's is %s, the second is %s", report.First, report.Verdict)}
	}
	return nil
}
