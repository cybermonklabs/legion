package dispatchcli

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var migrationOperand = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
var migrationWord = regexp.MustCompile(`[A-Za-z0-9_]+`)
var printableOperand = regexp.MustCompile(`^[A-Za-z0-9_./@:%+=,-]+$`)

type migrationToken struct {
	literal  []string
	pattern  *regexp.Regexp
	operands []string
}

func parseMigrationToken(word string) migrationToken {
	word = strings.TrimSuffix(word, "...")
	var token migrationToken
	var pattern strings.Builder
	pattern.WriteByte('^')
	end := 0
	for _, match := range migrationWord.FindAllStringIndex(word, -1) {
		name := word[match[0]:match[1]]
		if !migrationOperand.MatchString(name) {
			continue
		}
		pattern.WriteString(regexp.QuoteMeta(word[end:match[0]]))
		pattern.WriteString("(.+?)")
		token.operands = append(token.operands, name)
		end = match[1]
	}
	if len(token.operands) == 0 {
		token.literal = strings.Split(word, "|")
		return token
	}
	pattern.WriteString(regexp.QuoteMeta(word[end:]))
	pattern.WriteByte('$')
	token.pattern = regexp.MustCompile(pattern.String())
	return token
}

func (token migrationToken) match(word string, bindings map[string]string) bool {
	if token.pattern == nil {
		return len(token.literal) == 0 || slices.Contains(token.literal, word)
	}
	values := token.pattern.FindStringSubmatch(word)
	if values == nil {
		return false
	}
	for i, name := range token.operands {
		if earlier, ok := bindings[name]; ok && earlier != values[i+1] {
			return false
		}
		bindings[name] = values[i+1]
	}
	return true
}

type oldForm struct {
	words []migrationToken
	flags map[string]migrationToken
	rank  int
	row   clikit.MigrationRow
}

func parseOldForm(row clikit.MigrationRow) (oldForm, bool) {
	form := oldForm{row: row}
	words := strings.Fields(row.Old)
	if len(words) < 2 || words[0] != "dispatch" || row.Class == clikit.MigrationRetiredName {
		return form, false
	}
	for rest := words[1:]; len(rest) > 0; {
		word := rest[0]
		rest = rest[1:]
		if word == "with" || strings.HasPrefix(word, "[") {
			break
		}
		if strings.HasPrefix(word, "--") {
			name, value, inline := strings.Cut(word[2:], "=")
			if !inline && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
				value, rest = rest[0], rest[1:]
			}
			if form.flags == nil {
				form.flags = make(map[string]migrationToken)
			}
			form.rank++
			var token migrationToken
			if value != "" {
				token = parseMigrationToken(value)
				if token.pattern == nil {
					form.rank++
				}
			}
			form.flags[name] = token
			continue
		}
		token := parseMigrationToken(word)
		if token.pattern == nil {
			form.rank++
		}
		form.words = append(form.words, token)
	}
	return form, len(form.words) > 0
}

func migrationArgs(cmd *cobra.Command, rest []string, wanted map[string]migrationToken) (flags map[string]string, words []string) {
	flags = make(map[string]string)
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		switch {
		case arg == "--":
			return flags, append(words, rest[i+1:]...)
		case strings.HasPrefix(arg, "--"):
			name, value, inline := strings.Cut(arg[2:], "=")
			if !inline && i+1 < len(rest) && rest[i+1] != "--" {
				known := cmd.Flag(name)
				pattern := wanted[name]
				if known != nil && known.NoOptDefVal == "" || pattern.pattern != nil || len(pattern.literal) != 0 {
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
	return flags, words
}

func (form oldForm) match(args []string, cmd *cobra.Command) (map[string]string, bool) {
	flags, words := migrationArgs(cmd, args, form.flags)
	if len(words) < len(form.words) {
		return nil, false
	}
	bindings := make(map[string]string)
	for i, word := range form.words {
		if !word.match(words[i], bindings) {
			return nil, false
		}
	}
	for flag, token := range form.flags {
		value, present := flags[flag]
		if !present || !token.match(value, bindings) {
			return nil, false
		}
	}
	return bindings, true
}

func (form oldForm) namesRemovedLeafFlag(cmd *cobra.Command) bool {
	path := strings.Fields(cmd.CommandPath())[1:]
	if len(form.words) < len(path) {
		return false
	}
	for i, name := range path {
		words := form.words[i].literal
		if len(words) != 1 || words[0] != name {
			return false
		}
	}
	for name := range form.flags {
		if cmd.Flag(name) == nil {
			return true
		}
	}
	return false
}

type migration struct {
	root  *cobra.Command
	forms []oldForm
}

type callArgsKey struct{}

func withCallArgs(ctx context.Context, args []string) context.Context {
	return context.WithValue(ctx, callArgsKey{}, slices.Clone(args))
}

func callArgs(cmd *cobra.Command, words []string) []string {
	if args, ok := cmd.Context().Value(callArgsKey{}).([]string); ok {
		return args
	}
	return append(strings.Fields(cmd.CommandPath())[1:], words...)
}

func installMigration(program *clikit.Program) {
	m := &migration{root: program.Root}
	for _, row := range program.Migration {
		if form, ok := parseOldForm(row); ok {
			m.forms = append(m.forms, form)
		}
	}
	program.Retired = m.retired
	base := program.Root.FlagErrorFunc()
	program.Root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		var unknown *pflag.NotExistError
		if args, ok := cmd.Context().Value(callArgsKey{}).([]string); ok && errors.As(err, &unknown) {
			if refusal := m.refusal(cmd, args); refusal != nil {
				return refusal
			}
		}
		return base(cmd, err)
	})
	var groups func(*cobra.Command)
	groups = func(cmd *cobra.Command) {
		for _, child := range cmd.Commands() {
			if !child.HasSubCommands() {
				continue
			}
			args := child.Args
			child.Args = func(cmd *cobra.Command, words []string) error {
				if refusal := m.refusal(cmd, callArgs(cmd, words)); refusal != nil {
					return refusal
				}
				if args == nil {
					return nil
				}
				return args(cmd, words)
			}
			groups(child)
		}
	}
	groups(program.Root)
}

func (m *migration) retired(first string) *cobra.Command {
	if first == "" || strings.HasPrefix(first, "-") || first == cobra.ShellCompRequestCmd || first == cobra.ShellCompNoDescRequestCmd {
		return nil
	}
	for _, cmd := range m.root.Commands() {
		if cmd.Name() == first || cmd.HasAlias(first) {
			return nil
		}
	}
	if !slices.ContainsFunc(m.forms, func(form oldForm) bool {
		return form.row.Class != clikit.MigrationUnchanged && form.words[0].match(first, map[string]string{})
	}) {
		return nil
	}
	return &cobra.Command{
		Use: first, Short: "A retired form of the old dispatch; the call names its new form", DisableFlagParsing: true,
		Args: func(_ *cobra.Command, words []string) error {
			call := append([]string{first}, words...)
			if refusal := m.refusal(m.root, call); refusal != nil {
				return refusal
			}
			return m.root.Args(m.root, call)
		},
		RunE: func(*cobra.Command, []string) error { return nil },
	}
}

func (m *migration) refusal(cmd *cobra.Command, args []string) error {
	registeredLeaf := cmd != m.root && cmd.Runnable() && !cmd.HasSubCommands()
	var picked *oldForm
	var bindings map[string]string
	for i := range m.forms {
		form := &m.forms[i]
		if registeredLeaf && !form.namesRemovedLeafFlag(cmd) {
			continue
		}
		if values, matches := form.match(args, cmd); matches && (picked == nil || form.rank > picked.rank) {
			picked, bindings = form, values
		}
	}
	if picked == nil || picked.row.Class == clikit.MigrationUnchanged {
		return nil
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
		refusal.Problem.Hint += "\n" + bindReplacement(row.Note, bindings)
	}
	refusal.Problem.Hint = strings.TrimPrefix(refusal.Problem.Hint, "\n")
	return refusal
}

func bindReplacement(form string, bindings map[string]string) string {
	return migrationWord.ReplaceAllStringFunc(form, func(word string) string {
		value, ok := bindings[word]
		if !ok {
			return word
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return strconv.Quote(value)
		}
		if !printableOperand.MatchString(value) {
			return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
		}
		return value
	})
}
