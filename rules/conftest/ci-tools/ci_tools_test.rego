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

test_clean_tree_passes_with_its_summary if {
	count(refusals(fixture)) == 0
	summaries(fixture) == {".github/ci-tools.yaml holds 6 row(s), each agreeing with the pin that installs it, and 1 no_second_source entry; 2 tool URL(s) fetched by the 3 file(s) under .github that rule 3 reads, this manifest not among them, name one of those; of 4 file(s) under .github swept, none names a tool blob by a registry reference; 1 file(s) under .github are not valid UTF-8, so neither rule read them: .github/actions/install-tool/binary.dat"}
}

test_input_that_is_not_one_document_fails_closed if {
	every bad in [{}, [], [{"path": "a", "contents": fixture}, {"path": "b", "contents": fixture}], [{"path": "a", "contents": "text"}]] {
		result := deny with input as bad
		some p in result
		startswith(p.msg, "preparation error: expected one JSON document")
		nothing := warn with input as bad
		count(nothing) == 0
	}
}

test_every_key_of_the_document_is_required if {
	every key in ["manifest", "inputs", "directories", "pins", "files", "children"] {
		result := refusals(object.remove(fixture, [key]))
		some message in result
		startswith(message, "preparation error: the collected document carries no ")
		endswith(message, key)
		count(summaries(object.remove(fixture, [key]))) == 0
	}
}

test_find_and_the_walk_must_list_one_tree if {
	"preparation error: find lists .github/actions/install-tool/action.yml, and the collector carries no record of it" in refusals(patched([{"op": "remove", "path": "/files/0"}]))
	"preparation error: the collector carries .github/extra, which find does not list" in refusals(patched([{"op": "add", "path": "/files/-", "value": {"path": ".github/extra", "state": "text", "text": ""}}]))
	"preparation error: the collector carries more than one record of .github/actions/install-tool/action.yml" in refusals(patched([{"op": "add", "path": "/files/-", "value": fixture.files[0]}]))
	"preparation error: the collector carries a record of elsewhere/x, which is not a read of a file under .github" in refusals(patched([{"op": "replace", "path": "/files/0/path", "value": "elsewhere/x"}]))
	some failed in refusals(patched([{"op": "replace", "path": "/children/0/status", "value": 1}]))
	startswith(failed, "preparation error: find exited 1 listing .github")
	"preparation error: find's listing of .github is not NUL-terminated" in refusals(patched([{"op": "replace", "path": "/children/0/stdout", "value": ".github/ci-tools.yaml"}]))
}

test_each_input_is_required_once if {
	"preparation error: expected one record of packages/daemon/docker/worker.Dockerfile among the collected inputs, found 0" in refusals(patched([{"op": "remove", "path": "/inputs/1"}]))
	"preparation error: expected one record of packages/daemon/docker/worker.Dockerfile among the collected inputs, found 2" in refusals(patched([{"op": "add", "path": "/inputs/-", "value": fixture.inputs[1]}]))
	"preparation error: expected one result of the pairing command, found 0" in refusals(patched([{"op": "remove", "path": "/children/2"}]))
	some missing in refusals(patched([{"op": "replace", "path": "/children/1", "value": {"name": "repo-paths", "state": "missing", "error": "no status"}}]))
	startswith(missing, "preparation error: the repo-paths command left no result the collector could read")
	"preparation error: the collected files hold 7, which is not a record" in refusals(patched([{"op": "add", "path": "/files/-", "value": 7}]))
}

test_a_missing_or_undecodable_pin_input_is_refused if {
	"packages/daemon/docker/worker.Dockerfile:1: this file is missing or is not readable as text, and the mise, jj and uv rows of .github/ci-tools.yaml carry the versions its ARG MISE_VERSION, ARG JJ_TOOL and ARG UV_VERSION pin" in refusals(patched([{"op": "replace", "path": "/inputs/1", "value": {"path": "packages/daemon/docker/worker.Dockerfile", "state": "undecodable", "error": "invalid start byte"}}]))
	".bun-version:1: this file is missing, and every bun row of .github/ci-tools.yaml carries the version it pins" in refusals(patched([{"op": "replace", "path": "/inputs/0", "value": {"path": ".bun-version", "state": "missing"}}]))
}

test_repo_paths_must_answer_with_an_own_address if {
	failed := refusals(patched([
		{"op": "replace", "path": "/children/1/status", "value": 2},
		{"op": "replace", "path": "/children/1/stderr", "value": "no answer\n"},
	]))
	"::error file=.github/ci-tools.yaml::.github/scripts/repo-paths.sh did not answer plugin_download_url (it exited 2: no answer), and this gate allows a release-asset URL of this repository's own by reading that answer. Without it every rule below would judge this repository's own published address as a fetch." in failed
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

test_the_pairing_check_is_read_where_the_installer_is if {
	".github/ci-tools.yaml:1: cannot check the Quint release pairing: ci-tools: line 1: .github/scripts/ci-tools.sh: No such file or directory" in refusals(patched([{"op": "replace", "path": "/directories/0/is_dir", "value": true}]))
	".github/ci-tools.yaml:3: the quint row is missing from the Quint release pairing" in refusals(pairing_with("quint\tversion\tthe quint row is missing from the Quint release pairing\n", 0, ""))
	".github/ci-tools.yaml:5: the tool row's version is wrong\twith a tab" in refusals(pairing_with("tool\tversion\tthe tool row's version is wrong\twith a tab\n", 0, ""))
	".github/ci-tools.yaml:1: cannot check the Quint release pairing: .github/scripts/ci-tools.sh printed garbage, which is not a <row>\\t<field>\\t<message> record" in refusals(pairing_with("garbage\n", 0, ""))
	count(refusals(pairing_with("", 0, "a warning of the check\n"))) == 0
}

test_start_guard_reads_what_the_look_behind_read if {
	count(data.ci_tools_guard_cases) > 20
	every case in data.ci_tools_guard_cases {
		found := sort([[a.line, a.url, a.group] |
			some body in [asset_body, api_body]
			some h in hits(sweep(body), case.text)
			a := address(h)
		])
		found == sort([[f.line, f.url, f.repository] | some f in case.found])
	}
}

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

test_rule_three_reads_neither_the_manifest_nor_a_test_file if {
	count(refusals(with_file(".github/scripts/thing.test.sh", "curl -O https://github.com/other/thing/releases/download/v1/thing.tar.gz"))) == 0
	".github/scripts/thing.sh:1: this file fetches a release asset of other/thing at https://github.com/other/thing/releases/download/v1/thing.tar.gz, and no row of .github/ci-tools.yaml names that URL. A tool CI installs from a release asset has a second source, and a fetch nothing names has none. Add a row naming its second source and fetch it with .github/scripts/ci-tools.sh, or, where those bytes are published nowhere but there, a no_second_source entry carrying url, digest, pinned_in, why." in refusals(with_file(".github/scripts/thing.sh", "curl -O https://github.com/other/thing/releases/download/v1/thing.tar.gz"))
}

test_each_rule_family_refuses if {
	some url in refusals(patched([{"op": "replace", "path": "/manifest/root/fields/tools/items/0/fields/primary/text", "value": "https://github.com/example/tool/releases/download/v0.9.0/tool.tar.gz"}]))
	contains(url, "the tool row's primary is https://github.com/example/tool/releases/download/v0.9.0/tool.tar.gz and this row's version is 1.0.0")
	some bun in refusals(patched([{"op": "replace", "path": "/inputs/0/text", "value": "9.9.8\n"}]))
	contains(bun, "the bun-linux-x64 row's version is 9.9.9 and .bun-version pins 9.9.8")
	some why in refusals(patched([{"op": "replace", "path": "/manifest/root/fields/no_second_source/items/0/fields/why/text", "value": "TODO"}]))
	contains(why, "this entry's why is TODO, which says nothing a reader could act on")
	some short in refusals(with_file(".github/notes.md", "image ghcr.io/example/fixture/ci@sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071"))
	startswith(short, ".github/notes.md:1: this file names the tool row's blob as ghcr.io/example/fixture/ci@sha256:")
	some host in refusals(with_file(".github/scripts/cli.sh", "x\ncurl -O https://GET.pulumi.com/releases/sdk/pulumi-v1.tar.gz"))
	startswith(host, ".github/scripts/cli.sh:2: this file fetches a download from get.pulumi.com at https://GET.pulumi.com/releases/sdk/pulumi-v1.tar.gz")
	some arm in refusals(patched([{"op": "replace", "path": "/manifest/root/fields/tools/items/1/fields/name/text", "value": "mise-aarch64"}]))
	contains(arm, "the mise-aarch64 row is the arm64 build of a mise row this file does not hold")
}
