import glob, os, re, subprocess, sys, tempfile
R = os.getcwd(); P = sys.argv[1]; BASE = '/work/tmp/base'; BZL = os.environ['BZL']
D = '//packages/envoy/internal/dispatch/'
T = {'WF': D + 'workflowstore:workflowstore_test', 'TC': D + 'store:store_table_classes_test', 'ST': D + 'statements:statements_test', 'KT': D + 'statements/kindstest:kindstest_test',
     'TS': D + 'toolspec:toolspec_test', 'BW': D + 'blockwire:blockwire_test', 'GN': '//packages/envoy/checks/graph-kinds:graph-kinds_test',
     'GS': D + 'graphstore:graphstore_test_shard_1', 'SU': D + 'store/storetest:storetest_test_shard_1', 'SK': D + 'store/storetest:storetest_kinds_test', 'CG': '//packages/contracts:check_go', 'GK': D + 'graphstore:graphstore_kinds_test', 'RC': D + 'refs:refs_count_document_project_test', 'BD': '//packages/envoy-client:bun_test_dispatch'}
HEAD = subprocess.run(['git', 'rev-parse', 'HEAD'], capture_output=True, text=True, check=True).stdout.strip()
NONE = 'has no line in packages/envoy/internal/dispatch/statements/kinds.txt'
CASES = [
 ('seven_no_kind', {'GK': 'node/step is only a kind in packages/envoy/internal/dispatch/statements/kinds.txt', 'TC': 'node/pull_request_attestation is only a kind in packages/envoy/internal/dispatch/statements/kinds.txt', 'ST': ''}),
 ('reports_none', {'GK': 'link/reports has no line', 'ST': ''}), ('table_copies_none', {'TC': 'table_copies has no line'}),
 ('handoff_migration', {'TC': 'node/handoff is only a kind in packages/envoy/internal/dispatch/statements/kinds.txt', 'ST': ''}), ('plan_type_gone', {'TC': 'node/plan is a type in packages/envoy/internal/dispatch/statements/kinds.txt, and the schema has no such type', 'ST': ''}),
 ('left_block_step', {'RC': 'node/step is the type of nodes of the kind step in packages/envoy/internal/dispatch/statements/kinds.txt, and here of the kind block'}), ('left_step_plan', {'RC': 'node/plan is the type of nodes of the kind plan in packages/envoy/internal/dispatch/statements/kinds.txt, and here of the kind step'}),
 ('left_step_step', {'RC': ''}), ('left_handoff_type', {'RC': ''}),
 ('milestone_none', {'WF': 'node/milestone has no line', 'GK': 'node/milestone has no line', 'TC': 'node/milestone', 'ST': ''}), ('command_milestone_none', {'TS': 'dispatch_milestone is a new command'}),
 ('table_agreements_none', {'TC': 'agreements has no line'}), ('table_pending_none', {'TC': 'workflow_task_pending_ci_failures has no line'}), ('table_refusals_none', {'TC': 'workflow_task_return_refusals has no line'}),
 ('step_migration', {'TC': 'node/step is only a kind in packages/envoy/internal/dispatch/statements/kinds.txt', 'ST': ''}), ('type_gone_migration', {'TC': 'node/callout is a type in packages/envoy/internal/dispatch/statements/kinds.txt, and the schema has no such type', 'ST': ''}),
 ('node_none', {'TC': 'node/courier ' + NONE, 'ST': ''}), ('node_copy', {'TC': '', 'ST': 'node/comment and node/courier say the same thing'}),
 ('node_alone', {'TC': '', 'ST': 'node/courier is a new kind'}), ('node_own', {'TC': '', 'ST': ''}),
 ('link_none', {'BW': 'link/escorted_by ' + NONE, 'ST': ''}), ('link_copy', {'BW': '', 'ST': 'link/escorted_by and link/followed_by say the same thing'}),
 ('link_own', {'BW': '', 'ST': ''}),
 ('command_none', {'TS': 'dispatch_mute does not say which job it does'}), ('command_copy', {'TS': 'dispatch_unfollow and dispatch_mute do the same job|dispatch_mute and dispatch_unfollow do the same job'}),
 ('command_alone', {'TS': 'dispatch_mute is a new command'}), ('command_gone', {'TS': 'dispatch_mute names dispatch_hush as the nearest command'}), ('command_own', {'TS': ''}),
 ('left_in_database', {'GS': 'node/courier ' + NONE + '|link/escorted_by ' + NONE}), ('left_in_database_own', {'GS': '', 'ST': ''}),
 ('graph_link_none', {'GK': 'link/escorted_by ' + NONE}), ('graph_node_none', {'GK': 'node/courier ' + NONE}), ('graph_own', {'GK': '', 'ST': ''}), ('graph_invented', {'GK': 'link/invented_by begins with invented_'}),
 ('sensor_unplugged', {'SK': 'TestAKindLeftInADatabaseOfOpenFailsItsTest'}), ('store_unplugged', {'TC': 'TestAKindLeftInACopyOfTheTemplateFailsItsTest'}), ('nearest_bare', {'ST': 'node/comment names no nearest one'}),
 ('view_fixed_none', {'TC': 'link/escorted_by ' + NONE}), ('view_fixed_own', {'TC': '', 'ST': ''}),
 ('view_case_none', {'TC': 'takes its kind from no column'}), ('view_column_none', {'TC': 'takes its kind from user_threads.kind'}), ('table_with_kinds', {'TC': 'kindstest.Tables has .*escort_refs'}),
 ('schema_link_none', {'GN': 'the block schema.s field "escorted_by" makes links, and .*kinds.go declares no link of that name'}), ('schema_link_declared', {'GN': '', 'GK': 'link/escorted_by ' + NONE}), ('schema_ask_none', {'GN': 'the block schema.s field "escorted_by" makes links, and .*kinds.go declares no link of that name'}), ('schema_ask_declared', {'GN': '', 'GK': 'link/escorted_by ' + NONE}), ('schema_actor_none', {'GN': 'the block schema.s field "escorted_by" makes links, and .*kinds.go declares no link of that name'}), ('schema_actor_declared', {'GN': '', 'GK': 'link/escorted_by ' + NONE}),
 ('outside_eighth', {'BD': 'hush is a new command'}), ('launcher_eighth', {'BD': 'hush is a new command'}), ('eighth_gone', {'BD': 'hush names postman, and there is no such command'}), ('eighth_no_reason', {'BD': 'hush does not say why unfollow cannot do it'}), ('eighth_own', {'BD': ''}), ('eighth_near_login', {'BD': ''}), ('eighth_replaces_gone', {'BD': 'hush names postman, and there is no such command'}), ('eighth_replaces_login', {'BD': 'hush replaces login, which has no end'}), ('eighth_replaces_ended', {'BD': ''}), ('eighth_replaces_ended_copy', {'BD': ''}), ('eighth_copy', {'BD': 'hush and issues do the same job'}), ('eighth_copy_no_stop', {'BD': 'hush and issues do the same job'}), ('launcher_copy', {'BD': 'agent and issues do the same job'}), ('launcher_copy_no_stop', {'BD': 'agent and issues do the same job'}), ('outside_copy', {'BD': 'login and issues do the same job'}), ('tool_takes_login', {'BD': 'login and followers do the same job', 'TS': ''}),
 ('route_tool_takes_login', {'BD': 'login and unfollow do the same job', 'TS': ''}),
 ('route_declaration_alone', {'CG': '.'}),
 ('declared_invented', {'BW': 'link/invented_by begins with invented_'}), ('help_cut', {'BD': 'lists every command with its whole statement'}), ('left_by_a_small_test', {'RC': 'link/escorted_by ' + NONE}),
 ('kindstest_forgets_a_table', {'KT': '', 'TC': 'kindstest.Tables has'}), ('kinds_line_goes', {'BW': 'link/depends_on ' + NONE}), ('standing_grows', {'ST': 'standing_kinds.txt has changed, and it never does'}),
 ('pair_declared', {'GK': 'node/decision is only a type in packages/envoy/internal/dispatch/statements/kinds.txt, of nodes of the kind block'}), ('pair_declared_type', {'GK': 'node/artifact is only a kind in packages/envoy/internal/dispatch/statements/kinds.txt'}), ('pair_declared_implied', {'GK': 'node/artifact is only a kind in packages/envoy/internal/dispatch/statements/kinds.txt'}),
 ('pair_line', {'GK': 'node/decision is the type of nodes of the kind page .*and here of the kind block', 'ST': ''}),
 ('pair_left', {'RC': 'node/decision is only a type in packages/envoy/internal/dispatch/statements/kinds.txt'}), ('pair_left_own', {'RC': ''}), ('pair_left_invented', {'RC': 'node/document is only a type in packages/envoy/internal/dispatch/statements/kinds.txt'}),
 ('pair_migration', {'TC': 'node/artifact is only a kind in packages/envoy/internal/dispatch/statements/kinds.txt'}), ('pair_own', {'GK': '', 'ST': ''}), ('pair_no_kind_line', {'ST': 'node/waybill gives its nodes the kind satchel, and no line says what that kind is'}),
 ('nearest_implied', {'ST': ''}), ('replaces_implied', {'ST': 'node/courier replaces node/artifact, which has no end'}),
 ('nearest_colon', {'ST': 'node/comment names no nearest one'}), ('nearest_colon_new', {'ST': 'node/courier names no nearest one'}),
 ('third_copy', {'BD': 'quiet and agent do the same job'}),
 ('view_kind_from_end', {'TC': 'takes its kind from refs.to_kind'}), ('view_end_from_kind', {'TC': 'takes its from_kind from refs.kind'}), ('view_columns_own', {'TC': ''}),
 ('left_pair', {'GS': 'node/issue is the type of nodes of the kind issue in packages/envoy/internal/dispatch/statements/kinds.txt, and here of the kind courier', 'ST': ''}),
 ('architect_new', {'BD': 'hush is a new command'}), ('architect_own', {'BD': ''}), ('near_close', {'BD': ''}), ('replaces_take', {'BD': 'hush replaces task take, which has no end'}),
 ('copy_of_register', {'BD': 'hush and plan register do the same job'}), ('copy_of_take', {'BD': 'hush and task take do the same job'}), ('copy_of_close', {'BD': 'hush and issue close do the same job'}),
 ('cli_branch', {'BD': '', 'TS': ''}),
 ('off_list_register', {'BD': 'plan register is a new command'}), ('off_list_take', {'BD': 'task take is a new command'}), ('off_list_close', {'BD': 'issue close is a new command'}),
 ('eighth_copy_parent', {'BD': 'hush and parent-approve do the same job'}),
 ('command_copy_issues', {'TS': 'dispatch_mute and dispatch_issues do the same job|dispatch_issues and dispatch_mute do the same job'}),
 ('command_copy_parent', {'TS': 'dispatch_mute and dispatch_parent_approve do the same job|dispatch_parent_approve and dispatch_mute do the same job'}),
]
LOGS = subprocess.run([BZL, 'info', '--config=ci', 'bazel-testlogs'], capture_output=True, text=True, check=True).stdout.strip()
ONLY = sys.argv[2:]
if ONLY: CASES = [c for c in CASES if c[0] in ONLY]
def git(*a, cwd=R): return subprocess.run(['git', *a], cwd=cwd, check=True, capture_output=True, text=True).stdout
def bazel(labels, *extra):
    r = subprocess.run([BZL, 'test', '--config=ci', '--nocache_test_results', '--keep_going', '--test_output=all', *extra, *labels], cwd=R, capture_output=True, text=True)
    out = re.sub(r'\x1b\[[0-9;]*m', '', r.stdout + r.stderr)
    status = {l: (re.findall(re.escape(l) + r'\s+(?:\(cached\) )?([A-Z][A-Z ]+?)(?: in |\s*$)', out, re.M) or ['?'])[-1] for l in labels}
    logs = {}
    for l in labels:
        files = sorted(glob.glob(os.path.join(LOGS, l[2:].replace(':', '/'), '**', 'test.log'), recursive=True))
        logs[l] = '\n'.join(re.sub(r'\x1b\[[0-9;]*m', '', open(f, errors='replace').read()) for f in files)
        if not logs[l].strip() and status[l] in ('PASSED', 'FAILED'): sys.exit(f'no log of {l} under {LOGS}')
    return r.returncode, status, logs, out
def faults(log): return [l.strip()[:420] for l in log.splitlines() if 'storetest: dispatch_test' not in l and 'cut at 64 rows' not in l and re.search(r'_test\.go:\d+: |kindstest\.go:\d+: |--- FAIL|\(fail\)|^error:|do the same job|panic:', l)][:14]
subprocess.run(['git', 'worktree', 'add', '-q', '--detach', BASE, HEAD], check=True)
git('config', 'user.email', 't@example.invalid'); git('config', 'user.name', 't')
bad = []
code, status, logs, out = bazel(list(T.values()))
print('## head unchanged', HEAD, 'exit', code)
for k, l in T.items():
    print('   ', l, status[l])
    if status[l] != 'PASSED': bad.append(('head', k)); print('\n'.join('        ' + x for x in faults(logs[l]))); 
if code: print(out[-3000:])
su = logs[T['SU']]; print('## the whole log of', T['SU'], status[T['SU']], len(su), 'characters', su.count('--- PASS'), 'passed', su.count('--- FAIL'), 'failed'); print(su); print('## end of that log', flush=True)
code, status, logs, out = bazel([T['TC']], '--test_arg=-test.v')
print('## tests that store_table_classes_test runs'); print('\n'.join(sorted(set(re.findall(r'--- \w+: Test\w+', logs[T['TC']])))), flush=True)
for name, want in CASES:
    git('checkout', '-q', '-f', '--detach', HEAD); git('apply', '--index', f'{P}/{name}.patch')
    labels = [T[k] for k in want]; code, status, logs, out = bazel(labels)
    lines = []; ok = True
    for k, pattern in want.items():
        l = T[k]; failed = status[l] == 'FAILED'; right = (failed and all(re.search(x, logs[l]) for x in ([pattern] if k != 'GS' else pattern.split('|')))) if pattern else status[l] == 'PASSED'
        slow = name in ('step_migration', 'pair_migration', 'handoff_migration', 'plan_type_gone') and k == 'TC' and re.search(r'gave up waiting|duplicate key', logs[l]); right = right and not slow
        ok &= right; took = (re.findall(re.escape(l) + r'.*? in ([0-9.]+s)', out) or ['?'])[-1]; lines.append(f'    {l} {status[l]} in {took}' + (' | wanted a failure' if pattern else ' | wanted a pass') + ('' if right else '  <<< NOT AS WANTED'))
        lines += ['        ' + x for x in faults(logs[l])] if status[l] != 'PASSED' else []
        if status[l] not in ('PASSED', 'FAILED'): lines.append(out[-2500:])
    git('commit', '-q', '-m', name); head = git('rev-parse', 'HEAD').strip()
    sel = subprocess.run([*os.environ.get('SELECT_WITH', '').split(), 'python3', '-I', '.github/scripts/ci-required.py', HEAD, head], cwd=R, capture_output=True, text=True, env={**os.environ, 'GITHUB_WORKSPACE': BASE, 'BAZEL': BZL})
    chosen = set(sel.stdout.split())
    print(f'## {name} | {"as wanted" if ok else "NOT AS WANTED"} | bazel exit {code}'); print('\n'.join(lines))
    if sel.returncode: bad.append((name, 'selector')); print('    selector exit', sel.returncode, sel.stderr[-700:] if not os.environ.get('SELECT_ALL_ERR') else sel.stderr[:6000])
    elif name.startswith('command_') and T['BD'] not in chosen: bad.append((name, 'ci does not select BD for a changed declaration')); print('    ci does not select bun_test_dispatch')
    else: print(f'    ci selects {len(chosen)} targets;', ', '.join(f'{k} {"yes" if T[k] in chosen else "NO"}' for k in want), flush=True)
    if name.startswith('command_') and not sel.returncode: print('    a changed declaration selects bun_test_dispatch:', T['BD'] in chosen)
    if not ok: bad.append((name, ''))
    # a test that refuses a plant stops a merge only where ci runs it; graphstore_test is no small one, and the change says so
    if not sel.returncode:
        for k, pattern in want.items():
            if pattern and k != 'GS' and T[k] not in chosen: bad.append((name, f'ci does not select {k}'))
git('checkout', '-q', '-f', '--detach', HEAD)
print('## cases not as wanted:', bad)
