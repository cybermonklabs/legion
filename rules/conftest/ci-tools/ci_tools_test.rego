package main

import rego.v1

# fixtures.json holds two things. ci_tools_fixture is the document .github/scripts/ci-tools-input.py
# wrote over a miniature tree, with the three commands' results as .github/scripts/check-ci-tools.sh
# runs them: the six rows of check-ci-tools.test.sh's green tree, one no_second_source entry its
# workflow fetches and pins, an action, a file that is not UTF-8, find's listing, repo-paths.sh's
# answer, and a pairing check that failed because that tree holds no helper, which nothing there
# asks for. ci_tools_guard_cases are texts and the addresses the gate's own Python patterns, start
# guard and all, found in each, computed with Python's re. A case below changes one thing in the
# document and says what the policy then refuses.
fixture := data.ci_tools_fixture

given(document) := [{"path": "ci-tools.json", "contents": document}]

refusals(document) := {p.msg | some p in result} if result := deny with input as given(document)

summaries(document) := result if result := warn with input as given(document)

patched(operations) := json.patch(fixture, operations)

# with_file(path, text): the fixture with one more file under .github, in the walk and in find's
# listing alike.
with_file(path, text) := patched([
	{"op": "add", "path": "/files/-", "value": {"path": path, "state": "text", "text": text}},
	{"op": "replace", "path": "/children/0/stdout", "value": concat("", [fixture.children[0].stdout, path, "\u0000"])},
])

# OPA holds each test query to its default five-second deadline, and the lint job runs this check
# beside its other checks. So no test rule below evaluates the policy more than once: a case that
# holds one document to a refusal and to no summary is two rules, and the guard cases run in
# shards.
test_clean_tree_passes if count(refusals(fixture)) == 0

test_clean_tree_has_its_summary if {
	summaries(fixture) == {".github/ci-tools.yaml holds 6 row(s), each agreeing with the pin that installs it, and 1 no_second_source entry; 2 tool URL(s) fetched by the 3 file(s) under .github that rule 3 reads, this manifest not among them, name one of those; of 4 file(s) under .github swept, none names a tool blob by a registry reference; 1 file(s) under .github are not valid UTF-8, so neither rule read them: .github/actions/install-tool/binary.dat"}
}

# An input that is not one JSON document fails closed: a preparation refusal, and no summary.
not_one_document_refused(bad) if {
	result := deny with input as bad
	some p in result
	startswith(p.msg, "preparation error: expected one JSON document")
}

not_one_document_unsummarised(bad) if {
	nothing := warn with input as bad
	count(nothing) == 0
}

test_not_one_document_empty_object_refused if not_one_document_refused({})

test_not_one_document_empty_object_has_no_summary if not_one_document_unsummarised({})

test_not_one_document_empty_list_refused if not_one_document_refused([])

test_not_one_document_empty_list_has_no_summary if not_one_document_unsummarised([])

test_not_one_document_two_documents_refused if {
	not_one_document_refused([{"path": "a", "contents": fixture}, {"path": "b", "contents": fixture}])
}

test_not_one_document_two_documents_have_no_summary if {
	not_one_document_unsummarised([{"path": "a", "contents": fixture}, {"path": "b", "contents": fixture}])
}

test_not_one_document_text_contents_refused if not_one_document_refused([{"path": "a", "contents": "text"}])

test_not_one_document_text_contents_have_no_summary if not_one_document_unsummarised([{"path": "a", "contents": "text"}])

# Every key of the document is required: without it, a preparation refusal that names it, and no
# summary.
required_key_refused(key) if {
	result := refusals(object.remove(fixture, [key]))
	some message in result
	startswith(message, "preparation error: the collected document carries no ")
	endswith(message, key)
}

required_key_unsummarised(key) if count(summaries(object.remove(fixture, [key]))) == 0

test_required_key_manifest_refused if required_key_refused("manifest")

test_required_key_manifest_has_no_summary if required_key_unsummarised("manifest")

test_required_key_inputs_refused if required_key_refused("inputs")

test_required_key_inputs_has_no_summary if required_key_unsummarised("inputs")

test_required_key_directories_refused if required_key_refused("directories")

test_required_key_directories_has_no_summary if required_key_unsummarised("directories")

test_required_key_pins_refused if required_key_refused("pins")

test_required_key_pins_has_no_summary if required_key_unsummarised("pins")

test_required_key_files_refused if required_key_refused("files")

test_required_key_files_has_no_summary if required_key_unsummarised("files")

test_required_key_children_refused if required_key_refused("children")

test_required_key_children_has_no_summary if required_key_unsummarised("children")

# find and the walk must list one tree.
test_one_tree_listed_file_unrecorded if {
	"preparation error: find lists .github/actions/install-tool/action.yml, and the collector carries no record of it" in refusals(patched([{"op": "remove", "path": "/files/0"}]))
}

test_one_tree_recorded_file_unlisted if {
	"preparation error: the collector carries .github/extra, which find does not list" in refusals(patched([{"op": "add", "path": "/files/-", "value": {"path": ".github/extra", "state": "text", "text": ""}}]))
}

test_one_tree_file_recorded_twice if {
	"preparation error: the collector carries more than one record of .github/actions/install-tool/action.yml" in refusals(patched([{"op": "add", "path": "/files/-", "value": fixture.files[0]}]))
}

test_one_tree_record_outside_github if {
	"preparation error: the collector carries a record of elsewhere/x, which is not a read of a file under .github" in refusals(patched([{"op": "replace", "path": "/files/0/path", "value": "elsewhere/x"}]))
}

test_one_tree_find_failed if {
	some failed in refusals(patched([{"op": "replace", "path": "/children/0/status", "value": 1}]))
	startswith(failed, "preparation error: find exited 1 listing .github")
}

test_one_tree_listing_not_nul_terminated if {
	"preparation error: find's listing of .github is not NUL-terminated" in refusals(patched([{"op": "replace", "path": "/children/0/stdout", "value": ".github/ci-tools.yaml"}]))
}

# Each input is required once.
test_input_once_worker_dockerfile_missing if {
	"preparation error: expected one record of packages/daemon/docker/worker.Dockerfile among the collected inputs, found 0" in refusals(patched([{"op": "remove", "path": "/inputs/1"}]))
}

test_input_once_worker_dockerfile_twice if {
	"preparation error: expected one record of packages/daemon/docker/worker.Dockerfile among the collected inputs, found 2" in refusals(patched([{"op": "add", "path": "/inputs/-", "value": fixture.inputs[1]}]))
}

test_input_once_pairing_result_missing if {
	"preparation error: expected one result of the pairing command, found 0" in refusals(patched([{"op": "remove", "path": "/children/2"}]))
}

test_input_once_repo_paths_result_unreadable if {
	some missing in refusals(patched([{"op": "replace", "path": "/children/1", "value": {"name": "repo-paths", "state": "missing", "error": "no status"}}]))
	startswith(missing, "preparation error: the repo-paths command left no result the collector could read")
}

test_input_once_file_record_not_a_record if {
	"preparation error: the collected files hold 7, which is not a record" in refusals(patched([{"op": "add", "path": "/files/-", "value": 7}]))
}

# A missing or undecodable pin input is refused.
test_pin_input_undecodable_refused if {
	"packages/daemon/docker/worker.Dockerfile:1: this file is missing or is not readable as text, and the mise, jj and uv rows of .github/ci-tools.yaml carry the versions its ARG MISE_VERSION, ARG JJ_TOOL and ARG UV_VERSION pin" in refusals(patched([{"op": "replace", "path": "/inputs/1", "value": {"path": "packages/daemon/docker/worker.Dockerfile", "state": "undecodable", "error": "invalid start byte"}}]))
}

test_pin_input_missing_refused if {
	".bun-version:1: this file is missing, and every bun row of .github/ci-tools.yaml carries the version it pins" in refusals(patched([{"op": "replace", "path": "/inputs/0", "value": {"path": ".bun-version", "state": "missing"}}]))
}

# repo-paths.sh must answer, with an address of this repository's own.
test_repo_paths_unanswered_refused if {
	failed := refusals(patched([
		{"op": "replace", "path": "/children/1/status", "value": 2},
		{"op": "replace", "path": "/children/1/stderr", "value": "no answer\n"},
	]))
	"::error file=.github/ci-tools.yaml::.github/scripts/repo-paths.sh did not answer plugin_download_url (it exited 2: no answer), and this gate allows a release-asset URL of this repository's own by reading that answer. Without it every rule below would judge this repository's own published address as a fetch." in failed
}

test_repo_paths_not_an_address_refused if {
	"::error file=.github/ci-tools.yaml::.github/scripts/repo-paths.sh answered plugin_download_url with not-an-address, which is not a GitHub release-asset address, so this gate cannot read this repository's own name out of it." in refusals(patched([{"op": "replace", "path": "/children/1/stdout", "value": "not-an-address\n"}]))
}

test_own_repository_is_compared_casefolded if {
	count(refusals(with_file(".github/workflows/publish.yaml", "curl -O https://github.com/CyberMonkLabs/Legion/releases/download/v1/a.tar.gz"))) == 0
}

# The pairing is read where the model installer's directory is or a bundle row is: the
# fixture's failed check asks for nothing, and the same failure behind the directory is refused.
pairing_with(stdout, status, stderr) := patched([
	{"op": "replace", "path": "/directories/0/is_dir", "value": true},
	{"op": "replace", "path": "/children/2/stdout", "value": stdout},
	{"op": "replace", "path": "/children/2/status", "value": status},
	{"op": "replace", "path": "/children/2/stderr", "value": stderr},
])

test_pairing_failure_behind_the_installer_refused if {
	".github/ci-tools.yaml:1: cannot check the Quint release pairing: ci-tools: line 1: .github/scripts/ci-tools.sh: No such file or directory" in refusals(patched([{"op": "replace", "path": "/directories/0/is_dir", "value": true}]))
}

test_pairing_missing_row_refused if {
	".github/ci-tools.yaml:3: the quint row is missing from the Quint release pairing" in refusals(pairing_with("quint\tversion\tthe quint row is missing from the Quint release pairing\n", 0, ""))
}

test_pairing_message_keeps_its_tab if {
	".github/ci-tools.yaml:5: the tool row's version is wrong\twith a tab" in refusals(pairing_with("tool\tversion\tthe tool row's version is wrong\twith a tab\n", 0, ""))
}

test_pairing_garbage_record_refused if {
	".github/ci-tools.yaml:1: cannot check the Quint release pairing: .github/scripts/ci-tools.sh printed garbage, which is not a <row>\\t<field>\\t<message> record" in refusals(pairing_with("garbage\n", 0, ""))
}

test_pairing_warning_alone_refuses_nothing if {
	count(refusals(pairing_with("", 0, "a warning of the check\n"))) == 0
}

# The start guard reads what the look-behind read: each guard case's addresses, by both bodies,
# are the ones Python's re found. The cases run in shards of consecutive indices, and the last
# shard runs to the end of the list, so each case of fixtures.json is read by exactly one shard.
start_guard_cases_read(low, high) if {
	every case in array.slice(data.ci_tools_guard_cases, low, high) {
		found := sort([[a.line, a.url, a.group] |
			some body in [asset_body, api_body]
			some h in hits(sweep(body), case.text)
			a := address(h)
		])
		found == sort([[f.line, f.url, f.repository] | some f in case.found])
	}
}

test_start_guard_cases_0_to_8 if start_guard_cases_read(0, 9)

test_start_guard_cases_9_to_17 if start_guard_cases_read(9, 18)

test_start_guard_cases_from_18 if start_guard_cases_read(18, count(data.ci_tools_guard_cases))

test_python_readings_of_text if {
	py_strip("\u001c x \u3000") == "x"
	one_line("a\u2028b \u00a0 c\n") == "a b c"
	splitlines("a\r\nb\u0085c\n") == ["a", "b", "c"]
	splitlines("") == []
	splitlines("\n") == [""]
	fold("STRASSE") == fold("stra\u00dfe")
	fold("\ufb01le") == fold("FILE")
	fold("\u017f") == fold("S")
	fold("\u212a") == fold("k")
	fold("\u0130") != fold("i")
}

# Rule three reads no test file, and reads the same fetch in a script beside it.
test_rule_three_skips_a_test_file if {
	count(refusals(with_file(".github/scripts/thing.test.sh", "curl -O https://github.com/other/thing/releases/download/v1/thing.tar.gz"))) == 0
}

test_rule_three_reads_a_script if {
	".github/scripts/thing.sh:1: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/download/v1/thing.tar.gz, and no row of .github/ci-tools.yaml names that URL. A tool CI installs from a release asset has a second source, and a fetch nothing names has none. Add a row naming its second source and fetch it with .github/scripts/ci-tools.sh, or, where those bytes are published nowhere but there, a no_second_source entry carrying url, digest, pinned_in, why." in refusals(with_file(".github/scripts/thing.sh", "curl -O https://github.com/other/thing/releases/download/v1/thing.tar.gz"))
}

# Each rule family refuses.
test_rule_family_primary_url_refuses if {
	some url in refusals(patched([{"op": "replace", "path": "/manifest/root/fields/tools/items/0/fields/primary/text", "value": "https://github.com/example/tool/releases/download/v0.9.0/tool.tar.gz"}]))
	contains(url, "the tool row's primary is https://github.com/example/tool/releases/download/v0.9.0/tool.tar.gz and this row's version is 1.0.0")
}

test_rule_family_bun_pin_refuses if {
	some bun in refusals(patched([{"op": "replace", "path": "/inputs/0/text", "value": "9.9.8\n"}]))
	contains(bun, "the bun-linux-x64 row's version is 9.9.9 and .bun-version pins 9.9.8")
}

test_rule_family_decline_why_refuses if {
	some why in refusals(patched([{"op": "replace", "path": "/manifest/root/fields/no_second_source/items/0/fields/why/text", "value": "TODO"}]))
	contains(why, "this entry's why is TODO, which says nothing a reader could act on")
}

test_rule_family_blob_reference_refuses if {
	some short in refusals(with_file(".github/notes.md", "image ghcr.io/example/fixture/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071"))
	startswith(short, ".github/notes.md:1: this file names the tool row's blob as ghcr.io/example/fixture/ci@sha256:")
}

test_rule_family_download_host_refuses if {
	some host in refusals(with_file(".github/scripts/cli.sh", "x\ncurl -O https://GET.pulumi.com/releases/sdk/pulumi-v1.tar.gz"))
	startswith(host, ".github/scripts/cli.sh:2: this file fetches a download from get.pulumi.com at https://GET.pulumi.com/releases/sdk/pulumi-v1.tar.gz")
}

test_rule_family_arm_row_refuses if {
	some arm in refusals(patched([{"op": "replace", "path": "/manifest/root/fields/tools/items/1/fields/name/text", "value": "mise-aarch64"}]))
	contains(arm, "the mise-aarch64 row is the arm64 build of a mise row this file does not hold")
}
