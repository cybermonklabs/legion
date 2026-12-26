"""Extract the shared production SQL inventory once before its PostgreSQL partitions."""

load("@rules_go//go/private:providers.bzl", "GoStdLib")
load("//bazel/go:srcs.bzl", "GoSrcsInfo")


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
    args = ctx.actions.args()
    args.add_all(["-root", ctx.file.source.path, "-srcdir", ".", "-exports", exports.path, "-out", inventory.path])
    ctx.actions.run(
        executable = ctx.attr._inventory[DefaultInfo].files_to_run,
        arguments = [args],
        inputs = depset([ctx.file.source, exports, stdlib] + archives),
        outputs = [inventory],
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
