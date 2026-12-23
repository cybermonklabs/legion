"""go_inner_test: the dispatch-fence trace driver's Go test, held by the model's target alone,
and one more for each Go fault, built from that fault's patch (go_patched_library)."""

load("@rules_go//go:def.bzl", "GoInfo", "go_context", "go_rule", "new_go_info", _go_test = "go_test")
load("//bazel/go:defs.bzl", "all_files")

_PATCH = """
set -euo pipefail
patch=$(readlink -f "$1")
diff=$(readlink -f "$2")
shift 2
work=$(mktemp -d "$PWD/go-patched-library.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
count=$(($# / 3))
for ((i = 1; i <= count; i++)); do
  src=${!i}
  short_index=$((i + count))
  short=${!short_index}
  mkdir -p "$work/$(dirname "$short")"
  cp -- "$src" "$work/$short"
done
before=$(cd "$work" && find . -type f | sort)
"$patch" --batch --forward --silent --no-backup-if-mismatch -p1 -d "$work" -i "$diff"
after=$(cd "$work" && find . -type f | sort)
if [ "$before" != "$after" ]; then
  echo "go_patched_library: $diff adds or removes a file, where it may only change the library's own files" >&2
  exit 1
fi
for ((i = 1; i <= count; i++)); do
  short_index=$((i + count))
  out_index=$((i + 2 * count))
  cp -- "$work/${!short_index}" "${!out_index}"
done
"""

def _go_patched_library_impl(ctx):
    base = ctx.attr.base[GoInfo]
    outs = [ctx.actions.declare_file("%s/%s" % (ctx.label.name, src.basename)) for src in base.srcs]
    ctx.actions.run_shell(
        command = _PATCH,
        arguments = [ctx.file._patch.path, ctx.file.patch.path] +
                    [src.path for src in base.srcs] +
                    [src.short_path for src in base.srcs] +
                    [out.path for out in outs],
        inputs = depset(base.srcs + [ctx.file.patch, ctx.file._patch], transitive = [ctx.attr._patch_runtime[DefaultInfo].files]),
        outputs = outs,
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "GoFaultPatch",
        progress_message = "Applying %s to %s" % (ctx.file.patch.short_path, ctx.attr.base.label),
    )
    go = go_context(ctx, importpath = base.importpath, importmap = base.importmap)
    go_info = new_go_info(go, ctx.attr, importpath = base.importpath, generated_srcs = outs, deps = base.deps)
    archive = go.archive(go, go_info)
    return [go_info, archive, DefaultInfo(files = depset([archive.data.export_file]))]

go_patched_library = go_rule(
    implementation = _go_patched_library_impl,
    doc = """The Go library `base` compiled from its own sources with `patch` applied (patch -p1 from
    the repository root), under base's import path and with base's dependencies. A patch that does
    not apply, or that adds or removes a file, fails the build. A binary that links it in place of
    base runs exactly the code the patch plants, which the models command checks as a fault.""",
    attrs = {
        "base": attr.label(mandatory = True, providers = [GoInfo]),
        "patch": attr.label(mandatory = True, allow_single_file = [".patch"]),
        "_go_context_data": attr.label(default = "@rules_go//:go_context_data"),
        "_patch": attr.label(default = "@patch//:patch", allow_single_file = True, cfg = "exec"),
        "_patch_runtime": attr.label(default = "@patch//:files", cfg = "exec"),
    },
)

def go_inner_test(name, deps = [], fault_base = None, faults = {}, **kwargs):
    """rules_go's go_test, tagged ci-inner and manual, with no args or services of its own, and
    one such test for each of `faults`, which links `fault_base` built from that fault's patch.

    formal_model_dispatch_fence holds them in its data and runs the replay inside the models
    command, so no CI route selects them apart from that target, and the target carries every
    attribute of the run (bazel/test-inventory.sh names one left on the inner alone). It is not
    go_tagged_inner, which needs an ordinary go_test as `of`, a second test in the population, nor
    the inner of bazel/go/defs.bzl's go_test, which always passes -test.paniconexit0, which a
    step_test cannot carry. It declares the package's all_files as bazel/go/defs.bzl's rules do,
    and each test holds //:bazel_pins in its data as every test target does
    (.github/scripts/graph_inputs.py), which its step holds too.

    Each fault's test is `<name>_<fault>`, and its library `<name>_<fault>_legion`
    (go_patched_library), so Bazel builds the faulted replay the models command runs in place of
    go test of a patched tree (tests/models/manifest.json's faults[].binary), whose build would
    otherwise fall inside the step's deadline.

    Args:
      name: the test's name, as Gazelle writes it.
      deps: the test's deps, as Gazelle writes them.
      fault_base: the label in deps that each fault's patch changes.
      faults: {fault name: its patch file}, as tests/models/manifest.json names them.
      **kwargs: passed to rules_go's go_test (srcs).
    """
    all_files()
    _go_test(name = name, deps = deps, data = ["//:bazel_pins"], tags = ["ci-inner", "manual"], **kwargs)
    if faults and fault_base not in deps:
        fail("%s: fault_base %r is not one of its deps, so no fault's patch would reach the test" % (name, fault_base))
    for fault, patch in faults.items():
        library = "%s_%s_legion" % (name, fault)
        go_patched_library(name = library, base = fault_base, patch = patch, tags = ["manual"])
        _go_test(
            name = "%s_%s" % (name, fault),
            deps = [":" + library if dep == fault_base else dep for dep in deps],
            data = ["//:bazel_pins"],
            tags = ["ci-inner", "manual"],
            **kwargs
        )
