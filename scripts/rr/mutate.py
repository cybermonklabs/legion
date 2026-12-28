#!/usr/bin/env python3
"""mutate.py <checkout> <out dir> [-full] [name-regex]

Takes one condition out of a copy of a source file at a time, gives that copy to `go test` with
-overlay, and names the tests that then fail. It never writes into the checkout. Each row prints
`git diff --numstat` of the copy against the checkout's file, and a row whose edit does not apply or
does not build is UNKNOWN and no pass.
"""
import concurrent.futures, json, os, re, subprocess, sys, tempfile

checkout, out = sys.argv[1], sys.argv[2]
rest = sys.argv[3:]
full = "-full" in rest
rest = [r for r in rest if r != "-full"]
want = re.compile(rest[0]) if rest else re.compile("")
SKIP = "CiKeysAsBazel|CiGivesNoKey|CiKeysTheRace"

K, B, S = "kinds.go", "bazel.go", "starlark.go"
M = "module.go"
R = "runfiles.go"
ROWS = [
    # --- outside()
    ("O2 a name can begin with _", K, "`^[A-Za-z_]\\w*$`", "`^[A-Za-z]\\w*$`"),
    ("O3 a name can begin with a capital", K, "`^[A-Za-z_]\\w*$`", "`^[a-z_]\\w*$`"),
    ("O4 a name can begin with a small letter", K, "`^[A-Za-z_]\\w*$`", "`^[A-Z_]\\w*$`"),
    ("O5 a string with a prefix is no name", K, "`^[A-Za-z_]\\w*$`", "`^[A-Za-z_]`"),
    ("O6 what follows a dot is no name", K, '\t\tcase partAt(parts, i-1) == ".":\n', ""),
    ("O7 the name of an argument is none", K, '\t\tcase partAt(parts, i+1) == "=" && partAt(parts, i+2) != "=":\n', ""),
    ("O8 an argument is followed by =", K, 'case partAt(parts, i+1) == "=" && partAt(parts, i+2)', "case partAt(parts, i+2)"),
    ("O9 a name before == is no argument (guard 1)", K, 'partAt(parts, i+1) == "=" && partAt(parts, i+2) != "=":', 'partAt(parts, i+1) == "=":'),
    ("O10 what implements the rule is none", K, '\t\tcase partAt(parts, i-1) == "=" && partAt(parts, i-2) == "implementation":\n', ""),
    ("O11 implementation is followed by =", K, 'case partAt(parts, i-1) == "=" && partAt(parts, i-2) == "implementation":', 'case partAt(parts, i-2) == "implementation":'),
    ("O12 only implementation names a function", K, 'case partAt(parts, i-1) == "=" && partAt(parts, i-2) == "implementation":', 'case partAt(parts, i-1) == "=":'),
    ("O13 Bazel's own name where the file gives it", K, "case !isGiven && (slices.Contains(builtin, part) || slices.Contains(pure, part)):", "case slices.Contains(builtin, part) || !isGiven && slices.Contains(pure, part):"),
    ("O14 Bazel's own names are none", K, "(slices.Contains(builtin, part) || slices.Contains(pure, part)):", "slices.Contains(pure, part):"),
    ("O15 a name that the file does not give is refused too", K, "case !isGiven && (slices.Contains(builtin, part) || slices.Contains(pure, part)):", "case !isGiven:"),
    ("O16 an aspect by its name", K, "return d.name == part && from.file", "return from.file"),
    ("O17 an aspect by its file", K, " && from.file == d.file", ""),
    ("O18 an aspect by its name there", K, " && from.name == d.name", ""),
    ("O19 any aspect is refused", K, "return d.name == part && from.file", "return false && from.file"),
    ("O20 a builtin: rule", K, '{"rule", "aspect"', '{"aspect"'),
    ("O21 a builtin: aspect", K, '"rule", "aspect", ', '"rule", '),
    ("O22 a builtin: subrule", K, '"subrule", ', ''),
    ("O23 a builtin: attr", K, '"attr", ', ''),
    ("O24 a builtin: Label", K, '"Label", ', ''),
    ("O25 a builtin: True", K, '"True", ', ''),
    ("O26 a builtin: False", K, '"False", ', ''),
    ("O27 a builtin: None", K, ', "None"}', '}'),
    ("P1 a function of Starlark is none", K, "(slices.Contains(builtin, part) || slices.Contains(pure, part)):", "slices.Contains(builtin, part):"),
    ("P2 but where the file gives it", K, "case !isGiven && (slices.Contains(builtin, part) || slices.Contains(pure, part)):", "case !isGiven && slices.Contains(builtin, part) || slices.Contains(pure, part):"),
    ("P3 sorted is one", K, '"sorted", ', ''),
    ("P4 a plain attribute brings in no file", K, 'case !isGiven && part == "attr" && partAt(parts, i+1)', 'case false && part == "attr" && partAt(parts, i+1)'),
    ("P5 but where the file gives attr", K, 'case !isGiven && part == "attr" &&', 'case part == "attr" &&'),
    ("P6 a plain attribute is of attr", K, 'part == "attr" && partAt(parts, i+1) == "." &&', 'partAt(parts, i+1) == "." &&'),
    ("P7 with a dot", K, 'partAt(parts, i+1) == "." && slices.Contains(plain', 'slices.Contains(plain'),
    ("P8 of these types", K, 'slices.Contains(plain, partAt(parts, i+2)) && ', ''),
    ("P9 and called", K, ' && partAt(parts, i+3) == "(":', ':'),
    ("P10 up to its own bracket", K, "if depth--; depth == 0 {", "if depth--; depth < 0 {"),
    ("P11 with the brackets in it", K, 'case "(", "[", "{":\n\t\t\tdepth++', 'case "(":\n\t\t\tdepth = 1'),
    # --- inputs()
    ("I1 the names are looked at", K, "\t\twhy, digest := k.outside(given, statement), shortDigest(statement)", '\t\twhy, digest := "", shortDigest(statement)'),
    ("I2 a missing statement", K, 'if statement == "" {', 'if false {'),
    ("I3 the digest", K, 'why == "" && digest != d.digest', 'false && digest != d.digest'),
    ("I4 a file that cannot be read in the forms", K, "\t\tif err != nil {\n\t\t\treturn nil, fmt.Sprintf(\"the test runs what a rule of the kind %s makes, and %v\", name, err)\n\t\t}\n", ""),
    ("I5 a taken .bzl is followed", K, '\t\t\tdefining = append(defining, f)\n', ""),
    ("I6 the defining file is followed", K, '\t\tdefining = append(defining, d.file)\n', ""),
    # --- eachLoaded, fileOf
    ("F1 a statement in another form stops the walk", B, "\t\tstatements, err := statementsOf(queue[0], body)\n\t\tif err != nil {", "\t\tstatements, err := statementsOf(queue[0], body)\n\t\tif false {"),
    ("F2 a load is followed", B, "\t\t\t\tqueue = append(queue, s.file)\n", ""),
    ("F3 a file of a module is not", B, "\t\t\tcase s.file[0] == '@':\n", ""),
    ("F4 only where follow says so", B, "case follow(s.file):", "default:"),
    ("F5 a relative label is of the file's package (guard 4)", B, "\t\tpkg = path.Dir(from)\n", "\t\t_ = from\n"),
    ("F6 a relative label is one", B, 'if strings.HasPrefix(label, ":") {', "if false {"),
    # --- the parts
    ("S1 three double quotes", S, """[rb]{0,2}\"\"\"(?:[^\\\\]|\\\\.)*?\"\"\"|""", ""),
    ("S2 three single quotes", S, """[rb]{0,2}'''(?:[^\\\\]|\\\\.)*?'''|""", ""),
    ("S3 an escape in three double quotes", S, """\"\"\"(?:[^\\\\]|\\\\.)*?\"\"\"|""", """\"\"\".*?\"\"\"|"""),
    ("S4 an escape in three single quotes", S, """'''(?:[^\\\\]|\\\\.)*?'''|""", """'''.*?'''|"""),
    ("S5 double quotes", S, """[rb]{0,2}\"(?:[^\"\\\\\\n]|\\\\.)*\"|""", ""),
    ("S6 single quotes", S, """[rb]{0,2}'(?:[^'\\\\\\n]|\\\\.)*'|""", ""),
    ("S7 an escaped double quote (guard 5)", S, """\"(?:[^\"\\\\\\n]|\\\\.)*\"|""", """\"(?:[^\"\\n])*\"|"""),
    ("S8 an escaped single quote", S, """'(?:[^'\\\\\\n]|\\\\.)*'|""", """'(?:[^'\\n])*'|"""),
    ("S9 a comment", S, """|#[^\\n]*|\\w+""", """|\\w+"""),
    ("S10 a prefix of double quotes", S, """[rb]{0,2}\"(?:[^\"\\\\\\n]""", """\"(?:[^\"\\\\\\n]"""),
    ("S11 a prefix of single quotes", S, """[rb]{0,2}'(?:[^'\\\\\\n]""", """'(?:[^'\\\\\\n]"""),
    ("S12 a string ends in its line", S, """\"(?:[^\"\\\\\\n]|""", """\"(?:[^\"\\\\]|"""),
    ("S13 a line's end can be in a string after \\", S, "(?s)", ""),
    # --- the cut
    ("C1 comments are no parts", S, "\t\tif part[0] == '#' {\n\t\t\tcontinue\n\t\t}\n", ""),
    ("C2 a bracket holds the next line", S, "starts := depth == 0 && (", "starts := ("),
    ("C3 a statement at the start of the file", S, "(m[0] == 0 || text[m[0]-1] == '\\n')", "(m[0] > 0 && text[m[0]-1] == '\\n')"),
    ("C4 a statement at the start of a line", S, "(m[0] == 0 || text[m[0]-1] == '\\n')", "(m[0] == 0)"),
    ("C5 a file that begins with a space", S, "case len(out) == 0, part", "case part"),
    ("C6 load elsewhere than at the start", S, "case len(out) == 0, part == loadWord(file), another", "case len(out) == 0, another"),
    ("C7 a line that joins nothing", S, ", another && (out[len(out)-1].parts[0] != \"def\" || text[m[0]-1] != ' '):", ", another && false:"),
    ("C8 only a function has a body", S, "(out[len(out)-1].parts[0] != \"def\" || text[m[0]-1] != ' ')", "(text[m[0]-1] != ' ')"),
    ("C9 a body stands after spaces", S, "(out[len(out)-1].parts[0] != \"def\" || text[m[0]-1] != ' ')", "(out[len(out)-1].parts[0] != \"def\")"),
    ("C10 only at the start of a line", S, "another := depth == 0 && strings.Contains(text[last[1]:m[0]], \"\\n\")", "another := depth == 0"),
    ("C11 a bracket holds a line that is set in", S, "another := depth == 0 && strings", "another := strings"),
    ("C12 round brackets open", S, 'case "(", "[", "{":', 'case "[", "{":'),
    ("C13 square brackets open", S, 'case "(", "[", "{":', 'case "(", "{":'),
    ("C14 curly brackets open", S, 'case "(", "[", "{":', 'case "(", "[":'),
    ("C15 a bracket closed too often", S, "if depth--; depth < 0 {", "if depth--; false {"),
    ("C16 a ;", S, 'case ";", `\\`,', 'case `\\`,'),
    ("C17 a \\", S, 'case ";", `\\`,', 'case ";",'),
    ("C18 a double quote alone", S, '`"`, `\'`:', "`'`:"),
    ("C19 a single quote alone", S, ', `\'`:', ":"),
    ("C20 a bracket with no end", S, "if depth != 0 {", "if false {"),
    ("C21 the line of a refusal", S, 'line += strings.Count(text[last[0]:m[0]], "\\n")', "line = 1"),
    # --- a load
    ("L1 a load in another form", S, "== loadWord(file) && !s.load(file) {", "== loadWord(file) && !s.load(file) && false {"),
    ("L2 the bracket right after load", S, "`^\\w+\\(` + gap", "`^\\w+\\s*\\(` + gap"),
    ("L3 space before the label", S, "`^\\w+\\(` + gap + `", "`^\\w+\\(` + `"),
    ("L4 a comment in a load", S, "gap = `(?:\\s|#[^\\n]*\\n)*`", "gap = `(?:\\s)*`"),
    ("L5 a label of the repository", S, "((?://|:|@", "((?::|@"),
    ("L6 a relative label (guard 4)", S, "((?://|:|@", "((?://|@"),
    ("L7 a label of a module", S, "((?://|:|@\\w[\\w.-]*//)", "((?://|:)"),
    ("L8 no label of @// or @@// (guard 3)", S, "|@\\w[\\w.-]*//)", "|@[\\w@.-]*//)"),
    ("L9 no label of @legion//", S, ' || strings.HasPrefix(m[1], "@legion//")', ""),
    ("L10 no escape in a label", S, '[^"\\\\\\n]*)"(?:`', '[^"\\n]*)"(?:`'),
    ("L11 names in plain double quotes", S, '(?:\\w+ = )?"\\w+")*`', '(?:\\w+ = )?\\S+)*`'),
    ("L12 an alias", S, '(?:\\w+ = )?"\\w+")*`', '"\\w+")*`'),
    ("L13 a comma at the end", S, "+ gap + `,?` + gap + `\\)$`", "+ gap + `\\)$`"),
    ("L14 nothing after the bracket", S, "+ gap + `\\)$`)", "+ gap + `\\)`)"),
    ("L15 a file of the checkout by its path", S, "\t\ts.file = fileOf(s.file, file)\n", ""),
    ("L16 the names that a load gives", S, "\t\t\ts.names[here] = there\n", "\t\t\t_ = here\n"),
    ("L17 an alias gives its own name", S, "\t\t\t\there = s.parts[i-2]\n", ""),
    ("L18 include is the word of MODULE.bazel", S, 'strings.HasSuffix(file, "MODULE.bazel")', 'file == "none"'),
    # --- what a file gives
    ("V1 a load gives names", S, "\t\t\t\tgives[here] = givenName{file: s.file, name: there}\n", "\t\t\t\t_, _ = here, there\n"),
    ("V2 a function gives its name", S, "\t\t\tgives[p[1]] = givenName{file: file, name: p[1]}\n", ""),
    ("V3 name = gives its name", S, "\t\t\tgives[p[0]] = givenName{file, p[0], s.text}\n", ""),
    ("V4 another form is refused", S, "\t\tdefault:\n\t\t\treturn nil, unreadable(file, s.line)\n", ""),
    ("V5 a comparison is no name =", S, 'case partAt(p, 1) == "=" && partAt(p, 2) != "=":', 'case partAt(p, 1) == "=":'),
    ("V6 a string stands alone", S, "case len(p) == 1 && strings", "case strings"),
    ("V7 a word alone is no string", S, "case len(p) == 1 && strings.ContainsAny(p[0], `\"'`):", "case len(p) == 1:"),
    ("V8 def is followed by name(", S, 'case p[0] == "def" && partAt(p, 2) == "(":', 'case p[0] == "def":'),
    ("V9 a name given twice", S, "if _, again := given[name]; again {", "if _, again := given[name]; again && false {"),
    # --- eachLoaded's refusals
    ("E1 a load of a repository that no version fixes", B, "case s.file[0] == '@' && !m.fixes(s.file):", "case false:"),
    ("E2 a load of one that a version fixes", B, "case s.file[0] == '@' && !m.fixes(s.file):", "case s.file[0] == '@':"),
    ("E3 a relative load where no package is", B, """case strings.HasPrefix(s.parts[2], `":`) && !isPackage(""", """case false && !isPackage("""),
    ("E4 only of a relative load", B, """case strings.HasPrefix(s.parts[2], `":`) && !isPackage(""", """case !isPackage("""),
    ("E5 a package by BUILD", B, ' || isFile(filepath.Join(dir, "BUILD"))', ''),
    ("E6 a package by BUILD.bazel", B, 'isFile(filepath.Join(dir, "BUILD.bazel")) || ', ''),
    ("E8 a directory is no BUILD file", B, "return err == nil && !info.IsDir()", "return err == nil"),
    ("E7 the files of MODULE.bazel are in every key", B, "for _, name := range m.files {", "for _, name := range m.files[:0] {"),
    # --- what a definition names elsewhere
    ("W1 it is read", K, "if digest := shortDigest(text); digest != other.digest {", "if digest := shortDigest(text); false && digest != other.digest {"),
    ("W2 only of another repository", K, 'case !strings.HasPrefix(label, "@") && ', 'case false && '),
    ("W3 @tar", K, '"1c711b4f9c4ce282"', '"1c711b4f9c4ce283"'),
    ("W4 @go_module_proxy", K, '"b413c31dbf04567a"', '"b413c31dbf04567b"'),
    ("W5 the Go toolchain by its extension", K, """`"go_sdk"`, "register_toolchains"}, "93bd20cd8fde275e\"""", """"register_toolchains"}, "93bd20cd8fde275e\""""),
    ("W6 nothing in MODULE.bazel", K, '"nothing in MODULE.bazel")', '"")'),
    # --- readModule
    ("M1 a missing include", M, "if errors.Is(err, os.ErrNotExist) && len(m.files) == 0 {", "if errors.Is(err, os.ErrNotExist) {"),
    ("M2 bazel_dep fixes its module", M, "m.fixed[d[1]] = true", "_ = d[1]"),
    ("M3 an include outside bazel/", M, 'case !strings.HasPrefix(s.file, "bazel/"):', "case false:"),
    ("M4 an include is read", M, "queue = append(queue, s.file)", "_ = s.file"),
    ("M5 a statement is judged", M, 'why != "" {\n\t\t\treturn nil, unfollowed(s.in', 'false {\n\t\t\treturn nil, unfollowed(s.in'),
    ("M6 @bazel_tools", M, 'map[string]bool{"bazel_tools": true}', "map[string]bool{}"),
    ("M7 a rule or extension of ours", M, 'case strings.HasPrefix(label, "//"), by[2]', "case by[2]"),
    ("M8 a rule of a module", M, """, by[2] == "repo_rule" && m.fixes(label) && !strings.HasSuffix(label, "/repo:local.bzl"):""", ":"),
    ("M9 a rule of a repository that nothing fixes", M, """by[2] == "repo_rule" && m.fixes(label) && !""", """by[2] == "repo_rule" && !"""),
    ("M10 local.bzl", M, """ && !strings.HasSuffix(label, "/repo:local.bzl"):""", ":"),
    ("M11 an extension of a module", M, """case by[2] == "extension" && m.fixes(label):""", """case by[2] == "extension":"""),
    ("M12 an extension of ours fixes nothing", M, """m.fixes(label) && !strings.HasSuffix(label, "/repo:local.bzl"):
\t\t\tmakers[variable] = \"\"""", """m.fixes(label) && !strings.HasSuffix(label, "/repo:local.bzl"):
\t\t\tmakers[variable] = "x\""""),
    ("M13 one pair of brackets", M, """ || slices.Contains(s.parts[open+1:], "(")""", ""),
    ("M14 nothing after the bracket", M, """ || s.parts[len(s.parts)-1] != ")" {""", " {"),
    ("M15 something before it", M, "if open < 1 ||", "if open < 0 ||"),
    ("M16 what only makes repositories", M, """case made && extension == "", head == "include":""", """case head == "include":"""),
    ("M17 an include has been judged", M, """case made && extension == "", head == "include":""", """case made && extension == "":"""),
    ("M18 a tag has the name of its extension", M, 'head = extension + "." + tag', "_ = tag"),
    ("M19 use_repo in its form", M, """case head == "use_repo" && useRepo.MatchString(text):""", """case head == "use_repo":"""),
    ("M20 of an extension of a module", M, """from != "" && from != "go_deps" {""", "from == from {"),
    ("M35 go_deps fixes nothing", M, """ && from != "go_deps" {""", " {"),
    ("M21 by another name", M, """here = inside[i-2]""", """_ = inside[i-2]"""),
    ("M22 the names are fixed", M, "m.fixed[here] = true", "_ = here"),
    ("M23 a toolchain that nothing fixes", M, """if p != "," && !m.fixes(strings.Trim(p, `"`)) {""", "if false {"),
    ("M24 a statement that nobody read", M, "if !read {", "if !read && false {"),
    ("M25 an argument that nobody read", M, "if !slices.Contains(known, argument) {", "if !slices.Contains(known, argument) && false {"),
    ("M26 a file that no key holds", M, "!file.MatchString(p) {", "false {"),
    ("M27 in single quotes too", M, """strings.ContainsAny(p, `"'`)""", """strings.ContainsAny(p, `"`)"""),
    ("M28 patches of patches/", M, "^\"//(?:bazel/)?patches:", "^\"//(?:bazel/)patches:"),
    ("M29 patches of bazel/patches", M, "^\"//(?:bazel/)?patches:", "^\"//patches:"),
    ("M30 patches of no other place", M, "^\"//(?:bazel/)?patches:", "^\"//.*:"),
    ("M31 go_work", M, """`^"//:go\\.work"$`""", "``"),
    ("M32 nogo", M, """`^"//bazel/go:nogo"$`""", "``"),
    ("M33 fixes: only by its name", M, """strings.HasPrefix(label, "@") && m.fixed[name]""", """strings.HasPrefix(label, "@") && (m.fixed[name] || true)"""),
    ("M34 fixes: only of another repository", M, """return strings.HasPrefix(label, "@") && m.fixed[name]""", """return m.fixed[name]"""),
    # --- deciding
    ("D1 what uses the word", M, "if holds(s) || used", "if used"),
    ("D2 what gives the rule, and the tags", M, """ || used[s.in+" "+s.parts[0]] && s.parts[1] != "(" {""", " {"),
    ("D3 no other call of the rule", M, """ && s.parts[1] != "(" {""", " {"),
    ("D4 the extension of a use_repo", M, """used[s.in+" "+s.parts[2]] = true""", """_ = s.parts[2]"""),
    ("D5 the text", M, 'text += s.text + "\\n"', 'text += "\\n"'),
    ("D6 contents refuses with it", R, "return nil, err.Error()", 'return nil, ""'),
    # --- RuleReader: runners, string forms, extract after #14442
    ("X1 a runner of ours is read as a kind", R, "if len(kinds[r.RuleClass].defined) > 0 {", "if false {"),
    ("X2 the runner's kind joins the kinds", R, "\t\t\tv.kinds = append(v.kinds, r.RuleClass)\n\t\t}\n\t}\n\twhys = append(whys, g.built(v, makers)...)", "\t\t}\n\t}\n\twhys = append(whys, g.built(v, makers)...)"),
    ("X3 timed_service_test is a read kind", K, '\t"timed_service_test": {defined: []definition{{"bazel/sh/defs.bzl", "timed_service_test", "56c3b5cb08a223b2"}}},\n', ""),
    ("X4 its digest", K, '"timed_service_test", "56c3b5cb08a223b2"', '"timed_service_test", "56c3b5cb08a223b3"'),
    ("X5 a runner's name is known (ruleNames)", "kinds_test.go", "if !known && !runs && !compiles || from.text", "if !known && !compiles || from.text"),
    ("X11 a Go test rule's name is known (ruleNames)", "kinds_test.go", "if !known && !runs && !compiles || from.text", "if !known && !runs || from.text"),
    ("X6 a string in single quotes, three quotes", K, 'label := strings.Trim(quoted, `"\'`)', 'label := strings.Trim(quoted, `"`)'),
    ("X6b a string with a prefix", K, 'quoted := strings.TrimLeft(part, "rbRB")', "quoted := part"),
    ("X7 a string with an escape", K, '!strings.HasPrefix(label, "@") && !strings.Contains(label, `\\`):', '!strings.HasPrefix(label, "@"):'),
    ("Y1 go_srcs's digest", K, '"0c920bc95bca892e"', '"0c920bc95bca8920"'),
    ("Y2 inner_archive's digest", K, '"2012675e0d9f0b9d"', '"2012675e0d9f0b90"'),
    ("Y3 go_sdk_tool's digest", K, '"635efd722ac3aad1"', '"635efd722ac3aad0"'),
    ("Y4 go_module_proxy's digest", K, '"go_module_proxy": {defined: []definition{{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa7"}}},', '"go_module_proxy": {defined: []definition{{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa0"}}},'),
    ("Y4b go_module_proxy's digest with the coverage binary", K, '{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa7"},\n\t\t},', '{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa0"},\n\t\t},'),
    ("Y5 go_module_command's digest", K, '"7f60a40b30657b93"', '"7f60a40b30657b90"'),
    ("Y6 go_coverage_test_binary's digest", K, '"8d81a17d470e058c"', '"8d81a17d470e0580"'),
    ("Y7 go_sdk_command's digest", K, '"aa763bfeb60de30a"', '"aa763bfeb60de300"'),
    ("Y8 _clickhouse_state's digest", K, '"d9b77e55c7712091"', '"d9b77e55c7712090"'),
    ("Z1 a text is cut again where it is another", S, "key := [2]string{file, text}", 'key := [2]string{file, ""}'),
    ("X9 extract_go_module_proxy's digest", K, '"5a963d0025521f41"', '"5a963d0025521f42"'),
    ("X10 @tar//:files is read", K, '"@tar//:files": {', '"@tar//:other": {'),
    # --- the reader's findings at d9fed577aae
    ("N1 a repository rule is read", K, 'if f := other.fetcher; f.file != "" {', 'if f := other.fetcher; false && f.file != "" {'),
    ("N2 a repository rule that cannot be read", K, "\t\t\t\tif err != nil {\n\t\t\t\t\treturn nil, fmt.Sprintf(\"the test runs what a rule of the kind %s makes, and the definition of %s in %s names %s. The repository rule", "\t\t\t\tif false && err != nil {\n\t\t\t\t\treturn nil, fmt.Sprintf(\"the test runs what a rule of the kind %s makes, and the definition of %s in %s names %s. The repository rule"),
    ("N3 its digest", K, "if digest := shortDigest(fetched); digest != f.digest {", "if digest := shortDigest(fetched); false && digest != f.digest {"),
    ("N4 deb_package's digest", K, '"506527af312f0809"', '"506527af312f0800"'),
    ("N5 go_module_proxy_repository's digest", K, '"5c52aaa3dd900e12"', '"5c52aaa3dd900e10"'),
    ("N6 @go_module_proxy's repository rule", K, 'definition{"bazel/go/module_proxy.bzl", "", "5c52aaa3dd900e12"}', "definition{}"),
    ("N7 @tar's repository rule", K, 'definition{"bazel/deb/repositories.bzl", "", "506527af312f0809"}', "definition{}"),
    ("N8 with what its file loads", K, "err = eachLoaded(root, m, []string{file}, func(string) bool { return true }", "err = eachLoaded(root, m, []string{file}, func(string) bool { return false }"),
    ("N9 the text of each file", K, "\t\ttext += string(raw)\n", ""),
    ("N10 a label of ours is exported", K, "file, why := exported(root, d.file, label)", 'file, why := "", ""'),
    ("N11 its file is in the keys", K, "files = append(files, file)", "files = append(files)"),
    ("N12 a relative label too", K, 'case strings.HasPrefix(label, "//") || strings.HasPrefix(label, ":"):', 'case strings.HasPrefix(label, "//"):'),
    ("N13 a relative label in the package of the definition", K, "pkg = path.Dir(from)", "pkg = path.Dir(pkg)"),
    ("N14 a label of the package's own name", K, "name = path.Base(pkg)", "name = pkg"),
    ("N15 BUILD.bazel before BUILD", K, '[]string{"BUILD.bazel", "BUILD"} {\n\t\tif isFile(', '[]string{"BUILD", "BUILD.bazel"} {\n\t\tif isFile('),
    ("N16 a BUILD file that is there", K, "if isFile(filepath.Join(root, filepath.FromSlash(pkg), b)) {", "if true {"),
    ("N17 no BUILD file", K, 'if build == "" || !isFile(', "if !isFile("),
    ("N18 a file that is there", K, ' || !isFile(filepath.Join(root, filepath.FromSlash(file))) {', " {"),
    ("N19 exports_files by its name", K, 's.parts[0] != "exports_files" || ', ""),
    ("N20 exports_files called", K, '"exports_files" || partAt(s.parts, 1) != "(" || ', '"exports_files" || '),
    ("N21 with a list", K, ' || partAt(s.parts, 2) != "["', ""),
    ("N22 a list of strings", K, "strs && (next", "(next"),
    ("N23 a list that ends the argument", K, '(next == "," || next == ")") && ', ""),
    ("N24 the name in the list", K, ' && slices.Contains(list, `"`+name+`"`)', ""),
    ("N25 a program is no file", K, "if slices.Contains(programs, label) {", "if false {"),
    ("N26 the programs", K, '"//bazel/go/internal/actionrunner", ', ""),
    ("N27 the coverage binary is read with its proxy", K, '\t\t\t{"bazel/go/module_proxy.bzl", "go_module_proxy", "7e92219b2a887fa7"},\n\t\t},', "\t\t},"),
    ("N28 a Go test binary by its exact name", B, 'return r.RuleClass == "go_test_binary"', 'return strings.Contains(r.RuleClass, "go_test")'),
    # --- the reader's N1 at 6aae5b22740: exports_files with another meaning
    ("N29 a load of exports_files", K, 'if _, loaded := s.names["exports_files"]; loaded || ', 'if _, loaded := s.names["exports_files"]; false && loaded || '),
    ("N30 the name in another place", K, ' || slices.Contains(s.parts[1:], "exports_files") ||', " ||"),
    ("N31 the name given by =", K, '"exports_files" && (partAt(s.parts, 1) != "(" || closing(', '"exports_files" && (closing('),
    ("N32 a call that goes on", K, " || closing(s.parts, 1) != len(s.parts)-1)", ")"),
    ("N33 a BUILD file in another meaning leaves no file", K, '\t\t\treturn "", fmt.Sprintf("line %d of %s gives exports_files another meaning", s.line, build)\n', ""),
]


def run(row):
    name, file, old, new = row
    if file is None:
        # "none": the tests with no edit at all, which must pass, so that a caught row is caught by its edit.
        d = tempfile.mkdtemp(dir=out)
        cmd = ["go", "test", "-count=1", "-timeout", "300s", "."]
        if not full:
            cmd[2:2] = ["-skip", SKIP]
        p = subprocess.run(cmd, cwd=os.path.join(checkout, "tools", "testkeys"), capture_output=True, text=True, env=dict(os.environ, GOMAXPROCS="2"))
        text = p.stdout + p.stderr
        open(os.path.join(d, "log"), "w").write(name + "\n" + text)
        ok = p.returncode == 0 and re.search(r"^ok\s+\S+\s+[\d.]+s", text, re.M)
        return name, "PASSES" if ok else "UNKNOWN: the tests fail with no edit: " + text[-300:], "no edit"
    src = os.path.join(checkout, "tools", "testkeys", file)
    text = open(src).read()
    if text.count(old) != 1 or old == new:
        return name, "UNKNOWN: the text occurs %d times in %s" % (text.count(old), file), ""
    d = tempfile.mkdtemp(dir=out)
    copy = os.path.join(d, file)
    open(copy, "w").write(text.replace(old, new))
    num = subprocess.run(["git", "diff", "--no-index", "--numstat", src, copy], capture_output=True, text=True).stdout.split("\t")
    stat = "+%s -%s %s" % (num[0], num[1], file)
    json.dump({"Replace": {src: copy}}, open(os.path.join(d, "o.json"), "w"))
    cmd = ["go", "test", "-overlay", os.path.join(d, "o.json"), "-count=1", "-timeout", "300s", "."]
    if not full:
        cmd[2:2] = ["-skip", SKIP]
    p = subprocess.run(cmd, cwd=os.path.join(checkout, "tools", "testkeys"), capture_output=True, text=True, env=dict(os.environ, GOMAXPROCS="2"))
    text = p.stdout + p.stderr
    open(os.path.join(d, "log"), "w").write(name + "\n" + text)
    if p.returncode == 0:
        ok = re.search(r"^ok\s+\S+\s+[\d.]+s", text, re.M)
        return name, "SURVIVES" if ok else "UNKNOWN: no test ran", stat
    if re.search(r"\[(build|setup) failed\]", text):
        return name, "UNKNOWN: a build failure: " + (re.search(r"^.*\.go:\d+.*$", text, re.M) or [text[:200]])[0], stat
    if "panic: test timed out" in text:
        return name, "TIMES OUT", stat
    names = sorted(set(re.findall(r"^--- FAIL: (\w+)", text, re.M)))
    if not names:
        return name, "UNKNOWN: no test is named: " + text[:300], stat
    first = [re.sub(r"\s+", " ", l.strip())[:230] for l in text.splitlines() if re.match(r"\s+\w+_test\.go:\d+:", l)]
    return name, "caught by %s: %d failure(s), the first: %s" % (", ".join(names), len(first), first[0] if first else "?"), stat


rows = [r for r in ROWS if want.search(r[0])]
if os.environ.get("MUTATE_ROWS"):
    wanted = set(open(os.environ["MUTATE_ROWS"]).read().splitlines())
    rows = [r for r in rows if r[0] in wanted]
    missing = wanted - {r[0] for r in ROWS} - {""}
    if missing:
        sys.exit("no such rows: %s" % sorted(missing))
results = [run(("none, first", None, "", ""))]
with concurrent.futures.ThreadPoolExecutor(int(os.environ.get("MUTATE_WORKERS", "4"))) as pool:
    results += list(pool.map(run, rows))
results.append(run(("none, last", None, "", "")))
for name, said, stat in results:
    print("%-55s | %-18s | %s" % (name, stat, said))
edits = results[1:-1]
print("none first: %s; none last: %s" % (results[0][1][:80], results[-1][1][:80]))
print("%d rows: %d caught, %d survive, %d time out, %d unknown" % (len(edits), sum(s.startswith("caught") for _, s, _ in edits),
    sum(s == "SURVIVES" for _, s, _ in edits), sum(s == "TIMES OUT" for _, s, _ in edits), sum(s.startswith("UNKNOWN") for _, s, _ in edits)))
