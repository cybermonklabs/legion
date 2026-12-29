"""A build action that runs one test of a Go test binary."""

def run_go_test(ctx, name, test, git, files, outputs, inputs = [], flags = "", **kwargs):
    """Runs one test of a Go test binary as a build action, with Git on its PATH.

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
        command = 'root=$PWD; export TEST_SRCDIR=$root PATH=$root/$1:/usr/bin:/bin%s; exec "$root/$2" -test.paniconexit0 -test.run "^%s$" %s' % (absolute, name, flags),
        arguments = [git[DefaultInfo].files_to_run.executable.dirname, test[DefaultInfo].files_to_run.executable.path],
        inputs = depset(transitive = inputs),
        tools = [test[DefaultInfo].files_to_run],
        outputs = outputs.values(),
        env = env,
        **kwargs
    )
