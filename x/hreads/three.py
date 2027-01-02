import subprocess
N = 'bf7fe22f6826b48be755dd74a7ab063548b27da3'
P = 'packages/envoy/internal/dispatch/platform/routing/'
def theirs(path):
    return lambda _: subprocess.run(['git', '-C', '/legion/scratch/tmp/i10462/clone1', 'cat-file', 'blob', f'{N}:{path}'], capture_output=True, text=True, check=True).stdout
EDIT = {P + name: theirs(P + name) for name in ('registry.go', 'finish_fields_test.go')}
