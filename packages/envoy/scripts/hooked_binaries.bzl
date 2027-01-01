"""hooked_test_binaries: the test binaries a forced-order.sh target runs, built on the hooked
nats-server once by one action Bazel caches (forced-order.sh -build-only, run by
hooked-binaries.sh), rather than inside the target's own timed run, where every run built them
again.

The action reaches no network: its modules come from @go_module_proxy, the declared
GOPROXY=file:// tree of every module go.work's modules require. It builds without the race
detector, which needs cgo and a C compiler the action does not declare, so only targets that run
-norace take its binaries. It runs the host's tar and patch, which its key does not hold: each
applies the declared files and patch, and nothing else, so the declared files are a sound key.

It builds one of the two builds of the fault cases' window (forced-order.sh -build): build (1),
the module version Envoy links, or build (2), the same server without the fix, which outside the
window builds nothing. The window is the planner's (internal/lastseqfault/window/cmd/plan), built
by Bazel with the records and hub rule it compiles in, which reads the declared go.work, go.mod
files and cut records."""

def _hooked_test_binaries_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 3300}

def _hooked_test_binaries_impl(ctx):
    sources = {}
    for file in ctx.files.srcs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
            ctx.file._jq.path,
            ctx.executable._plan.path,
            listing.path,
            ctx.executable._seedcache.path,
            ctx.file.seed.path,
            ctx.attr.module,
            ctx.attr.build,
            output.path,
        ] + ctx.attr.packages,
        inputs = depset(
            [listing, ctx.file.seed, ctx.file._proxy, ctx.file._jq, ctx.executable._plan, sdk.go, sdk.root_file, sdk.package_list] + sources.values(),
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.executable._seedcache],
        outputs = [output],
        env = {
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        execution_requirements = {"block-network": "1"},
        mnemonic = "HookedTestBinaries",
        resource_set = _hooked_test_binaries_resources,
        progress_message = "Building the hooked nats-server's test binaries of %{label}",
    )
    return [
        DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output])),
        OutputGroupInfo(listing = depset([listing])),
    ]

hooked_test_binaries = rule(
    implementation = _hooked_test_binaries_impl,
    attrs = {
        "build": attr.string(
            default = "linked",
            values = ["linked", "without-fix"],
            doc = "Which build of the two-build window to make, as forced-order.sh -build takes it: linked, build (1), the one build outside the window; or without-fix, build (2), which outside the window is a directory that holds only the plan.",
        ),
        "module": attr.string(
            mandatory = True,
            doc = "The directory of the Go module the packages are in, from the root.",
        ),
        "packages": attr.string_list(
            mandatory = True,
            doc = "The packages to build test binaries of, as forced-order.sh takes them (./internal/lastseqfault/).",
        ),
        "seed": attr.label(allow_single_file = True, mandatory = True, doc = "The go_module_seed of these builds."),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the build reads, each a source file, copied under its path from the root: forced-order.sh, the hooks and cut records of internal/testnats/testdata/hooked, the packages' Go sources and //:go_work.",
        ),
        "_build": attr.label(
            default = "//packages/envoy/scripts:hooked-binaries.sh",
            executable = True,
            cfg = "exec",
            allow_single_file = True,
        ),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
        "_plan": attr.label(
            default = "//packages/envoy/internal/lastseqfault/window/cmd/plan",
            executable = True,
            cfg = "exec",
        ),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_seedcache": attr.label(default = "//bazel/go/internal/seedcache", executable = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A directory of each package's test binary, built with -tags odatrace -trimpath and without -race on the hooked nats-server, with the manifest, the nats-server version, the plan, build values and source digest of the two-build window and test2json that forced-order.sh -binaries reads. Its output group listing is the file that lists the files the build read, one path from the root a line, which a target of build (2) holds to its runfiles (window/cmd/secondbuild).",
)
