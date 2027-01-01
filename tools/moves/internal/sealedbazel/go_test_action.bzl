"""Build actions that run a program in a TMPDIR of their own."""

def scratch_command(run):
    """The shell command of an action that runs its program in a TMPDIR of its own.

    Bazel gives a local action the TMPDIR of the client that started the build, a directory that
    Bazel never empties. A program that makes its scratch there, as t.TempDir() and os.MkdirTemp
    do, removes it only when it ends on its own: when Bazel kills the action, as an interrupted
    build does, the scratch stays behind. The nested Bazel of TestNativeClockCarry left about 3 GiB
    there each time. This TMPDIR is a directory of the action's own, at the path its first
    argument names, beside its first output. The command removes it when the program exits, with
    the program's exit status. Bazel removes an action's sandbox however the action ends, and a
    remote worker its working directory; an action that runs unsandboxed removes what a killed run
    left there before it starts again. Bazel leaves a nested Bazel's output tree read-only, so the
    command makes a tree writable before it removes it.

    Args:
      run: the shell command that runs the program, with $root the working directory; the
        arguments after the first are its own, from $2 on.

    Returns:
      The command, for ctx.actions.run_shell.
    """
    remove = 'chmod -R u+w "$scratch" 2>/dev/null; rm -rf "$scratch"'
    return ('root=$PWD; scratch=$root/$1; %s; mkdir -p "$scratch" || exit 1; export TMPDIR=$scratch; ' % remove +
            run + "; status=$?; %s; exit $status" % remove)

def scratch_path(outputs):
    """The path of an action's TMPDIR (scratch_command): beside its first output, so that no other action takes it."""
    return outputs[0].path + ".tmp"

def run_go_test(ctx, name, test, git, files, outputs, inputs = [], flags = "", **kwargs):
    """Runs one test of a Go test binary as a build action, with Git on its PATH, in a TMPDIR of its own (scratch_command).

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
    ctx.actions.run_shell(
        command = scratch_command('export TEST_SRCDIR=$root PATH=$root/$2:/usr/bin:/bin%s; "$root/$3" -test.paniconexit0 -test.run "^%s$" %s' % (absolute, name, flags)),
        arguments = [scratch_path(outputs.values()), git[DefaultInfo].files_to_run.executable.dirname, test[DefaultInfo].files_to_run.executable.path],
        inputs = depset(transitive = inputs),
        tools = [test[DefaultInfo].files_to_run],
        outputs = outputs.values(),
        env = env,
        **kwargs
    )
