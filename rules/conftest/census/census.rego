package main

import rego.v1

# check:census runs Conftest without --combine, so input is the one JSON document itself.
# Git's outputs remain NUL-separated: paths may contain spaces, colons and newlines.
# A change that writes a class table into the root ARCHITECTURE.md adds it to this interface;
# until then, base_gitattributes is the comparison base's .gitattributes, not a second class list.
valid_document if {
	is_object(input)
	every field in {"paths", "attrs", "nested", "gitattributes", "base_gitattributes", "base_ref"} {
		is_string(input[field])
	}
	input.base_ref != ""
}

deny contains "preparation error: expected one JSON document with string paths, attrs, nested, gitattributes, base_gitattributes and base_ref fields" if not valid_document

document := input if valid_document

nul_fields(text) := array.slice(fields, 0, count(fields) - 1) if {
	endswith(text, "\u0000")
	fields := split(text, "\u0000")
} else := [] if text == ""

paths := nul_fields(document.paths)
attribute_fields := nul_fields(document.attrs)
records := [{"path": path, "attribute": attribute_fields[i + 1], "value": attribute_fields[i + 2]} |
	some i, path in attribute_fields
	i % 3 == 0
	i + 2 < count(attribute_fields)
]

deny contains sprintf("preparation error: %s is not NUL-terminated Git output", [field]) if {
	some field in {"paths", "attrs", "nested"}
	text := document[field]
	text != ""
	not endswith(text, "\u0000")
}

deny contains "preparation error: Git listed no tracked paths" if count(paths) == 0

deny contains "preparation error: check-attr did not answer with one NUL triple per path" if count(attribute_fields) != count(paths) * 3

listed_paths := {path | some path in paths}
answered_paths := {record.path | some record in records}

deny contains sprintf("preparation error: git check-attr omitted tracked path %q", [path]) if {
	some path in listed_paths
	not path in answered_paths
}

deny contains sprintf("preparation error: git check-attr answered for unlisted path %q", [path]) if {
	some path in answered_paths
	not path in listed_paths
}

deny contains sprintf("preparation error: git check-attr record for %q names attribute %q instead of quality-class", [record.path, record.attribute]) if {
	some record in records
	record.attribute != "quality-class"
}

# (1) Effective values are independent of declarations that a later rule overrides.
deny contains sprintf("%q: effective quality-class is %q; set a class value in the root .gitattributes", [record.path, record.value]) if {
	some record in records
	record.value in {"unspecified", "unset", "set", ""}
}

# (2) Only the root attributes file is an input to the declared-set comparison.
deny contains sprintf("%q: tracked .gitattributes outside the root; move its rules into the root .gitattributes", [path]) if {
	some path in nul_fields(document.nested)
	path != ".gitattributes"
}

# Git's first field is a path pattern, never an attribute. A double-quoted pattern may
# contain whitespace and C-style escapes; retain it as one field before taking the rest.
attribute_tokens(text) := {[i + 1, token] |
	some i, line in split(text, "\n")
	not regex.match(`^[\t ]*(#|$)`, line)
	fields := regex.find_n(`"(?:[^"\\]|\\.)*"|[^\t\r ]+`, line, -1)
	some j, token in fields
	j > 0
}

declarations(text) := {[line, value] |
	some [line, token] in attribute_tokens(text)
	startswith(token, "quality-class=")
	value := trim_prefix(token, "quality-class=")
	value != ""
}

# (3) Refuse valueless tokens even when a later token or rule supplies a value.
deny contains sprintf(".gitattributes line %d: %q leaves quality-class with no value", [line, token]) if {
	some [line, token] in attribute_tokens(document.gitattributes)
	regex.match(`^([-!]*quality-class|quality-class=)$`, token)
}

listed := {value | some [_, value] in declarations(document.base_gitattributes)}
declared := {value | some [_, value] in declarations(document.gitattributes)}

deny contains "preparation error: the root .gitattributes declares no class value" if count(declared) == 0

deny contains sprintf("preparation error: .gitattributes at %q declares no class value", [document.base_ref]) if count(listed) == 0

# (4) Read every declaration, not only Git's effective value for tracked paths.
deny contains sprintf(".gitattributes line %d: declared quality-class=%s is absent from .gitattributes at %q", [line, value, document.base_ref]) if {
	some [line, value] in declarations(document.gitattributes)
	not value in listed
}

# (5) Removing the last declaration of a base class is a refusal too.
deny contains sprintf(".gitattributes at %q declares quality-class=%s, which no line of the root .gitattributes declares", [document.base_ref, value]) if {
	some value in listed
	not value in declared
}
