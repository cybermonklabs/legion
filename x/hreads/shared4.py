import runpy, subprocess
C = '/legion/scratch/tmp/i10462/clone1'
P = 'packages/envoy/internal/dispatch/'
old = runpy.run_path('/legion/scratch/tmp/i10462/x/hreads/shared2.py')
F = 'e84137eca93e2d6c07a9952d80068d3383202af7'
WHOLE = [p for p in old['WHOLE']] + ['packages/envoy/ARCHITECTURE.md', 'packages/envoy/cmd/dispatch/production_hooks_test.go',
    'packages/envoy/loadtest/BUILD.bazel', 'packages/envoy/loadtest/wholeread_test.go'] + [P + p for p in '''api/apitest/testserver/openapi.go
api/openapi.go
api/openapi_document.go
api/openapi_nohooks.go
api/openapi_testhooks.go
api/operation_document.go
api/tests/issues/check_ins_test.go
api/tests/requests/v2_refusal_documents_test.go
api/tests/routes/boundary_refusals_test.go
api/tests/routes/openapi_problems_test.go
api/tests/routes/openapi_serve_test.go
api/tests/routes/openapi_test.go
api/tests/routes/operation_document_test.go
api/tests/routes/registry_comparison_test.go
app/docbuild/docbuild.go
app/openapi_test.go
apptest/modules.go
model/text_scope.go'''.split()]
def taken(path):
    return lambda _: subprocess.run(['git', '-C', C, 'show', f'{F}:{path}'], capture_output=True, text=True, check=True).stdout
EDIT = {path: taken(path) for path in WHOLE}
EDIT[P + 'app/BUILD.bazel'] = old['build']
EDIT[P + 'app/declared_operation_test.go'] = lambda _: old['TEST']
