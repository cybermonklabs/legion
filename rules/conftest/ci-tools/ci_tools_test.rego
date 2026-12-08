package main

import rego.v1

# Native manifest and Dockerfile documents, with original-byte facts beside them.
# Each query evaluates the full gate once; Conftest gives each test a five-second deadline.
fixture := data.ci_tools_fixture
fixture_input := [{"path": ci_tools, "contents": fixture.manifest}, {"path": worker_dockerfile, "contents": fixture.worker}]
fixture_bytes := object.union({p: base64.encode(t) | some p, t in fixture.text}, {".github/actions/install-tool/binary.dat": "/w=="})
fixture_context := {"ci_file_bytes": fixture_bytes, "ci_scan_paths": fixture.scan_paths, "ci_scan_listing": base64.encode(concat("", [concat("", [p, "\u0000"]) | some p in fixture.scan_paths])), "ci_own_url": base64.encode(fixture.own_url), "ci_model_tools_present": false, "ci_pin_is_manifest": {".github/workflows/solo.yaml": false}}

refusals(given, context) := {p.msg | some p in result} if {
	result := deny with input as given with data.ci_tools_context as context
}

has_refusal(given, context, fragment) if {
	some message in refusals(given, context)
	contains(message, fragment)
}

patched(operations) := json.patch(fixture_input, operations)
context_patch(operations) := json.patch(fixture_context, operations)
changed_row(index, patch) := patched([{"op": "replace", "path": sprintf("/0/contents/tools/%d", [index]), "value": object.union(fixture.manifest.tools[index], patch)}])
with_file(path, text) := object.union(fixture_context, {
	"ci_file_bytes": object.union(fixture_bytes, {path: base64.encode(text)}),
	"ci_scan_paths": array.concat(fixture.scan_paths, [path]),
	"ci_scan_listing": base64.encode(concat("", [concat("", [p, "\u0000"]) | some p in array.concat(fixture.scan_paths, [path])])),
})

test_clean_native_tree if count(refusals(fixture_input, fixture_context)) == 0

test_invalid_scan_is_named_skip if {
	result := warn with input as fixture_input with data.ci_tools_context as fixture_context
	some message in result
	contains(message, ".github/actions/install-tool/binary.dat")
	contains(message, "not valid UTF-8")
}

# N-identity: explicit combined records, not repeated CLI arguments.
test_no_combined_array if has_refusal({}, fixture_context, "combined input")
test_no_records if has_refusal([], fixture_context, ci_tools)
test_duplicate_manifest_record if has_refusal(array.concat(fixture_input, [fixture_input[0]]), fixture_context, "exactly one")
test_wrong_manifest_path if has_refusal(patched([{"op":"replace","path":"/0/path","value":"elsewhere/ci-tools.yaml"}]), fixture_context, ci_tools)
test_manifest_not_object if has_refusal(patched([{"op":"replace","path":"/0/contents","value":"text"}]), fixture_context, "object")
test_manifest_multiple_documents if has_refusal(patched([{"op":"replace","path":"/0/contents","value":[fixture.manifest, fixture.manifest]}]), fixture_context, "object")
test_worker_missing if has_refusal([fixture_input[0]], fixture_context, worker_dockerfile)
test_worker_duplicate if has_refusal(array.concat(fixture_input, [fixture_input[1]]), fixture_context, worker_dockerfile)
test_worker_not_array if has_refusal(patched([{"op":"replace","path":"/1/contents","value":{}}]), fixture_context, "instruction array")
test_worker_bad_instruction if has_refusal(patched([{"op":"add","path":"/1/contents/-","value":{"Cmd":"arg","Value":[7]}}]), fixture_context, "instruction")
test_reordered_native_inputs if count(refusals(array.reverse(fixture_input), fixture_context)) == 0

# N-types: jv and Rego both guard each declared native class.
test_tools_not_array if has_refusal(patched([{"op":"replace","path":"/0/contents/tools","value":{}}]), fixture_context, "/tools")
test_row_not_object if has_refusal(patched([{"op":"add","path":"/0/contents/tools/-","value":7}]), fixture_context, "/tools/6")
test_version_not_string if has_refusal(changed_row(0, {"version":true}), fixture_context, "/version")
test_unicode_blank_name if has_refusal(changed_row(0, {"name":"\u3000\u0085"}), fixture_context, "/name")
test_trimmed_name_duplicate if has_refusal(patched([{"op":"add","path":"/0/contents/tools/-","value":object.union(fixture.manifest.tools[0], {"name":" tool "})}]), fixture_context, "also the name")
test_max_time_zero if has_refusal(changed_row(0, {"max_time":0}), fixture_context, "/max_time")
test_max_time_false if has_refusal(changed_row(0, {"max_time":false}), fixture_context, "/max_time")
test_max_time_null if has_refusal(changed_row(0, {"max_time":null}), fixture_context, "/max_time")
test_max_time_negative_allowed if count(refusals(changed_row(0, {"max_time":-1}), fixture_context)) == 0
test_permitted_null_fields if count(refusals(changed_row(0, {"primary":null,"primary_digest":null,"primary_digest_of":null,"primary_member":null,"mirror_member":null}), fixture_context)) == 0

# Required facts cannot default to an empty successful evaluation.
required_fact_refused(key) if has_refusal(fixture_input, object.remove(fixture_context, [key]), key)
test_missing_file_bytes if required_fact_refused("ci_file_bytes")
test_missing_scan_paths if required_fact_refused("ci_scan_paths")
test_missing_listing if required_fact_refused("ci_scan_listing")
test_missing_own_url if required_fact_refused("ci_own_url")
test_missing_model_directory_fact if required_fact_refused("ci_model_tools_present")
test_model_directory_fact_not_boolean if has_refusal(fixture_input, object.union(fixture_context, {"ci_model_tools_present":"false"}), "ci_model_tools_present")
test_missing_pin_identity_fact if required_fact_refused("ci_pin_is_manifest")
test_pin_identity_fact_not_object if has_refusal(fixture_input, object.union(fixture_context, {"ci_pin_is_manifest":false}), "ci_pin_is_manifest")
test_missing_false_pin_identity if has_refusal(fixture_input, context_patch([{"op":"replace","path":"/ci_pin_is_manifest","value":{}}]), "ci_pin_is_manifest: keys")
test_extra_pin_identity if has_refusal(fixture_input, object.union(fixture_context, {"ci_pin_is_manifest":{".github/workflows/solo.yaml":false,"extra":false}}), "ci_pin_is_manifest: keys")
test_pin_identity_not_boolean if has_refusal(fixture_input, object.union(fixture_context, {"ci_pin_is_manifest":{".github/workflows/solo.yaml":null}}), "ci_pin_is_manifest: expected boolean")
test_true_pin_identity_denies_self_pin if has_refusal(fixture_input, object.union(fixture_context, {"ci_pin_is_manifest":{".github/workflows/solo.yaml":true}}), "fetches nothing and checks nothing")
test_empty_pin_identity_without_declarations if {
	given := patched([{"op":"remove","path":"/0/contents/no_second_source"}])
	context := context_patch([{"op":"replace","path":"/ci_pin_is_manifest","value":{}}])
	not has_refusal(given, context, "ci_pin_is_manifest")
}
test_file_bytes_not_string if has_refusal(fixture_input, context_patch([{"op":"replace","path":"/ci_file_bytes/.bun-version","value":7}]), ".bun-version")
test_scan_path_not_string if has_refusal(fixture_input, context_patch([{"op":"add","path":"/ci_scan_paths/-","value":7}]), "ci_scan_paths")

# N-framing and N-inventory: original listing bytes, supplied names and loaded keys agree.
test_listing_unterminated if has_refusal(fixture_input, object.union(fixture_context, {"ci_scan_listing":base64.encode(".github/ci-tools.yaml")}), "NUL-terminated")
test_listing_invalid_filename_utf8 if has_refusal(fixture_input, object.union(fixture_context, {"ci_scan_listing":"LmdpdGh1Yi//AA=="}), "UTF-8")
test_listing_duplicate if has_refusal(fixture_input, object.union(fixture_context, {"ci_scan_listing":base64.encode(".github/ci-tools.yaml\u0000.github/ci-tools.yaml\u0000")}), "duplicate")
test_scan_paths_duplicate if has_refusal(fixture_input, object.union(fixture_context, {"ci_scan_paths":array.concat(fixture.scan_paths, [fixture.scan_paths[0]])}), "duplicate")
test_listed_file_unloaded if has_refusal(fixture_input, context_patch([{"op":"remove","path":"/ci_file_bytes/.github~1workflows~1solo.yaml"}]), ".github/workflows/solo.yaml")
test_loaded_file_unlisted if has_refusal(fixture_input, context_patch([{"op":"add","path":"/ci_file_bytes/.github~1extra","value":""}]), ".github/extra")
test_supplied_file_omitted if has_refusal(fixture_input, object.union(fixture_context, {"ci_scan_paths":array.slice(fixture.scan_paths, 1, count(fixture.scan_paths))}), "listing")
test_original_listing_omitted if has_refusal(fixture_input, object.union(fixture_context, {"ci_scan_listing":base64.encode(concat("", [concat("", [p,"\u0000"]) | some p in array.slice(fixture.scan_paths, 1, count(fixture.scan_paths))]))}), "listing")
test_unrequired_outside_record if has_refusal(fixture_input, context_patch([{"op":"add","path":"/ci_file_bytes/elsewhere~1x","value":""}]), "elsewhere/x")
test_invalid_required_utf8 if has_refusal(fixture_input, context_patch([{"op":"replace","path":"/ci_file_bytes/.bun-version","value":"/w=="}]), ".bun-version")
test_missing_required_file if has_refusal(fixture_input, context_patch([{"op":"remove","path":"/ci_file_bytes/.bun-version"}]), ".bun-version")
test_missing_declared_pin if has_refusal(fixture_input, context_patch([{"op":"remove","path":"/ci_file_bytes/.github~1workflows~1solo.yaml"}]), "/no_second_source/0/pinned_in")
test_malformed_file_base64 if has_refusal(fixture_input, context_patch([{"op":"replace","path":"/ci_file_bytes/.bun-version","value":"!not-base64!"}]), "base64")
# Full-policy base64 controls on a required input and an arbitrary scan file. A malformed value
# is an input failure, never text or a named skip, and so is an unpadded, line-broken or
# noncanonical spelling of "9.9.9", whose canonical encoding the last control accepts.
bytes_refused_as_base64(path, encoded) if has_refusal(fixture_input, context_patch([{"op":"replace","path":concat("", ["/ci_file_bytes/", replace(path, "/", "~1")]),"value":encoded}]), concat("", [path, ": malformed base64 file bytes"]))
base64_controls(encoded) if {
	bytes_refused_as_base64(".bun-version", encoded)
	bytes_refused_as_base64(".github/actions/install-tool/action.yml", encoded)
}
test_base64_malformed if base64_controls("!")
test_base64_unpadded if base64_controls("OS45Ljk")
test_base64_line_break if base64_controls("OS45Ljk=\n")
test_base64_noncanonical_bits if base64_controls("OS45Ljl=")
test_base64_canonical_control if {
	not bytes_refused_as_base64(".bun-version", "OS45Ljk=")
	not bytes_refused_as_base64(".github/actions/install-tool/action.yml", "OS45Ljk=")
}
test_malformed_own_base64 if has_refusal(fixture_input, object.union(fixture_context, {"ci_own_url":"!"}), "ci_own_url")
test_own_not_an_address if has_refusal(fixture_input, object.union(fixture_context, {"ci_own_url":base64.encode("not-an-address")}), "release-asset address")
test_own_repository_casefolded if count(refusals(fixture_input, with_file(".github/workflows/publish.yaml", "curl https://github.com/CyberMonkLabs/Legion/releases/download/v1/a"))) == 0

# Pinned-runtime UTF-8 round trips distinguish replacement text from invalid bytes.
test_utf8_invalid_matrix if { every encoded in ["wK8=", "7aCA", "4oI=", "gA==", "/w=="] { not valid_utf8(encoded) } }
test_utf8_valid_matrix if { every encoded in ["w6k=", "77++", "77u/", "YQBi", "77+9", ""] { valid_utf8(encoded) } }

# N-pairing: a separate availability predicate must work before iterating the deny set.
test_pairing_directory_trigger if has_refusal(fixture_input, object.union(fixture_context, {"ci_model_tools_present":true}), "quint row is missing")
test_pairing_missing_package if {
	result := deny with input as fixture_input with data.ci_tools_context as object.union(fixture_context, {"ci_model_tools_present":true}) with data.ci_tools.pairing as {}
	some p in result
	contains(p.msg, "pairing policy is unavailable")
}
test_pairing_empty_or_wrong_package if {
	result := deny with input as fixture_input with data.ci_tools_context as object.union(fixture_context, {"ci_model_tools_present":true}) with data.ci_tools.pairing as {"other":[]}
	some p in result
	contains(p.msg, "pairing policy is unavailable")
}
test_pairing_apalache_arm_trigger if has_refusal(patched([{"op":"add","path":"/0/contents/tools/-","value":object.union(fixture.manifest.tools[0], {"name":"apalache-aarch64"})}]), fixture_context, "quint row is missing")

# All 26 measured URL guards remain byte-for-byte semantic fixtures.
start_guard_cases_read(low, high) if {
	every case in array.slice(data.ci_tools_guard_cases, low, high) {
		found := sort([[a.line, a.url, a.group] | some body in [asset_body, api_body]; some h in hits(sweep(body), case.text); a := address(h)])
		found == sort([[f.line, f.url, f.repository] | some f in case.found])
	}
}
test_start_guard_cases_0_to_8 if start_guard_cases_read(0, 9)
test_start_guard_cases_9_to_17 if start_guard_cases_read(9, 18)
test_start_guard_cases_from_18 if start_guard_cases_read(18, count(data.ci_tools_guard_cases))
test_unicode_text_boundaries if {
	py_strip("\u001c x \u3000") == "x"
	one_line("a\u2028b \u00a0 c\n") == "a b c"
	splitlines("a\r\nb\u0085c\n") == ["a", "b", "c"]
	splitlines("") == []
	splitlines("\n") == [""]
	fold("STRASSE") == fold("straße")
	fold("ﬁle") == fold("FILE")
	fold("ſ") == fold("S")
	fold("K") == fold("k")
	fold("İ") != fold("i")
}

test_rule_three_skips_test_basename if count(refusals(fixture_input, with_file(".github/scripts/thing.test.sh", "curl https://github.com/other/thing/releases/download/v1/a"))) == 0
test_rule_three_reads_script if has_refusal(fixture_input, with_file(".github/scripts/thing.sh", "curl https://github.com/other/thing/releases/download/v1/a"), ".github/scripts/thing.sh:1: this file fetches")
test_rule_family_primary_url if has_refusal(changed_row(0, {"primary":"https://github.com/example/tool/releases/download/v0.9.0/a"}), fixture_context, "which that URL does not hold")
test_rule_family_bun_pin if has_refusal(fixture_input, object.union(fixture_context, {"ci_file_bytes":object.union(fixture_bytes, {".bun-version":base64.encode("9.9.8\n")})}), "and .bun-version pins 9.9.8")
test_rule_family_decline_why if has_refusal(patched([{"op":"replace","path":"/0/contents/no_second_source/0/why","value":"TODO"}]), fixture_context, "says nothing a reader")
test_rule_family_blob_reference if has_refusal(fixture_input, with_file(".github/notes.md", "ghcr.io/example/fixture/ci@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), "a registry reference")
test_rule_family_download_host if has_refusal(fixture_input, with_file(".github/scripts/cli.sh", "x\ncurl https://GET.pulumi.com/releases/sdk/pulumi-v1.tar.gz"), ".github/scripts/cli.sh:2: this file fetches a download")
test_rule_family_arm_orphan if has_refusal(changed_row(0, {"name":"orphan-aarch64"}), fixture_context, "base name")

# N-ARG-host: instruction and assignment order, later bare redeclarations, source claims.
test_last_assigned_arg if assigned_arg("PIN", [{"Cmd":"arg","Value":["PIN=old","PIN=new"]},{"Cmd":"arg","Value":["PIN"]}]) == "new"
test_host_userinfo_case_port if url_host("HTTPS://user:password@GET.PULUMI.COM:443/releases/v1") == "get.pulumi.com"
test_host_brackets if url_host("https://[2001:db8::1]:443/v1") == "2001:db8::1"
test_malformed_host_claim if has_refusal(changed_row(5, {"second_url":"get.pulumi.com/plugin-v4.4.4"}), fixture_context, "cannot name the host")
