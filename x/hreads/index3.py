import os, re, subprocess, tempfile
D = 'packages/envoy/internal/dispatch/'
FILES = [D + 'routes/' + f for f in ('BUILD.bazel', 'caller_header_test.go', 'keyed_writes_test.go', 'router_test.go', 'whoami_test.go')] + \
        [D + 'api/tests/rest/' + f for f in ('BUILD.bazel', 'store_missing_test.go')]
parts = {}
for part in re.split(r'(?m)^(?=diff --git )', open('/legion/scratch/tmp/i10462/x/hreads/tests-mount-modules.diff').read()):
    if part:
        parts[re.match(r'diff --git a/(\S+)', part).group(1)] = part
def hunk(name):
    def apply(text):
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, 'f'); open(p, 'w').write(text)
            r = subprocess.run(['patch', '--no-backup-if-mismatch', '-s', p], input=parts[name], text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            assert r.returncode == 0, (name, r.stdout)
            return open(p).read()
    return apply
EDIT = {f: hunk(f) for f in FILES}
