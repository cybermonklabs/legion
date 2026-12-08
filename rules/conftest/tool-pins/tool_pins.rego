package main

import rego.v1

# check:tool-pins combines two native TOML inputs, selected by path. Conftest's --data
# loads .github/ci-tools.yaml with its native YAML parser as data.tools.
input_names := {"mise.toml", "mise.lock"}

# Complete rules cache the input lookups within each evaluation, including each with context.
files := {name: [file | some file in input; is_object(file); is_string(file.path); basename := array.reverse(split(file.path, "/"))[0]; basename == name] | some name in input_names}
documents := {name: found[0].contents | some name, found in files; count(found) == 1; is_object(found[0].contents)}

table(value) := value if is_object(value) else := {}

as_array(value) := value if is_array(value) else := []

deny contains sprintf("%s: expected exactly one parsed object in Conftest's combined TOML/YAML input", [name]) if {
	some name, found in files
	count(found) != 1
}

deny contains sprintf("%s: expected a parsed TOML/YAML object, got %v", [name, found[0].contents]) if {
	some name, found in files
	count(found) == 1
	not is_object(found[0].contents)
}

# These identities are the twelve consumers, not another list of versions or digests.
required contains {"row": sprintf("%s%s", [name, suffix]), "tool": tool, "platform": platform} if {
	some name, tool in {
		"golangci-lint": "aqua:golangci/golangci-lint",
		"shellcheck": "aqua:koalaman/shellcheck",
		"actionlint": "aqua:rhysd/actionlint",
		"conftest": "aqua:open-policy-agent/conftest",
		"oras": "aqua:oras-project/oras",
		"jv": "aqua:santhosh-tekuri/jsonschema",
	}
	some suffix, platform in {"": "linux-x64", "-aarch64": "linux-arm64"}
}

rows := {name: found |
	some r in required
	name := r.row
	found := [row | some row in manifest_tools; is_object(row); object.get(row, "name", null) == name]
}

manifest_tools := data.tools if is_array(data.tools) else := []

# Missing or malformed documents and tools tables retain the same empty-table fallback.
pin_tools := table(object.get(documents, ["mise.toml", "tools"], null))
lock_tools := table(object.get(documents, ["mise.lock", "tools"], null))
required_tools := {r.tool | some r in required}
pins := {tool: object.get(pin_tools, tool, null) | some tool in required_tools}
entries := {tool: as_array(object.get(lock_tools, tool, null)) | some tool in required_tools}
valid_entries := {tool: entry | some tool in required_tools; [entry] := object.get(lock_tools, tool, null); is_object(entry)}

nonempty_string(value) if {
	is_string(value)
	value != ""
}

deny contains sprintf(".github/ci-tools.yaml row %s (%s): expected one row for %s, found %d", [r.row, r.platform, r.tool, count(found)]) if {
	some r in required
	found := rows[r.row]
	count(found) != 1
}

deny contains sprintf("mise.toml tools[%q]: expected a version string for row %s (%s), got %v", [r.tool, r.row, r.platform, pins[r.tool]]) if {
	some r in required
	not nonempty_string(pins[r.tool])
}

deny contains sprintf("mise.lock tools[%q]: expected one locked entry for row %s (%s), found %v", [r.tool, r.row, r.platform, entries[r.tool]]) if {
	some r in required
	not valid_entries[r.tool]
}

# Key bindings by the required identity so consumers can iterate the cached objects directly.
bindings := {r: {"row": row, "entry": entry, "platform": table(object.get(entry, sprintf("platforms.%s", [r.platform]), null))} |
	some r in required
	[row] := rows[r.row]
	entry := valid_entries[r.tool]
}

deny contains sprintf("mise.lock %s (%s), row %s: expected a platform entry with a URL and sha256 checksum, got %v", [r.tool, r.platform, r.row, platform]) if {
	some r in required
	platform := bindings[r].platform
	not valid_platform(platform)
}

valid_platform(platform) if {
	nonempty_string(object.get(platform, "url", null))
	regex.match(`^sha256:[0-9a-f]{64}$`, object.get(platform, "checksum", null))
}

# Each pair names both files/fields and carries both values, including null for a missing
# field. No missing field can turn the comparison into an undefined (and silent) rule.
# Keeping the five together also preserves their undefined result for a non-string checksum.
comparisons := union({{
	{"required": r, "left": ".github/ci-tools.yaml version", "actual": version, "right": "mise.toml tools pin", "expected": pins[r.tool]},
	{"required": r, "left": ".github/ci-tools.yaml version", "actual": version, "right": "mise.lock version", "expected": object.get(entry, "version", null)},
	{"required": r, "left": ".github/ci-tools.yaml digest", "actual": object.get(row, "digest", null), "right": "mise.lock checksum without sha256:", "expected": trim_prefix(object.get(platform, "checksum", ""), "sha256:")},
	{"required": r, "left": ".github/ci-tools.yaml primary", "actual": object.get(row, "primary", null), "right": "mise.lock url", "expected": url},
	{"required": r, "left": ".github/ci-tools.yaml mirror_from", "actual": object.get(row, "mirror_from", null), "right": "mise.lock url", "expected": url},
} |
	some r, {"row": row, "entry": entry, "platform": platform} in bindings
	version := object.get(row, "version", null)
	url := object.get(platform, "url", null)
})

deny contains sprintf("row %s / %s / %s: %s = %v; %s = %v; both must be the same nonempty string", [c.required.row, c.required.platform, c.required.tool, c.left, c.actual, c.right, c.expected]) if {
	some c in comparisons
	not equal_nonempty(c.actual, c.expected)
}

# Equal values share their type, so expected is a nonempty string whenever actual is.
equal_nonempty(actual, expected) if {
	actual == expected
	nonempty_string(actual)
}
