// Package statements holds the rules that refuse a second record for one thing. Each table, each kind of node and link,
// and each command says the one thing that it holds or does, and a new one names the one that it replaces, or the
// nearest one and why that one cannot do it. Only tests use the package.
package statements

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

// Concepts are the twelve things that a table or a kind can hold.
var Concepts = []string{"node", "text", "link", "judgement", "mark", "actor", "event", "delivery", "observation", "view", "duty", "setting"}

var (
	issueKey      = regexp.MustCompile("^" + keyshape.IssueKeyShape + "$")
	temporaryPart = regexp.MustCompile(`^(.*), then (\S+) deletes it$`)
)

// Statement says what one name holds or does. The line of each type of node of the schema, and no other line, has a
// Kind: that of the type's nodes.
type Statement struct {
	Name, Concept, Says string
	From, Into          []string
	Temporary           bool
	Until, DeletedBy    string
	Replaces            string
	Nearest, Why        string
	Kind                string
}

// Words are what a refusal says about one sort of names. Thing is one of the names: a table, a kind or a command. Says
// ends "does not say": what a table holds, or which job a command does. Same is what two names with one sentence do:
// they hold the same thing, or do the same job. Missing follows a name that has no statement, and says where to write
// one. Until, Replaces and Nearest show how an author writes each part.
type Words struct {
	Thing, Says, Same, Missing string
	Until, Replaces, Nearest   string
}

// Set is every statement of one sort of names, and the names that need one. Exist are the names that there are: each has
// a statement, and no other name has one. Sources are further names that a view can be made from, which have no
// statement. Implied are names that there are with no statement of their own, because other statements name them: a
// statement can name one, but not replace it, since it has no end. Standing are the names that stood before the rule.
// Concepts are what a statement can give as its concept, and a set without them has no concepts.
type Set struct {
	Words                                       Words
	Stated                                      []Statement
	Standing, Exist, Sources, Implied, Concepts []string
}

// Refusals are the faults of a set of statements, each naming the thing and what it needs.
func (set Set) Refusals() []string {
	var problems []string
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	words := set.Words

	statements := map[string]Statement{}
	for _, statement := range set.Stated {
		name := statement.Name
		if _, twice := statements[name]; twice {
			refuse("%s has two statements: keep one", name)
			continue
		}
		if !slices.Contains(set.Exist, name) {
			refuse("%s has a statement, and it is no %s: take the statement out", name, words.Thing)
			continue
		}
		statements[name] = statement
	}
	for _, name := range slices.Sorted(slices.Values(set.Exist)) {
		if _, stated := statements[name]; !stated {
			problems = append(problems, set.missingRefusal(name))
		}
	}

	bySentence := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(statements)) {
		statement := statements[name]
		problems = append(problems, set.partRefusals(statement)...)
		problems = append(problems, set.nameRefusals(statement)...)
		old, stands := statements[statement.Replaces]
		if (stands || slices.Contains(set.Implied, statement.Replaces)) && !old.Temporary && statement.Replaces != name {
			refuse("%s replaces %s, which has no end: give %[2]s the part %s", name, statement.Replaces, words.Until)
		}
		if !slices.Contains(set.Standing, name) && statement.Replaces == "" && statement.Nearest == "" {
			refuse("%s is a new %s: name the nearest one that exists and why that one cannot do it, %s, or the one that it replaces, %s%s",
				name, words.Thing, words.Nearest, words.Replaces, set.namedLike(name))
		}
		if statement.Says == "" {
			continue
		}
		sentence := strings.ToLower(strings.TrimRight(strings.Join(strings.Fields(statement.Says), " "), ".!?"))
		for _, other := range bySentence[sentence] {
			if statement.Replaces != other && statements[other].Replaces != name {
				refuse("%s and %s %s, %q: keep one of them, or say in the one that takes the place of the other %s", other, name, words.Same, statement.Says, words.Replaces)
			}
		}
		bySentence[sentence] = append(bySentence[sentence], name)
	}
	return problems
}

func (set Set) missingRefusal(name string) string {
	return name + " " + set.Words.Missing + set.namedLike(name)
}

func (set Set) partRefusals(statement Statement) []string {
	var problems []string
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	name, words := statement.Name, set.Words
	if statement.Says == "" {
		refuse("%s does not say %s", name, words.Says)
	}
	if len(set.Concepts) != 0 && !slices.Contains(set.Concepts, statement.Concept) {
		refuse("%s has the concept %q: write one of %v", name, statement.Concept, set.Concepts)
	}
	if statement.Temporary && (strings.TrimSpace(statement.Until) == "" || !issueKey.MatchString(statement.DeletedBy)) {
		refuse("%s is temporary: say what ends it and which issue deletes it, %s", name, words.Until)
	}
	if statement.Nearest == "" && statement.Why != "" {
		refuse("%s names no nearest %s: %s", name, words.Thing, words.Nearest)
	}
	if statement.Nearest != "" && strings.TrimSpace(statement.Why) == "" {
		refuse("%s does not say why %s cannot do it: %s", name, statement.Nearest, words.Nearest)
	}
	if isView := statement.Concept == "view"; isView && len(statement.From) == 0 {
		refuse("%s is a view and names no %s that it is made from: add \"from <%[2]s>\"", name, words.Thing)
	} else if !isView && len(statement.From) != 0 {
		refuse("%s is no view, and only a view is made from others: take \"from\" out, or make its concept view", name)
	}
	if len(statement.Into) != 0 && !statement.Temporary {
		refuse("%s names what takes its rows, and no end: add %s", name, words.Until)
	}
	return problems
}

func (set Set) nameRefusals(statement Statement) []string {
	var problems []string
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	name, words := statement.Name, set.Words
	exists := func(named string) bool {
		return slices.Contains(set.Exist, named) || slices.Contains(set.Implied, named)
	}
	for _, named := range slices.Concat(statement.From, statement.Into, []string{statement.Replaces, statement.Nearest}) {
		if named == name {
			refuse("%s names itself: name another %s", name, words.Thing)
		}
	}
	for _, named := range statement.From {
		if !exists(named) && !slices.Contains(set.Sources, named) {
			refuse("%s names %s as a %s that it is made from, and there is no such %[3]s", name, named, words.Thing)
		}
	}
	for _, named := range statement.Into {
		if !exists(named) {
			refuse("%s names %s as a %s that takes its rows, and there is no such %[3]s", name, named, words.Thing)
		}
	}
	if named := statement.Nearest; named != "" && !exists(named) {
		refuse("%s names %s as the nearest %s, and there is no such %[3]s: name one that exists", name, named, words.Thing)
	}
	if named := statement.Replaces; named != "" && !exists(named) {
		refuse("%s names %s as the %s that it replaces, and there is no such %[3]s: write %s in place of %s", name, named, words.Thing, words.Nearest, words.Replaces)
	}
	return problems
}

func (set Set) namedLike(name string) string {
	wordsOf := func(name string) []string {
		return strings.FieldsFunc(name[strings.LastIndexByte(name, '/')+1:], func(letter rune) bool { return letter == '_' || letter == ' ' })
	}
	has := func(name, word string) bool {
		return slices.ContainsFunc(wordsOf(name), func(other string) bool { return sameWord(word, other) })
	}
	words := wordsOf(name)
	slices.Sort(words)
	words = slices.DeleteFunc(slices.Compact(words), func(word string) bool {
		return !slices.ContainsFunc(set.Exist, func(other string) bool { return !has(other, word) })
	})
	most := 1
	var nearest []string
	for _, other := range slices.Sorted(slices.Values(set.Exist)) {
		if other == name {
			continue
		}
		shared := 0
		for _, word := range words {
			if has(other, word) {
				shared++
			}
		}
		if shared > most {
			most, nearest = shared, nil
		}
		if shared == most {
			nearest = append(nearest, other)
		}
	}
	if len(nearest) == 0 {
		return ""
	}
	return fmt.Sprintf(". The %ss that share the most words of its name: %s", set.Words.Thing, strings.Join(nearest[:min(10, len(nearest))], ", "))
}

func sameWord(one, other string) bool {
	if len(one) > len(other) {
		one, other = other, one
	}
	stem, endsInY := strings.CutSuffix(one, "y")
	return other == one || other == one+"s" || other == one+"es" || endsInY && other == stem+"ies"
}

// Read reads the statements of a file, one on each line that is no comment, and the faults of its form.
func Read(path, text string) ([]Statement, []string) {
	return read(path, text, false)
}

func read(path, text string, kinds bool) ([]Statement, []string) {
	var stated []Statement
	var problems, names []string
	for _, line := range Lines(text) {
		statement, found := readLine(path, line, kinds)
		stated, problems, names = append(stated, statement), append(problems, found...), append(names, statement.Name)
	}
	if !slices.IsSorted(names) {
		problems = append(problems, path+" is out of order: keep the lines sorted by name")
	}
	return stated, problems
}

// Lines are the lines of a file that are neither empty nor a comment.
func Lines(text string) []string {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines
}

func readLine(path, line string, kinds bool) (Statement, []string) {
	var problems []string
	refuse := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	fields := strings.Split(line, "|")
	for i := range fields {
		fields[i] = strings.TrimSpace(fields[i])
	}
	var statement Statement
	statement.Name = fields[0]
	if space := strings.LastIndexByte(fields[0], ' '); space >= 0 {
		statement.Name, statement.Concept = fields[0][:space], fields[0][space+1:]
	}
	if len(fields) > 1 {
		statement.Says = fields[1]
	}
	parts := "from, until, into, replaces or nearest"
	if kinds {
		parts = "from, until, into, replaces, nearest or kind"
	}
	seen := map[string]bool{}
	for _, field := range fields[min(2, len(fields)):] {
		part, text, _ := strings.Cut(field, " ")
		if seen[part] {
			refuse("%s gives %s the part %s twice", path, statement.Name, part)
			continue
		}
		seen[part] = true
		if kinds && part == "kind" {
			statement.Kind = text
			continue
		}
		switch part {
		case "from":
			statement.From = strings.Split(text, ", ")
		case "into":
			statement.Into = strings.Split(text, ", ")
		case "until":
			statement.Temporary = true
			if end := temporaryPart.FindStringSubmatch(text); end != nil {
				statement.Until, statement.DeletedBy = end[1], end[2]
			}
		case "replaces":
			statement.Replaces = text
			if text == "" {
				refuse("%s names nothing that it replaces: write the name after \"replaces\", or take the part out", statement.Name)
			}
		case "nearest":
			statement.Nearest, statement.Why, _ = strings.Cut(text, ":")
			if statement.Nearest == "" && statement.Why == "" {
				refuse("%s names no nearest one: write its name and the reason after \"nearest\", or take the part out", statement.Name)
			}
		default:
			refuse("%s has for %s the part %q: a part begins with %s", path, statement.Name, field, parts)
		}
	}
	return statement, problems
}

// StandingRefusal refuses a change of the file with the names that stood before the rule, whose SHA-256 is sum.
func StandingRefusal(path, sum string, standing []byte, words Words) string {
	if fmt.Sprintf("%x", sha256.Sum256(standing)) == sum {
		return ""
	}
	return fmt.Sprintf("%s has changed, and it never does: take the change back. A new %s says %s or %s", path, words.Thing, words.Nearest, words.Replaces)
}
