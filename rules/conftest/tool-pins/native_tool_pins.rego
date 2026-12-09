package native_tool_pins

import rego.v1

# Identity inventories only. Versions, checksums and language package ownership
# come from the canonical manifest/locks and native repository acquisition.
checkers := {"actionlint": "actionlint", "conftest": "conftest", "golangci_lint": "golangci-lint", "jv": "jv", "shellcheck": "shellcheck"}
platforms := {
	"amd64": {"os": "linux", "cpu": "amd64", "suffix": ""},
	"arm64": {"os": "linux", "cpu": "arm64", "suffix": "-aarch64"},
	"darwin-amd64": {"os": "darwin", "cpu": "amd64", "suffix": "-darwin"},
	"darwin-arm64": {"os": "darwin", "cpu": "arm64", "suffix": "-darwin-aarch64"},
}
required_checks := {
	"//.github/scripts:quality_class_check": {"check": "census", "roles": {"conftest", "bun", "shell", "adapter"}},
	"//.github/scripts:shellcheck_check": {"check": "shellcheck", "roles": {"shellcheck", "shell", "adapter"}},
	"//.github/scripts:biome_tree_check": {"check": "biome", "roles": {"biome", "bun", "adapter"}},
	"//.github/scripts:gofmt_check": {"check": "gofmt", "roles": {"gofmt"}},
	"//.github/scripts:dispatch_envoy_boundary": {"check": "boundary", "roles": {"go", "dispatch_modules", "golangci_lint"}},
	"//.github/scripts:actionlint": {"check": "actionlint", "roles": {"actionlint", "shellcheck"}},
	"//scripts:bun_test_semantic_line_breaks_guides": {"check": "guides", "roles": {"bun"}},
	"//.github/scripts:check_ci_tools": {"check": "ci_tools", "roles": {"jv", "conftest", "shell"}},
	"//:check_tool_pins": {"check": "tool_pins", "roles": {"conftest", "go", "shell"}},
}
document_roles := {"manifest", "module_lock", "consumer_bindings", "self_bindings", "package", "bun_lock", "bun_version", "go_work", "go_sdk"}

table(value) := value if is_object(value) else := {}
as_array(value) := value if is_array(value) else := []
text(value) := value if is_string(value) else := ""
nonempty(value) if { is_string(value); value != "" }
sha256(value) if { is_string(value); regex.match(`^[0-9a-f]{64}$`, value) }
version(value) if { is_string(value); regex.match(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`, value) }
local_label(value) := trim_prefix(value, "@@") if startswith(value, "@@//") else := value

contracts := [entry | some entry in as_array(input); is_object(entry); basename := array.reverse(split(text(object.get(entry, "path", "")), "/"))[0]; basename == "pin-inputs.v1.json"]
contract := table(object.get(contracts[0], "contents", null)) if count(contracts) == 1 else := {}
paths := table(object.get(contract, "documents", null))
resolution_paths := table(object.get(contract, "resolutions", null))
expected_tools := table(object.get(contract, "expected_tools", null))
entries(path) := [entry | some entry in as_array(input); is_object(entry); object.get(entry, "path", null) == path]
value(path) := object.get(entries(path)[0], "contents", null) if count(entries(path)) == 1 else := null
document(role) := table(value(object.get(paths, role, "")))
resolution(role) := table(value(object.get(resolution_paths, role, "")))
expected_paths := union({
	{object.get(contracts[0], "path", "") | count(contracts) == 1},
	{path | some path in paths},
	{path | some path in resolution_paths},
})

deny contains "pin inputs: expected Conftest's combined array of native YAML/JSON documents" if not is_array(input)
deny contains sprintf("pin-inputs.v1.json: expected exactly one contract document, found %d", [count(contracts)]) if count(contracts) != 1
deny contains "pin-inputs.v1.json: unknown or malformed schema, document map, platform or configuration" if not valid_contract

valid_contract if {
	contract.schema == "legion.pin-inputs.v1"
	contract.schema_version == 1
	object.keys(paths) == document_roles
	object.keys(resolution_paths) == object.keys(checkers)
	count({path | some path in paths}) == count(document_roles)
	count({path | some path in resolution_paths}) == count(checkers)
	count(expected_paths) == 1 + count(document_roles) + count(checkers)
	nonempty(contract.manifest_label)
	valid_configuration(contract.configuration)
	contract.platform == contract.configuration.platform
	some platform in platforms
	contract.platform == sprintf("%s-%s", [platform.os, platform.cpu])
	every path in expected_paths { nonempty(path) }
	every role in {"actionlint", "conftest", "golangci_lint", "jv", "shellcheck", "go", "gofmt", "bun", "biome"} {
		tool := object.get(expected_tools, role, {})
		nonempty(object.get(tool, "label", null))
		valid_file(object.get(tool, "file", null))
	}
	local_label(expected_tools.go.label) == "//bazel/tools:go"
	local_label(expected_tools.gofmt.label) == "//bazel/tools:gofmt"
}

deny contains sprintf("%v: expected exactly one native input document, found %d", [path, count(entries(path))]) if { some path in expected_paths; count(entries(path)) != 1 }
deny contains sprintf("%v: expected a parsed object, not an absent, malformed or scalar document", [path]) if { some role, path in paths; role != "bun_version"; not is_object(value(path)) }
deny contains sprintf("%v: expected a parsed resolution object", [path]) if { some path in resolution_paths; not is_object(value(path)) }
deny contains sprintf("pin inputs: unexpected or malformed combined document %v", [entry]) if { some entry in as_array(input); not valid_entry(entry) }
valid_entry(entry) if { is_object(entry); nonempty(object.get(entry, "path", null)); object.get(entry, "path", "") in expected_paths; "contents" in object.keys(entry) }

manifest := document("manifest")
manifest_rows := array.concat(as_array(object.get(manifest, "tools", null)), as_array(object.get(manifest, "pins", null)))
rows(name) := [row | some row in manifest_rows; is_object(row); object.get(row, "name", null) == name]
row_url(row) := object.get(row, "url", object.get(row, "primary", ""))
required_rows contains {"role": role, "name": sprintf("%s%s", [base, platform.suffix]), "key": key, "platform": platform} if { some role, base in checkers; some key, platform in platforms }
row_maps(role) := {key: sprintf("%s%s", [base, platform.suffix]) | base := checkers[role]; some key, platform in platforms}

deny contains ".github/ci-tools.yaml: tools and pins must both be arrays" if { not valid_manifest_arrays }
valid_manifest_arrays if { is_array(object.get(manifest, "tools", null)); is_array(object.get(manifest, "pins", null)) }
deny contains sprintf(".github/ci-tools.yaml row %s: expected exactly one required platform row, found %d", [required.name, count(rows(required.name))]) if { some required in required_rows; count(rows(required.name)) != 1 }
deny contains sprintf(".github/ci-tools.yaml row %s: invalid version, integrity, release URL or source declaration", [required.name]) if { some required in required_rows; [row] := rows(required.name); not valid_row(row, required) }
deny contains sprintf(".github/ci-tools.yaml %s: the four platform rows must use one release version", [role]) if { some role in object.keys(checkers); versions := {row.version | some required in required_rows; required.role == role; some row in rows(required.name)}; count(versions) != 1 }

valid_row(row, required) if {
	version(object.get(row, "version", null))
	sha256(object.get(row, "digest", null))
	url := row_url(row)
	url == release_url(required.role, required.platform, row.version)
	object.get(row, "primary_member", "") == ""
	object.get(row, "mirror_member", "") == ""
	object.get(row, "mirror_from", url) == url
	object.get(row, "primary", url) == url
	object.get(row, "primary_source", "github-release") == "github-release"
}

# Source and asset identities contain no release version or checksum authority.
release_url("shellcheck", platform, v) := sprintf("https://github.com/koalaman/shellcheck/releases/download/v%s/shellcheck-v%s.%s.%s.tar.xz", [v, v, platform.os, {"amd64": "x86_64", "arm64": "aarch64"}[platform.cpu]])
release_url("actionlint", platform, v) := sprintf("https://github.com/rhysd/actionlint/releases/download/v%s/actionlint_%s_%s_%s.tar.gz", [v, v, platform.os, platform.cpu])
release_url("conftest", platform, v) := sprintf("https://github.com/open-policy-agent/conftest/releases/download/v%s/conftest_%s_%s_%s.tar.gz", [v, v, {"linux": "Linux", "darwin": "Darwin"}[platform.os], {"amd64": "x86_64", "arm64": "arm64"}[platform.cpu]])
release_url("golangci_lint", platform, v) := sprintf("https://github.com/golangci/golangci-lint/releases/download/v%s/golangci-lint-%s-%s-%s.tar.gz", [v, v, platform.os, platform.cpu])
release_url("jv", platform, v) := sprintf("https://github.com/santhosh-tekuri/jsonschema/releases/download/v%s/jv-v%s-%s-%s.tar.gz", [v, v, platform.os, platform.cpu])

deny contains sprintf("%s resolution: unknown schema, incomplete platform map or wrong repository/manifest identity", [role]) if { some role in object.keys(checkers); not valid_resolution_structure(role) }
valid_resolution_structure(role) if {
	r := resolution(role)
	r.schema == "legion.tool-resolution.v1"
	r.schema_version == 1
	nonempty(r.repository)
	r.manifest == contract.manifest_label
	r.declared_platform_rows == row_maps(role)
	object.keys(r.executables) == {checkers[role]}
	r.executables[checkers[role]].label == expected_tools[role].label
	r.executables[checkers[role]].label == sprintf("@@%s//:%s", [r.repository, checkers[role]])
	expected_tools[role].resolution == resolution_paths[role]
}

deny contains sprintf("%s resolution: wrong host/platform or selected row", [role]) if { some role in object.keys(checkers); not valid_resolution_host(role) }
valid_resolution_host(role) if {
	r := resolution(role)
	some key, platform in platforms
	r.host == {"os": platform.os, "cpu": platform.cpu, "platform": contract.platform}
	contract.platform == sprintf("%s-%s", [platform.os, platform.cpu])
	r.row == row_maps(role)[key]
}

deny contains sprintf("%s resolution: archive digest, version, declared URL or successful source differs from its canonical row", [role]) if { some role in object.keys(checkers); not valid_resolution_source(role) }
valid_resolution_source(role) if {
	r := resolution(role)
	[row] := rows(object.get(r, "row", ""))
	sha256(r.archive_sha256)
	r.archive_sha256 == row.digest
	r.version == row.version
	r.declared_url == row_url(row)
	valid_source(r, row)
}
valid_source(r, row) if { r.source_kind == "declared"; r.source_url == row_url(row) }
valid_source(r, row) if { r.source_kind == "second_url"; nonempty(object.get(row, "second_url", null)); object.get(row, "second_member", "") == ""; r.source_url == row.second_url; startswith(r.source_url, "https://") }
valid_source(r, row) if { r.source_kind == "ghcr-mirror"; row.second_source == "ghcr-mirror"; nonempty(manifest.registry); r.source_url == sprintf("https://%s/v2/%s/blobs/sha256:%s", [split(manifest.registry, "/")[0], concat("/", array.slice(split(manifest.registry, "/"), 1, count(split(manifest.registry, "/")))), row.digest]) }

deny contains sprintf("%s resolution: missing executable integrity, wrong archive member/path, file identity or observed release identity", [role]) if { some role in object.keys(checkers); not valid_resolved_executable(role) }
valid_resolved_executable(role) if {
	r := resolution(role)
	e := r.executables[checkers[role]]
	sha256(e.sha256)
	e.path == sprintf("dist/%s", [checkers[role]])
	e.archive_member == archive_member(role, r.version)
	e.identity == identity(role)
	valid_identity(r, e)
	endswith(expected_tools[role].file.path, sprintf("/%s", [e.path]))
	expected_tools[role].file.short_path == sprintf("../%s/%s", [r.repository, e.path])
}

# jv prints module build information and no release version: its archive digest and a real schema
# execution, which allows one instance and refuses another, identify it. Every other checker's
# version command names its release.
identity(role) := "schema_execution" if role == "jv" else := "version_command"
valid_identity(r, e) if {
	e.identity == "version_command"
	e.version_command == [e.path, "--version"]
	is_string(e.version_stdout)
	is_string(e.version_stderr)
	tokens := {trim_prefix(token, "v") | some token in regex.split(`[\s,]+`, sprintf("%s %s", [e.version_stdout, e.version_stderr]))}
	r.version in tokens
}
valid_identity(_, e) if {
	e.identity == "schema_execution"
	not "version_command" in object.keys(e)
	x := e.schema_execution
	nonempty(x.schema)
	x.allowed.command == [e.path, "schema.json", "allowed.json"]
	x.allowed.exit_code == 0
	x.refused.command == [e.path, "schema.json", "refused.json"]
	x.refused.exit_code == 1
	nonempty(x.allowed.instance)
	nonempty(x.refused.instance)
	x.allowed.instance != x.refused.instance
}
archive_member("shellcheck", v) := sprintf("shellcheck-v%s/shellcheck", [v])
archive_member("golangci_lint", v) := sprintf("golangci-lint-%s-%s/golangci-lint", [v, contract.platform])
archive_member("actionlint", _) := "actionlint"
archive_member("conftest", _) := "conftest"
archive_member("jv", _) := "jv"

consumers := document("consumer_bindings")
self := document("self_bindings")
all_bindings := array.concat(as_array(object.get(consumers, "targets", null)), as_array(object.get(self, "targets", null)))
bindings(target) := [binding | some binding in all_bindings; is_object(binding); local_label(text(object.get(binding, "target", ""))) == target]
binding(target) := table(bindings(target)[0]) if count(bindings(target)) == 1 else := {}

deny contains "consumer-bindings.v1.json: unknown schema/origin or missing eight-payload array/graph" if not valid_bindings_document(consumers, "configured_aspect")
deny contains "self-bindings.v1.json: unknown schema/origin or missing real pin-rule binding" if not valid_bindings_document(self, "rule_context")
valid_bindings_document(doc, origin) if { doc.schema == "legion.consumer-bindings.v1"; doc.schema_version == 1; doc.origin == origin; is_array(doc.targets); origin == "rule_context"; count(doc.targets) == 1; local_label(doc.targets[0].target) == "//:check_tool_pins" }
valid_bindings_document(doc, origin) if { doc.schema == "legion.consumer-bindings.v1"; doc.schema_version == 1; doc.origin == origin; is_array(doc.targets); origin == "configured_aspect"; count(doc.targets) == 8; is_array(doc.graph); count(doc.graph) > 0; every record in doc.targets { local_label(text(object.get(record, "target", ""))) != "//:check_tool_pins" } }

deny contains sprintf("configured bindings: unexpected payload identity %v", [object.get(record, "target", null)]) if { some record in all_bindings; not local_label(text(object.get(record, "target", ""))) in object.keys(required_checks) }
deny contains sprintf("%s: expected exactly one configured payload binding, found %d", [target, count(bindings(target))]) if { some target in object.keys(required_checks); count(bindings(target)) != 1 }
deny contains sprintf("%s: incomplete graph: payload is not native or its configured action metadata is malformed", [target]) if { some target, required in required_checks; not valid_native_binding(binding(target), required) }
valid_native_binding(record, required) if {
	record.native == true
	record.schema_version == 1
	record.check == required.check
	record.platform == contract.platform
	valid_configuration(record.configuration)
	record.configuration.platform == contract.platform
	is_object(record.tools)
	is_array(record.edges)
	is_array(record.inputs)
	count(record.inputs) > 0
	is_array(record.command)
	count(record.command) > 0
	every arg in record.command { is_string(arg) }
	is_array(record.tool_commands.argv)
	count(record.tool_commands.argv) > 0
	is_object(record.environment.fixed)
	record.environment.inherit == []
	is_array(record.environment.private)
	"HOME" in record.environment.private
	"TMPDIR" in record.environment.private
	is_object(record.action_environment)
	record.action_environment.PATH == ""
}
valid_configuration(config) if { is_object(config); nonempty(object.get(config, "bin_dir", null)); startswith(config.bin_dir, "bazel-out/"); nonempty(object.get(config, "cpu", null)); nonempty(object.get(config, "compilation_mode", null)); nonempty(object.get(config, "platform", null)) }
valid_file(file) if { is_object(file); nonempty(object.get(file, "path", null)); not startswith(file.path, "/"); nonempty(object.get(file, "short_path", null)); nonempty(object.get(file, "owner", null)) }

# Registered-action evidence. The aspect exports each payload's own Bazel actions
# (target.actions) as Bazel reports them. Exactly one must run the provider's
# command, with the binding's fixed environment and input closure, and the test
# must run it. Each role's file and runtime closure are inputs of that action, and
# its argv or a generated script/spec that action reads names the file. The tie
# ends at the Bazel action: whether an adapter honours its spec is shown by its
# real spawn and the wrong-tool plants, not here. The pin rule's own record comes
# from its rule context: its final action reads that record, so it cannot name
# that action, and it alone keeps the rule-context claims of role_used.
self_record(record) if local_label(text(object.get(record, "target", ""))) == "//:check_tool_pins"
payload_targets := {target | some target in object.keys(required_checks); target != "//:check_tool_pins"}
actions(record) := [action | some action in as_array(object.get(record, "actions", null)); is_object(action)]
check_actions(record) := [action | some action in actions(record); is_array(object.get(action, "argv", null)); count(action.argv) > 0; action.argv == object.get(record, "command", null)]
check_action(record) := check_actions(record)[0] if count(check_actions(record)) == 1 else := {}
action_inputs(record) := as_array(object.get(record, "inputs", null)) if self_record(record) else := as_array(object.get(check_action(record), "inputs", null))
consumed_contents(record) := [action.content | some action in actions(record); is_string(object.get(action, "content", null)); some output in as_array(object.get(action, "outputs", null)); output in as_array(object.get(check_action(record), "inputs", null))]

deny contains sprintf("%s: no registered Bazel action runs the binding's command; a QualityCheckInfo without the native action it describes is not a check", [target]) if { some target in payload_targets; count(check_actions(binding(target))) != 1 }
deny contains sprintf("%s: the registered native action's fixed environment differs from the binding's", [target]) if { some target in payload_targets; [action] := check_actions(binding(target)); not valid_action_environment(binding(target), action) }
deny contains sprintf("%s: the binding's input closure differs from the registered native action's inputs", [target]) if { some target in payload_targets; [action] := check_actions(binding(target)); not same_paths(object.get(binding(target), "inputs", null), object.get(action, "inputs", null)) }
deny contains sprintf("%s: no output of the registered native action is in the test's runfiles, so running the test never runs the action", [target]) if { some target in payload_targets; [action] := check_actions(binding(target)); not action_reached(binding(target), action) }
valid_action_environment(record, action) if { is_object(action.env); action.env == record.action_environment; action.env == record.environment.fixed }
same_paths(left, right) if { is_array(left); is_array(right); {path | some path in left} == {path | some path in right} }
action_reached(record, action) if { some path in as_array(object.get(action, "outputs", null)); path in as_array(object.get(record, "runfiles", null)) }

deny contains sprintf("%s role %s: incomplete graph: missing executable, configured edge, runtime/helper closure or actual command reference", [target, role]) if { some target, required in required_checks; some role in required.roles; not valid_role(binding(target), role) }
valid_role(record, role) if {
	tool := object.get(table(object.get(record, "tools", null)), role, {})
	valid_file(tool.file)
	nonempty(tool.label)
	is_array(tool.runtime)
	count(tool.runtime) > 0
	tool.file.path in tool.runtime
	inputs := {path | some path in action_inputs(record)}
	tool.file.path in inputs
	every path in tool.runtime { path in inputs }
	configured_edge(record, tool.label, tool.file.path)
	is_array(tool.runtime_edges)
	count(tool.runtime_edges) > 0
	every edge in tool.runtime_edges {
		nonempty(edge.label)
		is_array(edge.files)
		count(edge.files) > 0
		every path in edge.files { configured_runtime_edge(record, edge.label, path); path in tool.runtime }
	}
	role_used(record, tool.file.path)
	valid_role_identity(role, tool)
	valid_resolution_edge(record, tool)
	valid_aspect_node(record, tool)
}
configured_edge(record, label, path) if { some edge in as_array(object.get(record, "edges", null)); edge.label == label; path in as_array(object.get(edge, "files", null)) }
configured_runtime_edge(record, label, path) if { some edge in as_array(object.get(record, "edges", null)); edge.label == label; path in array.concat(as_array(object.get(edge, "files", null)), as_array(object.get(edge, "runtime", null))) }
role_used(record, path) if { not self_record(record); path in as_array(object.get(check_action(record), "argv", null)) }
role_used(record, path) if { not self_record(record); some content in consumed_contents(record); names_path(content, path) }
role_used(record, path) if { self_record(record); path in as_array(object.get(record, "command", null)) }
role_used(record, path) if { self_record(record); some argv in as_array(object.get(table(object.get(record, "tool_commands", null)), "argv", null)); path in as_array(argv) }
# Generated shell scripts quote each word (shell.quote) and specs are JSON strings.
names_path(content, path) if contains(content, sprintf("'%s'", [path]))
names_path(content, path) if contains(content, sprintf("\"%s\"", [path]))
valid_resolution_edge(record, tool) if { tool.kind != "release"; tool.resolution == null; tool.resolution_label == null }
valid_resolution_edge(record, tool) if { tool.kind == "release"; valid_file(tool.resolution); tool.resolution.path in action_inputs(record); nonempty(tool.resolution_label); configured_edge(record, tool.resolution_label, tool.resolution.path) }
valid_aspect_node(record, _) if { local_label(record.target) == "//:check_tool_pins" }
valid_aspect_node(record, tool) if { local_label(record.target) != "//:check_tool_pins"; some node in as_array(object.get(consumers, "graph", null)); node.label == tool.label; tool.file.path in as_array(object.get(node, "files", null)) }
valid_role_identity(role, tool) if { role in object.keys(checkers); tool.kind == "release"; tool.label == expected_tools[role].label; tool.file == expected_tools[role].file; tool.resolution.path == resolution_paths[role] }
valid_role_identity(role, tool) if { role in {"go", "gofmt"}; tool.kind == "go_sdk"; tool.label == expected_tools[role].label; tool.file == expected_tools[role].file }
valid_role_identity("bun", tool) if { tool.kind == "bun"; tool.label == expected_tools.bun.label; tool.file == expected_tools.bun.file }
valid_role_identity("adapter", tool) if { tool.kind == "first_party"; startswith(local_label(tool.label), "//") }
valid_role_identity("dispatch_modules", tool) if { tool.kind == "first_party"; local_label(tool.label) == "//packages/envoy/cmd/dispatch-modules:dispatch-modules" }
valid_role_identity("biome", tool) if { tool.kind == "bun_package"; tool.label == expected_tools.biome.label; tool.file == expected_tools.biome.file; array.reverse(split(tool.file.path, "/"))[0] == "biome" }
valid_role_identity("shell", tool) if { tool.kind == "runtime"; tool.label == expected_tools.shell.label; tool.file == expected_tools.shell.file; endswith(tool.label, "//:bash"); endswith(tool.file.path, "/bin/bash"); some path in tool.runtime; endswith(path, "/platform.json") }

deny contains sprintf("%s: the census/ShellCheck adapter must be the actual declared lint-inputs executable", [target]) if { some target in {"//.github/scripts:quality_class_check", "//.github/scripts:shellcheck_check"}; local_label(object.get(table(object.get(binding(target), "tools", {})), ["adapter", "label"], "")) != "//tools/bazelci/cmd/lint-inputs:lint-inputs" }
deny contains "actionlint: required explicit ShellCheck helper path or warning-severity environment is absent/disabled" if { not valid_actionlint_helper }
# The payload's generated spec, which its registered action reads, maps both roles
# to their configured files; the adapter builds -shellcheck=<path> from it. That
# action's own environment sets warning severity.
valid_actionlint_helper if {
	record := binding("//.github/scripts:actionlint")
	action := check_action(record)
	action.env.SHELLCHECK_OPTS == "--severity=warning"
	helper := record.tools.shellcheck.file.path
	helper in action.inputs
	some content in consumed_contents(record)
	json.is_valid(content)
	spec := json.unmarshal(content)
	spec.tools.shellcheck == helper
	spec.tools.actionlint == record.tools.actionlint.file.path
}

# Bazel enforces freshness with --lockfile_mode=error. These checks also require
# the actual lock/facts, selected SDK and language ownership as action inputs.
lock := document("module_lock")
workspace := document("go_work")
sdk := document("go_sdk")
sdk_facts := [facts | some key, facts in table(object.get(lock, "facts", null)); endswith(key, "//go:extensions.bzl%go_sdk"); is_object(facts)]
deny contains "MODULE.bazel.lock: unknown lock schema, missing SDK facts or workspace/SDK version mismatch" if not valid_sdk_lock
valid_sdk_lock if {
	lock.lockFileVersion == 28
	is_object(lock.moduleExtensions)
	is_object(lock.registryFileHashes)
	is_object(lock.factsVersions)
	count(sdk_facts) == 1
	version(workspace.Go)
	is_array(workspace.Use)
	count(workspace.Use) > 0
	sdk.GOVERSION == sprintf("go%s", [workspace.Go])
	contract.platform == sprintf("%s-%s", [sdk.GOHOSTOS, sdk.GOHOSTARCH])
	every platform in platforms {
		fact := object.get(sdk_facts[0], [workspace.Go, sprintf("%s_%s", [platform.os, platform.cpu])], null)
		is_array(fact)
		count(fact) == 2
		fact[0] == sprintf("go%s.%s-%s.tar.gz", [workspace.Go, platform.os, platform.cpu])
		sha256(fact[1])
	}
}

package_manifest := document("package")
bun_lock := document("bun_lock")
biome_version := object.get(package_manifest, ["devDependencies", "@biomejs/biome"], null)
biome_package := object.get(bun_lock, ["packages", "@biomejs/biome"], null)
biome_patch_key := sprintf("@biomejs/biome@%s", [text(biome_version)])
biome_patch := object.get(package_manifest, ["patchedDependencies", biome_patch_key], null)
deny contains "package.json / bun.lock: stale or missing root Biome version, package integrity, native packages or patch ownership" if not valid_biome_lock
valid_biome_lock if {
	bun_lock.lockfileVersion == 1
	bun_lock.configVersion == 1
	version(biome_version)
	bun_lock.workspaces[""].devDependencies == package_manifest.devDependencies
	bun_lock.patchedDependencies == package_manifest.patchedDependencies
	is_array(biome_package)
	count(biome_package) == 4
	biome_package[0] == biome_patch_key
	regex.match(`^sha512-[A-Za-z0-9+/]+=*$`, biome_package[3])
	nonempty(biome_patch)
	startswith(biome_patch, "patches/")
	biome_patch in binding("//:check_tool_pins").inputs
	every platform in platforms {
		name := sprintf("@biomejs/cli-%s-%s", [platform.os, {"amd64": "x64", "arm64": "arm64"}[platform.cpu]])
		biome_package[2].optionalDependencies[name] == biome_version
		entry := bun_lock.packages[name]
		is_array(entry)
		count(entry) == 4
		entry[0] == sprintf("%s@%s", [name, biome_version])
		regex.match(`^sha512-[A-Za-z0-9+/]+=*$`, entry[3])
	}
}

deny contains "Bun SDK: missing canonical version, required platform row or executable integrity" if not valid_bun_sdk
valid_bun_sdk if {
	v := value(object.get(paths, "bun_version", ""))
	version(v)
	every platform in platforms {
		[row] := rows(sprintf("bun-%s-%s", [platform.os, {"amd64": "x64", "arm64": "aarch64"}[platform.cpu]]))
		row.version == v
		sha256(row.digest)
		nonempty(row.npm_package)
		nonempty(row.npm_member)
	}
}

deny contains sprintf("%s: canonical language manifest/lock/patch is missing from the native action inputs", [target]) if { some target in {"//.github/scripts:biome_tree_check", "//scripts:bun_test_semantic_line_breaks_guides"}; not has_language_inputs(binding(target)) }
has_language_inputs(record) if { inputs := action_inputs(record); "bun.lock" in inputs; "package.json" in inputs; ".bun-version" in inputs }
deny contains "Biome: the canonical patch is absent from the native action's input closure" if { not biome_patch in action_inputs(binding("//.github/scripts:biome_tree_check")) }
