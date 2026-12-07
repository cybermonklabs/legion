package main

import rego.v1

# The rules of .github/scripts/check-ci-tools.sh that relate one field to another, one row to
# another, and the manifest to the other files of the tree. That script's header states every
# rule and what each refusal names; the shape of one row or entry is
# .github/ci-tools.schema.json's, and this file holds the rest. It reads the one JSON document
# .github/scripts/ci-tools-input.py collects, which Conftest supplies as input[0].contents with
# --combine --parser json.
#
# A refusal is an object of deny: msg is the sentence the entry prints, and at is where in the
# tree it was found, so two refusals of the same words at two places count as two, as the gate's
# problem list always has.
#
# The one warn rule is the summary line of a tree no rule refuses. Conftest reports a warn
# without failing, and the entry passes a tree only where this policy gave that one line: a
# policy in another namespace, an empty one, or a document no rule could read gives none, and so
# fails rather than passing unread.
#
# A row or entry the schema refuses is still read here wherever its fields can be read, so a
# tree with a shape fault can carry further refusals the gate's Python, which stopped reading
# such a row, left unsaid; the verdict on that tree is the same failure.

ci_tools := ".github/ci-tools.yaml"

ci_images := ".github/ci-images.yaml"

bun_pin_path := ".bun-version"

worker_dockerfile := "packages/daemon/docker/worker.Dockerfile"

pulumitest := "packages/envoy/infra/internal/pulumitest/pulumitest.go"

render_nats := "packages/envoy/loadtest/cluster/render-nats.sh"

model_tools := ".github/actions/install-model-tools"

helper := ".github/scripts/ci-tools.sh"

repo_paths := ".github/scripts/repo-paths.sh"

no_second_source := "no_second_source"

entry_fields := "url, digest, pinned_in, why"

# The words whose side is read at an address the row writes out, minus github-release: the hosts
# of those addresses are the download hosts rule 3 keeps.
url_sources := {"pypi", "pulumi-releases", "helm-releases"}

member_fields := ["primary_member", "mirror_member", "npm_member", "second_member"]

# CI_TOOLS_NPM_BASE's default in the helper: a URL in the tree is compared with the URL a job
# reads when no seam is set.
npm_base := "https://registry.npmjs.org"

# The repository the bun rows cover although no row of them writes its URL: oven-sh/setup-bun
# fetches that release asset, so every bun row's primary is empty and its second source is npm.
bun_repository := "oven-sh/bun"

reason_placeholders := {"todo", "tbd", "n/a", "na", "none", "-", "--", "unknown", "?", "fixme"}

reason_minimum := 40

# A file whose name holds this feeds URLs to a gate as fixtures; rule 3 reads none of them. (Not
# named test_*, which Conftest would run as a test.)
fixture_mark := ".test."

asset_remedy := sprintf(
	"Add a row naming its second source and fetch it with %s, or, where those bytes are published nowhere but there, a %s entry carrying %s.",
	[helper, no_second_source, entry_fields],
)

asset_built_remedy := sprintf(
	"Read the address from the row with %s instead, or, where those bytes have no second source, write this URL's text verbatim as a %s entry's url.",
	[helper, no_second_source],
)

npm_remedy := sprintf("Add the row, or fetch it with %s.", [helper])

npm_built_remedy := sprintf(
	"Read the address from the row with %s instead. No %s entry can decline this address: an entry takes a GitHub release-asset URL and nothing else.",
	[helper, no_second_source],
)

download_remedy := sprintf(
	"Read the address from the row with %s, or add a row naming this address and its second source.",
	[helper],
)

asset_reason := "A tool CI installs from a release asset has a second source, and a fetch nothing names has none."

download_reason(named_by) := sprintf(
	"That host is named by %s, and a tool CI installs from a service a row names is fetched at the row's own address, so a fetch nothing names has no second source.",
	[named_by],
)

# ---------------------------------------------------------------- Python's readings of text
# The gate's rules were written against Python's str and re, which read \s, \w and \d over all of
# Unicode and IGNORECASE with a table of their own. Go's regexp, which OPA runs, reads \s, \w and
# \d as ASCII, so each is written out here as the set Python reads (Python 3.13, Unicode 15.1;
# the classes \p{L}, \p{N} and \p{Nd} are Python's \w and \d exactly there).

# str.isspace, which \s, str.strip() and str.split() all read.
py_space := "\t\n\u000b\u000c\r\u001c\u001d\u001e\u001f \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

space_class := `\t-\r\x{1c}-\x{20}\x{85}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}`

sp := sprintf("[%s]", [space_class])

non_sp := sprintf("[^%s]", [space_class])

word_class := `\p{L}\p{N}_`

backtick := "\u0060"

# The characters a URL ends at: whitespace, or a quote of any of the three kinds a YAML or a
# shell line uses.
stop_class := sprintf(`%s"'%s`, [space_class, backtick])

# Python's IGNORECASE reads i, I, the dotted capital İ and the dotless ı as one letter; Go's reads
# i and I alone. Every other letter of every pattern here folds the same way in both, which was
# measured for each cased code point.
turkic_i := "[iİı]"

py_strip(s) := trim(s, py_space)

# " ".join(str(value).split()): a value quoted into a message carries no newline, so a block
# scalar cannot reach the Actions log as a line of its own.
one_line(s) := concat(" ", [w | some w in regex.split(sprintf("%s+", [sp]), s); w != ""])

# str.splitlines().
splitlines(s) := lines if {
	parts := regex.split(`\r\n|[\n\x{0b}\x{0c}\r\x{1c}-\x{1e}\x{85}\x{2028}\x{2029}]`, s)
	lines := trim_last_empty(parts)
}

trim_last_empty(parts) := array.slice(parts, 0, count(parts) - 1) if parts[count(parts) - 1] == ""

else := parts

# str.casefold(), as equality reads it: Go's lower() is Python's simple lower-case mapping of
# every code point, and these are the code points whose full case folding lowers to something
# else. Generated from Python's str.casefold over every code point; lower() of the result equals
# lower() of the casefold for each, and lower() is one-to-one on what casefold returns.
fold(s) := lower(strings.replace_n(casefold_table, s))

casefold_table := {
	"\u00b5": "\u03bc", "\u00df": "ss", "\u0130": "i\u0307", "\u0149": "\u02bcn", "\u017f": "s",
	"\u01f0": "j\u030c", "\u0345": "\u03b9", "\u0390": "\u03b9\u0308\u0301",
	"\u03b0": "\u03c5\u0308\u0301", "\u03c2": "\u03c3", "\u03d0": "\u03b2", "\u03d1": "\u03b8",
	"\u03d5": "\u03c6", "\u03d6": "\u03c0", "\u03f0": "\u03ba", "\u03f1": "\u03c1",
	"\u03f5": "\u03b5", "\u0587": "\u0565\u0582", "\u1c80": "\u0432", "\u1c81": "\u0434",
	"\u1c82": "\u043e", "\u1c83": "\u0441", "\u1c84": "\u0442", "\u1c85": "\u0442",
	"\u1c86": "\u044a", "\u1c87": "\u0463", "\u1c88": "\ua64b", "\u1e96": "h\u0331",
	"\u1e97": "t\u0308", "\u1e98": "w\u030a", "\u1e99": "y\u030a", "\u1e9a": "a\u02be",
	"\u1e9b": "\u1e61", "\u1e9e": "ss", "\u1f50": "\u03c5\u0313", "\u1f52": "\u03c5\u0313\u0300",
	"\u1f54": "\u03c5\u0313\u0301", "\u1f56": "\u03c5\u0313\u0342", "\u1f80": "\u1f00\u03b9",
	"\u1f81": "\u1f01\u03b9", "\u1f82": "\u1f02\u03b9", "\u1f83": "\u1f03\u03b9",
	"\u1f84": "\u1f04\u03b9", "\u1f85": "\u1f05\u03b9", "\u1f86": "\u1f06\u03b9",
	"\u1f87": "\u1f07\u03b9", "\u1f88": "\u1f00\u03b9", "\u1f89": "\u1f01\u03b9",
	"\u1f8a": "\u1f02\u03b9", "\u1f8b": "\u1f03\u03b9", "\u1f8c": "\u1f04\u03b9",
	"\u1f8d": "\u1f05\u03b9", "\u1f8e": "\u1f06\u03b9", "\u1f8f": "\u1f07\u03b9",
	"\u1f90": "\u1f20\u03b9", "\u1f91": "\u1f21\u03b9", "\u1f92": "\u1f22\u03b9",
	"\u1f93": "\u1f23\u03b9", "\u1f94": "\u1f24\u03b9", "\u1f95": "\u1f25\u03b9",
	"\u1f96": "\u1f26\u03b9", "\u1f97": "\u1f27\u03b9", "\u1f98": "\u1f20\u03b9",
	"\u1f99": "\u1f21\u03b9", "\u1f9a": "\u1f22\u03b9", "\u1f9b": "\u1f23\u03b9",
	"\u1f9c": "\u1f24\u03b9", "\u1f9d": "\u1f25\u03b9", "\u1f9e": "\u1f26\u03b9",
	"\u1f9f": "\u1f27\u03b9", "\u1fa0": "\u1f60\u03b9", "\u1fa1": "\u1f61\u03b9",
	"\u1fa2": "\u1f62\u03b9", "\u1fa3": "\u1f63\u03b9", "\u1fa4": "\u1f64\u03b9",
	"\u1fa5": "\u1f65\u03b9", "\u1fa6": "\u1f66\u03b9", "\u1fa7": "\u1f67\u03b9",
	"\u1fa8": "\u1f60\u03b9", "\u1fa9": "\u1f61\u03b9", "\u1faa": "\u1f62\u03b9",
	"\u1fab": "\u1f63\u03b9", "\u1fac": "\u1f64\u03b9", "\u1fad": "\u1f65\u03b9",
	"\u1fae": "\u1f66\u03b9", "\u1faf": "\u1f67\u03b9", "\u1fb2": "\u1f70\u03b9",
	"\u1fb3": "\u03b1\u03b9", "\u1fb4": "\u03ac\u03b9", "\u1fb6": "\u03b1\u0342",
	"\u1fb7": "\u03b1\u0342\u03b9", "\u1fbc": "\u03b1\u03b9", "\u1fbe": "\u03b9",
	"\u1fc2": "\u1f74\u03b9", "\u1fc3": "\u03b7\u03b9", "\u1fc4": "\u03ae\u03b9",
	"\u1fc6": "\u03b7\u0342", "\u1fc7": "\u03b7\u0342\u03b9", "\u1fcc": "\u03b7\u03b9",
	"\u1fd2": "\u03b9\u0308\u0300", "\u1fd3": "\u03b9\u0308\u0301", "\u1fd6": "\u03b9\u0342",
	"\u1fd7": "\u03b9\u0308\u0342", "\u1fe2": "\u03c5\u0308\u0300", "\u1fe3": "\u03c5\u0308\u0301",
	"\u1fe4": "\u03c1\u0313", "\u1fe6": "\u03c5\u0342", "\u1fe7": "\u03c5\u0308\u0342",
	"\u1ff2": "\u1f7c\u03b9", "\u1ff3": "\u03c9\u03b9", "\u1ff4": "\u03ce\u03b9",
	"\u1ff6": "\u03c9\u0342", "\u1ff7": "\u03c9\u0342\u03b9", "\u1ffc": "\u03c9\u03b9",
	"\ufb00": "ff", "\ufb01": "fi", "\ufb02": "fl", "\ufb03": "ffi", "\ufb04": "ffl", "\ufb05": "st",
	"\ufb06": "st", "\ufb13": "\u0574\u0576", "\ufb14": "\u0574\u0565", "\ufb15": "\u0574\u056b",
	"\ufb16": "\u057e\u0576", "\ufb17": "\u0574\u056d",
}

basename(path) := parts[count(parts) - 1] if parts := split(path, "/")

# str.rpartition(sep)[2]: what follows the last sep, or the whole text where it holds none.
after_last(s, sep) := parts[count(parts) - 1] if parts := split(s, sep)

# ---------------------------------------------------------------- the collected document
valid_document if {
	is_array(input)
	count(input) == 1
	is_object(input[0].contents)
}

doc := input[0].contents if valid_document

preparation(at, message) := {"at": [0, at], "msg": sprintf("preparation error: %s", [message])}

problems contains preparation("document", "expected one JSON document from .github/scripts/ci-tools-input.py, with --combine") if {
	not valid_document
}

document_keys := {"manifest": "object", "inputs": "array", "directories": "array", "pins": "array", "files": "array", "children": "array"}

of_kind(value, "object") if is_object(value)

of_kind(value, "array") if is_array(value)

problems contains preparation(key, sprintf("the collected document carries no %s %s", [kind, key])) if {
	some key, kind in document_keys
	not of_kind(object.get(doc, key, null), kind)
}

read_states := {"text", "missing", "unreadable", "undecodable"}

# A read the collector records: a path, its state, and its text where it decoded.
well_formed_read(r) if {
	is_string(r.path)
	r.state in read_states
	r.state != "text"
}

well_formed_read(r) if {
	is_string(r.path)
	r.state == "text"
	is_string(r.text)
}

with_lines(r) if r.state != "text"

with_lines(r) if {
	is_array(r.lines)
	every line in r.lines {
		is_string(line)
	}
}

# Each input rule 2 reads, and whether its lines are read too.
required_inputs := {bun_pin_path: false, worker_dockerfile: true, pulumitest: true, render_nats: true}

records_of(list, key, value) := [r | some r in list; is_object(r); r[key] == value]

problems contains preparation(path, sprintf("expected one record of %s among the collected inputs, found %d", [path, n])) if {
	some path, _ in required_inputs
	n := count(records_of(doc.inputs, "path", path))
	n != 1
}

# A record of any list that is not an object is read by no rule, so it is refused rather than
# passed over.
problems contains preparation(key, sprintf("the collected %s hold %v, which is not a record", [key, r])) if {
	some key, kind in document_keys
	kind == "array"
	some r in doc[key]
	not is_object(r)
}

problems contains preparation(sprintf("%v", [r]), sprintf("the collected inputs hold %v, which is no input a rule reads", [object.get(r, "path", r)])) if {
	some r in doc.inputs
	is_object(r)
	not object.get(required_inputs, object.get(r, "path", null), null) in {true, false}
}

problems contains preparation(r.path, sprintf("the record of %s is not a read of it (state %v)", [r.path, object.get(r, "state", null)])) if {
	some r in doc.inputs
	is_object(r)
	lines := object.get(required_inputs, object.get(r, "path", null), null)
	lines in {true, false}
	not read_with(r, lines)
}

read_with(r, false) if well_formed_read(r)

read_with(r, true) if {
	well_formed_read(r)
	with_lines(r)
}

input_read(path) := found[0] if {
	found := records_of(doc.inputs, "path", path)
	count(found) == 1
	read_with(found[0], required_inputs[path])
}

problems contains preparation(model_tools, sprintf("expected one directory record of %s, found %v", [model_tools, found])) if {
	found := records_of(doc.directories, "path", model_tools)
	not one_directory(found)
}

one_directory(found) if {
	count(found) == 1
	is_boolean(found[0].is_dir)
}

problems contains preparation(sprintf("%v", [r]), sprintf("the collected directories hold %v, which is no directory a rule reads", [r])) if {
	some r in doc.directories
	is_object(r)
	object.get(r, "path", null) != model_tools
}

model_tools_is_dir if {
	found := records_of(doc.directories, "path", model_tools)
	one_directory(found)
	found[0].is_dir
}

# The three commands the entry runs before the collector, each named by the file it wrote.
child_names := {"inventory", "repo-paths", "pairing"}

problems contains preparation(name, sprintf("expected one result of the %s command, found %d", [name, n])) if {
	some name in child_names
	n := count(records_of(doc.children, "name", name))
	n != 1
}

problems contains preparation(sprintf("%v", [r]), sprintf("the collected children hold %v, which is no command the entry runs", [object.get(r, "name", r)])) if {
	some r in doc.children
	is_object(r)
	not object.get(r, "name", null) in child_names
}

well_formed_child(r) if {
	r.state == "ran"
	is_number(r.status)
	is_string(r.stdout)
	is_string(r.stderr)
	is_boolean(r.stdout_utf8)
	is_boolean(r.stderr_utf8)
}

problems contains preparation(r.name, sprintf("the %s command left no result the collector could read: %v", [r.name, object.get(r, "error", r)])) if {
	some r in doc.children
	object.get(r, "name", null) in child_names
	not well_formed_child(r)
}

child(name) := found[0] if {
	found := records_of(doc.children, "name", name)
	count(found) == 1
	well_formed_child(found[0])
}

# ----------------------------------------------------- the manifest, and the files it names
manifest_states := {"parsed", "missing", "unreadable", "undecodable", "invalid"}

problems contains preparation("manifest", sprintf("the manifest record is not a read of %s: %v", [ci_tools, object.get(doc.manifest, "state", null)])) if {
	is_object(doc.manifest)
	not well_formed_manifest(doc.manifest)
}

well_formed_manifest(m) if {
	m.path == ci_tools
	m.state in manifest_states
	m.state != "parsed"
}

well_formed_manifest(m) if {
	m.path == ci_tools
	m.state == "parsed"
	is_object(m.root)
}

root := doc.manifest.root if {
	well_formed_manifest(doc.manifest)
	doc.manifest.state == "parsed"
}

fatal(at, message) := {"at": [1, at], "msg": sprintf("::error file=%s::%s", [ci_tools, message])}

problems contains fatal("missing", sprintf("%s is missing: it is the one place that says which version of a tool a job installs, which digest both of its sources are checked against, and where its second source is", [ci_tools])) if {
	doc.manifest.state == "missing"
}

problems contains fatal("unreadable", sprintf("%s cannot be read as text (%s)", [ci_tools, one_line(sprintf("%v", [object.get(doc.manifest, "error", "")]))])) if {
	doc.manifest.state in {"unreadable", "undecodable"}
}

problems contains fatal("invalid", sprintf("%s is not valid YAML: %s", [ci_tools, one_line(sprintf("%v", [object.get(doc.manifest, "error", "")]))])) if {
	doc.manifest.state == "invalid"
}

fields_of(node) := node.fields if {
	node.kind == "mapping"
	is_object(node.fields)
}

text(node, name) := t if {
	t := fields_of(node)[name].text
	is_string(t)
} else := ""

line_of(node) := node.line if {
	node.kind == "mapping"
	is_number(node.line)
} else := 0

key_line(node, name) := l if {
	l := fields_of(node)[name].key_line
	is_number(l)
} else := line_of(node)

items_of(node) := node.items if {
	node.kind == "sequence"
	is_array(node.items)
} else := []

rows := items_of(fields_of(root).tools)

entries := items_of(fields_of(root)[no_second_source])

registry := fields_of(root).registry.text

# A row this policy reads: a mapping with a name, the first row of that name. The rest of its
# shape is the schema's.
named_rows contains i if {
	some i, row in rows
	fields_of(row).name.type == "str"
	text(row, "name") != ""
}

name_of(i) := text(rows[i], "name")

first_of_name(name) := min({i | some i in named_rows; name_of(i) == name})

readable contains i if {
	some i in named_rows
	first_of_name(name_of(i)) == i
}

readable_names := {name_of(i) | some i in readable}

row_of_name(name) := rows[first_of_name(name)] if name in readable_names

row_line(i) := l if {
	l := line_of(rows[i])
	l != 0
} else := key_line(root, "tools")

version_of(i) := text(rows[i], "version")

# An entry this policy reads: a mapping carrying the four fields, which the schema holds to
# being there and nonempty.
entry_shaped contains j if {
	some j, entry in entries
	every name in ["url", "digest", "pinned_in", "why"] {
		text(entry, name) != ""
	}
}

# The file each entry names as its pin, read by the collector once per name.
pin_names := {text(entry, "pinned_in") | some entry in entries; text(entry, "pinned_in") != ""}

problems contains preparation(name, sprintf("expected one read of %s, the pin a %s entry names, found %d", [name, no_second_source, n])) if {
	some name in pin_names
	n := count(records_of(doc.pins, "pinned_in", name))
	n != 1
}

problems contains preparation(sprintf("%v", [r]), sprintf("the collected pins hold %v, which no %s entry names", [object.get(r, "pinned_in", r), no_second_source])) if {
	some r in doc.pins
	is_object(r)
	not object.get(r, "pinned_in", null) in pin_names
}

problems contains preparation(r.pinned_in, sprintf("the read of %s is not a read of a file (state %v)", [r.pinned_in, object.get(r, "state", null)])) if {
	some r in doc.pins
	object.get(r, "pinned_in", null) in pin_names
	not well_formed_pin(r)
}

well_formed_pin(r) if {
	is_string(r.name)
	well_formed_read(r)
	with_lines(r)
}

pin_of(name) := found[0] if {
	found := records_of(doc.pins, "pinned_in", name)
	count(found) == 1
	well_formed_pin(found[0])
}

# --------------------------------------------------- the addresses the patterns read as one
# GitHub serves one release asset at many addresses, and a rule that compares text reaches only
# the ones it spells out. Every form below was measured against github.com on 2026-11-09 with
# `curl -sS -I`, and each answered with the asset or a redirect to it.
#
# THE HOST IS READ WITHOUT REGARD TO CASE, because a URL's host is case-insensitive:
# `https://GitHub.com/…` answered 302 with the asset. A trailing dot (`github.com.`, 301 to the
# canonical form) and an explicit port (`github.com:443`, 302; `http://github.com:80`, 301) are
# the same host written two other ways, so both are read too, as is the `www.` prefix.
#
# THE SCHEME IS OPTIONAL AND READ WITHOUT REGARD TO CASE, AND USERINFO IS READ: a scheme is
# case-insensitive, so `HTTPS://…` is the same address; `curl` and `wget` are given a bare
# `github.com/…` and supply the scheme themselves; and `https://user@github.com/…` carries a
# credential this server ignores. Each of the three fetches the asset, so each is one spelling
# of one install.
#
# WHICH IS WHY THE START OF A MATCH IS GUARDED. An optional scheme would otherwise read any
# host whose text ENDS in github.com: `https://notgithub.com/<o>/<r>/releases/download/…` is a
# third party's address and no row of this manifest has anything to say about it. So a match
# begins at the scheme, or at a position no host character precedes — no letter, digit, `_`,
# `.`, `-`, `/` or `@`.
# `https://evil.example/github.com/<o>/<r>/releases/download/…` is NOT read either, by the `/`
# in that class, and that is a decision rather than a leftover: those bytes come from
# evil.example, the class this rule closes is the release assets github.com serves, and reading
# that address would name a repository of a host that has none. A third party that lays
# GitHub's path under its own host is a rule about hosts, which this is not.
# Go's regexp has no look-behind, so the guard is a character the match consumes: a match
# either starts with the scheme, or starts at the text's start, or starts with one character
# outside that class, which is then taken off the address. Each such match starts where the
# gate's look-behind match started, and none overlaps the one before it: an address ends at a
# character that ends a URL, which can start none, or, for the API's, at a digit, which the class
# holds.
#
# AN ACTIONS EXPRESSION IS READ AS A PIECE OF PATH, because `${{ inputs.repo }}` holds spaces
# and a job writes it where <owner>/<repo> stands, so no element class can match it. Such a URL
# holds a `$` and is refused as an address the job builds, which is the refusal that sends its
# writer to the row; what the expression stands for cannot be known here.
#
# THE PATH IS COMPARED AS TEXT. github.com reads `releases`, `download` and the tag with case:
# `/RELEASES/download/`, `/releases/DOWNLOAD/` and an upper-case tag each answered 404, so a rule
# that read the whole address without regard to case would refuse an address GitHub does not
# answer. The owner and the repository are the exception, which github.com reads in any case;
# they are compared casefolded wherever two repositories are compared, below. Two paths are
# read: the tag's own, and the `latest` permalink GitHub documents.
#
# AND THE API SERVES THE SAME BYTES at /repos/<owner>/<repo>/releases/assets/<id>, which answered
# 302 to the asset under `Accept: application/octet-stream`, so that address is read as well.
# Its host carries the owner one path element later than github.com's does, so it is a pattern
# of its own rather than another branch of the first.
#
# WHAT IS NOT READ, and why each one is out rather than in. The list is of the spellings that
# were measured, not of every spelling: a text comparison cannot hold every way a server or a
# client normalises an address, and this gate guards against an install somebody forgot to name,
# not one written to slip past it. Four spellings of the same path are invisible to these
# patterns because of the patterns' own shape: an extra slash before the owner or after it
# leaves a path element empty, which path_element cannot match; an extra slash after `releases`
# puts `/download` where `download` must stand; and a `/.` segment takes the owner's place, so
# `/releases/download/` then falls in the wrong element. `%64ownload` for `download`,
# `https:/` or `https:///` for `https://`, and a `user@` before a host written with no scheme
# are out for the same reason, and each fetches the asset. The suite drives the four.
# An extra slash after `download` is NOT one of them: the trailing stop class swallows it, so
# the rule reads that URL and refuses it, and the suite drives it.
# github.com answered 302 with the asset to each of the four, read between two readings of the
# canonical address and counted only where both answered 302 — a release asset answering 504 in
# an outage and one answering 504 because GitHub does not serve that shape look alike, and that
# control is what tells them apart. Whether it serves the after-`download` shape is not stated
# here, because it decides nothing: that shape is read whatever the server answers, and a
# reading of the world cannot settle a question about the text.
# Closing the four would mean normalising a path — percent-encoding and dot segments included —
# which is not a class a text comparison can close. Nor is any other host that can serve the
# bytes, the `release-assets.githubusercontent.com` address these redirects land on among them.
scheme := sprintf(`(?i:https?)://(?:[^/%s@]*@)?`, [stop_class])

guard_class := sprintf(`%s.\-/@`, [word_class])

github_host := sprintf(`(?i:(?:www\.)?g%sthub\.com)\.?(?::(?:80|443))?`, [turkic_i])

# One element of a path: anything up to the next `/`, or an Actions expression, which is one
# element's worth of path however many spaces and slashes it holds.
path_element := sprintf(`(?:\$\{\{[^{}]*\}\}|[^/%s])+`, [stop_class])

# <owner>/<repo>, the one group of an address: every rule that uses it compares the pair. One
# expression standing for the pair is the second branch.
repository := sprintf(`(%s/%s|\$\{\{[^{}]*\}\})`, [path_element, path_element])

asset_body := sprintf(`%s/%s/releases/(?:download|latest/download)/[^%s]*`, [github_host, repository, stop_class])

api_body := sprintf(`(?i:ap%s\.g%sthub\.com)\.?(?::(?:80|443))?/repos/%s/releases/assets/[0-9]+`, [turkic_i, turkic_i, repository])

# The pattern a file is swept with: group 1 is the body's own where the scheme starts the match,
# group 2 the consumed guard character and group 3 the body's own where it does not.
sweep(body) := sprintf(`(?:%s%s)|(^|[^%s])(?:%s)`, [scheme, body, guard_class, body])

# The patterns a whole value is read with, from its start: re.match and re.fullmatch.
from_start(body) := sprintf(`^(?:%s)?(?:%s)`, [scheme, body])

whole(body) := sprintf(`^(?:%s)?(?:%s)$`, [scheme, body])

# The repository of the release-asset address this text begins with, read by either pattern.
asset_at(url) := m[0][1] if {
	m := regex.find_all_string_submatch_n(from_start(asset_body), url, 1)
	count(m) == 1
} else := m[0][1] if {
	m := regex.find_all_string_submatch_n(from_start(api_body), url, 1)
	count(m) == 1
}

# The same, where the whole text is one address and nothing more.
asset_whole(url) := m[0][1] if {
	m := regex.find_all_string_submatch_n(whole(asset_body), url, 1)
	count(m) == 1
} else := m[0][1] if {
	m := regex.find_all_string_submatch_n(whole(api_body), url, 1)
	count(m) == 1
}

npm_url := sprintf(`(?:https://)?registry\.npmjs\.org/([^%s]+)`, [stop_class])

# hits(pattern, text): each match of pattern in text, in order, with the offset it starts at and
# the line breaks before it. regex.split's pieces are the text between the matches, so a match
# starts where the pieces and the matches before it end.
hits(pattern, text) := found if {
	matches := regex.find_all_string_submatch_n(pattern, text, -1)
	count(matches) > 0
	pieces := regex.split(pattern, text)
	sizes := [count(p) | some p in pieces]
	breaks := [strings.count(p, "\n") | some p in pieces]
	match_sizes := [count(m[0]) | some m in matches]
	match_breaks := [strings.count(m[0], "\n") | some m in matches]
	found := [{
		"groups": m,
		"offset": sum(array.slice(sizes, 0, k + 1)) + sum(array.slice(match_sizes, 0, k)),
		"breaks": sum(array.slice(breaks, 0, k + 1)) + sum(array.slice(match_breaks, 0, k)),
	} |
		some k, m in matches
	]
} else := []

# The address of one hit of a sweep() pattern, with the guard character taken off it.
address(h) := {"url": h.groups[0], "group": h.groups[1], "offset": h.offset, "line": h.breaks + 1} if {
	h.groups[1] != ""
} else := {
	"url": substring(h.groups[0], count(h.groups[2]), -1),
	"group": h.groups[3],
	"offset": h.offset + count(h.groups[2]),
	"line": (h.breaks + strings.count(h.groups[2], "\n")) + 1,
}

# ------------------------------------------------------------- rule 1, between fields
problems contains {"at": [3, i, 0], "msg": msg} if {
	some i in named_rows
	earlier := first_of_name(name_of(i))
	earlier != i
	msg := sprintf(
		"%s:%d: %s is also the name of the row on line %d, and a call site naming it would read one of the two. Give one of them another name.",
		[ci_tools, row_line(i), name_of(i), row_line(earlier)],
	)
}

problems contains {"at": [3, i, 1], "msg": msg} if {
	some i in readable
	row := rows[i]
	member := text(row, "primary_member")
	member != ""
	text(row, "primary_digest") == ""
	msg := sprintf(
		"%s:%d: the %s row takes %s out of the primary's archive and carries no primary_digest, so nothing holds the archive that member came out of. A row whose digest is of a member carries the digest of the bytes the primary serves beside it.",
		[ci_tools, key_line(row, "primary_member"), name_of(i), one_line(member)],
	)
}

problems contains {"at": [3, i, 2], "msg": msg} if {
	some i in readable
	row := rows[i]
	text(row, "primary_digest") != ""
	text(row, "primary_digest_of") == ""
	msg := sprintf(
		"%s:%d: the %s row carries a primary_digest and no primary_digest_of, so nothing says which bytes that digest is of. A digest that does not say what it is of is how an archive comes to be checked against a binary and called equal.",
		[ci_tools, key_line(row, "primary_digest"), name_of(i)],
	)
}

# A row's primary, mirror_from and second_url hold its version: a row whose version and URL
# disagree installs one version and pins another.
problems contains {"at": [3, i, 3, field], "msg": msg} if {
	some i in readable
	row := rows[i]
	some field in ["primary", "mirror_from", "second_url"]
	url := text(row, field)
	url != ""
	not contains(url, version_of(i))
	msg := sprintf(
		"%s:%d: the %s row's %s is %s and this row's version is %s, which that URL does not hold. A row whose version and URL disagree installs one version and pins another.",
		[ci_tools, key_line(row, field), name_of(i), field, one_line(url), version_of(i)],
	)
}

# A version as this gate reads one inside a member: a dotted run of digits.
version_token := `\p{Nd}+(?:\.\p{Nd}+)+`

tokens(s) := regex.find_n(version_token, s, -1)

# A member that holds a version-shaped token holds the row's own version: the tokens of the
# version are what a member is read against, since the jj row's version carries a suffix its
# member would not.
problems contains {"at": [3, i, 4, field], "msg": msg} if {
	some i in readable
	row := rows[i]
	version := version_of(i)
	own := {version} | {t | some t in tokens(version)}
	some field in member_fields
	member := text(row, field)
	others := [t | some t in tokens(member); not t in own]
	count(others) > 0
	msg := sprintf(
		"%s:%d: the %s row's %s is %s, which holds the version %s, and this row's version is %s. A member is the path inside what this row's address served, so a member at another version is a path that archive does not hold: move this member to %s, or the row to the version its member holds.",
		[ci_tools, key_line(row, field), name_of(i), field, one_line(member), others[0], version, version],
	)
}

# ------------------------------------------------------------- rule 2: the pins
problems contains {"at": [4, bun_pin_path], "msg": msg} if {
	input_read(bun_pin_path).state == "missing"
	msg := sprintf("%s:1: this file is missing, and every bun row of %s carries the version it pins", [bun_pin_path, ci_tools])
}

problems contains {"at": [4, bun_pin_path], "msg": msg} if {
	r := input_read(bun_pin_path)
	r.state in {"unreadable", "undecodable"}
	msg := sprintf(
		"%s:1: this file cannot be read as text (%s), and every bun row of %s carries the version it pins",
		[bun_pin_path, one_line(sprintf("%v", [object.get(r, "error", r.state)])), ci_tools],
	)
}

bun_pin := py_strip(input_read(bun_pin_path).text) if input_read(bun_pin_path).state == "text"

# The lines of a file the base reads with read_text: none where it is missing or not text.
lines_of(path) := input_read(path).lines if input_read(path).state == "text"

problems contains {"at": [4, worker_dockerfile], "msg": msg} if {
	not lines_of(worker_dockerfile)
	input_read(worker_dockerfile)
	msg := sprintf(
		"%s:1: this file is missing or is not readable as text, and the mise, jj and uv rows of %s carry the versions its ARG MISE_VERSION, ARG JJ_TOOL and ARG UV_VERSION pin",
		[worker_dockerfile, ci_tools],
	)
}

problems contains {"at": [4, pulumitest], "msg": msg} if {
	not lines_of(pulumitest)
	input_read(pulumitest)
	msg := sprintf(
		"%s:1: this file is missing or is not readable as text, and the pulumi-docker row of %s carries the version its const DockerPluginVersion pins",
		[pulumitest, ci_tools],
	)
}

# The value the last line matching a pattern captures. A later bare `ARG <name>` re-declares the
# build argument in another stage and carries no value, so it is no match of these patterns.
last_arg(pattern, lines) := values[count(values) - 1] if {
	values := [m[1] | some line in lines; some m in regex.find_all_string_submatch_n(pattern, line, 1)]
	count(values) > 0
} else := ""

arg_pattern(name) := sprintf(`^ARG%s+%s=(%s+)%s*$`, [sp, name, non_sp, sp])

worker_args := ["MISE_VERSION", "MISE_SHA256", "JJ_TOOL", "UV_VERSION", "UV_SHA256"]

worker_arg(name) := last_arg(arg_pattern(name), lines_of(worker_dockerfile))

problems contains {"at": [4, worker_dockerfile, name], "msg": msg} if {
	lines_of(worker_dockerfile)
	some name in worker_args
	worker_arg(name) == ""
	msg := sprintf(
		"%s:1: this file declares no ARG %s=<value>, and a row of %s carries what it pins",
		[worker_dockerfile, name, ci_tools],
	)
}

docker_plugin_pattern := sprintf(`^const%s+DockerPluginVersion%s*=%s*"([^"]*)"%s*$`, [sp, sp, sp, sp])

docker_plugin_version := last_arg(docker_plugin_pattern, lines_of(pulumitest))

problems contains {"at": [4, pulumitest, "const"], "msg": msg} if {
	lines_of(pulumitest)
	docker_plugin_version == ""
	msg := sprintf(
		"%s:1: this file declares no const DockerPluginVersion = \"<version>\", and the pulumi-docker row of %s carries what it pins",
		[pulumitest, ci_tools],
	)
}

# The Quint pairing is the model installer's own helper, ci_tools_check_quint_pairing, which the
# entry runs: its status and its <row>\t<field>\t<message> records are what this reads, so the
# installer and the gate judge one pairing. It is read where the model installer is in the tree
# or a row of the bundle is.
pairing_applies if model_tools_is_dir

pairing_applies if {
	some name in readable_names
	trim_suffix(name, "-aarch64") in {"quint", "quint-evaluator", "apalache"}
}

problems contains {"at": [5, "status"], "msg": msg} if {
	pairing_applies
	r := child("pairing")
	r.status != 0
	msg := sprintf("%s:1: cannot check the Quint release pairing: %s", [ci_tools, py_strip(r.stderr)])
}

problems contains {"at": [5, "output"], "msg": msg} if {
	pairing_applies
	r := child("pairing")
	r.status == 0
	not r.stdout_utf8
	msg := sprintf("%s:1: cannot check the Quint release pairing: %s printed records that are not UTF-8", [ci_tools, helper])
}

pairing_records := splitlines(child("pairing").stdout) if child("pairing").stdout_utf8

problems contains {"at": [5, k], "msg": msg} if {
	pairing_applies
	child("pairing").status == 0
	some k, record in pairing_records
	parts := split(record, "\t")
	count(parts) < 3
	msg := sprintf(
		"%s:1: cannot check the Quint release pairing: %s printed %s, which is not a <row>\\t<field>\\t<message> record",
		[ci_tools, helper, one_line(record)],
	)
}

problems contains {"at": [5, k], "msg": msg} if {
	pairing_applies
	child("pairing").status == 0
	some k, record in pairing_records
	parts := split(record, "\t")
	count(parts) >= 3
	message := concat("\t", array.slice(parts, 2, count(parts)))
	msg := sprintf("%s:%d: %s", [ci_tools, pairing_line(parts[0], parts[1]), message])
}

pairing_line(name, field) := l if {
	l := key_line(row_of_name(name), field)
	l != 0
} else := key_line(root, "tools")

# render-nats.sh is read only where a helm row exists: a tree that holds no helm row holds no
# version that file decides.
problems contains {"at": [6, render_nats], "msg": msg} if {
	"helm" in readable_names
	not lines_of(render_nats)
	input_read(render_nats)
	msg := sprintf(
		"%s:1: this file is missing or is not readable as text, and the helm row of %s carries the version its HELM= line pins",
		[render_nats, ci_tools],
	)
}

helm_pattern := sprintf(`^HELM=["']?(helm\.sh/helm/v\p{Nd}+/cmd/helm@v[^%s"']+)["']?%s*$`, [space_class, sp])

helm_module := last_arg(helm_pattern, lines_of(render_nats)) if "helm" in readable_names

helm_version := after_last(helm_module, "@v")

problems contains {"at": [6, render_nats, "line"], "msg": msg} if {
	lines_of(render_nats)
	helm_module == ""
	msg := sprintf(
		"%s:1: this file declares no HELM=helm.sh/helm/v<major>/cmd/helm@v<version> line, and the helm row of %s carries what it pins",
		[render_nats, ci_tools],
	)
}

row_pin_problem(i, msg) := {"at": [7, i, msg], "msg": msg}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	startswith(name_of(i), "bun-")
	bun_pin != ""
	version_of(i) != bun_pin
	msg := sprintf(
		"%s:%d: the %s row's version is %s and %s pins %s. Every job installs the version that file pins, so this row pins the digest of a Bun no job runs. Raising Bun takes two commits, unlike raising any other tool here: the new oven/bun row of %s first, then %s, the ARG BUN_VERSION default of %s and every FROM on the row it leaves, and the three bun-* rows of this file move in that second commit, with %s. No call site moves, because a call site names a row rather than a version; that is also why a second row of this tool would have no name one could use.",
		[ci_tools, key_line(rows[i], "version"), name_of(i), version_of(i), bun_pin_path, bun_pin, ci_images, bun_pin_path, worker_dockerfile, bun_pin_path],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "mise"
	declared := worker_arg("MISE_VERSION")
	declared != ""
	wanted := trim_prefix(declared, "v")
	version_of(i) != wanted
	msg := sprintf(
		"%s:%d: the mise row's version is %s and %s pins ARG MISE_VERSION=%s, which is %s without its leading v. .github/actions/install-mise installs the row's mise and the worker image installs the ARG's, and they are one tool.",
		[ci_tools, key_line(rows[i], "version"), version_of(i), worker_dockerfile, declared, wanted],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "mise"
	declared := worker_arg("MISE_SHA256")
	declared != ""
	text(rows[i], "digest") != declared
	msg := sprintf(
		"%s:%d: the mise row's digest is %s and %s pins ARG MISE_SHA256=%s. Both check the same binary, so one of the two admits bytes the other refuses.",
		[ci_tools, key_line(rows[i], "digest"), text(rows[i], "digest"), worker_dockerfile, declared],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "jj"
	declared := worker_arg("JJ_TOOL")
	declared != ""
	wanted := after_last(declared, "@")
	version_of(i) != wanted
	msg := sprintf(
		"%s:%d: the jj row's version is %s and %s pins ARG JJ_TOOL=%s, whose version is %s. .github/actions/install-jj installs the tool spec that ARG names and checks it against this row.",
		[ci_tools, key_line(rows[i], "version"), version_of(i), worker_dockerfile, declared, wanted],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "uv"
	declared := worker_arg("UV_VERSION")
	declared != ""
	version_of(i) != declared
	msg := sprintf(
		"%s:%d: the uv row's version is %s and %s pins ARG UV_VERSION=%s. The image's own toolchain stage builds uv from that ARG and .github/actions/install-uv installs this row, and they are one tool: move this row to the ARG's version, or the ARG to the row's.",
		[ci_tools, key_line(rows[i], "version"), version_of(i), worker_dockerfile, declared],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "uv"
	declared := worker_arg("UV_SHA256")
	declared != ""
	primary_digest := text(rows[i], "primary_digest")
	primary_digest != declared
	shown := one_line(primary_digest)
	msg := sprintf(
		"%s:%d: the uv row's primary_digest is %s and %s pins ARG UV_SHA256=%s. Both are the digest of the tarball that release serves, so one of the two admits bytes the other refuses: move this row's primary_digest to the ARG's value, or the ARG to the row's.",
		[ci_tools, key_line(rows[i], "primary_digest"), or_empty(shown), worker_dockerfile, declared],
	)
}

or_empty(s) := s if s != ""

else := "empty"

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "pulumi-docker"
	docker_plugin_version != ""
	version_of(i) != docker_plugin_version
	msg := sprintf(
		"%s:%d: the pulumi-docker row's version is %s and %s pins const DockerPluginVersion = \"%s\". The envoy-infra live tests install the plugin this row names at the version that constant holds: move this row to the constant's version, or the constant to the row's.",
		[ci_tools, key_line(rows[i], "version"), version_of(i), pulumitest, docker_plugin_version],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "helm"
	helm_version != ""
	version_of(i) != helm_version
	msg := sprintf(
		"%s:%d: the helm row's version is %s and %s pins HELM=%s, whose version is %s. The render runs an installed helm only where it answers v%s, and .github/actions/install-helm installs this row's, so the render passes this row's helm over and builds its own with go run: move this row to the HELM= line's version, or that line to the row's.",
		[ci_tools, key_line(rows[i], "version"), version_of(i), render_nats, helm_module, helm_version, helm_version],
	)
}

# A row named <tool>-aarch64 is the arm64 build of the <tool> row and carries its version; the
# bun rows answer to .bun-version instead.
problems contains row_pin_problem(i, msg) if {
	some i in readable
	name := name_of(i)
	endswith(name, "-aarch64")
	not startswith(name, "bun-")
	base_name := trim_suffix(name, "-aarch64")
	not base_name in readable_names
	msg := sprintf(
		"%s:%d: the %s row is the arm64 build of a %s row this file does not hold. An -aarch64 row carries the version of the row of its base name, which is what holds it to a pin, so this one answers to none: add the %s row beside it, or name this row after the tool it is.",
		[ci_tools, key_line(rows[i], "name"), name, base_name, base_name],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name := name_of(i)
	endswith(name, "-aarch64")
	not startswith(name, "bun-")
	base_name := trim_suffix(name, "-aarch64")
	base_version := text(row_of_name(base_name), "version")
	version_of(i) != base_version
	msg := sprintf(
		"%s:%d: the %s row's version is %s and the %s row's is %s. The jobs on ubuntu-24.04-arm install this row and the jobs on ubuntu-24.04 that one, and they are one release of one tool: move the two rows together.",
		[ci_tools, key_line(rows[i], "version"), name, version_of(i), base_name, base_version],
	)
}

# ------------------------------------------------------------- rule 3: the addresses
# This repository's own release assets are bytes it publishes and installs nowhere, and
# .github/scripts/repo-paths.sh is the one place its own addresses are derived. The entry runs it
# with GITHUB_REPOSITORY taken out of its environment: this gate reads the tree alone, so the
# name it compares against is the one the tree carries, not the one a fork's runner was handed.
own_url_answer := py_strip(child("repo-paths").stdout) if {
	r := child("repo-paths")
	r.status == 0
	r.stdout_utf8
	r.stderr_utf8
}

problems contains fatal("repo-paths", msg) if {
	r := child("repo-paths")
	r.status != 0
	msg := sprintf(
		"%s did not answer plugin_download_url (it exited %d: %s), and this gate allows a release-asset URL of this repository's own by reading that answer. Without it every rule below would judge this repository's own published address as a fetch.",
		[repo_paths, r.status, one_line(r.stderr)],
	)
}

problems contains fatal("repo-paths", msg) if {
	r := child("repo-paths")
	r.status == 0
	not own_url_answer
	msg := sprintf(
		"%s answered plugin_download_url with output that is not UTF-8, so this gate cannot read this repository's own name out of it.",
		[repo_paths],
	)
}

problems contains fatal("repo-paths", msg) if {
	url := own_url_answer
	not asset_at(url)
	msg := sprintf(
		"%s answered plugin_download_url with %s, which is not a GitHub release-asset address, so this gate cannot read this repository's own name out of it.",
		[repo_paths, one_line(url)],
	)
}

own_repository := fold(asset_at(own_url_answer))

# The rules below the gate's own name are judged only where that name is known, as the gate
# stopped where it was not.
row_addresses := [[i, k, field, side] |
	some i in readable
	some k, [field, side] in [["primary", "primary_source"], ["mirror_from", ""], ["second_url", "second_source"]]
]

# Every row's address a file may name, every entry's url, and the npm tarball each npm row
# derives, which is the URL .github/scripts/ci-tools.sh builds for that row.
allowed contains url if {
	some [i, _, field, _] in row_addresses
	url := text(rows[i], field)
	url != ""
}

allowed contains url if {
	some j in declines
	url := text(entries[j], "url")
}

allowed contains derived if {
	some i in readable
	npm_package := text(rows[i], "npm_package")
	npm_package != ""
	derived := sprintf("%s/%s/-/%s-%s.tgz", [npm_base, npm_package, after_last(npm_package, "/"), version_of(i)])
}

covered_scopes contains scope if {
	some i in readable
	scope := split(text(rows[i], "npm_package"), "/")[0]
	startswith(scope, "@")
}

# The repositories the rows cover, keyed casefolded as github.com reads an owner and a
# repository, each with the first row's field that put it there, which a refusal names.
repository_claims contains [fold(repo), [i, k], sprintf("the %s row's %s", [name_of(i), field])] if {
	some [i, k, field, _] in row_addresses
	repo := asset_at(text(rows[i], field))
}

repository_claims contains [fold(bun_repository), [i, 3], sprintf("the %s row", [name_of(i)])] if {
	some i in readable
	startswith(name_of(i), "bun-")
}

row_repositories[repo] := claim[2] if {
	some repo in {c[0] | some c in repository_claims}
	first := min({c[1] | some c in repository_claims; c[0] == repo})
	some claim in repository_claims
	claim[0] == repo
	claim[1] == first
}

# The download hosts: the host urllib.parse reads in each address whose side is written in a URL
# word that is not github-release, keyed lower-case as a host is read, with the first row's field
# that named it.
host_claims contains [host, [i, k], sprintf("the %s row's %s", [name_of(i), field])] if {
	some [i, k, field, side] in row_addresses
	side != ""
	text(rows[i], side) in url_sources
	host := fields_of(rows[i])[field].hostname
	is_string(host)
	host != ""
}

problems contains {"at": [8, i, field], "msg": msg} if {
	some [i, _, field, side] in row_addresses
	side != ""
	text(rows[i], side) in url_sources
	error := fields_of(rows[i])[field].hostname_error
	msg := sprintf(
		"%s:%d: the %s row's %s is %s, which urllib.parse cannot read as an address (%s), so this gate cannot name the host its source serves from",
		[ci_tools, key_line(rows[i], field), name_of(i), field, one_line(text(rows[i], field)), error],
	)
}

download_hosts[host] := claim[2] if {
	some host in {c[0] | some c in host_claims}
	first := min({c[1] | some c in host_claims; c[0] == host})
	some claim in host_claims
	claim[0] == host
	claim[1] == first
}

# Go's QuoteMeta, with the Turkic i read as Python's IGNORECASE reads it.
quote_host(host) := strings.replace_n(
	{
		"\\": "\\\\", ".": "\\.", "+": "\\+", "*": "\\*", "?": "\\?", "(": "\\(", ")": "\\)",
		"|": "\\|", "[": "\\[", "]": "\\]", "{": "\\{", "}": "\\}", "^": "\\^", "$": "\\$",
		"i": turkic_i, "I": turkic_i, "ı": turkic_i, "İ": turkic_i,
	},
	host,
)

# One pattern over every download host a row names, read under the same start guard, so a host
# whose text merely ends in one of these, and one laid under another host's path, are no match.
download_body := sprintf(`((?i:%s)\.?)(?::(?:80|443))?/[^%s]*`, [concat("|", [quote_host(h) | some h in sort(object.keys(download_hosts))]), stop_class]) if {
	count(download_hosts) > 0
}

# The files rule 3 reads: every file under .github/ that decoded, but this manifest, which
# declares addresses and fetches nothing, and the files whose name holds .test..
reach contains i if {
	some i, f in doc.files
	f.state == "text"
	f.path != ci_tools
	not contains(basename(f.path), fixture_mark)
}

# Rule 3's npm half claims every *.yml and *.yaml under .github/actions/ and .github/workflows/
# and nothing else, for the measured reason the entry's header gives.
npm_reach contains i if {
	some i in reach
	path := doc.files[i].path
	some suffix in [".yml", ".yaml"]
	endswith(path, suffix)
	some directory in [".github/actions/", ".github/workflows/"]
	startswith(path, directory)
}

# Each sweep below runs over the files that hold a literal every match of its pattern holds,
# which decides nothing but how long the sweep takes: the release-asset path, the API's path,
# the npm registry's host, and a stretch of each download host.
sweeps contains [i, "asset", asset_body] if {
	some i in reach
	some literal in ["/releases/download/", "/releases/latest/download/"]
	contains(doc.files[i].text, literal)
}

sweeps contains [i, "api", api_body] if {
	some i in reach
	contains(doc.files[i].text, "/repos/")
	contains(doc.files[i].text, "/releases/assets/")
}

sweeps contains [i, "download", download_body] if {
	count(download_hosts) > 0
	some i in reach
	may_name_a_host(i)
}

# The longest stretch of an ASCII host that holds none of i, k and s, the letters another
# character folds to under IGNORECASE: a match of that host holds this stretch in lower case.
host_literal(host) := literal if {
	regex.match(`^[\x00-\x7f]*$`, host)
	stretches := regex.split(`[iks]`, lower(host))
	longest := max({count(s) | some s in stretches})
	longest > 0
	literal := sort([s | some s in stretches; count(s) == longest])[0]
}

host_literals[host] := host_literal(host) if some host, _ in download_hosts

# A host with no such stretch is swept for in every file.
may_name_a_host(_) if {
	some host, _ in download_hosts
	not host_literals[host]
}

may_name_a_host(i) if {
	lowered := lower(doc.files[i].text)
	some literal in host_literals
	contains(lowered, literal)
}

found contains {"file": i, "offset": a.offset, "kind": kind, "line": a.line, "url": trim_right(a.url, ",);"), "what": sprintf("a release asset of %s", [a.group]), "repository": a.group} if {
	own_repository
	some [i, kind, body] in sweeps
	kind in {"asset", "api"}
	some h in hits(sweep(body), doc.files[i].text)
	a := address(h)
}

found contains {"file": i, "offset": h.offset, "kind": "npm", "line": h.breaks + 1, "url": trim_right(h.groups[0], ",);"), "what": sprintf("an npm package under %s", [scope]), "repository": null} if {
	own_repository
	some i in npm_reach
	contains(doc.files[i].text, "registry.npmjs.org")
	some h in hits(npm_url, doc.files[i].text)
	scope := split(h.groups[1], "/")[0]
	scope in covered_scopes
}

found contains {"file": i, "offset": a.offset, "kind": "download", "line": a.line, "url": trim_right(a.url, ",);"), "what": sprintf("a download from %s", [host]), "repository": null, "host": host} if {
	own_repository
	some [i, "download", body] in sweeps
	some h in hits(sweep(body), doc.files[i].text)
	a := address(h)
	host := lower(a.group)
}

own_address(f) if {
	f.repository != null
	fold(f.repository) == own_repository
}

named contains f if {
	some f in found
	not own_address(f)
	f.url in allowed
}

kind_remedies := {
	"asset": [asset_remedy, asset_built_remedy],
	"api": [asset_remedy, asset_built_remedy],
	"npm": [npm_remedy, npm_built_remedy],
	"download": [download_remedy, npm_built_remedy],
}

reason_of(f) := download_reason(named_by(f.host)) if f.kind == "download"

else := asset_reason

named_by(host) := name if name := download_hosts[trim_right(host, ".")]

else := "a row of this manifest"

problems contains {"at": [9, f.file, f.offset, f.kind], "msg": msg} if {
	some f in found
	not own_address(f)
	not f.url in allowed
	contains(f.url, "$")
	msg := sprintf(
		"%s:%d: this file builds the address of %s (%s). A row of %s is the one place a tool asset's address is written, and a built URL cannot be compared with a row. %s",
		[doc.files[f.file].path, f.line, f.what, one_line(f.url), ci_tools, kind_remedies[f.kind][1]],
	)
}

problems contains {"at": [9, f.file, f.offset, f.kind], "msg": msg} if {
	some f in found
	not own_address(f)
	not f.url in allowed
	not contains(f.url, "$")
	msg := sprintf(
		"%s:%d: this file fetches %s at %s, and no row of %s names that URL. %s %s",
		[doc.files[f.file].path, f.line, f.what, one_line(f.url), ci_tools, reason_of(f), kind_remedies[f.kind][0]],
	)
}

# ------------------------------------------------------------- rule 4: short references
# A tool blob is read at the full blobs/sha256: URL the helper builds. Written as a registry
# reference instead, its digest would meet rule 6 of .github/scripts/check-ci-images.sh. The
# sweep reads every file under .github/ that decoded but .github/ci-images.yaml, this manifest
# included; a reference two rows share names the last of them.
short_references[reference] := name_of(last) if {
	some reference in {sprintf("%s@sha256:%s", [registry, text(rows[i], "digest")]) | some i in readable}
	last := max({i | some i in readable; sprintf("%s@sha256:%s", [registry, text(rows[i], "digest")]) == reference})
}

swept contains i if {
	some i, f in doc.files
	f.state == "text"
	f.path != ci_images
}

problems contains {"at": [9, i, offset, "short"], "msg": msg} if {
	own_repository
	some i in swept
	contains(doc.files[i].text, sprintf("%s@sha256:", [registry]))
	some reference, name in short_references
	contains(doc.files[i].text, reference)
	offset := indexof(doc.files[i].text, reference)
	line := strings.count(substring(doc.files[i].text, 0, offset), "\n") + 1
	msg := sprintf(
		"%s:%d: this file names the %s row's blob as %s, a registry reference. Rule 6 of .github/scripts/check-ci-images.sh refuses a reference of this shape whose digest no row of %s holds, so this one fails that gate for the wrong reason. A tool blob is read at the full blobs/sha256: URL %s builds from the row.",
		[doc.files[i].path, line, name, reference, ci_images, helper],
	)
}

# ----------------------------------------- the files the sweep reads, and the ones it cannot
# A file that does not decode as UTF-8 is named in the summary rather than read; one that cannot
# be opened at all is refused, since the sweep would claim a reach it did not have.
problems contains {"at": [9, i, 0, "unreadable"], "msg": msg} if {
	some i, f in doc.files
	f.state == "unreadable"
	msg := sprintf("%s: this file under .github cannot be read (%s), so neither rule 3 nor rule 4 read it", [f.path, one_line(sprintf("%v", [object.get(f, "error", "")]))])
}

problems contains preparation(sprintf("%v", [object.get(f, "path", f)]), sprintf("the collector carries a record of %v, which is not a read of a file under .github", [object.get(f, "path", f)])) if {
	some f in doc.files
	is_object(f)
	not well_formed_file(f)
}

well_formed_file(f) if {
	well_formed_read(f)
	startswith(f.path, ".github/")
}

recorded_paths := sort([f.path | some f in doc.files; is_object(f); is_string(f.path)])

recorded := {path | some path in recorded_paths}

problems contains preparation(path, sprintf("the collector carries more than one record of %s", [path])) if {
	some k, path in recorded_paths
	k > 0
	recorded_paths[k - 1] == path
}

# find's listing of .github/ against the walk's records: a file one of them omits is a file no
# rule read, however the other came to hold it.
nul_fields(text) := array.slice(fields, 0, count(fields) - 1) if {
	endswith(text, "\u0000")
	fields := split(text, "\u0000")
} else := [] if text == ""

listed := {path | some path in nul_fields(child("inventory").stdout)}

problems contains preparation("inventory", sprintf("find exited %d listing .github: %s", [r.status, one_line(r.stderr)])) if {
	r := child("inventory")
	r.status != 0
}

problems contains preparation("inventory", "find's listing of .github is not NUL-terminated") if {
	r := child("inventory")
	r.stdout != ""
	not endswith(r.stdout, "\u0000")
}

problems contains preparation(path, sprintf("find lists %s, and the collector carries no record of it", [path])) if {
	child("inventory").status == 0
	some path in listed
	not path in recorded
}

problems contains preparation(f.path, sprintf("the collector carries %s, which find does not list", [f.path])) if {
	child("inventory").status == 0
	some f in doc.files
	not f.path in listed
}

# ------------------------------------------------- the declines: shape, then each rule
declared_urls := [[j, text(entries[j], "url")] | some j in entry_shaped; asset_whole(text(entries[j], "url"))]

problems contains {"at": [2, j], "msg": msg} if {
	some j in entry_shaped
	url := text(entries[j], "url")
	not asset_whole(url)
	msg := sprintf(
		"%s:%d: this %s entry's url is %s, which is not a GitHub release-asset address. An entry declines one such URL, written exactly as the file that fetches it writes it.",
		[ci_tools, key_line(entries[j], "url"), no_second_source, one_line(url)],
	)
}

first_declining(url) := min({j | some [j, u] in declared_urls; u == url})

problems contains {"at": [2, j], "msg": msg} if {
	some [j, url] in declared_urls
	earlier := first_declining(url)
	earlier != j
	msg := sprintf(
		"%s:%d: this URL is also declined by the %s entry on line %d, and two entries for one URL carry two reasons a reader must choose between. Keep one.",
		[ci_tools, key_line(entries[j], "url"), no_second_source, key_line(entries[earlier], "url")],
	)
}

declines contains j if {
	some [j, url] in declared_urls
	first_declining(url) == j
}

decline_repository(j) := asset_whole(text(entries[j], "url"))

written contains j if {
	some j in declines
	some i in reach
	contains(doc.files[i].text, text(entries[j], "url"))
}

decline_problem(j, k, msg) := {"at": [10, j, k], "msg": msg}

problems contains decline_problem(j, 0, msg) if {
	own_repository
	some j in declines
	not j in written
	msg := sprintf(
		"%s:%d: no file under .github writes %s, so this entry declines a second source for an install that is no longer here. Delete the entry, or correct its url to the text the file that fetches those bytes writes.",
		[ci_tools, key_line(entries[j], "url"), one_line(text(entries[j], "url"))],
	)
}

pinned(j) := pin_of(text(entries[j], "pinned_in"))

pin_text(j) := pinned(j).text if pinned(j).state == "text"

# Its pinned_in is neither this manifest nor a fixture: the entry's own digest: line is in the
# manifest and a fixture's digests are fed to a gate, so either would satisfy the rules below
# while nothing a job runs checked the bytes.
pinned_where_nothing_checks(j) if pinned(j).path == ci_tools

pinned_where_nothing_checks(j) if contains(pinned(j).name, fixture_mark)

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	pinned_where_nothing_checks(j)
	msg := sprintf(
		"%s:%d: this entry names %s as the file that pins these bytes, and that file fetches nothing and checks nothing, so it cannot be what pins them. Name the file whose install of these bytes checks the digest — the workflow, action or Dockerfile a job runs.",
		[ci_tools, key_line(entries[j], "pinned_in"), pinned(j).path],
	)
}

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	not pinned_where_nothing_checks(j)
	not pin_text(j)
	msg := sprintf(
		"%s:%d: this entry names %s as the file that pins these bytes, and that file is missing or is not readable as text. A URL with one source is pinned by a digest some file checks, or nothing holds it to anything.",
		[ci_tools, key_line(entries[j], "pinned_in"), pinned(j).path],
	)
}

digest_unpinned(j) if {
	pinned_text := pin_text(j)
	not contains(pinned_text, text(entries[j], "digest"))
}

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	not pinned_where_nothing_checks(j)
	digest_unpinned(j)
	msg := sprintf(
		"%s:%d: this entry's digest %s does not occur in %s, the file it names as the pin, so nothing checks the bytes this entry declines a second source for. One source never means no checksum.",
		[ci_tools, key_line(entries[j], "digest"), text(entries[j], "digest"), pinned(j).path],
	)
}

# A file named as Docker names a build file: `<x>.Dockerfile`, `Dockerfile.<x>` or plain
# `Dockerfile`, the three forms this repository's Dockerfiles take.
is_dockerfile(name) if name == "Dockerfile"

is_dockerfile(name) if startswith(name, "Dockerfile.")

is_dockerfile(name) if endswith(name, ".Dockerfile")

arg_line := sprintf(`^ARG%s+([%s]+)=(%s+)%s*$`, [sp, word_class, non_sp, sp])

pinned_as_form := sprintf(`^ARG%s+([%s]+)$`, [sp, word_class])

pin_checked(j) if {
	not pinned_where_nothing_checks(j)
	pin_text(j)
	not digest_unpinned(j)
}

# The ARG lines of the pin that hold the entry's digest, by line number.
holders(j) := [[n + 1, m[1]] |
	some n, line in pinned(j).lines
	some m in regex.find_all_string_submatch_n(arg_line, line, 1)
	m[2] == text(entries[j], "digest")
]

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	pin_checked(j)
	text(entries[j], "pinned_as") == ""
	is_dockerfile(pinned(j).name)
	found := holders(j)
	msg := sprintf(
		"%s:%d: this entry names %s, a Dockerfile, as the file that pins these bytes, and carries no `pinned_as: ARG <NAME>`. A Dockerfile checks a digest it holds as a build argument, and without that argument's name this gate can only find the digest somewhere in the file, which a comment that kept it after the ARG moved also satisfies. %s",
		[ci_tools, key_line(entries[j], "pinned_in"), pinned(j).path, holder_remedy(j, found)],
	)
}

holder_remedy(j, found) := sprintf(
	"%s:%d holds it as ARG %s: add `pinned_as: ARG %s` to this entry.",
	[pinned(j).path, found[count(found) - 1][0], found[count(found) - 1][1], found[count(found) - 1][1]],
) if count(found) > 0

else := sprintf(
	"No ARG line of %s holds %s: declare the digest the install checks as an ARG of that file, and name it in `pinned_as`.",
	[pinned(j).path, text(entries[j], "digest")],
)

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	pin_checked(j)
	pinned_as := text(entries[j], "pinned_as")
	pinned_as != ""
	not regex.match(pinned_as_form, pinned_as)
	msg := sprintf(
		"%s:%d: this entry's pinned_as is %s, and the one form it takes is `ARG <NAME>`, the build argument of %s whose value is this entry's digest.",
		[ci_tools, key_line(entries[j], "pinned_as"), one_line(pinned_as), pinned(j).path],
	)
}

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	pin_checked(j)
	pinned_as := text(entries[j], "pinned_as")
	arg := regex.find_all_string_submatch_n(pinned_as_form, pinned_as, 1)[0][1]
	value := last_arg(arg_pattern(arg), pinned(j).lines)
	value != text(entries[j], "digest")
	msg := sprintf(
		"%s:%d: this entry's digest is %s and %s pins %s=%s. The install checks the bytes against that ARG, so one of the two admits bytes the other refuses: move this digest to the ARG's value, or the ARG to this digest.",
		[ci_tools, key_line(entries[j], "digest"), text(entries[j], "digest"), pinned(j).path, pinned_as, or_no_arg(value)],
	)
}

or_no_arg(value) := value if value != ""

else := "(no such ARG)"

# No row already covers its repository, compared without regard to case because github.com
# reads an owner and a repository that way, so a decline never bypasses a tool that has a
# second source.
problems contains decline_problem(j, 2, msg) if {
	own_repository
	some j in declines
	repository := decline_repository(j)
	covered_by := row_repositories[fold(repository)]
	msg := sprintf(
		"%s:%d: %s already covers %s, so this tool has a second source and its call site reads it with %s. An entry declines a URL nothing else serves; delete this one and fetch the bytes from the row.",
		[ci_tools, key_line(entries[j], "url"), covered_by, repository, helper],
	)
}

# Its why is a sentence rather than a placeholder. Whether that reason is TRUE is the reviewer's
# judgement and no gate's.
problems contains decline_problem(j, 3, msg) if {
	own_repository
	some j in declines
	why := one_line(text(entries[j], "why"))
	vacant(why)
	msg := sprintf(
		"%s:%d: this entry's why is %s, which says nothing a reader could act on. Write at least %d characters naming which second source was looked for, why there is none today, and what building one would take. Whether that reason is true is the reviewer's judgement and not this gate's, which is why it has to be readable.",
		[ci_tools, key_line(entries[j], "why"), why, reason_minimum],
	)
}

vacant(why) if lower(trim(why, " .")) in reason_placeholders

vacant(why) if count(why) < reason_minimum

# ------------------------------------------------------------- the verdict
deny contains problem if some problem in problems

# The middle clause counts installs, not addresses: this manifest is not among the files rule 3
# reads, so a row's own URL and an entry's own url are no part of it. A file that did not decode
# is named at the end, and the clause is absent where there is none.
unread := [f.path | some f in doc.files; f.state in {"undecodable", "missing"}]

unread_clause := "" if count(unread) == 0

else := sprintf("; %d file(s) under .github are not valid UTF-8, so neither rule read them: %s", [count(unread), concat(", ", unread)])

summary := sprintf(
	"%s holds %d row(s), each agreeing with the pin that installs it, and %d %s %s; %d tool URL(s) fetched by the %d file(s) under .github that rule 3 reads, this manifest not among them, name one of those; of %d file(s) under .github swept, none names a tool blob by a registry reference%s",
	[ci_tools, count(readable), count(declines), no_second_source, entry_word, count(named), count(reach), count(swept), unread_clause],
)

entry_word := "entry" if count(declines) == 1

else := "entries"

warn contains summary if {
	valid_document
	count(problems) == 0
}
