package dispatchcli

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
)

var migrationOperand = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
var printableOperand = regexp.MustCompile(`^[A-Za-z0-9_./@:%+=,-]+$`)

type oldForm struct {
	path         []string
	selectors    []string
	flags        map[string]string
	needsOperand bool
	row          clikit.MigrationRow
}

func parseOldForm(row clikit.MigrationRow) (oldForm, bool) {
	form := oldForm{row: row}
	words := strings.Fields(row.Old)
	if len(words) < 2 || words[0] != "dispatch" || row.Class == clikit.MigrationRetiredName {
		return form, false
	}
	words = words[1:]
	for len(words) > 0 {
		word := words[0]
		if strings.HasPrefix(word, "-") || strings.HasPrefix(word, "[") || word == "with" || migrationOperand.MatchString(strings.TrimSuffix(strings.TrimSuffix(word, "..."), "@vN")) {
			break
		}
		if strings.Contains(word, "|") {
			form.selectors = strings.Split(word, "|")
			words = words[1:]
			break
		}
		form.path = append(form.path, word)
		words = words[1:]
	}
	for len(words) > 0 {
		word := words[0]
		words = words[1:]
		if strings.HasPrefix(word, "--") {
			name, value, inline := strings.Cut(word[2:], "=")
			if !inline && len(words) > 0 && !strings.HasPrefix(words[0], "-") {
				value, words = words[0], words[1:]
			}
			if form.flags == nil {
				form.flags = make(map[string]string)
			}
			form.flags[name] = value
		} else if migrationOperand.MatchString(strings.TrimSuffix(word, "...")) {
			form.needsOperand = true
		}
	}
	return form, len(form.path) > 0
}

func migrationArgs(cmd *cobra.Command, rest []string, wanted map[string]string) (flags map[string]string, words []string, help bool) {
	flags = make(map[string]string)
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		switch {
		case arg == "--":
			return flags, append(words, rest[i+1:]...), help
		case arg == "-h" || arg == "--help" || arg == "--help=true":
			help = true
		case strings.HasPrefix(arg, "--"):
			name, value, inline := strings.Cut(arg[2:], "=")
			if !inline {
				known := cmd.Flag(name)
				if i+1 < len(rest) && (known != nil && known.NoOptDefVal == "" || wanted[name] != "" && rest[i+1] != "--") {
					i++
					value = rest[i]
				}
			}
			flags[name] = value
		case strings.HasPrefix(arg, "-") && arg != "-":
			for offset := 1; offset < len(arg); offset++ {
				flag := cmd.Flags().ShorthandLookup(arg[offset : offset+1])
				if flag == nil {
					break
				}
				if flag.NoOptDefVal == "" {
					if offset+1 == len(arg) && i+1 < len(rest) {
						i++
					}
					break
				}
			}
		default:
			words = append(words, arg)
		}
	}
	return flags, words, help
}

func (form oldForm) match(args []string, cmd *cobra.Command) (bindings map[string]string, matched bool) {
	if len(args) < len(form.path) || !slices.Equal(form.path, args[:len(form.path)]) {
		return nil, false
	}
	if cmd.Hidden && cmd.DisableFlagParsing {
		return nil, false
	}
	path := strings.Fields(cmd.CommandPath())
	if len(path)-1 > len(form.path) && len(form.flags) == 0 {
		return nil, false
	}
	flags, words, help := migrationArgs(cmd, args[len(form.path):], form.flags)
	if help && cmd != cmd.Root() && len(form.flags) == 0 {
		return nil, false
	}
	if len(form.selectors) != 0 && (len(words) == 0 || !slices.Contains(form.selectors, words[0])) {
		return nil, false
	}
	if form.needsOperand && len(words) == 0 {
		return nil, false
	}
	for flag, operand := range form.flags {
		value, present := flags[flag]
		if !present || operand != "" && !migrationOperand.MatchString(operand) && value != operand {
			return nil, false
		}
		if value != "" && migrationOperand.MatchString(operand) {
			if bindings == nil {
				bindings = make(map[string]string)
			}
			bindings[operand] = value
		}
	}
	return bindings, true
}

func migrationRank(form oldForm) int {
	rank := 4*len(form.path) + 2*len(form.flags)
	if len(form.selectors) != 0 || form.needsOperand {
		rank++
	}
	return rank
}

func migrationBefore(program *clikit.Program) func([]string) (*cobra.Command, error) {
	forms := make([]oldForm, 0, len(program.Migration))
	for _, row := range program.Migration {
		if form, ok := parseOldForm(row); ok {
			forms = append(forms, form)
		}
	}
	return func(args []string) (*cobra.Command, error) {
		cmd, _, _ := program.Root.Find(args)
		if cmd == nil {
			cmd = program.Root
		}
		var picked *oldForm
		var bindings map[string]string
		for i := range forms {
			form := &forms[i]
			if values, matches := form.match(args, cmd); matches && (picked == nil || migrationRank(*form) > migrationRank(*picked)) {
				picked, bindings = form, values
			}
		}
		if picked == nil || picked.row.Class == clikit.MigrationUnchanged {
			return nil, nil
		}
		row := picked.row
		verb := "retired"
		if row.Class == clikit.MigrationSplit {
			verb = "split"
		}
		refusal := clikit.Usage(fmt.Sprintf("The old form %q is %s.", row.Old, verb))
		for _, replacement := range row.New {
			refusal.Problem.Hint += "\n" + bindReplacement(replacement, bindings)
		}
		if row.Note != "" {
			refusal.Problem.Hint += "\n" + row.Note
		}
		refusal.Problem.Hint = strings.TrimPrefix(refusal.Problem.Hint, "\n")
		return cmd, refusal
	}
}

func bindReplacement(form string, bindings map[string]string) string {
	words := strings.Fields(form)
	for i, word := range words {
		if value, ok := bindings[word]; ok {
			if !printableOperand.MatchString(value) {
				value = "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
			}
			words[i] = value
		}
	}
	return strings.Join(words, " ")
}
