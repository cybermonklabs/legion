package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// MODULE.bazel and the files that it includes are in every key, and a version there stands for each file of a
// Bazel module, of a Go module and of the Go toolchain. That holds only while no statement makes a file of the
// checkout a part of one of them. So testkeys knows the statements that a person read, by their arguments, and
// refuses any other with its line.

// module is what MODULE.bazel and the files that it includes say.
type module struct {
	files      []string
	statements []moduleStatement
	// fixed are the repositories whose files a version fixes: a Bazel module, and what an extension of one makes.
	fixed map[string]bool
}

type moduleStatement struct {
	statement
	in string
}

// arguments are the statements that change what a version stands for, each with the arguments that it can
// have. A tag has the name of its extension, as go_sdk.nogo.
var arguments = map[string][]string{
	"module":                   {"name"},
	"bazel_dep":                {"name", "version"},
	"single_version_override":  {"module_name", "patch_strip", "patches", "version"},
	"go_sdk.from_file":         {"go_work"},
	"go_sdk.nogo":              {"includes", "nogo"},
	"go_deps.from_file":        {"go_work"},
	"go_deps.gazelle_override": {"directives", "path"},
	"go_deps.module_override":  {"patch_strip", "patches", "path"},
	"oci.pull":                 {"digest", "image", "name", "platforms"},
}

// taken are the arguments that name a file of the checkout, with the ones that they can name. Every key holds the
// patches. go.work gives the versions of the Go toolchain and of the Go modules, which the go command says as
// well. The analyzers of nogo can fail a build, and no part of them is in what it makes.
var taken = map[string]*regexp.Regexp{
	"patches": regexp.MustCompile(`^"//(?:bazel/)?patches:[^"\\]+"$`),
	"go_work": regexp.MustCompile(`^"//:go\.work"$`),
	"nogo":    regexp.MustCompile(`^"//bazel/go:nogo"$`),
}

var (
	dependency = regexp.MustCompile(`^bazel_dep \( name = "([\w.-]+)" ,`)
	maker      = regexp.MustCompile(`^(\w+) = use_(repo_rule|extension) \( "([^"\\]*)" , "(\w+)"(?: ,)? \)$`)
	useRepo    = regexp.MustCompile(`^use_repo \( (\w+)(?: , (?:\w+ = )?"[^"\\]*")*(?: ,)? \)$`)
)

// unfollowed tells the author of the file which line brings in what no key would show.
func unfollowed(file string, line int, why string) error {
	return fmt.Errorf("testkeys cannot follow line %d of %s: %s", line, file, why)
}

func readModule(root string) (*module, error) {
	m := &module{fixed: map[string]bool{"bazel_tools": true}} // whose version is .bazelversion
	for queue := []string{"MODULE.bazel"}; len(queue) > 0; queue = queue[1:] {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(queue[0])))
		if errors.Is(err, os.ErrNotExist) && len(m.files) == 0 {
			return m, nil
		}
		if err != nil {
			return nil, err
		}
		statements, err := statementsOf(queue[0], string(raw))
		if err != nil {
			return nil, err
		}
		m.files = append(m.files, queue[0])
		for _, s := range statements {
			m.statements = append(m.statements, moduleStatement{s, queue[0]})
			if d := dependency.FindStringSubmatch(strings.Join(s.parts, " ")); d != nil {
				m.fixed[d[1]] = true
			}
			switch {
			case s.file == "" || slices.Contains(m.files, s.file):
			case !strings.HasPrefix(s.file, "bazel/"):
				return nil, unfollowed(queue[0], s.line, "it includes a file outside bazel/")
			default:
				queue = append(queue, s.file)
			}
		}
	}
	makers := map[string]string{} // by the file and the variable: the extension of a module, or "" for what only makes repositories
	for _, s := range m.statements {
		if why := m.unknown(s, makers); why != "" {
			return nil, unfollowed(s.in, s.line, why)
		}
	}
	return m, nil
}

// unknown says what of a statement testkeys has not read. A rule or an extension of this repository only makes
// repositories. What a test gets of one is in its keys by its content, and no load can take a file of one.
func (m *module) unknown(s moduleStatement, makers map[string]string) string {
	text := strings.Join(s.parts, " ")
	if by := maker.FindStringSubmatch(text); by != nil {
		variable, label, name := s.in+" "+by[1], by[3], by[4]
		switch {
		case strings.HasPrefix(label, "//"), by[2] == "repo_rule" && m.fixes(label) && !strings.HasSuffix(label, "/repo:local.bzl"):
			makers[variable] = ""
		case by[2] == "extension" && m.fixes(label):
			makers[variable] = name
		default:
			return "testkeys does not know what " + label + " brings in"
		}
		return ""
	}
	open := slices.Index(s.parts, "(")
	if open < 1 || slices.Contains(s.parts[open+1:], "(") || s.parts[len(s.parts)-1] != ")" {
		return "it is not one call of the form name(...), name.tag(...) or name = use_extension(...)"
	}
	head, inside := strings.Join(s.parts[:open], ""), s.parts[open+1:len(s.parts)-1]
	variable, tag, _ := strings.Cut(head, ".")
	extension, made := makers[s.in+" "+variable]
	switch {
	case made && extension == "", head == "include":
		return ""
	case made:
		head = extension + "." + tag
	case head == "use_repo" && useRepo.MatchString(text):
		// go_deps makes the Go modules, which go.mod and go.sum fix and not MODULE.bazel, and a key holds those
		// only where the test gets a module. So nothing may load a file of one.
		if from := makers[s.in+" "+inside[0]]; from != "" && from != "go_deps" {
			for i, p := range inside {
				if here := strings.Trim(p, `"`); here != p {
					if inside[i-1] == "=" {
						here = inside[i-2]
					}
					m.fixed[here] = true
				}
			}
		}
		return ""
	case head == "register_toolchains":
		for _, p := range inside {
			if p != "," && !m.fixes(strings.Trim(p, `"`)) {
				return "it registers " + p + ", and no version in MODULE.bazel fixes that"
			}
		}
		return ""
	}
	known, read := arguments[head]
	if !read {
		return "testkeys does not know " + head
	}
	argument := ""
	for i, p := range inside {
		if partAt(inside, i+1) == "=" {
			argument = p
		}
		if !slices.Contains(known, argument) {
			return fmt.Sprintf("testkeys does not know the argument %q of %s", argument, head)
		}
		if file := taken[argument]; file != nil && strings.ContainsAny(p, `"'`) && !file.MatchString(p) {
			return fmt.Sprintf("%s of %s names %s, and no key holds that", argument, head, p)
		}
	}
	return ""
}

// fixes says that a version fixes the repository of a label, @name//x:y.
func (m *module) fixes(label string) bool {
	name, _, _ := strings.Cut(strings.TrimPrefix(label, "@"), "//")
	return strings.HasPrefix(label, "@") && m.fixed[name]
}

// deciding gives the text and the place of each statement that holds one of these words, of the one that gives
// the rule or the extension that it uses, and of each tag of that extension.
func (m *module) deciding(words []string) (text string, places []string) {
	holds := func(s moduleStatement) bool {
		return slices.ContainsFunc(words, func(w string) bool { return slices.Contains(s.parts, w) })
	}
	used := map[string]bool{}
	for _, s := range m.statements {
		if holds(s) {
			used[s.in+" "+s.parts[0]] = true
			if s.parts[0] == "use_repo" {
				used[s.in+" "+s.parts[2]] = true
			}
		}
	}
	for _, s := range m.statements {
		if holds(s) || used[s.in+" "+s.parts[0]] && s.parts[1] != "(" {
			text += s.text + "\n"
			places = append(places, fmt.Sprintf("%s:%d", s.in, s.line))
		}
	}
	return text, places
}
