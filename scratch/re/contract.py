import os, re, sys
sys.argv, base = [sys.argv[0]], sys.argv[1]
R = os.environ["TMPDIR"] + "/re/"
exec(open(R + "m/mk.py").read())
D = "packages/envoy/internal/dispatch/doctext/"
S = D + "editorcode/scratch/"
def turned(name):
    s = show(base, D + name).decode().replace("package doctext_test", "package scratch_test")
    assert "//go:build" not in s
    s = "//go:build editorengine\n\n" + s
    return s.replace("doctext.Go()", "v8()").replace('"../pmdoc/testdata/', '"../../../pmdoc/testdata/').encode()
codec = '''//go:build editorengine

package scratch_test

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var v8 = sync.OnceValue(func() doctext.Codec {
	engine, err := editorengine.New(editorengine.Config{Instances: 3})
	if err != nil {
		panic(err)
	}
	return editorcode.New(engine, pmdoc.ServedSchema)
})
'''
build = '''load("//bazel/go:defs.bzl", "go_test")

go_test(
    name = "scratch_v8_test",
    size = "medium",
    timeout = "long",
    srcs = [
        "codec_test.go",
        "gocopy_test.go",
        "stored_test.go",
    ],
    data = [
        "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_any_md",
        "//packages/envoy/internal/dispatch/pmdoc:files_testdata_corpus_errors_any_md",
    ],
    tagged = "editorengine",
    tags = [
        "cpu:4",
        "resources:memory:5500",
    ],
    deps = [
        "//packages/envoy/internal/dispatch/doctext",
        "//packages/envoy/internal/dispatch/doctext/doctexttest",
        "//packages/envoy/internal/dispatch/doctext/editorcode",
        "//packages/envoy/internal/dispatch/editorengine",
        "//packages/envoy/internal/dispatch/pmdoc",
    ],
)
'''
files = {S + "codec_test.go": codec.encode(), S + "BUILD.bazel": build.encode()}
P = "packages/envoy/internal/dispatch/pmdoc/BUILD.bazel"
files[P] = show(base, P).replace(b"dispatch/doctext:__pkg__", b"dispatch/doctext:__subpackages__")
for name in ("gocopy_test.go", "stored_test.go"): files[S + name] = turned(name)
print(commit(tree(base, files), [base], "scratch: the tests of the seam against the editor's code (INFRA-8402)"))
