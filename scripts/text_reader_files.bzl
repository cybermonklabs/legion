"""text_reader_files: the files of a tree aggregate that can hold a read of the Dispatch server's
lines, and the two files of the rule that its test reads, as the data of
//scripts:bun_test_text_readers.

A Bazel glob stops at a package's boundary, so the tree's files are filtered here instead: a script,
a test, a document or a JSON or YAML file by its extension anywhere in the tree, each file without
an extension (the test reads one only where it starts with #!, which a rule cannot see), and the Go
files of packages/daemon and packages/envoy/infra, the Go that the code-rule analyzer textreaders
does not reach; never a file of a fixture directory (testdata/, fixtures/, *.fixture/) or of
history (docs/plans/, docs/solutions/, docs/superpowers/, a changelog and its .changes/ fragments),
which the test passes over, but the analyzer's census of the server's messages and the cases both
halves of the rule judge (READ_PATHS). The bun runner copies every file of a test's data, so the
files left out are copies saved. scripts/text-readers.ts walks the same kinds and passes over the
same paths (READ_KINDS, READ_GO_ROOTS, FIXTURE_DIRECTORIES, HISTORY_DIRECTORIES, HISTORY_NAMES):
change both together.
"""

READ_KINDS = [".sh", ".bash", ".py", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".md", ".mdx", ".jq", ".json", ".yaml", ".yml"]
READ_GO_ROOTS = ["packages/daemon/", "packages/envoy/infra/"]
FIXTURE_DIRECTORIES = ["testdata", "fixtures", "*.fixture"]
HISTORY_DIRECTORIES = ["docs/plans/", "docs/solutions/", "docs/superpowers/"]
HISTORY_NAMES = ["CHANGELOG.md", ".changes"]
READ_PATHS = [
    "packages/envoy/internal/lint/textreaders/messages.txt",
    "packages/envoy/internal/lint/textreaders/testdata/cases.txt",
]

def _reads(path):
    if path in READ_PATHS:
        return True
    for directory in HISTORY_DIRECTORIES:
        if path.startswith(directory):
            return False
    segments = path.split("/")
    for name in segments:
        if name in HISTORY_NAMES:
            return False
    for directory in segments[:-1]:
        for fixture in FIXTURE_DIRECTORIES:
            if directory.endswith(fixture[1:]) if fixture.startswith("*") else directory == fixture:
                return False
    if "." not in segments[-1]:
        return True
    for kind in READ_KINDS:
        if path.endswith(kind):
            return True
    if path.endswith(".go"):
        for root in READ_GO_ROOTS:
            if path.startswith(root):
                return True
    return False

def _text_reader_files_impl(ctx):
    files = [file for file in ctx.files.srcs if _reads(file.short_path)]
    return [DefaultInfo(files = depset(files), runfiles = ctx.runfiles(files = files))]

text_reader_files = rule(
    implementation = _text_reader_files_impl,
    attrs = {"srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The tree aggregate.")},
    doc = "The files of srcs whose kind or path can hold a read of the Dispatch server's lines, and the rule's files its test reads.",
)
