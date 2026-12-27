package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// testkeys reads of a Starlark file which files it loads and which names it gives. It reads each in one form
// and refuses the file where it meets another, since a form that it passed over could load a file that is in
// no key, or give another meaning to a name of a definition that a person read.

// starlark finds the parts of a Starlark file: a string, a comment, a name or number, or a sign.
var starlark = regexp.MustCompile(`(?s)[rb]{0,2}"""(?:[^\\]|\\.)*?"""|[rb]{0,2}'''(?:[^\\]|\\.)*?'''|[rb]{0,2}"(?:[^"\\\n]|\\.)*"|[rb]{0,2}'(?:[^'\\\n]|\\.)*'|#[^\n]*|\w+|\S`)

// starlarkOf gives the parts of the text without its comments.
func starlarkOf(text string) []string {
	return slices.DeleteFunc(starlark.FindAllString(text, -1), func(p string) bool { return p[0] == '#' })
}

// partAt gives a part, or "" where there is none.
func partAt(parts []string, i int) string {
	if i < 0 || i >= len(parts) {
		return ""
	}
	return parts[i]
}

// statement is one statement at the top level of a file: its first line, its text, and the parts of that
// without comments. Of a load it has the file of the checkout, or the label of a module's file, and for each
// name that the load gives the name there.
type statement struct {
	line  int
	text  string
	parts []string
	file  string
	names map[string]string
}

// loadWord is the word that takes in another file: include in MODULE.bazel and the files that it includes,
// and load in every other.
func loadWord(file string) string {
	if strings.HasSuffix(file, "MODULE.bazel") {
		return "include"
	}
	return "load"
}

// unreadable tells the author of the file which line to write in another form, and in which.
func unreadable(file string, line int) error {
	forms := `each statement at the top level of the file in one of four forms, load("//x:y.bzl", "name", other = "name"), def name(...), name = value or a string,`
	if loadWord(file) == "include" {
		forms = `each include as include("//x:y.MODULE.bazel")`
	}
	return fmt.Errorf(`testkeys cannot read line %d of %s: write %s from the start of a line, and no ; and no \ outside a string`, line, file, forms)
}

// cut holds what cutStatements gave for each file and text.
var cut sync.Map

type cutFile struct {
	statements []statement
	err        error
}

// statementsOf gives the statements of the top level of a file, cut once for each text: ci reads MODULE.bazel
// and the same .bzl files again for each test, and cutting them is the most of that work. What it gives is the
// same for the same text, and no caller changes it.
func statementsOf(file, text string) ([]statement, error) {
	key := [2]string{file, text}
	if c, ok := cut.Load(key); ok {
		return c.(cutFile).statements, c.(cutFile).err
	}
	statements, err := cutStatements(file, text)
	cut.Store(key, cutFile{statements, err})
	return statements, err
}

// cutStatements cuts a file into the statements of its top level. One begins at each line that has nothing
// before its first part and that no bracket or string of an earlier line holds. Any other line that none
// holds is of a function's body, after spaces. A \ or a ; outside strings would make that untrue, and so
// would a string or a bracket with no end.
func cutStatements(file, text string) ([]statement, error) {
	var out []statement
	line, begin, depth, last := 1, 0, 0, []int{0, 0}
	for _, m := range starlark.FindAllStringIndex(text, -1) {
		part := text[m[0]:m[1]]
		if part[0] == '#' {
			continue
		}
		line += strings.Count(text[last[0]:m[0]], "\n")
		another := depth == 0 && strings.Contains(text[last[1]:m[0]], "\n")
		last = m
		starts := depth == 0 && (m[0] == 0 || text[m[0]-1] == '\n')
		switch {
		case starts:
			out, begin = append(out, statement{line: line}), m[0]
		case len(out) == 0, part == loadWord(file), another && (out[len(out)-1].parts[0] != "def" || text[m[0]-1] != ' '):
			return nil, unreadable(file, line)
		}
		switch part {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth--; depth < 0 {
				return nil, unreadable(file, line)
			}
		case ";", `\`, `"`, `'`:
			return nil, unreadable(file, line)
		}
		s := &out[len(out)-1]
		s.text, s.parts = text[begin:m[1]], append(s.parts, part)
	}
	if depth != 0 {
		return nil, unreadable(file, out[len(out)-1].line)
	}
	for i := range out {
		if s := &out[i]; s.parts[0] == loadWord(file) && !s.load(file) {
			return nil, unreadable(file, s.line)
		}
	}
	return out, nil
}

const gap = `(?:\s|#[^\n]*\n)*`

// loadForm is the one form of a load or an include. Its label names a file of this repository, as //x:y or
// :y, or one of a module, as @module//x:y.
var loadForm = regexp.MustCompile(`^\w+\(` + gap + `"((?://|:|@\w[\w.-]*//)[^"\\\n]*)"(?:` + gap + `,` + gap + `(?:\w+ = )?"\w+")*` + gap + `,?` + gap + `\)$`)

// load reads what a load takes in, and says whether it is in the form that testkeys reads.
func (s *statement) load(file string) bool {
	m := loadForm.FindStringSubmatch(s.text)
	if m == nil || strings.HasPrefix(m[1], "@legion//") { // this repository, by the name of its own module
		return false
	}
	if s.file = m[1]; s.file[0] != '@' {
		s.file = fileOf(s.file, file)
	}
	s.names = map[string]string{}
	for i := 4; i < len(s.parts); i++ { // after load("label",
		if there := strings.Trim(s.parts[i], `"`); there != s.parts[i] {
			here := there
			if s.parts[i-1] == "=" {
				here = s.parts[i-2]
			}
			if _, again := s.names[here]; again {
				return false
			}
			s.names[here] = there
		}
	}
	return true
}

// givenName is where a name of a file comes from: the file and the name there, and the text of the statement
// where that is name = value of the file itself.
type givenName struct{ file, name, text string }

// givenBy gives each name that a file gives at its top level.
func givenBy(file, text string) (map[string]givenName, error) {
	statements, err := statementsOf(file, text)
	if err != nil {
		return nil, err
	}
	given := map[string]givenName{}
	for _, s := range statements {
		gives := map[string]givenName{}
		switch p := s.parts; {
		case p[0] == "load":
			for here, there := range s.names {
				gives[here] = givenName{file: s.file, name: there}
			}
		case p[0] == "def" && partAt(p, 2) == "(":
			gives[p[1]] = givenName{file: file, name: p[1]}
		case partAt(p, 1) == "=" && partAt(p, 2) != "=":
			gives[p[0]] = givenName{file, p[0], s.text}
		case len(p) == 1 && strings.ContainsAny(p[0], `"'`):
		default:
			return nil, unreadable(file, s.line)
		}
		for name, from := range gives {
			if _, again := given[name]; again {
				return nil, fmt.Errorf("testkeys cannot read line %d of %s: it gives %s a second time", s.line, file, name)
			}
			given[name] = from
		}
	}
	return given, nil
}
