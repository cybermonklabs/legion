"""parts.py [part]...: each native Bazel part's rows as its own bun test command, with its files, pattern and row kind."""
import os, pathlib, re, subprocess, sys, tempfile, time

ROOT = pathlib.Path(os.environ['PLANT_ROOT'])
W = ROOT / 'packages' / 'envoy-client'
build = (W / 'BUILD.bazel').read_text()
names = {'_NATIVE': sorted('src/__tests__/' + p.name for p in (W / 'src/__tests__').glob('native-*.test.ts'))}
exec(build[build.index('_NATIVE_REPORT = '):build.index('_NATIVE_SERVICE_ENV = ')], names)
only, bad, total = sys.argv[1:], 0, 0
for name, kind, files, pattern in names['_NATIVE_PARTS'] + names['_NATIVE_REST']:
    if only and name not in only:
        continue
    command = ['bun', 'test', '--timeout', '45000', '--preload', '@legion/test-fixtures/row-deadline', '--reporter=junit', '--reporter-outfile=/dev/null'] + (['-t', pattern] if pattern else []) + [f'./src/__tests__/{f}.test.ts' for f in files]
    started = time.time()
    done = subprocess.run(command, cwd=W, env={**os.environ, 'LEGION_TEST_NATIVE_ROWS': kind}, capture_output=True, text=True, errors='replace')
    log, seconds = done.stdout + done.stderr, time.time() - started
    passed, failed = (int((re.findall(rf'^ *(\d+) {word}$', log, re.M) or ['0'])[-1]) for word in ('pass', 'fail'))
    total += passed
    bad += done.returncode != 0
    print(f"PART {'ok  ' if done.returncode == 0 else 'FAIL'} {name}: {passed} pass {failed} fail {seconds:.0f}s{'  OVER 45 s' if seconds > 45 else ''}", flush=True)
    if done.returncode:
        print('\n'.join('    ' + line[:300] for line in log.split('\n') if line.startswith('(fail)') or re.match(r'^\w*[eE]rror:', line)), flush=True)
print(f'PARTS {total} pass, {bad} parts failed', flush=True)
sys.exit(1 if bad else 0)
