package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// kind is a kind of rule of which a person has read what it takes. cquery shows what a BUILD file gives
// a rule, and leaves out what the rule takes by itself (--noimplicit_deps), so that is written here.
type kind struct {
	// defined are the statements that define the rule and the aspects in it, for a rule of this repository. A
	// version in MODULE.bazel stands for the rules of a module.
	defined []definition
	// takes are the files that the rule takes by itself, but for those of bazel/go, of a Bazel module and of
	// the Go toolchain, which every key holds or has a version for.
	takes []string
	// modules says that the rule takes a tree of the workspace's Go modules by itself.
	modules bool
}

// definition is the statement name = rule(...) or name = aspect(...) of a file, by a digest of the text that
// was read. Another text can take another file, so it leaves no key until someone has read it, corrected
// takes and moved the digest. Bazel lets a rule take a file by itself only through such a statement.
type definition struct{ file, name, digest string }

// kinds are the kinds that testkeys knows. A rule of another kind leaves no key.
var kinds = map[string]kind{
	"alias": {}, "config_setting": {}, "filegroup": {}, "string_flag": {}, "int_flag": {}, "sh_binary": {},
	"go_binary": {}, "go_library": {}, "go_test_binary": {}, "itest_service": {}, "itest_service_group": {},

	"go_srcs": {defined: []definition{
		{"bazel/go/srcs.bzl", "go_srcs", "0c920bc95bca892e"},
		{"bazel/go/inner_archive.bzl", "inner_archive", "2012675e0d9f0b9d"},
	}},
	"go_module_command": {defined: []definition{{"bazel/go/module_command.bzl", "go_module_command", "7f60a40b30657b93"}}},
	"go_sdk_tool":       {defined: []definition{{"bazel/tools/defs.bzl", "go_sdk_tool", "635efd722ac3aad1"}}},
	"go_sdk_command":    {defined: []definition{{"bazel/go/sdk_command.bzl", "go_sdk_command", "aa763bfeb60de30a"}}},
	// Its tree of modules is @go_module_proxy, which MODULE.bazel makes from the modules of go.work and from
	// those of a nats-server release. The go command takes only what the modules of go.work name, each checked
	// by their go.sum, so the go.mod and go.sum of that release are not in the key.
	"go_coverage_test_binary": {
		defined: []definition{{"bazel/go/coverage_binary.bzl", "go_coverage_test_binary", "cd00af99b2351172"}},
		takes:   []string{"bazel/tools/go-module-pinned.sh"},
		modules: true,
	},
	"go_module_proxy": {
		defined: []definition{{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa7"}},
		takes:   []string{"bazel/tools/go-module-pinned.sh"},
	},
	// Its tar is @tar, which the second file fetches by the digests in the first.
	"extract_go_module_proxy": {
		defined: []definition{{"bazel/go/module_proxy.bzl", "extract_go_module_proxy", "8dfc1243557ead64"}},
		takes:   []string{"bazel/deb/tar.lock.json", "bazel/deb/repositories.bzl"},
	},
	"_clickhouse_state": {defined: []definition{{"bazel/clickhouse/state.bzl", "_clickhouse_state", "d9b77e55c7712091"}}},
}

// inputs gives the files that a rule of the kind takes by itself, with the file that defines it and all that
// this loads, or the reason why the kind is not the one that was read.
func (k kind) inputs(root, name string) (files []string, why string) {
	var defining []string
	for _, d := range k.defined {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(d.file)))
		if err != nil {
			return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the file that defines it cannot be read: %v", name, err)
		}
		statement, why := statementOf(string(raw), d.name)
		if why == "" {
			why = k.outside(d.file, string(raw), statement)
		}
		if digest := shortDigest(statement); why == "" && digest != d.digest {
			why = fmt.Sprintf("is not the one that was read for testkeys: its digest is %s, and that one's %s", digest, d.digest)
		}
		if why != "" {
			return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the definition of %s in %s %s. Read which files it takes by itself, and correct kinds.go", name, d.name, d.file, why)
		}
		defining = append(defining, d.file)
	}
	for _, f := range k.takes {
		if files = append(files, f); strings.HasSuffix(f, ".bzl") {
			defining = append(defining, f)
		}
	}
	err := eachLoaded(defining, func(string) bool { return true }, func(f string) (string, error) {
		files = append(files, f)
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		return readableLoads(string(raw)), err
	})
	if err != nil {
		return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and a file that its definition loads cannot be read: %v", name, err)
	}
	return files, ""
}

func shortDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// ownName are the ways to name this repository in a label, legion by the name of its module.
var ownName = strings.NewReplacer(`"@@//`, `"//`, `"@//`, `"//`, `"@legion//`, `"//`)

var singleQuoted = regexp.MustCompile(`(` + loadBegins + `)'([^'"\n]*)'`)

// readableLoads writes each load of the text as loadPattern reads it: in double quotes, and a file of this
// repository without the repository's name.
func readableLoads(text string) string {
	return ownName.Replace(singleQuoted.ReplaceAllString(text, `$1"$2"`))
}

// starlark finds the parts of a Starlark statement: a string, a comment, a name or number, or a sign.
var starlark = regexp.MustCompile(`(?s)[rb]{0,2}""".*?"""|[rb]{0,2}'''.*?'''|[rb]{0,2}"(?:[^"\\\n]|\\.)*"|[rb]{0,2}'(?:[^'\\\n]|\\.)*'|#[^\n]*|\w+|\S`)

// statementOf gives the one statement name = rule(...), name = aspect(...) or name = subrule(...) of the
// text, up to the bracket that closes it.
func statementOf(text, name string) (statement, why string) {
	assigned := regexp.MustCompile(`(?m)^[ \t]*` + regexp.QuoteMeta(name) + `[ \t]*=[^=]`)
	if n := len(assigned.FindAllString(text, -1)); n != 1 {
		return "", fmt.Sprintf("is given %d times, and not once", n)
	}
	at := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` = (?:rule|aspect|subrule)\(`).FindStringIndex(text)
	if at == nil {
		return "", "is no call of rule, aspect or subrule"
	}
	depth := 0
	for _, m := range starlark.FindAllStringIndex(text[at[0]:], -1) {
		switch text[at[0]+m[0] : at[0]+m[1]] {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth--; depth > 0 {
				continue
			}
			end := at[0] + m[1]
			if rest, _, _ := strings.Cut(text[end:], "\n"); strings.TrimSpace(rest) != "" {
				return "", fmt.Sprintf("goes on after its closing bracket with %q", strings.TrimSpace(rest))
			}
			return text[at[0]:end], ""
		}
	}
	return "", "has no end"
}

// builtin are the names that a definition can use and that are Bazel's own.
var builtin = []string{"rule", "aspect", "subrule", "attr", "Label", "True", "False", "None"}

// outside says that a statement of the file takes a part of itself from a name that is given elsewhere, as
// with attrs = COMMON, whose value can change while the statement stays. The name of an argument is none, nor
// is that of the function that implements the rule, whose file is in the key. A name of Bazel's own is none
// where the file gives it no other meaning, nor is that of an aspect or a subrule that comes from its place
// in defined.
func (k kind) outside(file, text, statement string) string {
	given := givenBy(file, text)
	parts := starlarkOf(statement)
	for i := 2; i < len(parts); i++ { // after name =
		part := parts[i]
		first := part[0]
		named := first == '_' || first >= 'A' && first <= 'Z' || first >= 'a' && first <= 'z'
		from, isGiven := given[part]
		switch {
		case !named || strings.ContainsAny(part, `"'`):
		case partAt(parts, i-1) == ".":
		case partAt(parts, i+1) == "=" && partAt(parts, i+2) != "=" && (partAt(parts, i-1) == "(" || partAt(parts, i-1) == ","):
		case partAt(parts, i-1) == "=" && partAt(parts, i-2) == "implementation":
		case !isGiven && slices.Contains(builtin, part):
		case slices.ContainsFunc(k.defined, func(d definition) bool { return d.name == part && from == d.file+" "+d.name }):
		default:
			return fmt.Sprintf("takes a part of itself from %s, which is given outside that statement", part)
		}
	}
	return ""
}

// assignment finds each line that gives a name of the file itself: a function, or name = and a, b =.
var assignment = regexp.MustCompile(`(?m)^(?:def[ \t]+\w+|[\w(\[][\w \t,()\[\]]*=[^=])`)

var word = regexp.MustCompile(`\w+`)

// givenBy gives the names that the file gives at its top level, each with the file and the name there that it
// comes from.
func givenBy(file, text string) map[string]string {
	given := map[string]string{}
	for _, line := range assignment.FindAllString(text, -1) {
		for _, name := range word.FindAllString(line, -1) {
			given[name] = file + " " + name
		}
	}
	parts := starlarkOf(readableLoads(text))
	for i := 0; i < len(parts); i++ {
		if parts[i] != "load" || partAt(parts, i+1) != "(" || partAt(parts, i-1) == "." {
			continue
		}
		from := strings.Trim(partAt(parts, i+2), `"`)
		if strings.HasPrefix(from, "//") || strings.HasPrefix(from, ":") {
			from = fileOf(from, file)
		}
		for i += 3; i < len(parts) && parts[i] != ")"; i++ {
			if there := strings.Trim(parts[i], `"'`); there != parts[i] {
				here := there
				if parts[i-1] == "=" {
					here = parts[i-2]
				}
				given[here] = from + " " + there
			}
		}
	}
	return given
}

// starlarkOf gives the parts of the text without its comments.
func starlarkOf(text string) []string {
	return slices.DeleteFunc(starlark.FindAllString(text, -1), func(p string) bool { return strings.HasPrefix(p, "#") })
}

// partAt gives a part, or "" where there is none.
func partAt(parts []string, i int) string {
	if i < 0 || i >= len(parts) {
		return ""
	}
	return parts[i]
}
