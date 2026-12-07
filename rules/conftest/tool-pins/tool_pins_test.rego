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
changed_rows(name, patch) := array.concat([object.union(row, patch) | some row in fixture_rows; row.name == name], [row | some row in fixture_rows; row.name != name])

named_refusal(result, name, platform) if {
	some message in result
	contains(message, name)
	contains(message, platform)
}

test_pass_all_ten_rows if {
	{r.row | some r in required} == {
		"golangci-lint", "golangci-lint-aarch64",
		"shellcheck", "shellcheck-aarch64",
		"conftest", "conftest-aarch64",
		"oras", "oras-aarch64",
		"jv", "jv-aarch64",
	}
	count(evaluate(fixture, fixture_rows)) == 0
}

# Conftest's verify runs each test under OPA's default deadline of 5 s a test, and sets no other.
# So each check that walks the required tuples is a helper that takes one tool and walks that
# tool's two platform rows, with one test per tool: every row and value is still exercised, and
# no test evaluates the policy for all ten rows.
golangci_lint_tool := "aqua:golangci/golangci-lint"
shellcheck_tool := "aqua:koalaman/shellcheck"
conftest_tool := "aqua:open-policy-agent/conftest"
oras_tool := "aqua:oras-project/oras"
jv_tool := "aqua:santhosh-tekuri/jsonschema"

# The required tuples of one tool, its two platform rows. A tool `required` does not hold has
# none, so a helper given it fails rather than passing with nothing walked.
required_of(tool) := found if {
	found := {r | some r in required; r.tool == tool}
	count(found) == 2
}

# The per-tool tests name these five tools, which must be every tool `required` holds: a tool
# added there fails this test until it has tests of its own.
test_per_tool_tests_name_every_required_tool if {
	{r.tool | some r in required} == {golangci_lint_tool, shellcheck_tool, conftest_tool, oras_tool, jv_tool}
}

each_row_field_mismatch(tool) if {
	every r in required_of(tool) {
		every field in ["version", "digest", "primary", "mirror_from"] {
			named_refusal(evaluate(fixture, changed_rows(r.row, {field: "different"})), r.row, r.platform)
		}
	}
}

test_each_row_field_mismatch_golangci_lint if each_row_field_mismatch(golangci_lint_tool)
test_each_row_field_mismatch_shellcheck if each_row_field_mismatch(shellcheck_tool)
test_each_row_field_mismatch_conftest if each_row_field_mismatch(conftest_tool)
test_each_row_field_mismatch_oras if each_row_field_mismatch(oras_tool)
test_each_row_field_mismatch_jv if each_row_field_mismatch(jv_tool)

# Keep each field of each tool as a separate test: every row and malformed value is still
# exercised, and no test puts more than the 12 policy evaluations of one field of one tool's two
# rows under one Conftest test deadline.
malformed_row_field_refused(field, tool) if {
	every r in required_of(tool) {
		every value in [null, "", 123, [], {}] {
			named_refusal(evaluate(fixture, changed_rows(r.row, {field: value})), r.row, r.platform)
		}
		rows_without_field := [object.remove(row, {field}) | some row in fixture_rows]
		named_refusal(evaluate(fixture, rows_without_field), r.row, r.platform)
	}
}

test_row_version_missing_or_malformed_golangci_lint if malformed_row_field_refused("version", golangci_lint_tool)
test_row_version_missing_or_malformed_shellcheck if malformed_row_field_refused("version", shellcheck_tool)
test_row_version_missing_or_malformed_conftest if malformed_row_field_refused("version", conftest_tool)
test_row_version_missing_or_malformed_oras if malformed_row_field_refused("version", oras_tool)
test_row_version_missing_or_malformed_jv if malformed_row_field_refused("version", jv_tool)
test_row_digest_missing_or_malformed_golangci_lint if malformed_row_field_refused("digest", golangci_lint_tool)
test_row_digest_missing_or_malformed_shellcheck if malformed_row_field_refused("digest", shellcheck_tool)
test_row_digest_missing_or_malformed_conftest if malformed_row_field_refused("digest", conftest_tool)
test_row_digest_missing_or_malformed_oras if malformed_row_field_refused("digest", oras_tool)
test_row_digest_missing_or_malformed_jv if malformed_row_field_refused("digest", jv_tool)
test_row_primary_missing_or_malformed_golangci_lint if malformed_row_field_refused("primary", golangci_lint_tool)
test_row_primary_missing_or_malformed_shellcheck if malformed_row_field_refused("primary", shellcheck_tool)
test_row_primary_missing_or_malformed_conftest if malformed_row_field_refused("primary", conftest_tool)
test_row_primary_missing_or_malformed_oras if malformed_row_field_refused("primary", oras_tool)
test_row_primary_missing_or_malformed_jv if malformed_row_field_refused("primary", jv_tool)
test_row_mirror_from_missing_or_malformed_golangci_lint if malformed_row_field_refused("mirror_from", golangci_lint_tool)
test_row_mirror_from_missing_or_malformed_shellcheck if malformed_row_field_refused("mirror_from", shellcheck_tool)
test_row_mirror_from_missing_or_malformed_conftest if malformed_row_field_refused("mirror_from", conftest_tool)
test_row_mirror_from_missing_or_malformed_oras if malformed_row_field_refused("mirror_from", oras_tool)
test_row_mirror_from_missing_or_malformed_jv if malformed_row_field_refused("mirror_from", jv_tool)

missing_and_duplicate_rows(tool) if {
	every r in required_of(tool) {
		missing := [row | some row in fixture_rows; row.name != r.row]
		named_refusal(evaluate(fixture, missing), r.row, r.platform)
		duplicate := array.concat(fixture_rows, [row | some row in fixture_rows; row.name == r.row])
		named_refusal(evaluate(fixture, duplicate), r.row, r.platform)
	}
}

test_missing_and_duplicate_rows_golangci_lint if missing_and_duplicate_rows(golangci_lint_tool)
test_missing_and_duplicate_rows_shellcheck if missing_and_duplicate_rows(shellcheck_tool)
test_missing_and_duplicate_rows_conftest if missing_and_duplicate_rows(conftest_tool)
test_missing_and_duplicate_rows_oras if missing_and_duplicate_rows(oras_tool)
test_missing_and_duplicate_rows_jv if missing_and_duplicate_rows(jv_tool)

pin_moves_without_rows(tool) if {
	every r in required_of(tool) {
		given := with_pins(object.union(fixture_pins, {r.tool: "1.2.4"}))
		named_refusal(evaluate(given, fixture_rows), r.row, r.platform)
	}
}

test_pin_moves_without_rows_golangci_lint if pin_moves_without_rows(golangci_lint_tool)
test_pin_moves_without_rows_shellcheck if pin_moves_without_rows(shellcheck_tool)
test_pin_moves_without_rows_conftest if pin_moves_without_rows(conftest_tool)
test_pin_moves_without_rows_oras if pin_moves_without_rows(oras_tool)
test_pin_moves_without_rows_jv if pin_moves_without_rows(jv_tool)

missing_and_malformed_pins(tool) if {
	every r in required_of(tool) {
		given := with_pins(object.remove(fixture_pins, {r.tool}))
		named_refusal(evaluate(given, fixture_rows), r.row, r.platform)
		every value in [null, "", 123, [], {}] {
			bad := with_pins(object.union(fixture_pins, {r.tool: value}))
			named_refusal(evaluate(bad, fixture_rows), r.row, r.platform)
		}
	}
}

test_missing_and_malformed_pins_golangci_lint if missing_and_malformed_pins(golangci_lint_tool)
test_missing_and_malformed_pins_shellcheck if missing_and_malformed_pins(shellcheck_tool)
test_missing_and_malformed_pins_conftest if missing_and_malformed_pins(conftest_tool)
test_missing_and_malformed_pins_oras if missing_and_malformed_pins(oras_tool)
test_missing_and_malformed_pins_jv if missing_and_malformed_pins(jv_tool)

missing_and_malformed_lock_entries(tool) if {
	every r in required_of(tool) {
		given := with_locks(object.remove(fixture_locks, {r.tool}))
		named_refusal(evaluate(given, fixture_rows), r.row, r.platform)
		every value in [null, {}, [], [null], [{}, {}]] {
			bad := with_locks(object.union(fixture_locks, {r.tool: value}))
			named_refusal(evaluate(bad, fixture_rows), r.row, r.platform)
		}
	}
}

test_missing_and_malformed_lock_entries_golangci_lint if missing_and_malformed_lock_entries(golangci_lint_tool)
test_missing_and_malformed_lock_entries_shellcheck if missing_and_malformed_lock_entries(shellcheck_tool)
test_missing_and_malformed_lock_entries_conftest if missing_and_malformed_lock_entries(conftest_tool)
test_missing_and_malformed_lock_entries_oras if missing_and_malformed_lock_entries(oras_tool)
test_missing_and_malformed_lock_entries_jv if missing_and_malformed_lock_entries(jv_tool)

each_locked_version_mismatch_or_missing(tool) if {
	every r in required_of(tool) {
		every value in ["1.2.4", null, "", 123] {
			entry := object.union(fixture_locks[r.tool][0], {"version": value})
			given := with_locks(object.union(fixture_locks, {r.tool: [entry]}))
			named_refusal(evaluate(given, fixture_rows), r.row, r.platform)
		}
	}
}

test_each_locked_version_mismatch_or_missing_golangci_lint if each_locked_version_mismatch_or_missing(golangci_lint_tool)
test_each_locked_version_mismatch_or_missing_shellcheck if each_locked_version_mismatch_or_missing(shellcheck_tool)
test_each_locked_version_mismatch_or_missing_conftest if each_locked_version_mismatch_or_missing(conftest_tool)
test_each_locked_version_mismatch_or_missing_oras if each_locked_version_mismatch_or_missing(oras_tool)
test_each_locked_version_mismatch_or_missing_jv if each_locked_version_mismatch_or_missing(jv_tool)

missing_and_malformed_platforms(tool) if {
	every r in required_of(tool) {
		key := sprintf("platforms.%s", [r.platform])
		entry := object.remove(fixture_locks[r.tool][0], {key})
		given := with_locks(object.union(fixture_locks, {r.tool: [entry]}))
		named_refusal(evaluate(given, fixture_rows), r.row, r.platform)
		every value in [null, "", [], {}, {"url": ""}, {"url": "different", "checksum": "not-sha256"}, {"url": "different", "checksum": null}] {
			bad_entry := object.union(object.remove(fixture_locks[r.tool][0], {key}), {key: value})
			bad := with_locks(object.union(fixture_locks, {r.tool: [bad_entry]}))
			named_refusal(evaluate(bad, fixture_rows), r.row, r.platform)
		}
	}
}

test_missing_and_malformed_platforms_golangci_lint if missing_and_malformed_platforms(golangci_lint_tool)
test_missing_and_malformed_platforms_shellcheck if missing_and_malformed_platforms(shellcheck_tool)
test_missing_and_malformed_platforms_conftest if missing_and_malformed_platforms(conftest_tool)
test_missing_and_malformed_platforms_oras if missing_and_malformed_platforms(oras_tool)
test_missing_and_malformed_platforms_jv if missing_and_malformed_platforms(jv_tool)

test_native_inputs_missing_or_malformed if {
	every i in [0, 1] {
		given := [file | some j, file in fixture; j != i]
		count(evaluate(given, fixture_rows)) > 0
		every value in [null, "", [], 123, {}] {
			bad := array.concat([object.union(object.remove(file, {"contents"}), {"contents": value}) | some j, file in fixture; j == i], [file | some j, file in fixture; j != i])
			count(evaluate(bad, fixture_rows)) > 0
		}
	}
}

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
	missing_platform := with_locks(object.union(fixture_locks, {tool: [entry]}))
	has_message(evaluate(missing_platform, fixture_rows), "expected a platform entry with a URL and sha256 checksum")
}
