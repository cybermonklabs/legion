"""Commands of go_test_action.bzl's scratch_command, in files that scratch-command.test.sh runs."""

load(":go_test_action.bzl", "scratch_command")

_RUNS = {
    "": '"$@"',
    "-exec": 'root=/nonexistent scratch=/nonexistent\nexec "$@"',
}

def _scratch_command_file_impl(ctx):
    files = []
    for suffix, run in _RUNS.items():
        out = ctx.actions.declare_file(ctx.label.name + suffix + ".sh")
        ctx.actions.write(out, scratch_command(run))
        files.append(out)
    return [DefaultInfo(files = depset(files))]

scratch_command_file = rule(
    implementation = _scratch_command_file_impl,
    doc = "Writes to <name>.sh the scratch_command that runs its arguments as a command, as registry_gazelle_cache runs gazellefill, and to <name>-exec.sh one whose run sets root and scratch and then execs its arguments.",
)
