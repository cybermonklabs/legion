"""Measurement only: a build action that fills a disk cache with the nested build of //:gazelle."""

def _gazelle_cache_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    env = {"REGISTRY_GAZELLE_CACHE_OUT": out.path}
    inputs = [ctx.attr.repository_cache.files]
    for variable, target in [
        ("LEGION_REGISTRY_BAZEL", ctx.attr.bazel),
        ("LEGION_REGISTRY_BUILDIFIER", ctx.attr.buildifier),
        ("LEGION_REGISTRY_BUILDOZER", ctx.attr.buildozer),
        ("LEGION_REGISTRY_BAZEL_TREE", ctx.attr.tree),
        ("LEGION_REGISTRY_REPOSITORY_CACHE", ctx.attr.repository_cache_listing),
        ("LEGION_REGISTRY_BAZEL_MODULES", ctx.attr.modules),
    ]:
        files = target.files.to_list()
        if len(files) != 1:
            fail("%s: %s gives %d files" % (ctx.label, target.label, len(files)))
        env[variable] = files[0].path
        inputs.append(target.files)
    ctx.actions.run_shell(
        command = 'root=$PWD; export TEST_SRCDIR=$root PATH=$root/$1:/usr/bin:/bin REGISTRY_GAZELLE_CACHE_OUT=$root/$REGISTRY_GAZELLE_CACHE_OUT; exec "$root/$2" -test.paniconexit0 -test.run "^TestRegistryGazelleCacheFill$" -test.v',
        arguments = [ctx.executable.git.dirname, ctx.executable.test.path],
        inputs = depset(transitive = inputs),
        tools = [ctx.attr.git[DefaultInfo].files_to_run, ctx.attr.test[DefaultInfo].files_to_run],
        outputs = [out],
        env = env,
        mnemonic = "RegistryGazelleCache",
        execution_requirements = {"cpu:4": ""},
    )
    return [DefaultInfo(files = depset([out]))]

gazelle_cache = rule(
    implementation = _gazelle_cache_impl,
    attrs = {
        "bazel": attr.label(mandatory = True, allow_single_file = True, cfg = "exec"),
        "buildifier": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "buildozer": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "git": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "modules": attr.label(mandatory = True),
        "repository_cache": attr.label(mandatory = True),
        "repository_cache_listing": attr.label(mandatory = True, allow_single_file = True),
        "test": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "tree": attr.label(mandatory = True, allow_single_file = True),
    },
)
