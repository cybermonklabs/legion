"""The files that Bazel puts before a test when it runs, one on a line, for `testkeys ci`:

    bazel cquery <the options of the bazel test command> --output=starlark \
      --starlark:file=tools/testkeys/runfiles.bzl <target>

Beside these the test action gets Bazel's own test-setup.sh and generate-xml.sh, and nothing else. After
a line with the target's label, each line holds, with tabs between them: whether the file is of a source
tree or a rule makes it; whether it is a file or a directory; the label of the file or of that rule; its
path below Bazel's directory; and, for a link in the runfiles, the path of the link.
"""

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
        ["target\t%s" % target.label, _line(info.files_to_run.executable)] +
        [_line(file) for file in runfiles.files.to_list()] +
        [_line(link.target_file, link.path) for link in runfiles.symlinks.to_list()] +
        [_line(link.target_file, "/" + link.path) for link in runfiles.root_symlinks.to_list()] +
        ["empty\t%s" % name for name in runfiles.empty_filenames.to_list()],
    )
