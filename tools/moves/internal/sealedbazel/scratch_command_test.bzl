"""Commands of go_test_action.bzl's scratch_command, in files that scratch-command.test.sh runs."""

load(":go_test_action.bzl", "ARGUMENTS_COMMAND", "go_test_command", "scratch_command")

_RUNS = {
    "": ARGUMENTS_COMMAND,
    "-exec": 'root=/nonexistent scratch=/nonexistent lock=/nonexistent\nexec "$@"',
    "-go-test": go_test_command("TestFake", ["FAKE_OUT"], "-test.v"),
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
    doc = "Writes three scratch_commands: <name>.sh runs its arguments as a command, as registry_gazelle_cache runs gazellefill; <name>-exec.sh sets the command's variables and then execs its arguments; <name>-go-test.sh runs go_test_command's TestFake, as run_go_test runs a test.",
)
