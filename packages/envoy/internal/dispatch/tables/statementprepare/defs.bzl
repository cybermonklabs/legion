"""Extract the shared production SQL inventory once before its PostgreSQL partitions."""

load("@rules_go//go/private:providers.bzl", "GoStdLib")
load("//bazel/go:srcs.bzl", "GoSrcsInfo")

_INVENTORY_COMMAND = """
set -euo pipefail
inventory=$1
tree=$2
exports=$3
out=$4
work=$(mktemp -d "$PWD/statement-inventory.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
cp -RL -- "$tree" "$work/src"
"$inventory" -root "$work/src" -srcdir "$PWD" -exports "$exports" -out "$out"
"""


def _statement_inventory_impl(ctx):
    packages = {}
    archives = []
    for dep in ctx.attr.deps:
        if GoSrcsInfo not in dep:
            continue
        for package in dep[GoSrcsInfo].packages.to_list():
            archive = package.export_file
            if archive == None or package.importpath in packages or archive.root.path != ctx.bin_dir.path:
                continue
            packages[package.importpath] = archive.path
            archives.append(archive)
    stdlib = ctx.attr._stdlib[GoStdLib].root_file
    exports = ctx.actions.declare_file(ctx.label.name + ".exports.json")
    ctx.actions.write(exports, json.encode({
        "packages": {name: packages[name] for name in sorted(packages)},
        "stdlib": stdlib.path,
    }) + "\n")
    inventory = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.run_shell(
        command = _INVENTORY_COMMAND,
        arguments = [ctx.executable._inventory.path, ctx.file.source.path, exports.path, inventory.path],
        tools = [ctx.attr._inventory[DefaultInfo].files_to_run],
        inputs = depset([ctx.file.source, exports, stdlib] + archives),
        outputs = [inventory],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchStatementInventory",
        progress_message = "Extracting every owned production SQL site for %{label}",
        execution_requirements = {"block-network": "1"},
    )
    return [DefaultInfo(files = depset([inventory]), runfiles = ctx.runfiles(files = [inventory]))]


statement_inventory = rule(
    implementation = _statement_inventory_impl,
    attrs = {
        "source": attr.label(
            mandatory = True,
            allow_single_file = True,
            doc = "The go_source_tree of the complete production SQL lint source scope.",
        ),
        "deps": attr.label_list(
            mandatory = True,
            doc = "The same go_tree_srcs targets that supply the production SQL lint compiler exports.",
        ),
        "_inventory": attr.label(
            default = "//packages/envoy/internal/dispatch/tables/statementprepare/cmd/inventory",
            executable = True,
            cfg = "exec",
        ),
        "_stdlib": attr.label(default = "@rules_go//:stdlib", providers = [GoStdLib]),
    },
    doc = "One content-addressed whole-scope inventory action shared by every preparation test partition.",
)
