"""The files that Bazel puts before a test when it runs, one on a line, for `testkeys ci`:

    bazel cquery <the options of the bazel test command> --output=starlark \
      --starlark:file=tools/testkeys/runfiles.bzl <target>

The list leaves out what the test action gets beside the target's own runfiles: the program of --run_under
with its files, the names of the repositories (_repo_mapping), and Bazel's test-setup.sh and generate-xml.sh.
`testkeys ci` accounts for those by the command's options, MODULE.bazel and .bazelversion.

After a line with the target's label come lines with the build options that the target has, each with its
name and its value as cquery writes it in JSON, but for those that Starlark cannot show. Each other line
holds, with tabs between them: whether the file is of a source tree or a rule makes it; whether it is a file
or a directory; the label of the file or of that rule; its path below Bazel's directory; and, for a link in
the runfiles, the path of the link.
"""

def _value(value):
    if type(value) == "bool":
        return "true" if value else "false"
    if value == None:
        return "null"
    if type(value) == "list":
        return "[%s]" % ", ".join([str(v) for v in value])
    return str(value)

def _options(target):
    options = build_options(target)
    shown = {name: _value(options[name]) for name in sorted(options)}
    return [
        "option\t%s\t%s" % (name.removeprefix("//command_line_option:"), value)
        for name, value in shown.items()
        if not value.startswith("<unknown object")
    ]

def _line(file, at = ""):
    return "\t".join([
        "source" if file.is_source else "made",
        "directory" if file.is_directory else "file",
        str(file.owner),
        file.path,
        at,
    ])

def format(target):
    """The lines of one target.

    Args:
      target: the configured target, of a test rule.

    Returns:
      the lines, as one string.
    """
    info = providers(target)["DefaultInfo"]
    runfiles = info.default_runfiles
    return "\n".join(
        ["target\t%s" % target.label] +
        _options(target) +
        [_line(info.files_to_run.executable)] +
        [_line(file) for file in runfiles.files.to_list()] +
        [_line(link.target_file, link.path) for link in runfiles.symlinks.to_list()] +
        [_line(link.target_file, "/" + link.path) for link in runfiles.root_symlinks.to_list()] +
        ["empty\t%s" % name for name in runfiles.empty_filenames.to_list()],
    )
