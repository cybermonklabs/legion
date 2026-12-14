import base64, json, os, pathlib, re, subprocess, sys

spec = json.loads(pathlib.Path(sys.argv[1]).read_text())
log_dir = pathlib.Path('/work/out/logs')
log_dir.mkdir(parents=True, exist_ok=True)
uncaught = 0

for c in spec:
    cid = c['id']
    pfile = pathlib.Path('/work/tmp') / f"{cid}.patch"
    pfile.write_bytes(base64.b64decode(c['patch_b64']))
    st = subprocess.run(['git', 'status', '--porcelain'], capture_output=True, text=True)
    if st.stdout.strip():
        print(f"CTL {cid} DIRTY-BEFORE: {st.stdout.strip()[:200]}", flush=True)
        uncaught += 1
        continue
    ap = subprocess.run(['git', 'apply', str(pfile)], capture_output=True, text=True)
    if ap.returncode != 0:
        print(f"CTL {cid} APPLY-FAIL: {ap.stderr.strip()[:300]}", flush=True)
        uncaught += 1
        continue
    out_text = ""
    rc = -1
    try:
        if c['kind'] == 'go_build':
            cmd = ['go', '-C', 'packages/daemon', 'build', './...']
        else:
            cmd = ['go', '-C', 'packages/daemon', 'test', '-p=1', '-count=1', '-v', '-timeout', '30m', '-run', c['run']] + c['packages']
        r = subprocess.run(cmd, capture_output=True, text=True)
        rc = r.returncode
        out_text = (r.stdout or '') + '\n' + (r.stderr or '')
        (log_dir / f"ctl-{cid}.out").write_text(out_text)
    finally:
        rev = subprocess.run(['git', 'apply', '-R', str(pfile)], capture_output=True, text=True)
        dq = subprocess.run(['git', 'diff', '--quiet'])
        st2 = subprocess.run(['git', 'status', '--porcelain'], capture_output=True, text=True)
        restored = (rev.returncode == 0 and dq.returncode == 0 and not st2.stdout.strip())
    # Identical mutations share one application and the union of their original selectors.
    # Each logical control still has to fail its own exact target and semantic assertion.
    for c in c.get('logical_controls', [c]):
        cid = c['id']
        (log_dir / f"ctl-{cid}.out").write_text(out_text)
        missing_fragments = [s for s in c.get('expected_fragments', []) if s not in out_text]
        if c['kind'] == 'go_build':
            ok = (rc != 0 and 'internal/admit/admit.go' in out_text and 'PullRequest' in out_text and 'undefined' in out_text and not missing_fragments and restored)
            print(f"CTL {cid} kind=go_build rc={rc} caught={ok} missing_fragments={missing_fragments} restored={restored}", flush=True)
            for ln in out_text.splitlines():
                if 'admit.go' in ln or 'PullRequest' in ln:
                    print(f"  build: {ln[:350]}", flush=True)
        else:
            build_fail = ('[build failed]' in out_text or '[setup failed]' in out_text)
            panic = bool(re.search(r'^panic:', out_text, re.M))
            skipped = bool(re.search(r'--- SKIP:|\[no test files\]', out_text))
            failed_all = re.findall(r'^\s*--- FAIL: (\S+)', out_text, re.M)
            missing_exp = [t for t in c['expected_fail'] if t not in failed_all]
            missing_sub = [s for s in c['expected_subtests'] if s not in failed_all]
            missing_targets = [s for s in c.get('expected_targets', []) if s not in failed_all]
            ok = (rc != 0 and not build_fail and not panic and not skipped and not missing_exp and not missing_sub and not missing_targets and not missing_fragments and restored)
            print(f"CTL {cid} rc={rc} caught={ok} build_fail={build_fail} panic={panic} skipped={skipped} missing_exp={missing_exp} missing_sub={missing_sub} missing_targets={missing_targets} missing_fragments={missing_fragments} restored={restored}", flush=True)
            for ln in out_text.splitlines():
                if re.search(r'^\s*--- FAIL: ', ln):
                    print(f"  fail: {ln.strip()[:300]}", flush=True)
            # Print assertion lines (skipping noisy json logs and healthz)
            asserts = [ln.strip() for ln in out_text.splitlines() if re.search(r'_test\.go:\d+:', ln) and '"time"' not in ln and 'answered /healthz' not in ln and 'daemon_test.go:1431' not in ln and 'tasks_rig_test.go:253' not in ln]
            for ln in asserts[:12]:
                print(f"  assert: {ln[:380]}", flush=True)
        if not ok:
            uncaught += 1

print(f"CTLS-UNCAUGHT {uncaught}", flush=True)
sys.exit(0 if uncaught == 0 else 1)
