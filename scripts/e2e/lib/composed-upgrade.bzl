"""The released writers and the candidate of composed-workflows.sh's upgrade case, from pinned inputs.

For each released writer, one build compiles its legion, legiond, `testhooks` dispatch and two-tree
seed offline from the release's source archive and module proxy (bazel/dispatch_release_sources.bzl),
with the release-order stamp read from main's history when the case was written. A second build packs
the writer's pi-envoy and pi-legion with its own frozen lockfile: the one action that reaches the
network, as the release source's own fetch does.

The candidate's legion and legiond are the archives Bazel already keeps of this tree, linked again
with the driver's order of the API contract entries and with the commit of a Git repository that
holds their sources, which the test clones as the client's tree.

The writers' release-order stamps were read with scripts/daemon-contract-order.sh --stamp from main's
history at _MAIN_BASIS. v35.2.2's entries begin with v34.1.0's, and the candidate's with v35.2.2's
(packages/daemon/internal/daemon/owner_order.txt), so all three number them alike.
"""

load("@owner_order//:order.bzl", "OWNER_ORDER")
load("@rules_go//go:def.bzl", "GoArchive", "go_context")
load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/go:variant.bzl", "go_variant_rule")
load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")
load(":plugin_pack.bzl", "plugin_pack")

_API = "github.com/sjawhar/legion/daemon/internal/api"
_APP = "github.com/sjawhar/legion/daemon/internal/app"
_CLIENT_KEY = "STABLE_LEGION_UPGRADE_CLIENT_COMMIT"
_LEGION = "//packages/daemon/cmd/legion"
_LEGIOND = "//packages/daemon/cmd/legiond"

_TOOLS = """
mkdir -p "$work/bin"
for tool in "$@"; do
  printf '#!/bin/sh\\nexec %q "$@"\\n' "$PWD/${tool#*=}" >"$work/bin/${tool%%=*}"
  chmod +x "$work/bin/${tool%%=*}"
done
export PATH="$work/bin:/usr/bin:/bin"
"""

_WRITER = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
plugins=$PWD/$3
bun=$(readlink -f "$4")
ref=$5 commit=$6 tree=$7 stamp=$8 main_basis=$9
shift 9
root=$PWD
work=$out.work
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
""" + _TOOLS + UNPACK_RELEASE + """
export HOME="$work/home" TMPDIR="$work/tmp" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
tar -xf "$release/source.tar" -C "$work/src"
archived=$(git get-tar-commit-id <"$release/source.tar")
[[ $archived == "$commit" ]] || { echo "$ref: source.tar is the archive of $archived, not $commit" >&2; exit 1; }
git --git-dir="$work/git" init -q
git --git-dir="$work/git" --work-tree="$work/src" add -A -f
written=$(git --git-dir="$work/git" write-tree)
[[ $written == "$tree" ]] || { echo "$ref: source.tar holds the tree $written, not $tree" >&2; exit 1; }
git --git-dir="$work/git" ls-tree -r --name-only "$tree" packages/daemon/internal/api >"$out/source-api-paths.txt"
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local CGO_ENABLED=0
export GOPATH="$work/go" GOCACHE="$work/cache" GOFLAGS='-trimpath -modcacherw'
target_go_dir=$work/target-go
. "$root/scripts/e2e/lib/two-tree-completion.sh"
contract=$(bash "$work/src/scripts/daemon-contract.sh")
two_tree_compile "$commit" "$stamp" "$work/src" "$out"
two_tree_identity "$ref" "$commit" "$tree" "$stamp" "$main_basis" "$contract" "$out/legion" "$out"
mkdir -p "$work/templates/scripts/e2e/lib"
cp -L "$root"/scripts/e2e/lib/two-tree-seed*.go.txt "$work/templates/scripts/e2e/lib/"
seed_source=$(two_tree_seed_prepare "$work/templates" "$commit" "$work/src" "$out" "$contract")
two_tree_seed_build "$ref" "$work/src" "$out/seed"
mkdir -p "$out/seed-source"
for name in main native engine; do
  cp "$work/src/packages/daemon/cmd/two-tree-seed/$name.go" "$out/seed-source/"
done
jq --arg from "$work/src/packages/daemon/cmd/two-tree-seed/" \\
  '.templates |= map(.file |= "seed-source/" + ltrimstr($from))' "$out/seed-sources.json" >"$work/seed-sources.json"
mv "$work/seed-sources.json" "$out/seed-sources.json"
go -C "$work/src/packages/envoy" build -buildvcs=false -tags testhooks -o "$out/dispatch" ./cmd/dispatch
mkdir -p "$out/root"
(cd "$work/src" && cp --parents -- packages/daemon/internal/runtime/tmux/spawn.go packages/daemon/internal/supervise/plugin.go \\
  packages/daemon/internal/daemon/daemon_configuration.go packages/daemon/internal/daemon/daemon_supervision.go "$out/root/")
mkdir -p "$out/plugins"
cp "$plugins/pi-envoy.tgz" "$plugins/pi-legion.tgz" "$out/plugins/"
jq -n --arg ref "$ref" --arg commit "$commit" --arg tree "$tree" --arg stamp "$stamp" --arg mainBasis "$main_basis" \\
  --argjson sourceContract "$contract" --arg seedSource "$seed_source" \\
  '{ref:$ref,commit:$commit,tree:$tree,stamp:$stamp,mainBasis:$mainBasis,sourceContract:$sourceContract,seedSource:$seedSource}' \\
  >"$out/writer.json"
"""

_PLUGINS = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
bun=$(readlink -f "$3")
shift 3
work=$out.work
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
""" + _TOOLS + UNPACK_RELEASE + """
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export HOME="$work/home" TMPDIR="$work/tmp" BUN_INSTALL_CACHE_DIR="$work/bun-cache" DO_NOT_TRACK=1 NO_COLOR=1
tar -xf "$release/source.tar" -C "$work/src"
cd "$work/src"
bun install --frozen-lockfile --ignore-scripts >&2
bun packages/contracts/scripts/gen-api.ts >&2
for package in pi-envoy pi-legion; do
  tarball=$(bash scripts/e2e/lib/pack-plugin.sh "$package" "$work/pack-$package")
  mv -- "$tarball" "$out/$package.tgz"
done
"""

_CLIENT_TREE = """
set -euo pipefail
listing=$1
bundle=$PWD/$2
identity=$PWD/$3
key=$4
stamp=$5
main_basis=$6
shift 6
work=$identity.work
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/tree" "$work/home"
""" + _TOOLS + """
export HOME="$work/home" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
while IFS=$'\\t' read -r from to; do
  mkdir -p "$work/tree/$(dirname "$to")"
  cp -- "$from" "$work/tree/$to"
done <"$listing"
cd "$work/tree"
git init -q -b main
git add -A -f
GIT_AUTHOR_NAME=candidate GIT_AUTHOR_EMAIL=candidate@example.invalid GIT_AUTHOR_DATE='@0 +0000' \\
  GIT_COMMITTER_NAME=candidate GIT_COMMITTER_EMAIL=candidate@example.invalid GIT_COMMITTER_DATE='@0 +0000' \\
  git commit -q --no-gpg-sign --no-verify -m candidate
commit=$(git rev-parse HEAD)
tree=$(git rev-parse 'HEAD^{tree}')
git bundle create "$bundle" HEAD main 2>/dev/null
printf '%s %s\\n' "$key" "$commit" >"$identity.status"
jq -n --arg commit "$commit" --arg tree "$tree" --arg stamp "$stamp" --arg mainBasis "$main_basis" \\
  '{commit:$commit,tree:$tree,stamp:$stamp,mainBasis:$mainBasis}' >"$identity"
"""

def _tools(ctx):
    return ["%s=%s" % (name, file.path) for name, file in [("git", ctx.file._git), ("jq", ctx.file._jq)]]

def _tool_inputs(ctx):
    return [ctx.attr._git[DefaultInfo].default_runfiles.files, ctx.attr._jq[DefaultInfo].default_runfiles.files]

def _writer_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    if release.commit != ctx.attr.commit:
        fail("%s: %s is the release source of %s, not %s" % (ctx.label, ctx.attr.release.label, release.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    plugins = ctx.file.plugins
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _WRITER,
        arguments = [
            release.archive.path,
            output.path,
            plugins.path,
            ctx.file._bun.path,
            ctx.attr.ref,
            ctx.attr.commit,
            ctx.attr.tree,
            ctx.attr.stamp,
            ctx.attr.main_basis,
            "go=" + sdk.go.path,
        ] + _tools(ctx),
        inputs = depset(
            [ctx.file._bun, ctx.file._git, ctx.file._jq, plugins, sdk.go, sdk.root_file, sdk.package_list] + ctx.files.srcs,
            transitive = [release.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers] + _tool_inputs(ctx),
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        resource_set = _writer_resources,
        mnemonic = "ComposedUpgradeWriter",
        progress_message = "Building the released writer %s (%s) for %%{label}" % (ctx.attr.ref, ctx.attr.commit),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def _writer_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 6000}

_writer = rule(
    implementation = _writer_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "main_basis": attr.string(mandatory = True, doc = "The commit of main whose history gave stamp."),
        "plugins": attr.label(allow_single_file = True, mandatory = True),
        "recipe": attr.label(),
        "ref": attr.string(mandatory = True),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "srcs": attr.label_list(allow_files = True, doc = "two-tree-completion.sh, the files it reads, and the seed templates."),
        "stamp": attr.string(mandatory = True),
        "tree": attr.string(mandatory = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _plugins_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _PLUGINS,
        arguments = [release.archive.path, output.path, ctx.file._bun.path] + _tools(ctx),
        inputs = depset([ctx.file._bun, ctx.file._git, ctx.file._jq], transitive = [release.files] + _tool_inputs(ctx)),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "ComposedUpgradePlugins",
        progress_message = "Packing the plugins of %s for %%{label}" % release.commit,
    )
    return [DefaultInfo(files = depset([output]))]

_plugins = rule(
    implementation = _plugins_impl,
    attrs = {
        "recipe": attr.label(),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
    },
)

def release_writer_plugins(name, release):
    """Pack both plugins from the pinned release's source and lockfile."""
    _plugins(name = name, release = release, testonly = True)

def _fields(value):
    return {field: getattr(value, field) for field in dir(value) if field not in ("to_json", "to_proto")}

def _client_impl(ctx):
    go = go_context(ctx)
    files = depset(transitive = [src[DefaultInfo].files for src in ctx.attr.srcs]).to_list()
    for file in files:
        if file.owner.workspace_name:
            fail("%s: %s is a file of the repository @%s, not of this tree" % (ctx.label, file.short_path, file.owner.workspace_name))
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join(["%s\t%s\n" % (file.path, file.short_path) for file in files]))
    bundle = ctx.actions.declare_file(ctx.label.name + "/client.bundle")
    identity = ctx.actions.declare_file(ctx.label.name + "/identity.json")
    status = ctx.actions.declare_file(ctx.label.name + "/identity.json.status")
    ctx.actions.run_shell(
        command = _CLIENT_TREE,
        arguments = [listing.path, bundle.path, identity.path, _CLIENT_KEY, ctx.attr.stamp, ctx.attr.main_basis] + _tools(ctx),
        inputs = depset([listing, ctx.file._git, ctx.file._jq] + files, transitive = _tool_inputs(ctx)),
        outputs = [bundle, identity, status],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "ComposedUpgradeClientTree",
        progress_message = "Committing the candidate's sources for %{label}",
    )
    stamped = struct(**(_fields(go) | {"mode": struct(**(_fields(go.mode) | {"stamp": True}))}))
    linked = []
    for program, revision in [(ctx.attr.legion, "main.revision"), (ctx.attr.legiond, _APP + ".revision")]:
        archive = program[GoArchive]
        executable = ctx.actions.declare_file(ctx.label.name + "/" + program[DefaultInfo].files_to_run.executable.basename)
        go.link(
            stamped,
            archive = struct(**(_fields(archive) | {"x_defs": archive.x_defs | {
                revision: "{%s}" % _CLIENT_KEY,
                _API + ".contractOrder": ctx.attr.stamp,
            }})),
            executable = executable,
            version_file = status,
            info_file = status,
        )
        linked.append(executable)
    return [DefaultInfo(files = depset([identity]), runfiles = ctx.runfiles(files = [identity, bundle] + linked))]

_client = go_variant_rule(
    implementation = _client_impl,
    attrs = {
        "legion": attr.label(mandatory = True, providers = [GoArchive]),
        "legiond": attr.label(mandatory = True, providers = [GoArchive]),
        "main_basis": attr.string(mandatory = True, doc = "Where stamp comes from."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The files of the client's tree."),
        "stamp": attr.string(mandatory = True),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
    },
)

_MAIN_BASIS = "0cbfabe62a00c5fe3524dfb1b7da5e5eb5576cda"

_V34_1_0_ORDER = [
    "20261125161436",
    "20261125181543",
    "20261125211005",
    "20261125174608",
    "20261125180842",
    "20261125161152",
    "20261125182642",
    "20261125181047",
    "20261125170509",
    "20261126071719",
    "20261125170906",
    "20261125174131",
    "20261125181104",
    "20261127094305",
    "20261125174555",
    "20261127202231",
    "20261127193422",
    "20261126014218",
    "20261127185859",
    "20261128003114",
    "20261130013039",
    "20261129180443",
    "20261129202346",
    "20261129150644",
    "20261130235917",
    "20261128211104",
    "20261202111020",
    "20261202200044",
    "20261202220541",
    "20261201150105",
    "20261203014205",
    "20261130093045",
    "20261202015637",
    "20261203053525",
    "20261203053527",
    "20261205030037",
    "20261201105125",
    "20261202213731",
    "20261204042728",
    "20261206051627",
    "20261206024004",
    "20261205161145",
    "20261207143754",
    "20261202110122",
    "20261203092931",
    "20261207092854",
    "20261208050656",
    "20261204221307",
    "20261209150614",
    "20261205113131",
    "20261207043452",
    "20261207105549",
    "20261206033633",
    "20261201103851",
    "20261211120656",
    "20261130060630",
    "20261130065724",
    "20261130090804",
    "20261205194654",
    "20261205222410",
    "20261205232616",
    "20261209115026",
    "20261203034101",
    "20261130223940",
    "20261205154217",
    "20261211144214",
    "20261213110235",
    "20261214231304",
    "20261215031312",
    "20261214022113",
    "20261204065549",
    "20261204104720",
    "20261204144550",
    "20261204155717",
    "20261204223640",
    "20261205210926",
    "20261206090929",
    "20261206215122",
    "20261208114946",
    "20261209015059",
    "20261214065839",
    "20261214073354",
    "20261214162916",
    "20261211051455",
    "20261130025255",
    "20261216100342",
    "20261217042417",
    "20261215201949",
    "20261218203636",
    "20261218082828",
    "20261218082829",
    "20261218082830",
    "20261218082831",
    "20261218082832",
    "20261218082835",
    "20261219051005",
    "20261220050634",
    "20261219151642",
    "20261220174136",
    "20261220024424",
    "20261219111956",
    "20261220172023",
    "20261220042206",
    "20261220062702",
    "20261221081853",
    "20261220050804",
    "20261221154702",
    "20261219113849",
    "20261220155657",
    "20261221093521",
    "20261221110851",
    "20261220074923",
    "20261221072851",
    "20261221094715",
    "20261222014317",
    "20261221143320",
    "20261222102342",
    "20261222003224",
    "20261220091612",
    "20261222015927",
    "20261221195623",
    "20261221104227",
    "20261219182747",
    "20261219182905",
    "20261220094954",
    "20261221104757",
    "20261222213147",
    "20261220133029",
    "20261223001920",
    "20261223024530",
    "20261221112141",
    "20261223080304",
    "20261222014610",
    "20261223205930",
    "20261219222820",
    "20261223201129",
]

_V35_2_2_ORDER = _V34_1_0_ORDER + [
    "20261220192537",
    "20261221084027",
    "20261221120732",
    "20261222213812",
]

UPGRADE_WRITERS = [
    struct(
        ref = "legion-v34.1.0",
        commit = "6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865",
        tree = "60d69bceeb87b719c7974917acf60bf62518b3a8",
        order = _V34_1_0_ORDER,
        repository = "dispatch_upgrade_older_writer_source",
    ),
    struct(
        ref = "legion-v35.2.2",
        commit = "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7",
        tree = "e63783ddd43d83223ac2a7487d637cf1d54175dd",
        order = _V35_2_2_ORDER,
        repository = "dispatch_upgrade_newer_writer_source",
    ),
]

def composed_upgrade(name, recipes):
    """Declares the writers' and the candidate's builds; returns the test's data and env.

    Args:
      name: the prefix of the targets.
      recipes: dispatch_release_recipe of each writer's repository, by the repository's name.

    Returns:
      A struct of data and env for the test.
    """
    built = []
    for writer in UPGRADE_WRITERS:
        stem = "%s_%s" % (name, writer.ref.removeprefix("legion-").replace(".", "_"))
        release = "@%s//:release" % writer.repository
        _plugins(
            name = stem + "_plugins",
            release = release,
            recipe = recipes[writer.repository],
        )
        _writer(
            name = stem + "_writer",
            ref = writer.ref,
            commit = writer.commit,
            tree = writer.tree,
            stamp = "v1:" + ",".join(writer.order),
            main_basis = _MAIN_BASIS,
            plugins = ":%s_plugins" % stem,
            release = release,
            recipe = recipes[writer.repository],
            srcs = ["//scripts/e2e/lib:reads_composed_upgrade"],
        )
        built.append(":%s_writer" % stem)
    plugin_pack(name = name + "_plugins")
    go_srcs(
        name = name + "_client_go_srcs",
        deps = [_LEGION, _LEGIOND],
    )
    _client(
        name = name + "_client",
        srcs = [
            ":%s_client_go_srcs" % name,
            "//:go_work",
            "//packages/contracts:daemon_api_fixtures",
            "//scripts:daemon-contract.sh",
        ],
        legion = _LEGION,
        legiond = _LEGIOND,
        stamp = OWNER_ORDER,
        main_basis = "packages/daemon/internal/daemon/owner_order.txt",
    )
    return struct(
        data = built + [":%s_client" % name, ":%s_plugins" % name, "//scripts/e2e/lib:reads_composed_upgrade"],
        env = {
            "LEGION_E2E_UPGRADE_CLIENT": "$(rlocationpath :%s_client)" % name,
            "LEGION_E2E_UPGRADE_WRITERS": " ".join(["$(rlocationpath %s)" % label for label in built]),
            "LEGION_E2E_UPGRADE_PLUGINS": "$(rlocationpath :%s_plugins)" % name,
        },
    )
