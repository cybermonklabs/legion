package proof

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

// Outcomes answers each case of a walk with the proved rule, in the order it was given them. A
// case is the line the walk renders from the request the shipped decision receives; the identity
// this gives each one is its place, so an answer that comes back under another identity, or an
// answer that does not come back at all, fails rather than standing in for the case it was not.
func (o *Oracle) Outcomes(ctx context.Context, lines []string) ([]enum.Outcome, error) {
	cases := make([]string, len(lines))
	for i, line := range lines {
		cases[i] = fmt.Sprintf("x%d\t%s", i, line)
	}
	answers, err := o.Answer(ctx, cases)
	if err != nil {
		return nil, err
	}
	if len(answers) != len(lines) {
		return nil, fmt.Errorf("the proved rule answered %d cases of %d", len(answers), len(lines))
	}
	outcomes := make([]enum.Outcome, len(answers))
	for i, answer := range answers {
		if want := fmt.Sprintf("x%d", i); answer.ID != want {
			return nil, fmt.Errorf("answer %d is for the case %q, not %q", i, answer.ID, want)
		}
		outcomes[i] = enum.Outcome{Reuse: answer.Reuse, Result: answer.Result}
	}
	return outcomes, nil
}
