import pathlib,sys
e=pathlib.Path(sys.argv[1])/'packages/envoy'; d=e/'internal/dispatch'
def sub(path,*pairs):
    text=path.read_text()
    for old,new in pairs:
        if text.count(old)!=1: sys.exit(f'{path}: {text.count(old)} of {old[:80]!r}')
        text=text.replace(old,new)
    path.write_text(text)
(e/'dispatchops/deploys/BUILD.bazel').write_text('''load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "deploys",
    srcs = ["deploys.go"],
    importpath = "github.com/sjawhar/envoy/dispatchops/deploys",
    visibility = ["//packages/envoy:__subpackages__"],
    deps = [
        "//packages/envoy/commitid",
        "//packages/envoy/dispatchwire",
        "//packages/envoy/internal/dispatch/api/apicode",
        "//packages/envoy/internal/dispatch/model",
        "//packages/envoy/internal/dispatch/platform/routing",
        "@com_github_danielgtaylor_huma_v2//:huma",
    ],
)
''')
b=d/'api/delivery/BUILD.bazel'; t=b.read_text()
sub(b,('        "route_api_v2_deploys+get.go",\n',''),('        "route_api_v2_deploys+post.go",\n',''),
 ('        "deploy_receipts.go",\n','        "deploy_operations.go",\n        "deploy_receipts.go",\n'),
 ('        "//packages/envoy/commitid",\n','        "//packages/envoy/commitid",\n        "//packages/envoy/dispatchops/deploys",\n'))
sub(d/'app/BUILD.bazel',('        "declared.go",\n','        "declared.go",\n        "deploys.go",\n'),
 ('        "//packages/envoy/internal/dispatch/api/core/requestkit",\n','        "//packages/envoy/internal/dispatch/api/core/requestkit",\n        "//packages/envoy/internal/dispatch/api/delivery",\n'),
 ('        "call_test.go",\n','        "call_test.go",\n        "deploys_test.go",\n'),
 ('        ":app",\n','        ":app",\n        "//packages/envoy/dispatchops/deploys",\n'))
sub(d/'app/humadoc/BUILD.bazel',('    deps = [\n        "//packages/envoy/dispatchwire",\n','    deps = [\n        "//packages/envoy/dispatchops/deploys",\n        "//packages/envoy/dispatchwire",\n'))
