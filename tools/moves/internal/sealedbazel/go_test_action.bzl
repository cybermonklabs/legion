"""Build actions that run a program in a TMPDIR of their own."""

ARGUMENTS_COMMAND = '"$@"'

def scratch_command(run):
    """The shell command that run_in_scratch gives ctx.actions.run_shell; public for scratch_command_test.

    It runs run in a subshell with TMPDIR a new directory <X>.d in <TMPDIR>/bazel-action-scratch-<uid>,
    and removes that directory when run exits. From before it makes the directory until it exits, the
    command and every process it starts hold a lock on <X>.lock beside it, which the kernel drops when
    the last of them exits, also when Bazel kills them. Before it makes its own directory, the command
    removes each directory there whose lock no process holds: what a killed action left. When it
    cannot remove its own directory, it keeps the lock file, so that a later action removes both. It
    exits with run's exit status, or 1 when run exits 0 and its directory cannot be removed. It makes a tree
    owner-writable and readable before it removes it, since Bazel leaves a nested Bazel's output tree
    read-only. It needs flock.

    Args:
      run: the shell command that runs the program, with $root the working directory and the
        command's arguments as $1, $2 and on. It runs in a subshell, so an exit, an exec or a variable it
        sets does not skip or move the removal.

    Returns:
      The command, as lines.
    """
    return "\n".join([
        "root=$PWD base=${TMPDIR:-/tmp}/bazel-action-scratch-$UID",
        'remove() { [ -L "$1" ] || chmod -R u+rwX "$1" 2>/dev/null; rm -rf "$1"; }',
        'mkdir -p -m 0700 "$base" && [ -d "$base" ] && [ ! -L "$base" ] && [ -O "$base" ] || exit 1',
        'for stale in "$base"/*.lock; do',
        '  [ -e "$stale" ] || continue',
        '  { flock -n 8 && remove "${stale%.lock}.d" && rm -f "$stale"; } 8<"$stale"',
        "done",
        'new=$(mktemp "$base/XXXXXXXXXX.new") && exec 9>>"$new" && flock -n 9 && mv "$new" "${new%.new}.lock" || exit 1',
        "lock=${new%.new}.lock scratch=${new%.new}.d",
        'mkdir "$scratch" || exit 1',
        "export TMPDIR=$scratch",
        "(",
        run,
        ")",
        "status=$?",
        'if remove "$scratch"; then rm -f "$lock"; elif [ "$status" -eq 0 ]; then status=1; fi',
        'exit "$status"',
    ])

def run_in_scratch(ctx, command = ARGUMENTS_COMMAND, **kwargs):
    """ctx.actions.run_shell of command in a TMPDIR of its own (scratch_command).

    Bazel gives a local action the TMPDIR of the client that started the build, and never empties
    it. A program that makes its scratch there, as t.TempDir() and os.MkdirTemp do, removes it only
    when it ends on its own: when Bazel kills the action, as an interrupted build does, the scratch
    stays, about 3 GiB for the nested Bazel of TestNativeClockCarry. scratch_command removes it then
    too, when the next action that uses it starts. The scratch is not in the action's sandbox either:
    Bazel keeps a killed action's sandbox in its sandbox stash until an action of the same mnemonic
    runs, and --sandbox_base can name a small memory volume.

    Args:
      ctx: the context of the rule.
      command: the run of scratch_command; by default, the action's arguments as a command.
      **kwargs: the other arguments of ctx.actions.run_shell.
    """
    ctx.actions.run_shell(command = scratch_command(command), **kwargs)

def go_test_command(name, variables, flags = ""):
    """The command that runs one test of a Go test binary; public for scratch_command_test.

    Args:
      name: the name of the test.
      variables: the environment variables that hold paths under $root, which the command makes absolute.
      flags: more flags of the test binary.

    Returns:
      A command that runs test name of the binary at $root/$2, with TEST_SRCDIR $root and the
      directory $root/$1 first on PATH.
    """
    absolute = "".join([" %s=$root/$%s" % (variable, variable) for variable in variables])
    return 'export TEST_SRCDIR=$root PATH=$root/$1:/usr/bin:/bin%s; exec "$root/$2" -test.paniconexit0 -test.run "^%s$" %s' % (absolute, name, flags)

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
    run_in_scratch(
        ctx,
        command = go_test_command(name, outputs.keys(), flags),
        arguments = [git[DefaultInfo].files_to_run.executable.dirname, test[DefaultInfo].files_to_run.executable.path],
        inputs = depset(transitive = inputs),
        tools = [test[DefaultInfo].files_to_run],
        outputs = outputs.values(),
        env = env,
        **kwargs
    )
