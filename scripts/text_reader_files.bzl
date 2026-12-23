"""text_reader_files: the files of a tree aggregate that can hold a read of the Dispatch server's
lines, as the data of //scripts:bun_test_text_readers.

A Bazel glob stops at a package's boundary, so the tree's files are filtered here instead: a script,
a test or a document by its extension anywhere in the tree, and the Go files of packages/daemon and
packages/envoy/infra, the Go that the code-rule analyzer textreaders does not reach. The bun runner
copies every file of a test's data, so the files left out are copies saved. scripts/text-readers.ts
walks the same kinds (READ_KINDS, READ_GO_ROOTS): change both together.
"""

READ_KINDS = [".sh", ".bash", ".py", ".ts", ".tsx", ".mts", ".cts", ".js", ".mjs", ".cjs", ".md", ".mdx", ".jq"]
READ_GO_ROOTS = ["packages/daemon/", "packages/envoy/infra/"]

def _reads(path):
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
    doc = "The files of srcs whose kind or path can hold a read of the Dispatch server's lines.",
)
