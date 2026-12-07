package main

import rego.v1

# check:tool-pins combines two native TOML inputs, selected by path. Conftest's --data
# loads .github/ci-tools.yaml with its native YAML parser as data.tools.
input_names := {"mise.toml", "mise.lock"}
files(name) := [file | some file in input; is_object(file); is_string(file.path); basename := array.reverse(split(file.path, "/"))[0]; basename == name]

document(name) := found[0].contents if {
	found := files(name)
	count(found) == 1
	is_object(found[0].contents)
} else := {}

table(value) := value if is_object(value) else := {}
as_array(value) := value if is_array(value) else := []

deny contains sprintf("%s: expected exactly one parsed object in Conftest's combined TOML/YAML input", [name]) if {
	some name in input_names
	found := files(name)
	count(found) != 1
}

deny contains sprintf("%s: expected a parsed TOML/YAML object, got %v", [name, found[0].contents]) if {
	some name in input_names
	found := files(name)
	count(found) == 1
	not is_object(found[0].contents)
}

# These identities are the ten consumers, not another list of versions or digests.
required contains {"row": sprintf("%s%s", [name, suffix]), "tool": tool, "platform": platform} if {
	some name, tool in {
		"golangci-lint": "aqua:golangci/golangci-lint",
		"shellcheck": "aqua:koalaman/shellcheck",
		"conftest": "aqua:open-policy-agent/conftest",
		"oras": "aqua:oras-project/oras",
		"jv": "aqua:santhosh-tekuri/jsonschema",
	}
	some suffix, platform in {"": "linux-x64", "-aarch64": "linux-arm64"}
}

rows(name) := [row |
	some row in manifest_tools
	is_object(row)
	object.get(row, "name", null) == name
]

manifest_tools := data.tools if is_array(data.tools) else := []

entries(tool) := as_array(object.get(table(object.get(document("mise.lock"), "tools", null)), tool, null))
pin(tool) := object.get(table(object.get(document("mise.toml"), "tools", null)), tool, null)

nonempty_string(value) if {
	is_string(value)
	value != ""
}

deny contains sprintf(".github/ci-tools.yaml row %s (%s): expected one row for %s, found %d", [r.row, r.platform, r.tool, count(found)]) if {
	some r in required
	found := rows(r.row)
	count(found) != 1
}

deny contains sprintf("mise.toml tools[%q]: expected a version string for row %s (%s), got %v", [r.tool, r.row, r.platform, pin(r.tool)]) if {
	some r in required
	not nonempty_string(pin(r.tool))
}

deny contains sprintf("mise.lock tools[%q]: expected one locked entry for row %s (%s), found %v", [r.tool, r.row, r.platform, entries(r.tool)]) if {
	some r in required
	not valid_entry(r.tool)
}

valid_entry(tool) if {
	found := entries(tool)
	count(found) == 1
	is_object(found[0])
}

binding(r) := {"row": row, "entry": entry, "platform": platform} if {
	found := rows(r.row)
	count(found) == 1
	row := found[0]
	valid_entry(r.tool)
	entry := entries(r.tool)[0]
	platform := table(object.get(entry, sprintf("platforms.%s", [r.platform]), null))
}

deny contains sprintf("mise.lock %s (%s), row %s: expected a platform entry with a URL and sha256 checksum, got %v", [r.tool, r.platform, r.row, b.platform]) if {
	some r in required
	b := binding(r)
	not valid_platform(b.platform)
}

valid_platform(platform) if {
	nonempty_string(object.get(platform, "url", null))
	regex.match(`^sha256:[0-9a-f]{64}$`, object.get(platform, "checksum", null))
}

# Each pair names both files/fields and carries both values, including null for a missing
# field. No missing field can turn the comparison into an undefined (and silent) rule.
comparisons contains {"required": r, "left": left, "actual": actual, "right": right, "expected": expected} if {
	some r in required
	b := binding(r)
	checksum := object.get(b.platform, "checksum", "")
	some [left, actual, right, expected] in [
		[".github/ci-tools.yaml version", object.get(b.row, "version", null), "mise.toml tools pin", pin(r.tool)],
		[".github/ci-tools.yaml version", object.get(b.row, "version", null), "mise.lock version", object.get(b.entry, "version", null)],
		[".github/ci-tools.yaml digest", object.get(b.row, "digest", null), "mise.lock checksum without sha256:", trim_prefix(checksum, "sha256:")],
		[".github/ci-tools.yaml primary", object.get(b.row, "primary", null), "mise.lock url", object.get(b.platform, "url", null)],
		[".github/ci-tools.yaml mirror_from", object.get(b.row, "mirror_from", null), "mise.lock url", object.get(b.platform, "url", null)],
	]
}

deny contains sprintf("row %s / %s / %s: %s = %v; %s = %v; both must be the same nonempty string", [c.required.row, c.required.platform, c.required.tool, c.left, c.actual, c.right, c.expected]) if {
	some c in comparisons
	not equal_nonempty(c.actual, c.expected)
}

equal_nonempty(actual, expected) if {
	nonempty_string(actual)
	nonempty_string(expected)
	actual == expected
}
