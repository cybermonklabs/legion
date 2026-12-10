package main

import rego.v1

# The native manifest/Dockerfile gate. Static shape lives in .github/ci-tools.schema.json;
# these native class guards also prevent disagreements between the YAML readers from passing.
# .github/scripts/ci-tools-inputs.sh supplies the original bytes, the scan inventory and the
# process facts in data.ci_tools_context.
# Source locations are manifest JSON pointers or lines measured from original raw text.
# Quint pairing is implemented only in the separately loaded ci_tools.pairing namespace.

ci_tools := ".github/ci-tools.yaml"

ci_images := ".github/ci-images.yaml"

bun_pin_path := ".bun-version"
bazel_pin_path := ".bazelversion"


worker_dockerfile := "packages/daemon/docker/worker.Dockerfile"

pulumitest := "packages/envoy/infra/internal/pulumitest/pulumitest.go"

render_nats := "packages/envoy/loadtest/cluster/render-nats.sh"

helper := ".github/scripts/ci-tools.sh"

repo_paths := ".github/scripts/repo-paths.sh"

no_second_source := "no_second_source"

entry_required := ["url", "digest", "pinned_in", "why"]

entry_fields := concat(", ", entry_required)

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

# str.rpartition(sep)[2]: what follows the last sep, or the whole text where it holds none.
after_last(s, sep) := parts[count(parts) - 1] if parts := split(s, sep)

# ----------------------------------------------------------- native identities and classes
preparation(at, message) := {"at": [0, at], "msg": sprintf("preparation error: %s", [message])}
fatal(at, message) := {"at": [1, at], "msg": sprintf("::error file=%s::%s", [ci_tools, message])}

native_records(path) := [e | is_array(input); some e in input; is_object(e); object.get(e, "path", null) == path]
manifest_records := native_records(ci_tools)
worker_records := native_records(worker_dockerfile)
root := manifest_records[0].contents if { count(manifest_records) == 1; is_object(manifest_records[0].contents) }
worker := worker_records[0].contents if { count(worker_records) == 1; is_array(worker_records[0].contents) }

problems contains preparation("input", "expected native Conftest combined input") if not is_array(input)
problems contains preparation(path, sprintf("%s: expected exactly one native input identity, found %d", [path,count(found)])) if {
	some path in {ci_tools,worker_dockerfile}
	found := native_records(path)
	count(found) != 1
}
problems contains preparation(ci_tools, sprintf("%s: expected one native object manifest", [ci_tools])) if {
	count(manifest_records) == 1
	not is_object(manifest_records[0].contents)
}
problems contains preparation(worker_dockerfile, sprintf("%s: expected a native Dockerfile instruction array", [worker_dockerfile])) if {
	count(worker_records) == 1
	not is_array(worker_records[0].contents)
}
native_instruction(ins) if {
	is_object(ins)
	is_string(ins.Cmd)
	is_array(ins.Value)
	every value in ins.Value { is_string(value) }
}
problems contains preparation([worker_dockerfile,i], sprintf("%s instruction %d: malformed native instruction", [worker_dockerfile,i])) if {
	some i, ins in worker
	not native_instruction(ins)
}

fields_of(node) := node if is_object(node) else := {}
text(node, name) := py_strip(value) if { value := fields_of(node)[name]; is_string(value) } else := ""
items_of(value) := value if is_array(value) else := []
rows := items_of(root.tools)
pins := items_of(object.get(root,"pins",[]))
named_pins := {i | some i, pin in pins; text(pin,"name") != ""}
first_pin(name) := min({i | some i in named_pins; text(pins[i],"name") == name})
unique_pins := {i | some i in named_pins; first_pin(text(pins[i],"name")) == i; not text(pins[i],"name") in readable_names}
entries := items_of(object.get(root,no_second_source,[]))
registry := text(root,"registry")
named_rows contains i if { some i, row in rows; text(row,"name") != "" }
name_of(i) := text(rows[i],"name")
first_of_name(name) := min({i | some i in named_rows; name_of(i) == name})
readable contains i if { some i in named_rows; first_of_name(name_of(i)) == i }
readable_names := {name_of(i) | some i in readable}
row_of_name(name) := rows[first_of_name(name)] if name in readable_names
row_line(i) := sprintf("/tools/%d",[i])
version_of(i) := text(rows[i],"version")
tool_key(i, field) := sprintf("/tools/%d/%s",[i,field])
entry_key(j, field) := sprintf("/no_second_source/%d/%s",[j,field])

nonblank(value) if { is_string(value); py_strip(value) != "" }
optional_text(value) if value == null
optional_text(value) if is_string(value)
digest(value) if { is_string(value); regex.match(`^[0-9a-f]{64}$`,py_strip(value)) }
optional_digest(value) if value == null
optional_digest(value) if { is_string(value); py_strip(value) == "" }
optional_digest(value) if digest(value)
max_time(value) if { is_number(value); value != 0 }
max_time(value) if nonblank(value)
address_sources := url_sources | {"github-release"}
second_sources := address_sources | {"ghcr-mirror","npm"}
row_required := {"name","version","digest","digest_of","primary_source","primary","primary_digest","primary_digest_of","primary_member","second_source","max_time"}
row_text := {"name","version","digest_of","mirror_from","npm_package","npm_member","second_url","pairing_read_from","evaluator_version","apalache_version"}
row_optional_text := {"primary","primary_digest_of","primary_member","mirror_member","second_member"}
source_fields := {"ghcr-mirror":{"mirror_from","mirror_member"},"npm":{"npm_package","npm_member"}}
required_for(row) := fields if fields := source_fields[row.second_source] else := {"second_url","second_member"} if row.second_source in address_sources else := set()
class_valid(field,value) if { field in row_text; nonblank(value) }
class_valid(field,value) if { field in row_optional_text; optional_text(value) }
class_valid("digest",value) if digest(value)
class_valid("primary_digest",value) if optional_digest(value)
class_valid("primary_source",value) if value in address_sources
class_valid("second_source",value) if value in second_sources
class_valid("max_time",value) if max_time(value)
declared_fields := row_text | row_optional_text | {"digest","primary_digest","primary_source","second_source","max_time"}

problems contains fatal("registry", "/registry: expected a nonblank string") if { root; not nonblank(object.get(root,"registry",null)) }
problems contains fatal("tools", "/tools: expected a nonempty native array") if { root; not is_array(object.get(root,"tools",null)) }
problems contains fatal("tools", "/tools: expected a nonempty native array") if { root; is_array(root.tools); count(root.tools) == 0 }
problems contains fatal("declines", "/no_second_source: expected null or a native array") if {
	root
	value := object.get(root,no_second_source,null)
	value != null
	not is_array(value)
}
problems contains fatal(["row",i],sprintf("/tools/%d: expected an object row",[i])) if { some i, row in rows; not is_object(row) }
problems contains fatal(["class",i,field],sprintf("/tools/%d/%s: invalid native value class",[i,field])) if {
	some i, row in rows
	is_object(row)
	some field in object.keys(row) & declared_fields
	not class_valid(field,object.get(row,field,null))
}
problems contains fatal(["class",i,field],sprintf("/tools/%d/%s: missing required native field",[i,field])) if {
	some i, row in rows
	is_object(row)
	some field in row_required | required_for(row)
	not field in object.keys(row)
}
problems contains fatal(["entry",j],sprintf("/no_second_source/%d: expected an object entry",[j])) if { some j, entry in entries; not is_object(entry) }
problems contains fatal(["entry",j,field],sprintf("/no_second_source/%d/%s: missing field or invalid native value class",[j,field])) if {
	some j, entry in entries
	is_object(entry)
	some field in entry_required
	not entry_class(field,object.get(entry,field,null))
}
entry_class("digest",value) if digest(value)
entry_class(field,value) if { field in {"url","pinned_in","why"}; nonblank(value) }
problems contains fatal(["entry",j,"pinned_as"],sprintf("/no_second_source/%d/pinned_as: expected a string or null",[j])) if {
	some j, entry in entries
	is_object(entry)
	not optional_text(object.get(entry,"pinned_as",null))
}
entry_shaped contains j if { some j, entry in entries; every field in entry_required { nonblank(object.get(fields_of(entry),field,null)) } }
pin_names := {text(entry,"pinned_in") | some entry in entries; text(entry,"pinned_in") != ""}

# ---------------------------------------------------------- original bytes and inventories
context := data.ci_tools_context if is_object(data.ci_tools_context) else := {}
fact_classes := {"ci_file_bytes":"object","ci_scan_paths":"array","ci_scan_listing":"string","ci_own_url":"string","ci_model_tools_present":"boolean","ci_bazel_pin_present":"boolean","ci_pin_is_manifest":"object"}
problems contains preparation(key,sprintf("%s: missing fact or invalid %s value",[key,kind])) if {
	some key, kind in fact_classes
	type_name(object.get(context,key,null)) != kind
}
pin_is_manifest := context.ci_pin_is_manifest if is_object(context.ci_pin_is_manifest) else := {}
problems contains preparation("ci_pin_is_manifest","ci_pin_is_manifest: keys must equal the distinct consumed pinned_in paths") if {
	object.keys(pin_is_manifest) != pin_names
}
problems contains preparation(["ci_pin_is_manifest",path],sprintf("ci_pin_is_manifest: expected boolean for %s",[path])) if {
	some path, value in pin_is_manifest
	not is_boolean(value)
}
file_bytes := context.ci_file_bytes if is_object(context.ci_file_bytes) else := {}
file_paths := object.keys(file_bytes)
scan_paths := context.ci_scan_paths if is_array(context.ci_scan_paths) else := []
model_tools_is_dir if object.get(context,"ci_model_tools_present",null) == true
# Only canonical padded standard base64 passes: the value must equal its own re-encoding, so
# line breaks, missing padding and nonzero trailing bits refuse.
valid_base64(encoded) if {
	is_string(encoded)
	base64.is_valid(encoded)
	base64.encode(base64.decode(encoded)) == encoded
}
# The text of a value that is canonical padded standard base64 of valid UTF-8, undefined for any
# other value: the value must equal the re-encoding of its text after a JSON round trip, which
# replaces invalid UTF-8 and writes none of line breaks, missing padding or nonzero trailing bits.
utf8_text(encoded) := decoded if {
	is_string(encoded)
	base64.is_valid(encoded)
	decoded := base64.decode(encoded)
	base64.encode(json.unmarshal(json.marshal(decoded))) == encoded
}
valid_utf8(encoded) if is_string(utf8_text(encoded))
# Each original path's text, decoded once, including empty text.
decoded_text := {path: decoded | some path, encoded in file_bytes; decoded := utf8_text(encoded)}
bazel_applies if "bazel" in readable_names
bazel_applies if object.get(context,"ci_bazel_pin_present",null) == true
required_paths := {ci_tools,bun_pin_path,worker_dockerfile,pulumitest} | pin_names | {render_nats | "helm" in readable_names} | {bazel_pin_path | bazel_applies}
problems contains preparation(path,concat("; ",array.concat([sprintf("%s: missing or invalid UTF-8 required input",[path])],required_readers(path)))) if {
	some path in required_paths
	not is_string(object.get(decoded_text,path,null))
}
# What reads each required input, which its refusal names: the row that carries a version it pins,
# and each no_second_source entry that names it as the pin of its digest.
required_readers(path) := array.concat(
	[reader | reader := pin_reader(path)],
	[sprintf("%s %s names it as the pin that checks that entry's digest", [ci_tools, entry_key(j, "pinned_in")]) |
		some j, entry in entries
		text(entry, "pinned_in") == path
	],
)
pin_reader(path) := sprintf("every bun row of %s carries the version it pins", [ci_tools]) if path == bun_pin_path
else := sprintf("the pulumi-docker row of %s carries the version its const DockerPluginVersion pins", [ci_tools]) if {
	path == pulumitest
	"pulumi-docker" in readable_names
} else := sprintf("the helm row of %s carries the version its HELM= line pins", [ci_tools]) if {
	path == render_nats
	"helm" in readable_names
} else := sprintf("the bazel row of %s carries its pin", [ci_tools]) if {
	path == bazel_pin_path
	"bazel" in readable_names
}
problems contains preparation(path,sprintf("%s: malformed base64 file bytes",[path])) if {
	some path, encoded in file_bytes
	not valid_base64(encoded)
}
read_file(path) := {"path":path,"name":after_last(path,"/"),"state":"text","text":decoded_text[path]} if {
	is_string(object.get(decoded_text,path,null))
} else := {"path":path,"name":after_last(path,"/"),"state":"missing"} if not path in file_paths
else := {"path":path,"name":after_last(path,"/"),"state":"undecodable"}
doc := {"files":[read_file(path) | some path in sort(supplied)]}
path_parts(path) := [part | some part in split(path,"/"); not part in {"","."}]
canonical_path(path) := concat("/",path_parts(path)) if not startswith(path,"/")
else := concat("",["/",concat("/",path_parts(path))])

listing_encoded := object.get(context,"ci_scan_listing",null)
listing_text := utf8_text(listing_encoded)
nul_fields(value) := trim_last_empty(split(value,"\u0000")) if endswith(value,"\u0000")
else := [] if value == ""
listed_paths := nul_fields(listing_text)
listed := {p | some p in listed_paths}
supplied := {p | some p in scan_paths; is_string(p)}
problems contains preparation("listing","ci_scan_listing: malformed base64 or invalid UTF-8 filename listing") if not valid_utf8(listing_encoded)
problems contains preparation("listing","ci_scan_listing: original filename listing is not NUL-terminated") if {
	listing_text != ""
	not endswith(listing_text,"\u0000")
}
problems contains preparation("listing","ci_scan_listing: duplicate filename in original listing") if count(listed_paths) != count(listed)
problems contains preparation("scan","ci_scan_paths: duplicate filename") if count([p | some p in scan_paths; is_string(p)]) != count(supplied)
problems contains preparation(["scan",i],"ci_scan_paths: expected string filename") if { some i, path in scan_paths; not is_string(path) }
problems contains preparation(path,sprintf("%s: original listing and ci_scan_paths disagree",[path])) if some path in (listed - supplied) | (supplied - listed)
problems contains preparation(path,sprintf("%s: wrong-directory filename in scan listing",[path])) if {
	some path in listed | supplied
	not scan_path(path)
}
scan_path(path) if { startswith(path,".github/"); not regex.match(`(?:^|/)\.\.?/`,path); path != ".github/" }
problems contains preparation(path,sprintf("%s: listed scan file has no loaded bytes",[path])) if { some path in listed | supplied; not path in file_paths }
problems contains preparation(path,sprintf("%s: loaded filename is absent from scan listing and independently required inputs",[path])) if {
	some path in file_paths
	not path in listed
	not path in required_paths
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
# are out for the same reason, and each fetches the asset.
# An extra slash after `download` is NOT one of them: the trailing stop class swallows it, so
# the rule reads that URL and refuses it.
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

# The repository of the release-asset address this text begins with, read by either pattern from
# the text's start as re.match reads; with end "$", only where the whole text is that one address
# and nothing more, as re.fullmatch reads.
asset_repository(url, end) := m[0][1] if {
	m := regex.find_all_string_submatch_n(sprintf(`^(?:%s)?(?:%s)%s`, [scheme, asset_body, end]), url, 1)
	count(m) == 1
} else := m[0][1] if {
	m := regex.find_all_string_submatch_n(sprintf(`^(?:%s)?(?:%s)%s`, [scheme, api_body, end]), url, 1)
	count(m) == 1
}

asset_at(url) := asset_repository(url, "")

asset_whole(url) := asset_repository(url, "$")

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
		"%s %s: %s is also the name of the row at %s, and a call site naming it would read one of the two. Give one of them another name.",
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
		"%s %s: the %s row takes %s out of the primary's archive and carries no primary_digest, so nothing holds the archive that member came out of.",
		[ci_tools, tool_key(i, "primary_member"), name_of(i), one_line(member)],
	)
}

problems contains {"at": [3, i, 2], "msg": msg} if {
	some i in readable
	row := rows[i]
	text(row, "primary_digest") != ""
	text(row, "primary_digest_of") == ""
	msg := sprintf(
		"%s %s: the %s row carries a primary_digest and no primary_digest_of, so nothing says which bytes that digest is of.",
		[ci_tools, tool_key(i, "primary_digest"), name_of(i)],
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
		"%s %s: the %s row's %s is %s and this row's version is %s, which that URL does not hold. Move the URL or the row's version together.",
		[ci_tools, tool_key(i, field), name_of(i), field, one_line(url), version_of(i)],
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
		"%s %s: the %s row's %s is %s, which holds the version %s, and this row's version is %s. Move this member to %s, or the row to the version its member holds.",
		[ci_tools, tool_key(i, field), name_of(i), field, one_line(member), others[0], version, version],
	)
}
# ------------------------------------------------------------- rule 5: the pins list
problems contains fatal("pins","/pins: expected null or a native array of pin rows") if {
	root
	value := object.get(root,"pins",null)
	value != null
	not is_array(value)
}
problems contains fatal(["pin",i],sprintf("/pins/%d: expected an object pin row",[i])) if {
	some i, pin in pins
	not is_object(pin)
}
problems contains fatal(["pin",i,"name"],sprintf("/pins/%d/name: expected a nonblank string name",[i])) if {
	some i, pin in pins
	is_object(pin)
	not nonblank(object.get(pin,"name",null))
}
problems contains fatal(["pin",i,"duplicate"],sprintf("/pins/%d/name: %s is also the name of a tools row; %s answers a field of either list by name alone",[i,name,helper])) if {
	some i in named_pins
	name := text(pins[i],"name")
	name in readable_names
}
problems contains fatal(["pin",i,"duplicate"],sprintf("/pins/%d/name: %s is also the name of pin /pins/%d; keep one row of that name",[i,name,first_pin(name)])) if {
	some i in named_pins
	name := text(pins[i],"name")
	first_pin(name) != i
}
problems contains fatal(["pin",i,"version"],sprintf("/pins/%d/version: the %s pin's version must be one word of [A-Za-z0-9._+~-]",[i,text(pin,"name")])) if {
	some i in unique_pins
	pin := pins[i]
	not regex.match(`^[A-Za-z0-9._+~-]+$`,text(pin,"version"))
}
problems contains fatal(["pin",i,field],sprintf("/pins/%d/%s: the %s pin requires 64 lower-case bare hex characters",[i,field,text(pin,"name")])) if {
	some i in unique_pins
	pin := pins[i]
	some field, value in pin
	endswith(field,"digest")
	not digest(value)
}
problems contains fatal(["pin",i,field,"of"],sprintf("/pins/%d/%s: the %s pin carries %s and no nonblank %s_of",[i,field,text(pin,"name"),field,field])) if {
	some i in unique_pins
	pin := pins[i]
	some field, _ in pin
	endswith(field,"digest")
	text(pin,concat("",[field,"_of"])) == ""
}
problems contains fatal(["pin",i,field],sprintf("/pins/%d/%s: the %s pin requires an https address",[i,field,text(pin,"name")])) if {
	some i in unique_pins
	pin := pins[i]
	some field, _ in pin
	endswith(field,"url")
	not startswith(text(pin,field),"https://")
}

# ------------------------------------------------------------- rule 6: one reading of a row
# ParseRows and _tool_row read the first literal two-space `- name: ` line of each name.
# A non-indented line ends that row. Fields use their first colon and last assignment, with
# whitespace then double quotes stripped; deeper colon-bearing lines are fields too.
row_prefix := "  - name: "
manifest_lines := [trim_suffix(line,"\r") | some line in split(decoded_text[ci_tools],"\n")]
line_starts := {i | some i, line in manifest_lines; startswith(line,row_prefix)}
line_boundaries := line_starts | {i | some i, line in manifest_lines; line != ""; not startswith(line," ")}
line_name(i) := py_strip(substring(manifest_lines[i],count(row_prefix),-1))
line_first(name) := min({i | some i in line_starts; line_name(i) == name})
line_owner(i) := max({j | some j in line_boundaries; j < i})
line_fields := [[owner,i,py_strip(parts[0]),trim(py_strip(concat(":",array.slice(parts,1,count(parts)))),"\"")] |
	some i, line in manifest_lines
	startswith(line,"    ")
	stripped := py_strip(line)
	not startswith(stripped,"#")
	contains(stripped,":")
	owner := line_owner(i)
	owner in line_starts
	parts := split(stripped,":")
]
line_records := {r[1]: r | some r in line_fields}
line_reading(start) := {field: line_records[last][3] |
	records := [r | some r in line_fields; r[0] == start]
	some field in {r[2] | some r in records}
	last := max({r[1] | some r in records; r[2] == field})
}
all_rows := array.concat(rows,pins)
yaml_first(name) := min({i | some i, row in all_rows; text(row,"name") == name})
scalar_text(value) := value if is_string(value)
else := "" if value == null
else := "True" if value == true
else := "False" if value == false
else := sprintf("%v",[value]) if is_number(value)
same_reading(value,line) if scalar_text(value) == line
shown_field(row,field) := sprintf("`%s`",[one_line(scalar_text(row[field]))]) if {
	field in object.keys(row)
	scalar_text(row[field])
} else := sprintf("%v",[row[field]]) if field in object.keys(row)
else := "nothing"
problems contains fatal(["reading",start,field],sprintf("%s:%d: the %s row's %s is %s to YAML and %s to the line reader of tools/bazelci/pins and bazel/bun/repositories.bzl; write one value for both readers",[ci_tools,start+1,name,field,shown_field(row,field),shown_field(fields,field)])) if {
	some start in line_starts
	name := line_name(start)
	start == line_first(name)
	row := all_rows[yaml_first(name)]
	fields := line_reading(start)
	some field in object.keys(fields) | (object.keys(row) - {"name"})
	not same_reading(object.get(row,field,{"missing":true}),object.get(fields,field,{"missing":true}))
}


# ------------------------------------------------------------- rule 2: the pins
bun_pin := py_strip(decoded_text[bun_pin_path])

problems contains {"at": [4, bun_pin_path, "blank"], "msg": msg} if {
	bun_pin == ""
	msg := sprintf("%s: this file declares no nonblank Bun version, and every bun row of %s carries the version it pins", [bun_pin_path, ci_tools])
}

# A text input's lines, undefined where that input is missing or not readable as text.
lines_of(path) := splitlines(decoded_text[path]) if is_string(object.get(decoded_text,path,null))

# The value the last line matching a pattern captures. A later bare `ARG <name>` re-declares the
# build argument in another stage and carries no value, so it is no match of these patterns.
last_arg(pattern, lines) := values[count(values) - 1] if {
	values := [m[1] | some line in lines; some m in regex.find_all_string_submatch_n(pattern, line, 1)]
	count(values) > 0
} else := ""

arg_pattern(name) := sprintf(`^ARG%s+%s=(%s+)%s*$`, [sp, name, non_sp, sp])


# One extractor serves every Dockerfile decline. Assignment order uses instruction and value
# indices; later bare ARGs never erase the last assigned value.
assigned_arg(name, instructions) := unquote(value) if {
	assigned := [[i,j,substring(v,count(name)+1,-1)] |
		some i, ins in instructions
		native_instruction(ins)
		lower(ins.Cmd) == "arg"
		some j, v in ins.Value
		startswith(v,concat("",[name,"="]))
	]
	last := max({[a[0],a[1]] | some a in assigned})
	some a in assigned
	[a[0],a[1]] == last
	value := a[2]
} else := ""
unquote(value) := substring(value,1,count(value)-2) if {
	count(value) >= 2
	some quote in ["\"","'"]
	startswith(value,quote)
	endswith(value,quote)
} else := value
docker_instructions(path) := worker if canonical_path(path) == worker_dockerfile
else := parsed[0] if {
	canonical_path(path) != worker_dockerfile
	text := decoded_text[path]
	is_dockerfile(after_last(path,"/"))
	# Conftest's builtin advertises an object type but returns a document array for Dockerfiles.
	# A standard JSON round trip removes that incorrect static annotation before selecting [0].
	parsed := json.unmarshal(json.marshal(parse_config("dockerfile",text)))
	is_array(parsed)
	count(parsed) == 1
	is_array(parsed[0])
}
pin_arg(path,name) := assigned_arg(name,docker_instructions(path)) if is_dockerfile(after_last(path,"/"))
else := last_arg(arg_pattern(name),splitlines(decoded_text[path]))
problems contains preparation(path,sprintf("%s: cannot parse required Dockerfile pin as native Dockerfile instructions",[path])) if {
	some path in pin_names
	is_dockerfile(after_last(path,"/"))
	is_string(object.get(decoded_text,path,null))
	not docker_instructions(path)
}


bazel_pin := py_strip(decoded_text[bazel_pin_path]) if bazel_applies
# setup-bazel needs both pins and refuses a mismatch before installing anything.
problems contains {"at":[4,bazel_pin_path,"blank"],"msg":sprintf("%s: this file pins no Bazel version, and the bazel row of %s carries the version it pins",[bazel_pin_path,ci_tools])} if {
	bazel_pin == ""
}
problems contains {"at":[4,bazel_pin_path],"msg":sprintf("%s: this file pins Bazel %s and %s holds no bazel row, so .github/actions/setup-bazel cannot install it: add the bazel row and its bazel-aarch64 row at that version",[bazel_pin_path,one_line(decoded_text[bazel_pin_path]),ci_tools])} if {
	bazel_pin != ""
	not "bazel" in readable_names
}

docker_plugin_pattern := sprintf(`^const%s+DockerPluginVersion%s*=%s*"([^"]*)"%s*$`, [sp, sp, sp, sp])

docker_plugin_version := last_arg(docker_plugin_pattern, lines_of(pulumitest))

problems contains {"at": [4, pulumitest, "const"], "msg": msg} if {
	lines_of(pulumitest)
	docker_plugin_version == ""
	msg := sprintf(
		"%s: this file declares no const DockerPluginVersion = \"<version>\", and the pulumi-docker row of %s carries what it pins",
		[pulumitest, ci_tools],
	)
}

# Shared native pairing: a dedicated availability guard runs before any deny-set iteration.
pairing_applies if model_tools_is_dir
pairing_applies if {
	some name in readable_names
	trim_suffix(name,"-aarch64") in {"quint","quint-evaluator","apalache"}
}
pairing_available if {
	data.ci_tools.pairing.available == true
	is_set(data.ci_tools.pairing.deny)
}
problems contains preparation("pairing","shared native pairing policy is unavailable; load rules/conftest/quint-pairing") if {
	pairing_applies
	not pairing_available
}
problems contains problem if {
	pairing_applies
	pairing_available
	some problem in data.ci_tools.pairing.deny
}

# render-nats.sh is read only where a helm row exists: a tree that holds no helm row holds no
# version that file decides.
helm_pattern := sprintf(`^HELM=["']?(helm\.sh/helm/v\p{Nd}+/cmd/helm@v[^%s"']+)["']?%s*$`, [space_class, sp])

helm_module := last_arg(helm_pattern, lines_of(render_nats)) if "helm" in readable_names

helm_version := after_last(helm_module, "@v")

problems contains {"at": [6, render_nats, "line"], "msg": msg} if {
	lines_of(render_nats)
	helm_module == ""
	msg := sprintf(
		"%s: this file declares no HELM=helm.sh/helm/v<major>/cmd/helm@v<version> line, and the helm row of %s carries what it pins",
		[render_nats, ci_tools],
	)
}

problems contains {"at": [6, render_nats, "malformed", i], "msg": msg} if {
	"helm" in readable_names
	some i, line in lines_of(render_nats)
	startswith(line, "HELM=")
	not regex.match(helm_pattern, line)
	msg := sprintf("%s:%d: malformed required HELM= declaration; expected HELM=helm.sh/helm/v<major>/cmd/helm@v<version>", [render_nats, i + 1])
}

row_pin_problem(i, msg) := {"at": [7, i, msg], "msg": msg}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	startswith(name_of(i), "bun-")
	bun_pin != ""
	version_of(i) != bun_pin
	msg := sprintf(
		"%s %s: the %s row's version is %s and %s pins %s. Move every Bun row with .bun-version in the second commit of a Bun raise, after the new oven/bun image row.",
		[ci_tools, tool_key(i, "version"), name_of(i), version_of(i), bun_pin_path, bun_pin],
	)
}

# A bun-* pins row answers to .bun-version as a bun row does: the rule above reads readable,
# which holds tools rows alone. A blank .bun-version pins no version such a pin can match.
problems contains row_pin_problem(["pin", i], msg) if {
	some i in unique_pins
	name := text(pins[i], "name")
	startswith(name, "bun-")
	version := text(pins[i], "version")
	version != bun_pin
	pinned := object.get({"": "no version"}, bun_pin, bun_pin)
	msg := sprintf(
		"%s /pins/%d/version: the %s pin's version is %s and %s pins %s. Move every Bun row and pin with .bun-version in the second commit of a Bun raise, after the new oven/bun image row.",
		[ci_tools, i, name, version, bun_pin_path, pinned],
	)
}

problems contains row_pin_problem(i,msg) if {
	some i in readable
	name_of(i) == "bazel"
	bazel_pin != ""
	version_of(i) != bazel_pin
	msg := sprintf("%s %s: the bazel row's version is %s and %s pins %s. .github/actions/setup-bazel refuses that mismatch before installing anything: move this row and the bazel-aarch64 row to %s, or the file to the row's version.",
		[ci_tools,tool_key(i,"version"),version_of(i),bazel_pin_path,bazel_pin,bazel_pin])
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "pulumi-docker"
	docker_plugin_version != ""
	version_of(i) != docker_plugin_version
	msg := sprintf(
		"%s %s: the pulumi-docker row's version is %s and %s pins const DockerPluginVersion = \"%s\". Move this row to the constant's version, or the constant to the row's.",
		[ci_tools, tool_key(i, "version"), version_of(i), pulumitest, docker_plugin_version],
	)
}

problems contains row_pin_problem(i, msg) if {
	some i in readable
	name_of(i) == "helm"
	helm_version != ""
	version_of(i) != helm_version
	msg := sprintf(
		"%s %s: the helm row's version is %s and %s pins HELM=%s, whose version is %s. The render requires v%s: move this row to the HELM= line's version, or that line to the row's.",
		[ci_tools, tool_key(i, "version"), version_of(i), render_nats, helm_module, helm_version, helm_version],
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
		"%s %s: the %s row is the arm64 build of a %s row this file does not hold. A row with this base name is required: add the %s row beside it.",
		[ci_tools, tool_key(i, "name"), name, base_name, base_name],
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
		"%s %s: the %s row's version is %s and the %s row's is %s. They are one release of one tool: move the two rows together.",
		[ci_tools, tool_key(i, "version"), name, version_of(i), base_name, base_version],
	)
}

# ------------------------------------------------------------- rule 3: the addresses
# This repository's own release assets are bytes it publishes and installs nowhere, and
# .github/scripts/repo-paths.sh is the one place its own addresses are derived.
# .github/scripts/ci-tools-inputs.sh runs it with GITHUB_REPOSITORY taken out of its environment:
# this gate reads the tree alone, so the name it compares against is the one the tree carries, not
# the one a fork's runner was handed.
own_url_answer := py_strip(utf8_text(object.get(context,"ci_own_url",null)))
problems contains fatal("repo-paths","ci_own_url: missing, malformed base64 or invalid UTF-8 successful repo-paths output") if {
	not valid_utf8(object.get(context,"ci_own_url",null))
}

problems contains fatal("repo-paths", msg) if {
	url := own_url_answer
	not asset_whole(url)
	msg := sprintf(
		"%s answered plugin_download_url with %s, which is not a GitHub release-asset address, so this gate cannot read this repository's own name out of it.",
		[repo_paths, one_line(url)],
	)
}

# Rule 3's sweeps, rule 4 and every decline_problem below are judged only where this name is
# known, and where it is not, one of the two refusals above says why.
own_repository := fold(asset_at(own_url_answer))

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

row_repositories := first_claims(repository_claims)

# The claim of each key whose order, the second element, comes first.
first_claims(claims) := {key: claim[2] |
	some key in {c[0] | some c in claims}
	first := min({c[1] | some c in claims; c[0] == key})
	some claim in claims
	claim[0] == key
	claim[1] == first
}

# URL-source claims must have a parseable authority.
# Userinfo, port and brackets are authority syntax; the host itself is case-insensitive.
authority(url) := found[0][1] if {
	found := regex.find_all_string_submatch_n(`^(?i:https?)://([^/?#\s]+)(?:[/?#]|$)`,url,1)
	count(found) == 1
}
host_port(url) := after_last(authority(url),"@")
url_host(url) := lower(found[0][1]) if {
	found := regex.find_all_string_submatch_n(`^\[([0-9A-Fa-f:.]+)\](?::[0-9]+)?$`,host_port(url),1)
	count(found) == 1
	contains(found[0][1],":")
} else := lower(found[0][1]) if {
	found := regex.find_all_string_submatch_n(`^([^:@\[\]\s]+)(?::[0-9]+)?$`,host_port(url),1)
	count(found) == 1
	not regex.match(sp,found[0][1])
}
host_claims contains [host,[i,k],sprintf("the %s row's %s",[name_of(i),field])] if {
	some [i,k,field,side] in row_addresses
	side != ""
	text(rows[i],side) in url_sources
	host := url_host(text(rows[i],field))
}
problems contains {"at":[8,i,field],"msg":msg} if {
	some [i,_,field,side] in row_addresses
	side != ""
	text(rows[i],side) in url_sources
	text(rows[i],field) != ""
	not url_host(text(rows[i],field))
	msg := sprintf("%s %s: the %s row's %s is %s; this gate cannot name the host its source serves from (malformed URL-source address)",
		[ci_tools,tool_key(i,field),name_of(i),field,one_line(text(rows[i],field))])
}

download_hosts := first_claims(host_claims)

# Go's QuoteMeta, with the Turkic i read as Python's IGNORECASE reads it.
quote_host(host) := strings.replace_n(
	{
		"\\": "\\\\", ".": "\\.", "+": "\\+", "*": "\\*", "?": "\\?", "(": "\\(", ")": "\\)",
		"|": "\\|", "[": "\\[", "]": "\\]", "{": "\\{", "}": "\\}", "^": "\\^", "$": "\\$",
		"i": turkic_i, "I": turkic_i, "ı": turkic_i, "İ": turkic_i,
	},
	host,
)

host_pattern(host) := sprintf(`\[%s\]`,[quote_host(host)]) if contains(host,":") else := quote_host(host)

# One pattern over every download host a row names, read under the same start guard, so a host
# whose text merely ends in one of these, and one laid under another host's path, are no match.
download_body := sprintf(`((?i:%s)\.?)(?::(?:80|443))?/[^%s]*`, [concat("|", [host_pattern(h) | some h in sort(object.keys(download_hosts))]), stop_class]) if {
	count(download_hosts) > 0
}

# The files rule 3 reads: every file under .github/ that decoded, but this manifest, which
# declares addresses and fetches nothing, and the files whose name holds .test..
reach contains i if {
	some i, f in doc.files
	f.state == "text"
	f.path != ci_tools
	not contains(after_last(f.path, "/"), fixture_mark)
}

# Rule 3's npm half claims every *.yml and *.yaml under .github/actions/ and .github/workflows/
# and nothing else: the class this rule closes is GitHub release assets, and this repository
# writes the npm registry's address outside those two directories for reasons that fetch nothing
# (.github/scripts/check-bun-version.sh detects the string registry.npmjs.org/@oven/bun).
npm_reach contains i if {
	some i in reach
	path := doc.files[i].path
	strings.any_suffix_match(path, [".yml", ".yaml"])
	strings.any_prefix_match(path, [".github/actions/", ".github/workflows/"])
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
	host := trim(lower(a.group),"[]")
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

# ------------------------------------------------- the declines: shape, then each rule
declared_urls := [[j, text(entries[j], "url")] | some j in entry_shaped; asset_whole(text(entries[j], "url"))]

problems contains {"at": [2, j], "msg": msg} if {
	some j in entry_shaped
	url := text(entries[j], "url")
	not asset_whole(url)
	msg := sprintf(
		"%s %s: this %s entry's url is %s, which is not a GitHub release-asset address. An entry declines one such URL, exactly as the fetching file writes it.",
		[ci_tools, entry_key(j, "url"), no_second_source, one_line(url)],
	)
}

first_declining(url) := min({j | some [j, u] in declared_urls; u == url})

problems contains {"at": [2, j], "msg": msg} if {
	some [j, url] in declared_urls
	earlier := first_declining(url)
	earlier != j
	msg := sprintf(
		"%s %s: this URL is also declined by the %s entry at %s, and two entries for one URL carry two reasons a reader must choose between. Keep one.",
		[ci_tools, entry_key(j, "url"), no_second_source, entry_key(earlier, "url")],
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

# A required file under .github that did not decode may be the one that writes an entry's url,
# and rule 3 cannot read it. Its own refusal names it, so no entry is judged unused while such a
# file is unread.
required_unread contains f.path if {
	some f in doc.files
	f.path in required_paths
	f.state != "text"
}

problems contains decline_problem(j, 0, msg) if {
	own_repository
	count(required_unread) == 0
	some j in declines
	not j in written
	msg := sprintf(
		"%s %s: no file under .github writes %s, so this entry declines a second source for an install that is no longer here. Delete the entry, or correct its url.",
		[ci_tools, entry_key(j, "url"), one_line(text(entries[j], "url"))],
	)
}

pinned(j) := read_file(text(entries[j], "pinned_in"))

pin_text(j) := pinned(j).text if pinned(j).state == "text"

# Its pinned_in is neither this manifest nor a fixture: the entry's own digest: line is in the
# manifest and a fixture's digests are fed to a gate, so either would satisfy the rules below
# while nothing a job runs checked the bytes.
pinned_where_nothing_checks(j) if pin_is_manifest[pinned(j).path] == true

pinned_where_nothing_checks(j) if contains(pinned(j).name, fixture_mark)

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	pinned_where_nothing_checks(j)
	msg := sprintf(
		"%s %s: this entry names %s as its pin, but that file fetches nothing and checks nothing. Name the workflow, action or Dockerfile whose install checks the digest.",
		[ci_tools, entry_key(j, "pinned_in"), pinned(j).path],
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
		"%s %s: this entry's digest %s does not occur in %s, the file it names as the pin, so nothing checks those bytes. One source never means no checksum.",
		[ci_tools, entry_key(j, "digest"), text(entries[j], "digest"), pinned(j).path],
	)
}

# A file named as Docker names a build file: `<x>.Dockerfile`, `Dockerfile.<x>` or plain
# `Dockerfile`, the three forms this repository's Dockerfiles take.
is_dockerfile(name) if name == "Dockerfile"

is_dockerfile(name) if startswith(name, "Dockerfile.")

is_dockerfile(name) if endswith(name, ".Dockerfile")

pinned_as_form := sprintf(`^ARG%s+([%s]+)$`, [sp, word_class])

pin_checked(j) if {
	not pinned_where_nothing_checks(j)
	pin_text(j)
	not digest_unpinned(j)
}

# Native instruction indices are not physical lines. The value check preserves quotes,
# multi-assignment instructions and later bare ARGs.
holders(j) := [[n, name] |
	some n, ins in docker_instructions(pinned(j).path)
	native_instruction(ins)
	lower(ins.Cmd) == "arg"
	some value in ins.Value
	contains(value,"=")
	name := split(value,"=")[0]
	assigned_arg(name,docker_instructions(pinned(j).path)) == text(entries[j],"digest")
]

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	pin_checked(j)
	text(entries[j], "pinned_as") == ""
	is_dockerfile(pinned(j).name)
	found := holders(j)
	msg := sprintf(
		"%s %s: this entry names %s, a Dockerfile, as its pin and carries no `pinned_as: ARG <NAME>`. A digest in a comment is no checked ARG. %s",
		[ci_tools, entry_key(j, "pinned_in"), pinned(j).path, holder_remedy(j, found)],
	)
}

holder_remedy(j, found) := sprintf(
	"%s instruction %d holds it as ARG %s: add `pinned_as: ARG %s` to this entry.",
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
		"%s %s: this entry's pinned_as is %s, and the one form it takes is `ARG <NAME>`, the build argument of %s whose value is this entry's digest.",
		[ci_tools, entry_key(j, "pinned_as"), one_line(pinned_as), pinned(j).path],
	)
}

problems contains decline_problem(j, 1, msg) if {
	own_repository
	some j in declines
	pin_checked(j)
	pinned_as := text(entries[j], "pinned_as")
	arg := regex.find_all_string_submatch_n(pinned_as_form, pinned_as, 1)[0][1]
	value := pin_arg(pinned(j).path,arg)
	value != text(entries[j], "digest")
	msg := sprintf(
		"%s %s: this entry's digest is %s and %s pins %s=%s. Move this digest to the ARG's value, or the ARG to this digest.",
		[ci_tools, entry_key(j, "digest"), text(entries[j], "digest"), pinned(j).path, pinned_as, or_no_arg(value)],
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
		"%s %s: %s already covers %s, so this tool has a second source and its call site reads it with %s. Delete this entry and fetch the bytes from the row.",
		[ci_tools, entry_key(j, "url"), covered_by, repository, helper],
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
		"%s %s: this entry's why is %s, which says nothing a reader could act on. Write at least %d characters naming the second source sought, why there is none and what building one takes.",
		[ci_tools, entry_key(j, "why"), why, reason_minimum],
	)
}

vacant(why) if lower(trim(why, " .")) in reason_placeholders

vacant(why) if count(why) < reason_minimum

# ------------------------------------------------------------- the verdict
deny contains problem if some problem in problems

# The middle clause counts installs, not addresses: this manifest is not among the files rule 3
# reads, so a row's own URL and an entry's own url are no part of it. A file that did not decode
# is named at the end, and the clause is absent where there is none.
unread := [f.path | some f in doc.files; f.state == "undecodable"]

unread_clause := "" if count(unread) == 0

else := sprintf("; %d file(s) under .github are not valid UTF-8, so neither rule read them: %s", [count(unread), concat(", ", unread)])

summary := sprintf(
	"%s holds %d row(s), each agreeing with the pin that installs it, %d %s %s and %d pins row(s); %d tool URL(s) fetched by the %d file(s) under .github that rule 3 reads, this manifest not among them, name one of those; of %d file(s) under .github swept, none names a tool blob by a registry reference%s",
	[ci_tools, count(readable), count(declines), no_second_source, entry_word, count(unique_pins), count(named), count(reach), count(swept), unread_clause],
)

entry_word := "entry" if count(declines) == 1

else := "entries"

warn contains summary if count(problems) == 0
