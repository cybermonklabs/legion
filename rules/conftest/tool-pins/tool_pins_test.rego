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
with_lock_entry(tool, entry) := with_locks(object.union(fixture_locks, {tool: [entry]}))
changed_rows(name, patch) := array.concat([object.union(row, patch) | some row in fixture_rows; row.name == name], [row | some row in fixture_rows; row.name != name])

named_refusal(result, name, platform) if {
	some message in result
	contains(message, name)
	contains(message, platform)
}

# conftest verify runs each test rule as one OPA query and sets no timeout of its own, so
# OPA's tester holds each test rule to its fixed default of 5 seconds. That clock starts when
# the rule takes one of runtime.NumCPU() slots, and runs on while the check tasks beside this
# one share the CPU. All the cases of one test rule, however it is parameterized, share that
# one query and its limit. So each case below is a test rule of its own, and each makes at most
# four evaluations of the whole eight-row policy: a bad row value is one test rule for the four
# linux-x64 rows and one for the four linux-arm64 rows, one evaluation per row, and a bad pin or
# lock entry, which the two rows of its tool share, is one evaluation per tool. The one case
# with more, the manifest-rows case, makes five evaluations, none with a row to bind or compare.
#
# An empty required set leaves required_rows undefined, and a platform without exactly four rows
# or a required set without exactly four tools leaves platform_rows or tool_rows undefined, so
# each case fails rather than passing vacuously.
required_rows := required if count(required) > 0

platform_rows(platform) := rows if {
	rows := {r | some r in required; r.platform == platform}
	count(rows) == 4
}

tool_rows := tools if {
	tools := {r.tool: {row | some row in required; row.tool == r.tool} | some r in required}
	count(tools) == 4
}

test_pass_all_eight_rows if {
	{r.row | some r in required} == {"golangci-lint", "golangci-lint-aarch64", "shellcheck", "shellcheck-aarch64", "actionlint", "actionlint-aarch64", "conftest", "conftest-aarch64"}
	count(evaluate(fixture, fixture_rows)) == 0
}

# One row's field set to value, the other seven rows as the fixture has them.
row_field_refused(field, value, platform) if {
	every r in platform_rows(platform) {
		named_refusal(evaluate(fixture, changed_rows(r.row, {field: value})), r.row, r.platform)
	}
}

# The field removed from every row is one input, and its refusals name each row.
row_field_missing_refused(field) if {
	result := evaluate(fixture, [object.remove(row, {field}) | some row in fixture_rows])
	every r in required_rows {
		named_refusal(result, r.row, r.platform)
	}
}

test_row_version_mismatch_x64 if row_field_refused("version", "different", "linux-x64")
test_row_version_mismatch_arm64 if row_field_refused("version", "different", "linux-arm64")
test_row_version_null_x64 if row_field_refused("version", null, "linux-x64")
test_row_version_null_arm64 if row_field_refused("version", null, "linux-arm64")
test_row_version_empty_x64 if row_field_refused("version", "", "linux-x64")
test_row_version_empty_arm64 if row_field_refused("version", "", "linux-arm64")
test_row_version_number_x64 if row_field_refused("version", 123, "linux-x64")
test_row_version_number_arm64 if row_field_refused("version", 123, "linux-arm64")
test_row_version_array_x64 if row_field_refused("version", [], "linux-x64")
test_row_version_array_arm64 if row_field_refused("version", [], "linux-arm64")
test_row_version_object_x64 if row_field_refused("version", {}, "linux-x64")
test_row_version_object_arm64 if row_field_refused("version", {}, "linux-arm64")
test_row_version_missing if row_field_missing_refused("version")

test_row_digest_mismatch_x64 if row_field_refused("digest", "different", "linux-x64")
test_row_digest_mismatch_arm64 if row_field_refused("digest", "different", "linux-arm64")
test_row_digest_null_x64 if row_field_refused("digest", null, "linux-x64")
test_row_digest_null_arm64 if row_field_refused("digest", null, "linux-arm64")
test_row_digest_empty_x64 if row_field_refused("digest", "", "linux-x64")
test_row_digest_empty_arm64 if row_field_refused("digest", "", "linux-arm64")
test_row_digest_number_x64 if row_field_refused("digest", 123, "linux-x64")
test_row_digest_number_arm64 if row_field_refused("digest", 123, "linux-arm64")
test_row_digest_array_x64 if row_field_refused("digest", [], "linux-x64")
test_row_digest_array_arm64 if row_field_refused("digest", [], "linux-arm64")
test_row_digest_object_x64 if row_field_refused("digest", {}, "linux-x64")
test_row_digest_object_arm64 if row_field_refused("digest", {}, "linux-arm64")
test_row_digest_missing if row_field_missing_refused("digest")

test_row_primary_mismatch_x64 if row_field_refused("primary", "different", "linux-x64")
test_row_primary_mismatch_arm64 if row_field_refused("primary", "different", "linux-arm64")
test_row_primary_null_x64 if row_field_refused("primary", null, "linux-x64")
test_row_primary_null_arm64 if row_field_refused("primary", null, "linux-arm64")
test_row_primary_empty_x64 if row_field_refused("primary", "", "linux-x64")
test_row_primary_empty_arm64 if row_field_refused("primary", "", "linux-arm64")
test_row_primary_number_x64 if row_field_refused("primary", 123, "linux-x64")
test_row_primary_number_arm64 if row_field_refused("primary", 123, "linux-arm64")
test_row_primary_array_x64 if row_field_refused("primary", [], "linux-x64")
test_row_primary_array_arm64 if row_field_refused("primary", [], "linux-arm64")
test_row_primary_object_x64 if row_field_refused("primary", {}, "linux-x64")
test_row_primary_object_arm64 if row_field_refused("primary", {}, "linux-arm64")
test_row_primary_missing if row_field_missing_refused("primary")

test_row_mirror_from_mismatch_x64 if row_field_refused("mirror_from", "different", "linux-x64")
test_row_mirror_from_mismatch_arm64 if row_field_refused("mirror_from", "different", "linux-arm64")
test_row_mirror_from_null_x64 if row_field_refused("mirror_from", null, "linux-x64")
test_row_mirror_from_null_arm64 if row_field_refused("mirror_from", null, "linux-arm64")
test_row_mirror_from_empty_x64 if row_field_refused("mirror_from", "", "linux-x64")
test_row_mirror_from_empty_arm64 if row_field_refused("mirror_from", "", "linux-arm64")
test_row_mirror_from_number_x64 if row_field_refused("mirror_from", 123, "linux-x64")
test_row_mirror_from_number_arm64 if row_field_refused("mirror_from", 123, "linux-arm64")
test_row_mirror_from_array_x64 if row_field_refused("mirror_from", [], "linux-x64")
test_row_mirror_from_array_arm64 if row_field_refused("mirror_from", [], "linux-arm64")
test_row_mirror_from_object_x64 if row_field_refused("mirror_from", {}, "linux-x64")
test_row_mirror_from_object_arm64 if row_field_refused("mirror_from", {}, "linux-arm64")
test_row_mirror_from_missing if row_field_missing_refused("mirror_from")

each_row_missing_refused(platform) if {
	every r in platform_rows(platform) {
		named_refusal(evaluate(fixture, [row | some row in fixture_rows; row.name != r.row]), r.row, r.platform)
	}
}

test_each_row_missing_x64 if each_row_missing_refused("linux-x64")
test_each_row_missing_arm64 if each_row_missing_refused("linux-arm64")

each_row_duplicated_refused(platform) if {
	every r in platform_rows(platform) {
		duplicate := array.concat(fixture_rows, [row | some row in fixture_rows; row.name == r.row])
		named_refusal(evaluate(fixture, duplicate), r.row, r.platform)
	}
}

test_each_row_duplicated_x64 if each_row_duplicated_refused("linux-x64")
test_each_row_duplicated_arm64 if each_row_duplicated_refused("linux-arm64")

# The pin and the lock entry are a tool's, so the two rows of one tool share each input: one
# evaluation per tool, whose refusals name each row of that tool.
tool_rows_refused(result, rows) if {
	every r in rows {
		named_refusal(result, r.row, r.platform)
	}
}

pin_refused(value) if {
	every tool, rows in tool_rows {
		tool_rows_refused(evaluate(with_pins(object.union(fixture_pins, {tool: value})), fixture_rows), rows)
	}
}

test_pin_moves_without_rows if pin_refused("1.2.4")
test_pin_null if pin_refused(null)
test_pin_empty if pin_refused("")
test_pin_number if pin_refused(123)
test_pin_array if pin_refused([])
test_pin_object if pin_refused({})

test_pin_missing if {
	every tool, rows in tool_rows {
		tool_rows_refused(evaluate(with_pins(object.remove(fixture_pins, {tool})), fixture_rows), rows)
	}
}

lock_entries_refused(value) if {
	every tool, rows in tool_rows {
		tool_rows_refused(evaluate(with_locks(object.union(fixture_locks, {tool: value})), fixture_rows), rows)
	}
}

test_lock_entries_null if lock_entries_refused(null)
test_lock_entries_object if lock_entries_refused({})
test_lock_entries_empty if lock_entries_refused([])
test_lock_entries_null_entry if lock_entries_refused([null])
test_lock_entries_two if lock_entries_refused([{}, {}])

test_lock_entries_missing if {
	every tool, rows in tool_rows {
		tool_rows_refused(evaluate(with_locks(object.remove(fixture_locks, {tool})), fixture_rows), rows)
	}
}

locked_version_refused(value) if {
	every tool, rows in tool_rows {
		entry := object.union(fixture_locks[tool][0], {"version": value})
		tool_rows_refused(evaluate(with_lock_entry(tool, entry), fixture_rows), rows)
	}
}

test_locked_version_mismatch if locked_version_refused("1.2.4")
test_locked_version_null if locked_version_refused(null)
test_locked_version_empty if locked_version_refused("")
test_locked_version_number if locked_version_refused(123)

# The row's platform is removed before a bad value replaces it, since object.union would
# merge an object value into the fixture's platform rather than replace it.
platform_key(r) := sprintf("platforms.%s", [r.platform])
without_platform(r) := object.remove(fixture_locks[r.tool][0], {platform_key(r)})

platform_refused(value, platform) if {
	every r in platform_rows(platform) {
		entry := object.union(without_platform(r), {platform_key(r): value})
		named_refusal(evaluate(with_lock_entry(r.tool, entry), fixture_rows), r.row, r.platform)
	}
}

test_platform_null_x64 if platform_refused(null, "linux-x64")
test_platform_null_arm64 if platform_refused(null, "linux-arm64")
test_platform_empty_x64 if platform_refused("", "linux-x64")
test_platform_empty_arm64 if platform_refused("", "linux-arm64")
test_platform_array_x64 if platform_refused([], "linux-x64")
test_platform_array_arm64 if platform_refused([], "linux-arm64")
test_platform_object_x64 if platform_refused({}, "linux-x64")
test_platform_object_arm64 if platform_refused({}, "linux-arm64")
test_platform_empty_url_x64 if platform_refused({"url": ""}, "linux-x64")
test_platform_empty_url_arm64 if platform_refused({"url": ""}, "linux-arm64")
test_platform_bad_checksum_x64 if platform_refused({"url": "different", "checksum": "not-sha256"}, "linux-x64")
test_platform_bad_checksum_arm64 if platform_refused({"url": "different", "checksum": "not-sha256"}, "linux-arm64")
test_platform_null_checksum_x64 if platform_refused({"url": "different", "checksum": null}, "linux-x64")
test_platform_null_checksum_arm64 if platform_refused({"url": "different", "checksum": null}, "linux-arm64")

platform_missing_refused(platform) if {
	every r in platform_rows(platform) {
		named_refusal(evaluate(with_lock_entry(r.tool, without_platform(r)), fixture_rows), r.row, r.platform)
	}
}

test_platform_missing_x64 if platform_missing_refused("linux-x64")
test_platform_missing_arm64 if platform_missing_refused("linux-arm64")

# The native inputs with the one at path left out.
native_inputs_without(path) := others if {
	some i, file in fixture
	file.path == path
	others := [other | some j, other in fixture; j != i]
}

# The native input at path left out.
native_input_missing_refused(path) if count(evaluate(native_inputs_without(path), fixture_rows)) > 0

# The native input at path parsed to a value that is no object.
native_input_malformed_refused(path, value) if {
	count(evaluate(array.concat([{"path": path, "contents": value}], native_inputs_without(path)), fixture_rows)) > 0
}

test_mise_toml_missing if native_input_missing_refused("mise.toml")
test_mise_toml_null if native_input_malformed_refused("mise.toml", null)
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

has_message(result, fragment) if {
	some message in result
	contains(message, fragment)
}

# Hold the fail-closed diagnostics themselves, so a different refusal cannot mask a
# disabled document, pin or platform guard in the policy's negative controls.
test_specific_fail_closed_diagnostics if {
	has_message(evaluate([fixture[1]], fixture_rows), "mise.toml: expected exactly one parsed object")
	malformed := [{"path": "mise.toml", "contents": null}, fixture[1]]
	has_message(evaluate(malformed, fixture_rows), "mise.toml: expected a parsed TOML/YAML object")
	missing_pin := with_pins({})
	has_message(evaluate(missing_pin, fixture_rows), "expected a version string for row conftest")
	tool := "aqua:open-policy-agent/conftest"
	entry := object.remove(fixture_locks[tool][0], {"platforms.linux-x64"})
	has_message(evaluate(with_lock_entry(tool, entry), fixture_rows), "expected a platform entry with a URL and sha256 checksum")
}
