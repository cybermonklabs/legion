package issuecmd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func refuseRetiredBlockedBy(cmd *cobra.Command, update bool) error {
	flags := cmd.Flags()
	var problems []string
	if flags.Changed("blocked-by") {
		if update {
			problems = append(problems, "--blocked-by is retired: add a link with dispatch issue update KEY --needs KEY2 and remove one with dispatch issue update KEY --remove-needs KEY2, once for each key; each keeps every other link")
		} else {
			problems = append(problems, "--blocked-by is retired: give --needs KEY2 once for each key the issue waits for")
		}
	}
	if flags.Changed("clear-blocked-by") {
		problems = append(problems, "--clear-blocked-by is retired: remove a link with dispatch issue update KEY --remove-needs KEY2, once for each key")
	}
	if len(problems) > 0 {
		return clikit.Usage(problems...)
	}
	return nil
}

func stdinOnce(cmd *cobra.Command, names ...string) string {
	var readers []string
	for _, name := range names {
		if flag := cmd.Flags().Lookup(name); flag != nil && flag.Changed && flag.Value.String() == "-" {
			readers = append(readers, "--"+name)
		}
	}
	if len(readers) < 2 {
		return ""
	}
	return fmt.Sprintf("%s each read stdin; give at most one input from stdin", strings.Join(readers, " and "))
}

func readText(x dispatchcli.Exec, cmd *cobra.Command, name string) (string, error) {
	inline, _ := cmd.Flags().GetString(name)
	file, _ := cmd.Flags().GetString(name + "-file")
	return x.ReadText(name, inline, file)
}

func optionalString(cmd *cobra.Command, name string) *string {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	value, _ := cmd.Flags().GetString(name)
	return &value
}

func arrayFlag(cmd *cobra.Command, name string) []string {
	flag := cmd.Flags().Lookup(name)
	if flag == nil || !flag.Changed {
		return nil
	}
	if values, ok := flag.Value.(pflag.SliceValue); ok {
		return values.GetSlice()
	}
	return nil
}

func units16(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xffff && utf8.ValidRune(r) {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func keyList(flag string, keys []string, limit int) []string {
	var problems []string
	if len(keys) > limit {
		problems = append(problems, fmt.Sprintf("--%s is given %d times; give it at most %d times", flag, len(keys), limit))
	}
	if hasBlank(keys) {
		problems = append(problems, fmt.Sprintf("--%s needs a value that is not empty", flag))
	}
	return problems
}

func labelList(flag string, labels []string) []string {
	var problems []string
	if len(labels) > contracts.MaxIssueLabels {
		problems = append(problems, fmt.Sprintf("--%s is given %d times; give at most %d labels", flag, len(labels), contracts.MaxIssueLabels))
	}
	for _, label := range labels {
		if label == "" || units16(label) > contracts.IssueLabelMax {
			problems = append(problems, fmt.Sprintf("--%s %q: a label holds 1 to %d UTF-16 units", flag, label, contracts.IssueLabelMax))
		}
	}
	return problems
}

func hasBlank(values []string) bool {
	return slices.Contains(values, "")
}

func nonNilList(values []string) *[]string {
	if values == nil {
		values = []string{}
	}
	return &values
}

func issueOperand(command string, args []string) (string, error) {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return "", clikit.Usage(fmt.Sprintf("dispatch %s takes one operand, KEY: the issue's key or the owner/repo#n it imports", command))
	}
	return args[0], nil
}

func resolveIssue(ctx context.Context, x dispatchcli.Exec, ref string) (string, error) {
	if !strings.Contains(ref, "#") {
		return ref, nil
	}
	var found dispatchwire.Page[issues.IssueAddress]
	if _, err := x.Step(ctx, "resolve-issue", dispatchcli.StepInput{Query: issues.ResolveQuery{Ref: ref}.Values()}, &found); err != nil {
		return "", err
	}
	keys := make([]string, 0, len(found.Items))
	for _, item := range found.Items {
		keys = append(keys, item.Key)
	}
	slices.Sort(keys)
	switch len(keys) {
	case 0:
		return "", clikit.Failure(clikit.Problem{Code: "ISSUE_NOT_FOUND", Detail: "no Dispatch issue is linked to " + ref, Applied: clikit.AppliedNo})
	case 1:
		return keys[0], nil
	}
	return "", clikit.Failure(clikit.Problem{
		Code:    "AMBIGUOUS_ISSUE_REF",
		Detail:  "external issue reference \"" + ref + "\" is linked to multiple Dispatch issues: " + strings.Join(keys, ", "),
		Applied: clikit.AppliedNo,
	})
}
