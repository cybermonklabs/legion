package main

import rego.v1

fixture_checksums := {
	"linux-x64": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	"linux-arm64": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
}

fixture_url(tool, platform) := sprintf("https://github.com/%s/releases/download/v1.2.3/asset-1.2.3-%s.tar.gz", [trim_prefix(tool, "aqua:"), platform])
fixture_rows := [{"name": r.row, "version": "1.2.3", "digest": fixture_checksums[r.platform], "primary": fixture_url(r.tool, r.platform), "mirror_from": fixture_url(r.tool, r.platform)} | some r in required]
fixture_pins := {r.tool: "1.2.3" | some r in required}
fixture_locks := {r.tool: [{"version": "1.2.3", "platforms.linux-x64": {"checksum": concat("", ["sha256:", fixture_checksums["linux-x64"]]), "url": fixture_url(r.tool, "linux-x64")}, "platforms.linux-arm64": {"checksum": concat("", ["sha256:", fixture_checksums["linux-arm64"]]), "url": fixture_url(r.tool, "linux-arm64")}}] | some r in required}

# Exactly the native --combine --parser toml shape. The YAML rows are data.tools, as with
# the task's --data .github/ci-tools.yaml, never a third combined input.
fixture := [
	{"path": "mise.toml", "contents": {"tools": fixture_pins}},
	{"path": "mise.lock", "contents": {"tools": fixture_locks}},
]

evaluate(given, manifest) := result if {
	result := deny with input as given with data.tools as manifest
}

with_pins(value) := [{"path": "mise.toml", "contents": {"tools": value}}, fixture[1]]
with_locks(value) := [fixture[0], {"path": "mise.lock", "contents": {"tools": value}}]
with_lock_entries(by_tool) := with_locks(object.union(fixture_locks, {tool: [entry] | some tool, entry in by_tool}))
changed_rows(patches) := [object.union(row, object.get(patches, row.name, {})) | some row in fixture_rows]

named_refusal(result, name, platform) if {
	some message in result
	contains(message, name)
	contains(message, platform)
}

has_message(result, fragment) if {
	some message in result
	contains(message, fragment)
}

rows_refused(result, rows) if {
	every r in rows {
		named_refusal(result, r.row, r.platform)
	}
}

# conftest verify runs each test rule as one OPA query and sets no timeout of its own, so
# OPA's tester holds each test rule to its fixed default of 5 seconds. That clock starts when
# the rule takes one of runtime.NumCPU() slots, and runs on while the check tasks beside this
# one share the CPU. All the cases of one test rule, however it is parameterized, share that
# one query and its limit. The check task also waits for the whole run, and each evaluation of
# the whole eight-row policy costs about the same, so the cases make few evaluations: each one
# changes several rows, or every tool, in one evaluation, and asserts that every row it changed
# is still refused by name. A bad row field is one evaluation in which row i of ordered_rows
# carries value i mod 6 of row_field_values, and the field left out of every row is one more.
# A platform's four rows left out, or doubled, are one evaluation. A bad or missing pin, lock
# entry or locked version, which the two rows of its tool share, gives each tool a different
# variant in each evaluation, in the fewest evaluations that carry every variant. A bad or
# missing platform entry is one evaluation in which each of the eight rows carries a different
# variant. Each evaluation changes one input and keeps the others as the fixture has them, so
# a refusal that names a row can only come from the input under test, never from another
# input's guard. The case with the most, the manifest-rows case, makes five evaluations, none
# with a row to bind or compare.
#
# A required set without exactly eight rows leaves ordered_rows undefined, and a platform
# without exactly four rows or a required set without exactly four tools leaves platform_rows,
# tool_rows or ordered_tools undefined, so each case fails rather than passing vacuously.
ordered_rows := sort(required) if count(required) == 8

platform_rows(platform) := rows if {
	rows := {r | some r in required; r.platform == platform}
	count(rows) == 4
}

tool_rows := tools if {
	tools := {r.tool: {row | some row in required; row.tool == r.tool} | some r in required}
	count(tools) == 4
}

ordered_tools := sort(object.keys(tool_rows))

# Slot k of a case that spreads values over rows or tools carries value k mod n, so each slot
# carries one value and, with at least n slots, each value is on a slot.
spread(values, k) := values[k % count(values)]

# One object of tool variants per evaluation: evaluation e gives tool i of ordered_tools
# variant (4e + i) mod n, so each tool carries a different variant in each evaluation, in the
# fewest evaluations that carry every variant.
tool_variants(variants) := [{tool: spread(variants, (e * count(ordered_tools)) + i) | some i, tool in ordered_tools} |
	some e in numbers.range(0, ceil(count(variants) / count(ordered_tools)) - 1)
]

test_pass_all_eight_rows if {
	{r.row | some r in required} == {"golangci-lint", "golangci-lint-aarch64", "shellcheck", "shellcheck-aarch64", "actionlint", "actionlint-aarch64", "conftest", "conftest-aarch64"}
	count(evaluate(fixture, fixture_rows)) == 0
}

row_field_values := ["different", null, "", 123, [], {}]

# Row i of ordered_rows carries value i mod 6 in field: one evaluation changes all eight rows.
row_field_refused(field) if {
	result := evaluate(fixture, changed_rows({r.row: {field: spread(row_field_values, i)} | some i, r in ordered_rows}))
	rows_refused(result, ordered_rows)
}

# The field removed from every row is one input, and its refusals name each row.
row_field_missing_refused(field) if {
	result := evaluate(fixture, [object.remove(row, {field}) | some row in fixture_rows])
	rows_refused(result, ordered_rows)
}

test_row_version_bad_values if row_field_refused("version")
test_row_version_missing if row_field_missing_refused("version")

test_row_digest_bad_values if row_field_refused("digest")
test_row_digest_missing if row_field_missing_refused("digest")

test_row_primary_bad_values if row_field_refused("primary")
test_row_primary_missing if row_field_missing_refused("primary")

test_row_mirror_from_bad_values if row_field_refused("mirror_from")
test_row_mirror_from_missing if row_field_missing_refused("mirror_from")

# The four rows of the platform left out of one input, and its refusals name each of them.
each_row_missing_refused(platform) if {
	rows := platform_rows(platform)
	names := {r.row | some r in rows}
	rows_refused(evaluate(fixture, [row | some row in fixture_rows; not row.name in names]), rows)
}

test_each_row_missing_x64 if each_row_missing_refused("linux-x64")
test_each_row_missing_arm64 if each_row_missing_refused("linux-arm64")

# The four rows of the platform doubled in one input, and its refusals name each of them.
each_row_duplicated_refused(platform) if {
	rows := platform_rows(platform)
	names := {r.row | some r in rows}
	duplicate := array.concat(fixture_rows, [row | some row in fixture_rows; row.name in names])
	rows_refused(evaluate(fixture, duplicate), rows)
}

test_each_row_duplicated_x64 if each_row_duplicated_refused("linux-x64")
test_each_row_duplicated_arm64 if each_row_duplicated_refused("linux-arm64")

# The pin and the lock entry are a tool's, so the two rows of one tool share each input: the
# refusals of one evaluation name both rows of each tool it changed.
tools_refused(result, by_tool) if {
	every tool in object.keys(by_tool) {
		rows_refused(result, tool_rows[tool])
	}
}

# A variant {"value": v} puts v under the tool's key of the table, and the variant {} leaves
# the key out.
variant_table(by_tool) := {tool: value | some tool, variant in by_tool; value := variant.value}

pin_variants := [{"value": "1.2.4"}, {"value": null}, {"value": ""}, {"value": 123}, {"value": []}, {"value": {}}, {}]

test_pins_bad_or_missing if {
	every by_tool in tool_variants(pin_variants) {
		tools_refused(evaluate(with_pins(variant_table(by_tool)), fixture_rows), by_tool)
	}
}

lock_entries_variants := [{"value": null}, {"value": {}}, {"value": []}, {"value": [null]}, {"value": [{}, {}]}, {}]

test_lock_entries_bad_or_missing if {
	every by_tool in tool_variants(lock_entries_variants) {
		tools_refused(evaluate(with_locks(variant_table(by_tool)), fixture_rows), by_tool)
	}
}

test_locked_versions_bad if {
	every by_tool in tool_variants(["1.2.4", null, "", 123]) {
		locked := {tool: object.union(fixture_locks[tool][0], {"version": version}) | some tool, version in by_tool}
		tools_refused(evaluate(with_lock_entries(locked), fixture_rows), by_tool)
	}
}

# The two rows of a tool share its lock entry, so both rows' platforms are removed before the
# bad values replace them, since object.union would merge an object value into the fixture's
# platform rather than replace it.
platform_key(r) := sprintf("platforms.%s", [r.platform])
without_platforms(tool) := object.remove(fixture_locks[tool][0], {platform_key(r) | some r in tool_rows[tool]})

platform_variants := [{"value": null}, {"value": ""}, {"value": []}, {"value": {}}, {"value": {"url": ""}}, {"value": {"url": "different", "checksum": "not-sha256"}}, {"value": {"url": "different", "checksum": null}}, {}]

# Row i of ordered_rows carries platform variant i, in one evaluation. The diagnostic holds the
# platform guard itself, since a row's comparisons can refuse the same bad platform entry.
test_platform_bad_or_missing if {
	by_row := {r: spread(platform_variants, i) | some i, r in ordered_rows}
	locked := {tool: object.union(without_platforms(tool), {platform_key(r): value | some r in rows; value := by_row[r].value}) | some tool, rows in tool_rows}
	result := evaluate(with_lock_entries(locked), fixture_rows)
	rows_refused(result, ordered_rows)
	has_message(result, "expected a platform entry with a URL and sha256 checksum")
}

# The native inputs with the one at path left out.
native_inputs_without(path) := others if {
	some i, file in fixture
	file.path == path
	others := [other | some j, other in fixture; j != i]
}

# The native input at path left out.
native_input_missing(path) := evaluate(native_inputs_without(path), fixture_rows)
native_input_missing_refused(path) if count(native_input_missing(path)) > 0

# The native input at path parsed to a value that is no object.
native_input_malformed(path, value) := evaluate(array.concat([{"path": path, "contents": value}], native_inputs_without(path)), fixture_rows)
native_input_malformed_refused(path, value) if count(native_input_malformed(path, value)) > 0

# A missing or malformed mise.toml also leaves every pin missing, so its missing and null cases
# hold the document guards' own diagnostics: the pin refusals cannot mask a disabled document
# guard.
test_mise_toml_missing if has_message(native_input_missing("mise.toml"), "mise.toml: expected exactly one parsed object")
test_mise_toml_null if has_message(native_input_malformed("mise.toml", null), "mise.toml: expected a parsed TOML/YAML object")
test_mise_toml_empty if native_input_malformed_refused("mise.toml", "")
test_mise_toml_array if native_input_malformed_refused("mise.toml", [])
test_mise_toml_number if native_input_malformed_refused("mise.toml", 123)
test_mise_toml_object if native_input_malformed_refused("mise.toml", {})

test_mise_lock_missing if native_input_missing_refused("mise.lock")
test_mise_lock_null if native_input_malformed_refused("mise.lock", null)
test_mise_lock_empty if native_input_malformed_refused("mise.lock", "")
test_mise_lock_array if native_input_malformed_refused("mise.lock", [])
test_mise_lock_number if native_input_malformed_refused("mise.lock", 123)
test_mise_lock_object if native_input_malformed_refused("mise.lock", {})

test_manifest_rows_missing_or_malformed if {
	every value in [null, "", {}, [], [null]] {
		count(evaluate(fixture, value)) > 0
	}
}

# A missing pin is also a mismatch with each row's version, so this case holds the pin guard's
# own diagnostic: that refusal cannot mask a disabled pin guard. The document and platform
# guards' diagnostics are held on the mise.toml and platform cases above.
test_specific_fail_closed_diagnostics if {
	has_message(evaluate(with_pins({}), fixture_rows), "expected a version string for row conftest")
}
