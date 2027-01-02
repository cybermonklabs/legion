P = 'packages/envoy/internal/dispatch/'
def check(text):
    assert '<<<<<<<' not in text, 'conflict'
    return text
EDIT = {P + 'app/BUILD.bazel': check, P + 'platform/routing/registry.go': check, P + 'app/modules.go': check}
