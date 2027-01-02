load("@rules_itest//:itest.bzl", "ServiceTestLauncherInfo")

def proof_selection_test_inventory(name):
    inventory = {}
    for target, rule in native.existing_rules().items():
        entry = {key: rule[key] for key in ["kind", "args", "env"] if key in rule}
        for key in ["service", "test"]:
            if rule.get(key):
                entry[key] = str(rule[key])
        for key in ["srcs", "tests"]:
            if rule.get(key):
                entry[key] = [str(label) for label in rule[key]]
        inventory["//scripts:" + target] = entry
    _inventory(name = name, content = json.encode(inventory), testonly = True)

def _inventory_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(output, ctx.attr.content)
    return [DefaultInfo(files = depset([output]))]

_inventory = rule(
    implementation = _inventory_impl,
    attrs = {"content": attr.string(mandatory = True)},
)

_ProofInvocation = provider(fields = ["args"])

def _proof_invocation_impl(_, ctx):
    attrs = ctx.rule.attr
    if ctx.rule.kind == "timed_service_test":
        service = attrs.service
        return [_ProofInvocation(args = [
            attrs.args[0],
            service[ServiceTestLauncherInfo].launcher.short_path,
        ] + service[_ProofInvocation].args)]
    return [_ProofInvocation(args = [
        ctx.expand_location(arg, targets = attrs.data).replace("$$", "$")
        for arg in attrs.args
    ])]

_proof_invocation = aspect(
    implementation = _proof_invocation_impl,
    attr_aspects = ["service"],
)

def _live_test_impl(ctx):
    commands = {}
    files = ctx.files.data + [ctx.file._launcher]
    runfiles = ctx.runfiles()
    for target in ctx.attr.targets:
        info = target[DefaultInfo]
        exe = info.files_to_run.executable
        manifest = info.files_to_run.runfiles_manifest
        environment = target[RunEnvironmentInfo] if RunEnvironmentInfo in target else None
        commands[str(target.label).removeprefix("@@")] = {
            "argv": [exe.short_path] + target[_ProofInvocation].args,
            "env": environment.environment if environment else {},
            "inherit": environment.inherited_environment if environment else [],
            "manifest": manifest.short_path,
        }
        files.extend([exe, manifest])
        runfiles = runfiles.merge(info.default_runfiles)
    commands_file = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(commands_file, json.encode(commands))
    ctx.actions.write(
        ctx.outputs.executable,
        "#!/usr/bin/env bash\nset -euo pipefail\ncd \"$TEST_SRCDIR/$TEST_WORKSPACE\"\n" +
        "export PROOF_SELECTION_RUNS=\"$PWD/" + commands_file.short_path + "\"\n" +
        "exec bash " + ctx.file._launcher.short_path + " ProofSelectionLiveTest.test_retained_proof_runs_report_each_case\n",
        is_executable = True,
    )
    return [DefaultInfo(runfiles = runfiles.merge(ctx.runfiles(files = files + [commands_file])))]

_live_test = rule(
    implementation = _live_test_impl,
    test = True,
    attrs = {
        "targets": attr.label_list(aspects = [_proof_invocation]),
        "data": attr.label_list(allow_files = True),
        "_launcher": attr.label(default = ":proof-selection-test.sh", allow_single_file = True),
    },
)

def proof_selection_live_test(name, data):
    names = native.existing_rules()
    retained = [
        "child_adoption_test",
        "sub_architect_test",
        "parent_waits_released_and_closed_test",
        "parent_waits_held_boot_test",
        "task_copies_test",
        "owner_steps_client_planned_test",
        "owner_steps_client_cancelled_test",
        "owner_steps_client_hosts_test",
        "owner_steps_client_older_test",
    ]
    _live_test(
        name = name,
        data = data,
        targets = [":" + target for target in retained if target in names],
        size = "medium",
        tags = ["block-network", "external", "manual"],
    )
