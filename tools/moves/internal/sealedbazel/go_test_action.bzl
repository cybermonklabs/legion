"""Build actions that run a program in a TMPDIR of their own."""

def scratch_command(run):
    """The shell command that run_in_scratch gives ctx.actions.run_shell; public for scratch_command_test.

    The command's first argument is the path of the action's TMPDIR, relative to the working
    directory; the command refuses to start without it. It removes what is at that path, makes it
    an empty directory, exports it as TMPDIR, runs run in a subshell, removes the directory and
    exits with run's exit status, or 1 when run exits 0 and the directory cannot be removed. It
    fails before run when it cannot remove what a killed run left at the path. It makes a tree
    owner-writable and readable before it removes it: Bazel leaves a nested Bazel's output tree
    read-only.

    Args:
      run: the shell command that runs the program. It sees the working directory as $root and the
        command's arguments after the first as $1, $2 and on. It runs in a subshell, so an exit, an
        exec or a variable it sets does not skip or move the removal.

    Returns:
      The command, as lines.
    """
    return "\n".join([
        "root=$PWD scratch=$PWD/${1:?the first argument is the path of the TMPDIR of the action}",
        "shift",
        'remove() { chmod -R u+rwX "$scratch" 2>/dev/null; rm -rf "$scratch"; }',
        'remove && mkdir -p "$scratch" || exit 1',
        "export TMPDIR=$scratch",
        "(",
        run,
        ")",
        "status=$?",
        'remove || [ "$status" -ne 0 ] || status=1',
        'exit "$status"',
    ])

def run_in_scratch(ctx, command, arguments, outputs, **kwargs):
    """ctx.actions.run_shell of command in a TMPDIR of the action's own, beside its first output.

    Bazel gives a local action the TMPDIR of the client that started the build, a directory that
    Bazel never empties. A program that makes its scratch there, as t.TempDir() and os.MkdirTemp
    do, removes it only when it ends on its own: when Bazel kills the action, as an interrupted
    build does, the scratch stays behind. The nested Bazel of TestNativeClockCarry left about 3 GiB
    there each time. Here the TMPDIR is the path of the action's first output with .tmp added, which
    no other action takes, and scratch_command removes it when the program exits. Bazel removes an
    action's sandbox however the action ends, and a remote worker its working directory; an action
    that runs unsandboxed removes what a killed run left at the path before it starts again.

    Args:
      ctx: the context of the rule.
      command: the shell command that runs the program, the run of scratch_command.
      arguments: the arguments of command, its $1, $2 and on.
      outputs: the outputs of the action, at least one.
      **kwargs: the other arguments of ctx.actions.run_shell.
    """
    if not outputs:
        fail("%s: run_in_scratch needs an output, to put the action's TMPDIR beside it" % ctx.label)
    ctx.actions.run_shell(
        command = scratch_command(command),
        arguments = [outputs[0].path + ".tmp"] + arguments,
        outputs = outputs,
        **kwargs
    )

def run_go_test(ctx, name, test, git, files, outputs, inputs = [], flags = "", **kwargs):
    """Runs one test of a Go test binary as a build action, with Git on its PATH, in a TMPDIR of its own (run_in_scratch).

    Git goes in as its files and its runfiles. files_to_run of //bazel/tools:git, a filegroup, brings
    one program without the libraries it loads, which a sandbox on this machine does not show.

    Args:
      ctx: the context of the rule.
      name: the name of the test.
      test: the target of the test binary.
      git: the target of Git.
      files: (variable, target) pairs: the environment variable that gives the test the path of the
        target's one file or directory, which goes in with its runfiles.
      outputs: the files the test writes, each by the environment variable that gives its absolute path.
      inputs: depsets of the other files the test reads.
      flags: more flags of the test binary.
      **kwargs: the other arguments of ctx.actions.run_shell.
    """
    env = {variable: file.path for variable, file in outputs.items()}
    inputs = inputs + [git[DefaultInfo].files, git[DefaultInfo].default_runfiles.files]
    for variable, target in files:
        found = target[DefaultInfo].files.to_list()
        if len(found) != 1:
            fail("%s: %s gives %d files, not one" % (ctx.label, target.label, len(found)))
        env[variable] = found[0].path
        inputs += [target[DefaultInfo].files, target[DefaultInfo].default_runfiles.files]
    absolute = "".join([" %s=$root/$%s" % (variable, variable) for variable in outputs])
    run_in_scratch(
        ctx,
        command = 'export TEST_SRCDIR=$root PATH=$root/$1:/usr/bin:/bin%s; exec "$root/$2" -test.paniconexit0 -test.run "^%s$" %s' % (absolute, name, flags),
        arguments = [git[DefaultInfo].files_to_run.executable.dirname, test[DefaultInfo].files_to_run.executable.path],
        inputs = depset(transitive = inputs),
        tools = [test[DefaultInfo].files_to_run],
        outputs = outputs.values(),
        env = env,
        **kwargs
    )
