load("@joined_checker_checkout//:identity.bzl", "COMMIT", "TREE")
load("@owner_order//:order.bzl", "OWNER_ORDER")
load("@rules_go//go:def.bzl", "GoArchive", "go_context")
load("//bazel/go:variant.bzl", "go_variant_rule")
load("//packages/envoy/scripts:release_builds.bzl", "DispatchReleaseSourceInfo", "UNPACK_RELEASE")
load(":composed-upgrade.bzl", "UPGRADE_WRITERS", "release_writer_plugins")
load(":plugin_pack.bzl", "plugin_pack")

_A_COMMIT = "ceeda70da5f8dcc88578b69a9d0ae689110b6314"
_A_TREE = "c862c03f34d459258f75501d6ba45651f127ac51"
_RELEASE_ORDER = {
    writer.ref: writer.order
    for writer in UPGRADE_WRITERS
}
_A_ORDER = _RELEASE_ORDER["legion-v35.2.2"] + " ".join([
    "20261224170237 20261224081831 20261224203006 20261225051221 20261220224631 20261224171419 20261225190338 20261225163405",
    "20261225163406 20261225163407 20261225163408 20261226103146 20261224072637 20261226101839 20261222215651 20261226074928",
    "20261227122158 20261226112346 20261228014539 20261226081036 20261224174911 20261224210131 20261225060054 20261225061236",
    "20261225072159 20261225082003 20261225124348 20261225153747 20261225154324 20261225164057 20261225175220 20261225202051",
    "20261225213308 20261225232131 20261226052816 20261226215213 20261227000337 20261227223255 20261228072956 20261228084415",
    "20261228093502 20261229185957 20261229122709 20261229113545 20261230124720 20261230094144 20261230180105 20261230032242",
    "20261231065926 20261230062630 20261231053728 20261231063439 20261231133701 20261231051937 20261231152433 20261231085143",
    "20261231190116 20261231073459 20261230082657 20261231190926 20261229230759 20261231124442 20261225041832 20261231134258",
    "20270101005401 20261231084340 20261231042618 20261230142429",
]).split(" ")
_CANDIDATE_ORDER = _A_ORDER + [
    "20270101061035",
    "20270101043237",
    "20270101070937",
    "20261231151204",
    "20270101132127",
    "20261231125813",
    "20270101220252",
    "20270101170842",
    "20261227204729",
    "20270101235437",
    "20270101221728",
    "20270101225900",
]
_API = "github.com/sjawhar/legion/daemon/internal/api"
_APP = "github.com/sjawhar/legion/daemon/internal/app"
_PROGRAMS = {
    "legion": ("//packages/daemon/cmd/legion", "main.revision", []),
    "legiond": ("//packages/daemon/cmd/legiond", _APP + ".revision", []),
    "dispatch": ("//packages/envoy/cmd/dispatch:dispatch_test_plain", "main.buildCommit", ["testhooks"]),
}

_EARLIER_WRITER = """
set -euo pipefail
archive=$PWD/$1
out=$PWD/$2
plugins=$PWD/$3
bun=$(readlink -f "$4")
go=$(readlink -f "$5")
git=$PWD/$6
commit=$7 tree=$8 stamp=$9 manifest=${10} api=${11} app=${12}
work=$out.work
trap 'chmod -R u+w "$work" 2>/dev/null || true; find "$work" -depth -delete' EXIT
mkdir -p "$out" "$work/src" "$work/tmp" "$work/home"
""" + UNPACK_RELEASE + """
export HOME="$work/home" TMPDIR="$work/tmp" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1
archived=$("$git" get-tar-commit-id <"$release/source.tar")
[[ $archived == "$commit" ]] || { echo "writer archive is for $archived, expected $commit" >&2; exit 1; }
tar -xf "$release/source.tar" -C "$work/src"
"$git" --git-dir="$work/git" init -q --template= --object-format=sha1
"$git" --git-dir="$work/git" --work-tree="$work/src" -c core.filemode=true add -A -f
written=$("$git" --git-dir="$work/git" write-tree)
[[ $written == "$tree" ]] || { echo "writer archive holds tree $written, expected $tree" >&2; exit 1; }
export GOPROXY="file://$release/goproxy" GOSUMDB=off GOENV=off GOTOOLCHAIN=local GOTELEMETRY=off
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0 GOWORK="$work/src/go.work"
export GOPATH="$work/go" GOCACHE="$work/cache" GOFLAGS='-trimpath -modcacherw'
"$go" -C "$work/src/packages/daemon" build -buildvcs=false \\
  -ldflags "-B 0x$tree -X main.revision=$commit -X $api.contractOrder=$stamp" -o "$out/legion" ./cmd/legion
"$go" -C "$work/src/packages/daemon" build -buildvcs=false \\
  -ldflags "-B 0x$tree -X $app.revision=$commit -X $api.contractOrder=$stamp" -o "$out/legiond" ./cmd/legiond
"$go" -C "$work/src/packages/envoy" build -buildvcs=false -tags testhooks \\
  -ldflags "-B 0x$tree -X main.buildCommit=$commit" -o "$out/dispatch" ./cmd/dispatch
cp -- "$plugins/pi-envoy.tgz" "$plugins/pi-legion.tgz" "$out/"
printf '%s\\n' "$manifest" >"$out/writer.json"
"""

def _manifest(commit, tree, stamp):
    return json.encode({"commit": commit, "tree": tree, "stamp": stamp})

def _earlier_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 6000}

def _earlier_writer_impl(ctx):
    release = ctx.attr.release[DispatchReleaseSourceInfo]
    if release.commit != _A_COMMIT:
        fail("%s pins %s, expected %s" % (ctx.attr.release.label, release.commit, _A_COMMIT))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    stamp = "v1:" + ",".join(_A_ORDER)
    ctx.actions.run_shell(
        arguments = [
            release.archive.path,
            output.path,
            ctx.file.plugins.path,
            ctx.file._bun.path,
            sdk.go.path,
            ctx.file._git.path,
            _A_COMMIT,
            _A_TREE,
            stamp,
            _manifest(_A_COMMIT, _A_TREE, stamp),
            _API,
            _APP,
        ],
        command = _EARLIER_WRITER,
        env = {"PATH": "/usr/bin:/bin"},
        inputs = depset(
            [ctx.file.plugins, ctx.file._bun, ctx.file._git, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [release.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers, ctx.attr._git[DefaultInfo].default_runfiles.files],
        ),
        mnemonic = "JoinedCheckerEarlierWriter",
        outputs = [output],
        resource_set = _earlier_resources,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_earlier_writer = rule(
    implementation = _earlier_writer_impl,
    attrs = {
        "plugins": attr.label(allow_single_file = True, mandatory = True),
        "release": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _candidate_binary_impl(ctx):
    if not COMMIT or not TREE:
        fail("%s requires the candidate's Git checkout" % ctx.label)
    go = go_context(ctx)
    archive = ctx.attr.program[GoArchive]
    executable = ctx.actions.declare_file(ctx.label.name + "/" + ctx.attr.basename)
    defines = {ctx.attr.revision: COMMIT}
    if ctx.attr.basename != "dispatch":
        defines[_API + ".contractOrder"] = ctx.attr.stamp
    fields = {field: getattr(archive, field) for field in dir(archive) if field not in ("to_json", "to_proto")}
    fields["x_defs"] = archive.x_defs | defines
    go.link(
        go,
        archive = struct(**fields),
        executable = executable,
        gc_linkopts = ["-buildid=", "-B", "0x" + TREE],
        info_file = ctx.info_file,
        version_file = ctx.version_file,
    )
    return [DefaultInfo(files = depset([executable]))]

_candidate_binary = go_variant_rule(
    implementation = _candidate_binary_impl,
    attrs = {
        "basename": attr.string(mandatory = True),
        "program": attr.label(mandatory = True, providers = [GoArchive]),
        "revision": attr.string(mandatory = True),
        "stamp": attr.string(mandatory = True),
    },
)

def _candidate_writer_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        arguments = [output.path, _manifest(COMMIT, TREE, ctx.attr.stamp), ctx.file.plugins.path] + [binary.path for binary in ctx.files.programs],
        command = """
set -euo pipefail
out=$1 manifest=$2 plugins=$3
shift 3
mkdir -p "$out"
cp -- "$@" "$plugins/pi-envoy.tgz" "$plugins/pi-legion.tgz" "$out/"
printf '%s\\n' "$manifest" >"$out/writer.json"
""",
        env = {"PATH": "/usr/bin:/bin"},
        inputs = [ctx.file.plugins] + ctx.files.programs,
        mnemonic = "JoinedCheckerCandidateWriter",
        outputs = [output],
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_candidate_writer = rule(
    implementation = _candidate_writer_impl,
    attrs = {
        "plugins": attr.label(allow_single_file = True, mandatory = True),
        "programs": attr.label_list(allow_files = True, mandatory = True),
        "stamp": attr.string(mandatory = True),
    },
)

def joined_checker_upgrade_writers(name):
    """Declare the earlier and candidate writer directories for the installed proof."""
    earlier = name + "_a"
    candidate = name + "_b"
    release = "@dispatch_joined_checker_writer_source//:release"
    release_writer_plugins(name = earlier + "_plugins", release = release)
    _earlier_writer(
        name = earlier,
        plugins = ":" + earlier + "_plugins",
        release = release,
        testonly = True,
    )
    plugin_pack(name = candidate + "_plugins")
    present = OWNER_ORDER.removeprefix("v1:").split(",")
    order = [entry for entry in _CANDIDATE_ORDER if entry in present]
    order.extend([entry for entry in present if entry not in _CANDIDATE_ORDER])
    stamp = "v1:" + ",".join(order)
    programs = []
    for basename, (program, revision, gotags) in _PROGRAMS.items():
        target = candidate + "_" + basename
        _candidate_binary(
            name = target,
            basename = basename,
            gotags = gotags,
            program = program,
            revision = revision,
            stamp = stamp,
            testonly = True,
        )
        programs.append(":" + target)
    _candidate_writer(
        name = candidate,
        plugins = ":" + candidate + "_plugins",
        programs = programs,
        stamp = stamp,
        testonly = True,
    )
    return struct(
        data = [":" + earlier, ":" + candidate],
        env = {
            "LEGION_TEST_JOINED_UPGRADE_A": "$(rlocationpath :%s)" % earlier,
            "LEGION_TEST_JOINED_UPGRADE_B": "$(rlocationpath :%s)" % candidate,
            "LEGION_TEST_JOINED_UPGRADE_B_COMMIT": COMMIT,
            "LEGION_TEST_JOINED_UPGRADE_B_TREE": TREE,
        },
    )
