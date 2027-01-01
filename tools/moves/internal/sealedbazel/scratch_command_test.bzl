"""The command of go_test_action.bzl's scratch_command, in a file that scratch-command.test.sh runs."""

load(":go_test_action.bzl", "scratch_command")

def _scratch_command_file_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(out, scratch_command('"$root/$2" "${@:3}"'))
    return [DefaultInfo(files = depset([out]))]

scratch_command_file = rule(
    implementation = _scratch_command_file_impl,
    doc = "Writes to <name>.sh the scratch_command that runs the program its second argument names with the arguments after it, as registry_gazelle_cache runs gazellefill.",
)
