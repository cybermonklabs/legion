package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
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
	// takes are the files that the rule takes by itself and that no label of the definition names, but for those
	// of bazel/go, of a Bazel module and of the Go toolchain, which every key holds or has a version for. A file
	// that a label of the definition names is in the keys by that label (exported).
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
	// Its tree of modules is @go_module_proxy, a go_module_proxy that go_module_proxy_repository makes from the
	// modules of go.work and from those of a nats-server release, so that definition is read with it. The go command takes
	// only what the modules of go.work name, each checked by their go.sum, so the go.mod and go.sum of that
	// release are not in the key. Its two programs are of bazel/go. A seed that a BUILD file gives it is made by
	// a go_module_seed, which is no kind of this list, so a test that gets such a binary has no key. Its
	// overlay_tool is a tool, which cquery does not show, so a binary that names one has no key either.
	"go_coverage_test_binary": {
		defined: []definition{
			{"bazel/go/coverage_binary.bzl", "go_coverage_test_binary", "8d81a17d470e058c"},
			{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa7"},
		},
		modules: true,
	},
	"go_module_proxy": {defined: []definition{{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa7"}}},
	// It runs the tar of @tar's files, which deb_package makes, as MODULE.bazel says, from the file that it takes.
	"extract_go_module_proxy": {
		defined: []definition{{"bazel/go/module_proxy.bzl", "extract_go_module_proxy", "5a963d0025521f41"}},
		takes:   []string{"bazel/deb/tar.lock.json"},
	},
	"_clickhouse_state": {defined: []definition{{"bazel/clickhouse/state.bzl", "_clickhouse_state", "d9b77e55c7712091"}}},
	// It runs a test with a deadline: its program is a link to its _deadline, bazel/sh/deadline.sh. cquery shows
	// no _deadline, so a test that it runs is read with it.
	"timed_service_test": {defined: []definition{{"bazel/sh/defs.bzl", "timed_service_test", "56c3b5cb08a223b2"}}},
}

// elsewhere are the labels of other repositories that the definitions name. MODULE.bazel decides what each is, so
// it is read with them: the statements that deciding gives for these words, by a digest. Every key holds
// MODULE.bazel, but not each file that another statement could name. Where a repository rule of this repository
// makes the repository, its file is read too, whole, with all that it loads: a repository rule can read any file,
// by an attribute or from its function.
var elsewhere = map[string]struct {
	words   []string
	digest  string
	fetcher definition
}{
	// deb_package of bazel/deb/repositories.bzl fetches it by bazel/deb/tar.lock.json.
	"@tar//:files": {[]string{`"tar"`}, "1c711b4f9c4ce282", definition{"bazel/deb/repositories.bzl", "", "506527af312f0809"}},
	// go_module_proxy_repository of bazel/go/module_proxy.bzl makes it, of the modules of go.work and those of a
	// nats-server release (above).
	"@go_module_proxy//:proxy": {[]string{`"go_module_proxy"`}, "b413c31dbf04567a", definition{"bazel/go/module_proxy.bzl", "", "5c52aaa3dd900e12"}},
	// The Go toolchain has the version of go.work, and the C one that of hermetic_cc_toolchain.
	"@rules_go//go:toolchain": {[]string{`"go_sdk"`, "register_toolchains"}, "93bd20cd8fde275e", definition{}},
}

// programs are the programs of this repository that definitions name, which Bazel builds from their packages
// alone (TestTheProgramsOfTheKindsAreBuiltFromTheirPackagesAlone). Every key holds those, with all of bazel/go.
var programs = []string{"//bazel/go/internal/actionrunner", "//bazel/go/internal/seedcache"}

// inputs gives the files that a rule of the kind takes by itself, with the file that defines it and all that
// this loads, or the reason why the kind is not the one that was read.
func (k kind) inputs(root string, m *module, name string) (files []string, why string) {
	var defining []string
	for _, d := range k.defined {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(d.file)))
		if err != nil {
			return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the file that defines it cannot be read: %v", name, err)
		}
		given, err := givenBy(d.file, string(raw))
		if err != nil {
			return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and %v", name, err)
		}
		statement := given[d.name].text
		why, digest := k.outside(given, statement), shortDigest(statement)
		if statement == "" {
			why = fmt.Sprintf("is in no statement %s = ... of the file", d.name)
		} else if why == "" && digest != d.digest {
			why = fmt.Sprintf("is not the one that was read for testkeys: its digest is %s, and that one's %s", digest, d.digest)
		}
		if why != "" {
			return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the definition of %s in %s %s. Read which files it takes by itself, and correct kinds.go", name, d.name, d.file, why)
		}
		for _, part := range starlarkOf(statement) {
			// A string's content, in any of its forms. An escape can spell @, so a string with one counts as well.
			quoted := strings.TrimLeft(part, "rbRB")
			label := strings.Trim(quoted, `"'`)
			switch {
			case quoted == "" || quoted[0] != '"' && quoted[0] != '\'':
				continue
			case strings.HasPrefix(label, "//") || strings.HasPrefix(label, ":"):
				file, why := exported(root, d.file, label)
				if why != "" {
					return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the definition of %s in %s names %s. %s, so the label can stand for another file. Read what it is, and correct kinds.go", name, d.name, d.file, part, why)
				}
				if file != "" {
					files = append(files, file)
				}
				continue
			case !strings.HasPrefix(label, "@") && !strings.Contains(label, `\`):
				continue
			}
			other := elsewhere[label]
			text, places := m.deciding(other.words)
			if digest := shortDigest(text); digest != other.digest {
				return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the definition of %s in %s names %s. What decides that, %s, is not what was read for testkeys: its digest is %s, and that one's %s. Read which files it brings in, and correct kinds.go",
					name, d.name, d.file, part, cmp.Or(strings.Join(places, " and "), "nothing in MODULE.bazel"), digest, other.digest)
			}
			// Its text is the one that was read, so no key needs to hold it.
			if f := other.fetcher; f.file != "" {
				fetched, err := whole(root, m, f.file)
				if err != nil {
					return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the definition of %s in %s names %s. The repository rule that makes it, in %s, or a file that this loads, cannot be read: %v", name, d.name, d.file, part, f.file, err)
				}
				if digest := shortDigest(fetched); digest != f.digest {
					return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the definition of %s in %s names %s. The repository rule that makes it, in %s with all that this loads, is not the one that was read for testkeys: its digest is %s, and that one's %s. Read which files it reads, and correct kinds.go",
						name, d.name, d.file, part, f.file, digest, f.digest)
				}
			}
		}
		defining = append(defining, d.file)
	}
	for _, f := range k.takes {
		if files = append(files, f); strings.HasSuffix(f, ".bzl") {
			defining = append(defining, f)
		}
	}
	err := eachLoaded(root, m, defining, func(string) bool { return true }, func(f string) (string, error) {
		files = append(files, f)
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		return string(raw), err
	})
	if err != nil {
		return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and a file that its definition loads cannot be read: %v", name, err)
	}
	return files, ""
}

// whole is the text of a file and of each file of the checkout that it loads.
func whole(root string, m *module, file string) (text string, err error) {
	err = eachLoaded(root, m, []string{file}, func(string) bool { return true }, func(f string) (string, error) {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(f)))
		text += string(raw)
		return string(raw), err
	})
	return text, err
}

// prelude is the file that Bazel reads before each BUILD file of this repository, where there is one.
const prelude = "tools/build_rules/prelude_bazel"

// exported gives the file of a label of this repository in a definition of the file from, or why the label could
// stand for another file than the one at its place. A program of programs is no file. A file that the BUILD file
// of its package gives to exports_files by its name, in a list of strings, is the label's: Bazel then lets no
// other target of the package have that name, so no alias, rule or file that a rule makes can take it. A BUILD
// file can give the name exports_files another function, by a load or by =, or put the call in an expression
// that does something else, so a BUILD file that names exports_files in any other way leaves no file. So does
// a prelude, which Bazel puts before every BUILD file, and whose loads the BUILD file does not show.
func exported(root, from, label string) (file, why string) {
	if slices.Contains(programs, label) {
		return "", ""
	}
	if isFile(filepath.Join(root, filepath.FromSlash(prelude))) {
		return "", fmt.Sprintf("Bazel puts %s before every BUILD file, and it can give exports_files another meaning", prelude)
	}
	pkg, name, found := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	if strings.HasPrefix(label, ":") {
		pkg = path.Dir(from)
	} else if !found {
		name = path.Base(pkg)
	}
	build := ""
	for _, b := range []string{"BUILD.bazel", "BUILD"} {
		if isFile(filepath.Join(root, filepath.FromSlash(pkg), b)) {
			build = path.Join(pkg, b)
			break
		}
	}
	file = path.Join(pkg, name)
	if build == "" || !isFile(filepath.Join(root, filepath.FromSlash(file))) {
		return "", fmt.Sprintf("It names no file of a package, nor a program of %q", programs)
	}
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(build)))
	if err != nil {
		return "", err.Error()
	}
	statements, err := statementsOf(build, string(raw))
	if err != nil {
		return "", err.Error()
	}
	for _, s := range statements {
		if _, loaded := s.names["exports_files"]; loaded || slices.Contains(s.parts[1:], "exports_files") ||
			s.parts[0] == "exports_files" && (partAt(s.parts, 1) != "(" || closing(s.parts, 1) != len(s.parts)-1) {
			return "", fmt.Sprintf("line %d of %s gives exports_files another meaning", s.line, build)
		}
	}
	for _, s := range statements {
		// Each call of exports_files is a whole statement here, as the loop above refuses any other.
		if s.parts[0] != "exports_files" || partAt(s.parts, 2) != "[" {
			continue
		}
		end := closing(s.parts, 2)
		list := s.parts[3:end]
		strs := !slices.ContainsFunc(list, func(p string) bool { return p != "," && p[0] != '"' })
		if next := partAt(s.parts, end+1); strs && (next == "," || next == ")") && slices.Contains(list, `"`+name+`"`) {
			return file, ""
		}
	}
	return "", fmt.Sprintf("%s gives %s to no exports_files by its name", build, name)
}

func shortDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// builtin are the names that a definition can use and that are Bazel's own.
var builtin = []string{"rule", "aspect", "subrule", "attr", "Label", "True", "False", "None"}

// pure are the functions that every Bazel file has (bazel.build/rules/lib/globals/all). What one gives is made
// of its arguments, which the statement shows, so none brings in a file.
var pure = []string{
	"abs", "all", "any", "bool", "dict", "dir", "enumerate", "fail", "float", "getattr", "hasattr", "hash", "int", "len",
	"list", "max", "min", "print", "range", "repr", "reversed", "set", "sorted", "str", "tuple", "type", "zip",
}

// plain are the attributes of attr that hold a number, a string or the name of a file that the rule makes
// (bazel.build/rules/lib/toplevel/attr). Bazel makes no dependency of such a value, wherever it comes from.
var plain = []string{"bool", "int", "int_list", "output", "output_list", "string", "string_dict", "string_list", "string_list_dict"}

// outside says that a statement takes a part of itself from a name that is given elsewhere, as with
// attrs = COMMON, whose value can change while the statement stays. A name before = is none, as that of the
// statement and that of an argument, nor is that of the function that implements the rule, whose file is in
// the key, nor any in a plain attribute. A name of Bazel's own is none where the file does not give it, nor is
// that of an aspect or a subrule that comes from its place in defined.
func (k kind) outside(given map[string]givenName, statement string) string {
	parts := starlarkOf(statement)
	for i := 0; i < len(parts); i++ {
		part := parts[i]
		from, isGiven := given[part]
		switch {
		case !identifier.MatchString(part):
		case partAt(parts, i-1) == ".":
		case partAt(parts, i+1) == "=" && partAt(parts, i+2) != "=":
		case partAt(parts, i-1) == "=" && partAt(parts, i-2) == "implementation":
		case !isGiven && part == "attr" && partAt(parts, i+1) == "." && slices.Contains(plain, partAt(parts, i+2)) && partAt(parts, i+3) == "(":
			i = closing(parts, i+3)
		case !isGiven && (slices.Contains(builtin, part) || slices.Contains(pure, part)):
		case slices.ContainsFunc(k.defined, func(d definition) bool { return d.name == part && from.file == d.file && from.name == d.name }):
		default:
			return fmt.Sprintf("takes a part of itself from %s, which is given outside that statement", part)
		}
	}
	return ""
}

// closing gives the place of the bracket that closes the one at i.
func closing(parts []string, i int) int {
	for depth := 0; i < len(parts); i++ {
		switch parts[i] {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return i
}

var identifier = regexp.MustCompile(`^[A-Za-z_]\w*$`)
