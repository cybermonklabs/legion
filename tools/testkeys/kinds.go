package main

import (
	"cmp"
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
	// by their go.sum, so the go.mod and go.sum of that release are not in the key. Its two programs are of
	// bazel/go. A seed that a BUILD file gives it is made by a go_module_seed, which is no kind of this list, so
	// a test that gets such a binary has no key. Its overlay_tool is a tool, which cquery does not show, so a
	// binary that names one has no key either.
	"go_coverage_test_binary": {
		defined: []definition{{"bazel/go/coverage_binary.bzl", "go_coverage_test_binary", "8d81a17d470e058c"}},
		takes:   []string{"bazel/tools/go-module-pinned.sh"},
		modules: true,
	},
	"go_module_proxy": {
		defined: []definition{{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa7"}},
		takes:   []string{"bazel/tools/go-module-pinned.sh"},
	},
	// It runs the tar of @tar's files, which MODULE.bazel makes with the second file, from the first.
	"extract_go_module_proxy": {
		defined: []definition{{"bazel/go/module_proxy.bzl", "extract_go_module_proxy", "5a963d0025521f41"}},
		takes:   []string{"bazel/deb/tar.lock.json", "bazel/deb/repositories.bzl"},
	},
	"_clickhouse_state": {defined: []definition{{"bazel/clickhouse/state.bzl", "_clickhouse_state", "d9b77e55c7712091"}}},
	// It runs a test with a deadline: its program is a link to its _deadline, bazel/sh/deadline.sh, which every
	// key holds with the rest of bazel/sh. cquery shows no _deadline, so a test that it runs is read with it.
	"timed_service_test": {defined: []definition{{"bazel/sh/defs.bzl", "timed_service_test", "56c3b5cb08a223b2"}}},
}

// elsewhere are the labels of other repositories that the definitions name. MODULE.bazel decides what each is, so
// it is read with them: the statements that deciding gives for these words, by a digest. Every key holds
// MODULE.bazel, but not each file that another statement could name.
var elsewhere = map[string]struct {
	words  []string
	digest string
}{
	// deb_package of bazel/deb/repositories.bzl fetches it by bazel/deb/tar.lock.json.
	"@tar//:files": {[]string{`"tar"`}, "1c711b4f9c4ce282"},
	// A go_module_proxy of bazel/go, from go.work's modules and those of a nats-server release (above).
	"@go_module_proxy//:proxy": {[]string{`"go_module_proxy"`}, "8f58157d9e956872"},
	// The Go toolchain has the version of go.work, and the C one that of hermetic_cc_toolchain.
	"@rules_go//go:toolchain": {[]string{`"go_sdk"`, "register_toolchains"}, "93bd20cd8fde275e"},
}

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
			label := strings.Trim(strings.TrimLeft(part, "rb"), `"'`)
			if label == part || !strings.HasPrefix(label, "@") && !strings.Contains(label, `\`) {
				continue
			}
			text, places := m.deciding(elsewhere[label].words)
			if digest := shortDigest(text); digest != elsewhere[label].digest {
				return nil, fmt.Sprintf("the test runs what a rule of the kind %s makes, and the definition of %s in %s names %s. What decides that, %s, is not what was read for testkeys: its digest is %s, and that one's %s. Read which files it brings in, and correct kinds.go",
					name, d.name, d.file, part, cmp.Or(strings.Join(places, " and "), "nothing in MODULE.bazel"), digest, elsewhere[label].digest)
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
