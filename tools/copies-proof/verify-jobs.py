#!/usr/bin/env python3
import argparse
import csv
import hashlib
import json
import os
from contextlib import contextmanager
from pathlib import Path
import re
import subprocess
import sys


CONTRACT = Path(__file__).with_name('case-contract.json')
SHA = re.compile(r'[0-9a-f]{40}\Z')
OPERATION_ID = re.compile(r'[0-9a-f]{128}\Z')
SHA256 = re.compile(r'[0-9a-f]{64}\Z')
NAME = re.compile(r'[a-z][a-z0-9-]*\Z')
TERMINALS = {'pass', 'fail', 'skip'}
MERGE_PRESENT = 'gone-later-merge-present'
MERGE_PRUNED = 'gone-later-merge-pruned'
OMIT_MERGE_SEARCH = 'omit-merge-search'


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def git(*args):
    return subprocess.check_output(['git', *args], text=True).strip()


def clean_tree(tree):
    require(git('write-tree') == tree, f'index does not match tree {tree}')
    git('diff', '--quiet')
    require(not git('ls-files', '--others', '--exclude-standard'), 'unexpected untracked files in the test checkout')


def pinned_file(bundle, pin):
    name = pin['file']
    require(Path(name).name == name, 'input must be a file directly in the pinned bundle')
    path = bundle / name
    require(digest(path) == pin['sha256'], f'input digest differs for {name}')
    return path


def change(bundle, pin, reverse=False):
    path = pinned_file(bundle, pin)
    opts = ['--reverse'] if reverse else []
    if pin.get('test_only'):
        paths = git('apply', '--numstat', '-z', *opts, str(path)).split('\0')
        for line in filter(None, paths):
            _, _, filename = line.split('\t', 2)
            require(filename.endswith('_test.go') or 'testdata' in Path(filename).parts,
                    f'red overlay is not test-only: {filename}')
    git('update-index', '--refresh')
    git('apply', '--index', '--check', *opts, str(path))
    git('apply', '--index', *opts, str(path))


@contextmanager
def patched(bundle, pin, before, after):
    clean_tree(before)
    if pin:
        change(bundle, pin)
    try:
        clean_tree(after)
        yield
    finally:
        if pin:
            change(bundle, pin, reverse=True)
        clean_tree(before)


def read_events(path):
    return [json.loads(line) for line in path.read_text().splitlines()]


def observations(path):
    if not path.exists():
        return {}
    result = {}
    for row in read_events(path):
        key = row['case']
        require(key not in result, f'duplicate observation for {key}')
        result[key] = row
    return result


def read_t1_baseline(source, matrix, count):
    require(SHA.fullmatch(source['main']) and source['jj'], 'T1 source is missing its main commit or jj version')
    rows = source['rows']
    ids = {row['case'] for row in rows}
    lines = {row['source_line'] for row in rows}
    require(len(rows) == len(ids) == len(lines) == count and ids <= matrix and
            all(line.startswith('ROW | ') and re.search(r'\| on disk 0 of 2(?: \||$)', line)
                for line in lines), f'T1 source must identify {count} distinct measured matrix rows with 0 of 2 edits on disk')
    return ids


def check_t1_edits(key, facts, expected_count):
    before = facts['t1_edits']['before_open']
    after = facts['t1_edits']['after_open']
    require(len(before) == 2 and before.keys() == after.keys() and
            all(SHA256.fullmatch(value) for value in before.values()) and
            all(value is None or SHA256.fullmatch(value) for value in after.values()),
            f'{key}: T1 needs file hashes before and after opening for the two measured edits')
    require(sum(before[path] == after[path] for path in before) == expected_count,
            f'{key}: T1 on-disk edit count differs from {expected_count} of 2')


def check_collected_merge(key, facts, omit_search):
    merge = facts['merge_recovery']
    commit = merge['commit']
    last_launch = merge['last_launch_revision']
    parents = merge['original_parents']
    require(SHA.fullmatch(commit) and SHA.fullmatch(last_launch) and commit != last_launch,
            f'{key}: missing a distinct merge made after the last launch')
    require(isinstance(parents, list) and len(parents) == 2 and parents[0] != parents[1] and
            all(SHA.fullmatch(parent) for parent in parents), f'{key}: need both original parent IDs')
    before = merge['before_open']
    operation = before['operation']
    require(OPERATION_ID.fullmatch(operation) and before['operation_load_exit'] == 1 and
            f'No operation ID matching "{operation}"' in before['operation_load_output'],
            f'{key}: recorded operation was loadable before opening or the missing-operation diagnostic is absent')
    keep = before['keep_ref_target']
    require(keep is None or (SHA.fullmatch(keep) and keep != commit),
            f'{key}: keep ref named the later merge before opening')
    pruned = key == MERGE_PRUNED
    cat_file = before['cat_file']
    require(cat_file['argv'] == ['git', 'cat-file', '-e', commit] and cat_file['exit'] == int(pruned),
            f'{key}: git cat-file -e did not establish the merge object state before opening')
    files = facts['actual']['files']
    check_file_stats(key, files)
    require(facts.get('before_snapshot') is True and before['files'] == files,
            f'{key}: the visible file set, bytes, inodes or modes changed on opening')
    want = parents[:1] if omit_search or pruned else parents
    require(facts['actual']['parents'] == want, f'{key}: recovered parents differ from {want}')


def check_file_stats(key, files):
    require(isinstance(files, dict) and bool(files) and
            all(row['inode'] > 0 and isinstance(row['mode'], int) and SHA256.fullmatch(row['sha256'])
                for row in files.values()), f'{key}: missing file inode, mode, or bytes evidence')


def check_facts(key, facts):
    if key in ('repair-error-launches', 'unopenable-reports-mismatch'):
        should_launch = key == 'repair-error-launches'
        require(facts['backend_ready'] is should_launch and facts['checkout_mismatch'] is not should_launch,
                f'{key}: backend readiness or mismatch report differs from expectation')
        return
    require(facts.get('before_snapshot') is True, f'{key}: state was not observed before snapshot')
    for field in ('at', 'parents', 'bookmarks', 'files', 'unpushed'):
        expected = facts['expected'][field]
        actual = facts['actual'][field]
        require(expected == actual, f'{key}: observed {field} differs from its fixture expectation')
    require(SHA.fullmatch(facts['actual']['at']), f'{key}: no complete working-copy revision')
    require(all(SHA.fullmatch(parent) for parent in facts['actual']['parents']), f'{key}: incomplete parent revision')
    bookmarks = facts['actual']['bookmarks']
    require(bool(bookmarks) and all(isinstance(ids, list) and len(ids) <= 1 and all(SHA.fullmatch(i) for i in ids)
                                   for ids in bookmarks.values()), f'{key}: missing or conflicted bookmark evidence')
    files = facts['actual']['files']
    check_file_stats(key, files)
    require(all(not any(part.startswith('.jjconflict-') or part == 'JJ-CONFLICT-README'
                        for part in Path(path).parts) for path in files), f'{key}: visible conflict storage path')
    require(facts.get('plain_jj_works') is True, f'{key}: next plain jj command did not work')
    require(facts.get('late_descriptor_write_live') is True, f'{key}: late descriptor write was not observed live')
    if key == 'same-tree-own-push':
        require(facts['operation_before'] == facts['operation_after'] and facts['snapshot_count'] == 0,
                f'{key}: launch changed the operation head or took a snapshot')
    if key.startswith('kill-'):
        process = facts['process']
        require(process['signal'] == 'SIGKILL' and process['cut'] == key.removeprefix('kill-') and
                process['killed_pid'] != process['resumed_pid'] and min(process['killed_pid'], process['resumed_pid']) > 0,
                f'{key}: missing the named cut and distinct killed and recovery processes')


def check_issue_volume(key, facts, worker_image, binary_tree):
    pvc = facts['issue_volume']
    path = Path(pvc['checkout'])
    require(path.is_relative_to('/legion') and Path(pvc['jj']) == path / '.jj' and
            ('checkout' not in facts or path == Path(facts['checkout'])) and
            pvc['runtime_class'] == 'gvisor' and pvc['scope'] == 'Agent Sandbox' and
            pvc['filesystem'] in ('9p', 'v9fs') and pvc['directfs'] and pvc['runsc_version'] and
            pvc['bound_claim_uid'] == pvc['resumed_claim_uid'] and pvc['bound_claim_uid'] and
            pvc['worker_image_id'].endswith(worker_image.split('@')[-1]) and
            pvc['binary_tree'] == binary_tree and SHA256.fullmatch(pvc['binary_sha256']),
            f'{key}: missing same-claim Agent Sandbox evidence for the pinned worker image')


def sandbox_command(bundle, group):
    argv = group['argv']
    require(len(argv) >= 9 and argv[:2] == ['go', '-C'] and argv[3:6] == ['test', '-json', '-count=1'],
            'issue-PVC invocation must be a single Go test command')
    args = iter(argv[6:-1])
    options = {}
    for token in args:
        if token.startswith('-timeout='):
            options['timeout'] = token.removeprefix('-timeout=')
        elif token in ('-run', '-tags'):
            options[token.removeprefix('-')] = next(args, '')
        else:
            raise ValueError(f'unknown issue-PVC Go test option {token}')
    require(options.get('run') and options.get('timeout'), 'missing issue-PVC selector or timeout')
    return ['bash', str(bundle / 'run-sandbox-tests.sh'), argv[2], argv[-1],
            options['run'], options['timeout'], options.get('tags', '')]


def check_concurrent_commit(key, facts, should_remain):
    actor = facts['other_role']
    require(actor['commit_exit'] == 0 and SHA.fullmatch(actor['commit']) and actor['reachable'] is should_remain,
            f'{key}: concurrent commit did not complete, or its reachability differs from the expected arm')


def check_focused_case(key, facts, expected_failure):
    if key == 'pending-join-operation-collected':
        process = facts['process']
        require(process['signal'] == 'SIGKILL' and process['cut'] == 'before-integrate' and
                process['killed_pid'] != process['resumed_pid'] and min(process['killed_pid'], process['resumed_pid']) > 0,
                'the process did not die by SIGKILL before integrating the saved join')
        pending = facts['pending_join']
        operation = pending['operation']
        require(OPERATION_ID.fullmatch(operation) and pending['saved_before_open'] is True and
                pending['load_exit_before_open'] == 1 and
                f'No operation ID matching "{operation}"' in pending['load_output_before_open'],
                'the fixture did not observe a saved join whose operation was physically collected')
        if expected_failure:
            require(pending['reopen_exit'] in (0, 1) and pending['settled_after_open'] is False and
                    pending['saved_checkpoint_preserved'] is True,
                    'the omitted recovery did not leave the saved join checkpoint pending')
        else:
            require(pending['reopen_exit'] == 0 and pending['settled_after_open'] is True,
                    'the successful start did not clear the saved join checkpoint')
    elif key == 'streamed-merge-inventory':
        check_collected_merge(key, facts, expected_failure)
        if expected_failure:
            require(facts['inventory_stdout_limit'] == 40_000_000 and facts['inventory_bytes_read'] == 0 and
                    facts['stdout_overflow_reported'] is True,
                    'the restored inventory buffer did not exceed its limit before reading the merge')
        else:
            require(facts['inventory_stdout_limit'] == 0 and facts['inventory_bytes_read'] > 42_320_000,
                    'the streaming scan did not consume the synthetic prefix and real commit records')
    elif key == 'merge-commit-detail-overflow':
        check_collected_merge(key, facts, True)
        require(facts['detail_stdout_limit'] == 1 and facts['stdout_overflow_reported'] is not expected_failure,
                'the detail read did not exercise its cap and the expected overflow reporting')


def check_issue_case(key, facts, expected_failure):
    before, after = facts['files_before'], facts['files_after']
    check_file_stats(key, before)
    require(before == after, f'{key}: the visible bytes, modes, or inodes changed during issue provision')
    revision = facts['recorded_revision']
    require(SHA.fullmatch(revision), f'{key}: missing the recorded issue revision')
    if key.startswith('issue-files-'):
        parents = [revision] if key == 'issue-files-immutable' else facts['recorded_parents']
        require(facts['opened_parents'] == parents and all(SHA.fullmatch(p) for p in parents),
                f'{key}: the start did not retain its expected parent revisions')
        at = facts['opened_revision']
        require(SHA.fullmatch(at) and (at != revision if key == 'issue-files-immutable' else at == revision),
                f'{key}: the start opened the wrong revision')
        require('deleted.txt' not in after and after['mode.txt']['mode'] & 0o777 == 0o755 and
                after['ignored.txt']['sha256'] == hashlib.sha256(b'ignored content\n').hexdigest(),
                f'{key}: the deletion, executable mode, or ignored bytes changed')
        late = facts['files_after_late_write']['tracked.txt']
        require(late['inode'] == after['tracked.txt']['inode'] and
                late['sha256'] == hashlib.sha256(b'edited after the rewrite\nfrom the open file descriptor\n').hexdigest(),
                f'{key}: the open descriptor did not append to the original file')
        diff = facts['snapshot_diff']
        require(all(path in diff for path in ('tracked.txt', 'added.txt', 'deleted.txt', 'mode.txt')) and
                'ignored.txt' not in diff, f'{key}: the next snapshot recorded the wrong paths')
        return
    fault = facts['fault']
    require(after['local.txt']['sha256'] == hashlib.sha256(b'local edit\n').hexdigest(),
            f'{key}: the local edit disappeared')
    if key == 'issue-launch-unreadable-checkout':
        require(fault == 'unreadable checkout' and facts['checkout_probe_exit'] > 0 and facts['injections'] == 0 and
                facts['provision_ok'] is False and facts['worker_ready'] is False and facts['worker_pid'] == 0 and
                'checkout mismatch' in facts['provision_error'], f'{key}: the unreadable copy was not refused')
        return
    argv = facts['injected_argv']
    require(key == f'issue-launch-{fault}' and facts['injections'] == 1 and fault in argv and
            facts['checkout_probe_exit'] == 0, f'{key}: the repair fault was not injected into a readable checkout')
    if fault == 'update-ref':
        require(argv[0] == 'git' and any(arg.startswith('refs/legion/keep/') for arg in argv),
                f'{key}: the injected write was not the retained merge reference')
    else:
        require(argv[0] == 'jj' and '--ignore-working-copy' in argv, f'{key}: the fault missed metadata repair')
    require(facts['provision_ok'] is not expected_failure and facts['worker_ready'] is not expected_failure,
            f'{key}: provision or worker readiness differs from the selected arm')
    if expected_failure:
        require(facts['worker_pid'] == 0 and 'injected issue working-copy repair refusal' in facts['provision_error'],
                f'{key}: the control did not refuse at the injected repair error')
    else:
        require(facts['worker_pid'] > 0 and facts['worker_pid'] != facts['provision_pid'],
                f'{key}: no separate worker read the retained edit')


def check_issue_maintenance(key, facts, expected_failure):
    decision, warn = 'legion.agentMaintenanceMigration', 'core.warnAmbiguousRefs'
    role_settings = {'gc.auto': '0', 'maintenance.auto': 'false'}
    before, first = facts['before'], facts['first']
    old, latest = before['origin_main'], facts['latest_origin_main']
    require(SHA.fullmatch(old) and SHA.fullmatch(latest) and old != latest and
            decision not in before and warn not in before and
            all(before.get(setting) == value for setting, value in role_settings.items()),
            f'{key}: missing undecided clone, role settings, or changed remote main')
    files = facts['files_before']
    check_file_stats(key, files)
    require(files == facts['files_first'] and files['local.txt']['sha256'] == hashlib.sha256(b'local edit\n').hexdigest(),
            f'{key}: the retained edit, inode, or mode changed on the first start')
    argv = facts['injected_argv']
    require(facts['first_refetches'] == 0, f'{key}: the injected error triggered a whole-history fetch')
    if key == 'issue-maintenance-refusal':
        require(argv[0] == 'git' and '--file' in argv and decision in argv and argv[-1] == 'preserved',
                f'{key}: did not inject the maintenance decision write error')
        if expected_failure:
            require(facts['matching_attempts'] >= 1 and facts['first_opened'] is True and
                    facts['typed_migration_error'] is False and first.get(warn) == 'false',
                    f'{key}: the omission did not turn the failed migration into a launch that wrote the warning flag')
        else:
            require(facts['matching_attempts'] == 1 and facts['first_refused'] is True and
                    facts['typed_migration_error'] is True and
                    'injected failure before recording the maintenance decision' in facts['first_error'] and
                    facts['first_fetches'] == 0 and first == before,
                    f'{key}: the typed migration refusal wrote configuration, changed main, or allowed launch')
        return
    require(argv[0] == 'jj' and 'edit' in argv and '--ignore-working-copy' in argv and
            facts['matching_attempts'] == 1 and facts['first_opened'] is True and
            facts['next_opened'] is True and facts['files_next'] == files,
            f'{key}: the edit injection did not produce two starts in the same retained copy')
    again = facts['next']
    if expected_failure:
        require(facts['first_fetches'] == 0 and first['origin_main'] == old and
                decision not in first and
                any(again.get(setting) != value for setting, value in role_settings.items()),
                f'{key}: the skipped update did not leave main stale and expose role settings to deletion')
    else:
        require(facts['first_fetches'] == 1, f'{key}: reopening must fetch normally once')
        for state in (first, again):
            require(state['origin_main'] == latest and state.get(decision) == 'preserved' and state.get(warn) == 'false' and
                    all(state.get(setting) == value for setting, value in role_settings.items()),
                    f'{key}: a start failed to keep role settings, record preservation, or refresh main')


def check_ordinary_fetch(test, events, observations):
    for leaf in ('control:_the_id_is_not_whole', 'control:_a_different_Jujutsu_refusal'):
        name = f'{test}/{leaf}'
        result = [e['Action'] for e in events if e.get('Test') == name and e['Action'] in TERMINALS]
        observed = observations[name]
        commands = observed['fetch_argv']
        require(result == ['pass'] and observed['reopened'] is True and observed['fetches'] == 1 and
                observed['refetches'] == 0 and len(commands) == 1 and
                commands[0][0] == 'git' and 'fetch' in commands[0] and '--refetch' not in commands[0],
                f'{name}: require one successful reopen, one ordinary fetch, and zero whole-history fetches')


def check_post_repair_refetch(facts, expected_failure):
    lost, latest = facts['missing_object'], facts['expected_origin_main']
    require(SHA.fullmatch(lost) and SHA.fullmatch(latest) and facts['lost_exit_before'] == 128 and
            facts['edit_refusals'] == 1, 'a required object was not missing or the metadata edit was not refused once')
    files = facts['files_before']
    check_file_stats('issue post-repair refetch', files)
    require(files == facts['files_after'] and files['tracked.txt']['sha256'] == hashlib.sha256(b'private edit\n').hexdigest(),
            'the post-repair clone update changed the visible edit, files, modes, or inodes')
    order = ['edit refusal', 'ordinary fetch']
    fetch_args = facts['fetch_argv']
    require(len(fetch_args) == (1 if expected_failure else 2) and
            all(args[0] == 'git' and 'fetch' in args and ('--refetch' in args) == (i == 1)
                for i, args in enumerate(fetch_args)), 'the observed Git fetch arguments do not match the selected arm')
    if expected_failure:
        require(facts['order'] == order and facts['refused'] is True and facts['lost_exit_after'] == 128 and
                lost in facts['launch_error'], 'omitting the retry did not leave the required object missing and refuse launch')
    else:
        require(facts['order'] == order + ['whole-history fetch'] and facts['opened'] is True and
                facts['lost_exit_after'] == 0 and facts['origin_main'] == latest and facts['recovered_ancestor'] == lost,
                'the post-repair retry did not restore the missing ancestor and open at the current origin main')


def check_checkpoint(key, facts, expected_failure):
    before, after = facts['before'], facts['after']
    require(facts['reopened'] is True and not after['checkpoint']['Operation'],
            'the next launch did not reopen the same checkout and settle its checkpoint')
    for state in (before, after):
        require(OPERATION_ID.fullmatch(state['operation']) and SHA.fullmatch(state['head']) and
                SHA.fullmatch(state['revision']) and state['parents'] and all(SHA.fullmatch(p) for p in state['parents']),
                'the fixture did not observe a complete checkout revision, parent set, operation and Git HEAD')
        check_file_stats(key, state['files'])
    if not expected_failure:
        require(before['files'] == after['files'], 'the next launch changed the checked-out files')
    if key in ('checkpoint-resume-collected', 'checkpoint-resume-join', 'checkpoint-killed-then-git'):
        process = facts['process']
        cut = 'integrate' if key == 'checkpoint-resume-join' else 'update-stale'
        require(process['signal'] == 'SIGKILL' and process['cut'] == cut and
                process['killed_pid'] > 0 and process['resumed_pid'] > 0 and process['killed_pid'] != process['resumed_pid'],
                'the launch did not die at the requested checkpoint')
    if key == 'checkpoint-resume-collected':
        pending = before['checkpoint']
        require(OPERATION_ID.fullmatch(pending['Operation']) and pending['Operation'] != before['operation'] and
                pending['Attempt'] and pending['Head'] == facts['expected_parent'] and
                after['head'] == pending['Head'] and after['parents'] == [pending['Head']],
                'an interrupted collected recovery did not restore the saved Git HEAD and parent')
        return
    if key == 'checkpoint-resume-join':
        pending = before['checkpoint']
        require(pending['Operation'] == before['operation'] and not pending['Head'] and
                after['revision'] == facts['expected_revision'] and
                facts['restored_bookmark'] == facts['expected_bookmark'] and not facts['revived_bookmark'],
                'the interrupted join did not restore the revision and the shared bookmarks')
        return
    pending, role = facts['checkpoint_before'], facts['role_commit']
    require(OPERATION_ID.fullmatch(pending['Operation']) and before['checkpoint'] == pending and
            pending['Operation'] != before['operation'] and before['head'] == role and SHA.fullmatch(role),
            'the role did not make a later commit while the stale checkpoint still existed')
    if key == 'checkpoint-killed-then-git':
        require(SHA.fullmatch(pending['Head']) and pending['Head'] != role and pending['Attempt'] and
                before['operation'] == facts['operation_at_kill'],
                'the Git commit did not change HEAD while leaving the interrupted Jujutsu operation intact')
        preserved = after['head'] == role and facts['next_parent'] == role
    else:
        require(facts['refusals'] == 1 and before['parents'] == [role] and before['role_bookmark'] == role,
                'the recovery refusal or the role’s unpushed commit was not observed')
        if key == 'checkpoint-join-integrate':
            require(not pending['Head'], 'the join control did not start with a join-only checkpoint')
            preserved = after['role_bookmark'] == role
            if not expected_failure:
                require(after['head'] == role and after['parents'] == before['parents'] and
                        after['revision'] == before['revision'], 'the join checkpoint moved the checkout')
        else:
            require(SHA.fullmatch(pending['Head']) and pending['Head'] != role and
                    bool(pending['Merge']) == key.startswith('checkpoint-merge-'),
                    'the refused plain or merge recovery did not save the older Git HEAD')
            preserved = all(after[field] == before[field] for field in ('revision', 'parents', 'head', 'role_bookmark'))
    require(preserved != expected_failure, 'the role’s later work did not match the selected position-guard arm')


def check_resumed_merge(key, facts, expected_failure):
    edits = {
        'merge-resume-none': ('', '', None),
        'merge-resume-added': ('A role.txt', 'role.txt', b'added by the role\n'),
        'merge-resume-changed': ('M tracked.txt', 'tracked.txt', b'changed by the role\n'),
        'merge-resume-deleted': ('D tracked.txt', 'tracked.txt', None),
    }
    expected, path, new_content = edits[key]
    before, after, pending = facts['before'], facts['after'], facts['checkpoint_before']
    merge, successor = facts['original_merge'], facts['successor']
    require(SHA.fullmatch(merge) and SHA.fullmatch(successor) and merge != successor and
            facts['refusals'] == 1 and before['checkpoint'] == pending and pending['Merge'] == merge and
            OPERATION_ID.fullmatch(pending['Operation']) and pending['Operation'] == facts['recorded_operation'] and
            bool(pending['Attempt']) and before['parents'] == [successor],
            'the first refused edit did not leave a checkpoint and a child of the recovered merge successor')
    require(facts['reopened'] is True and not after['checkpoint']['Operation'] and
            len(facts['expected_parents']) == 2 and all(SHA.fullmatch(p) for p in facts['expected_parents']) and
            after['parents'] == facts['expected_parents'] and
            bool(facts['expected_change']) and facts['change'] == facts['expected_change'] and
            facts['read_diff'] is True and facts['expected_diff'] == expected,
            'the next launch did not settle the checkpoint on the expected two-parent merge')
    clean, dirty, reopened = facts['clean_files'], before['files'], after['files']
    for files in (clean, dirty, reopened):
        check_file_stats(key, files)
    if not path:
        require(clean == dirty, 'the no-edit fixture changed the recovery child')
    else:
        require({name: value for name, value in clean.items() if name != path} ==
                {name: value for name, value in dirty.items() if name != path},
                'the role changed paths outside the selected edit')
        require((path in clean) == (key != 'merge-resume-added'),
                'the selected edit did not start with the expected path presence')
        if new_content is None:
            require(path not in dirty, 'the role did not delete the selected path')
        else:
            require(dirty[path]['sha256'] == hashlib.sha256(new_content).hexdigest() and
                    clean.get(path, {}).get('sha256') != dirty[path]['sha256'],
                    'the role did not write the expected edit')
    commands, squashes = facts['commands'], facts['squashes']
    if expected_failure:
        require(commands == ['edit'] and not squashes and expected and facts['diff'] == '',
                'the omitted squash did not leave the expected role edit out of the recovered merge')
    else:
        require(commands == ['squash', 'edit'] and len(squashes) == 1 and
                squashes[0][:6] == ['jj', 'squash', '--from', '@', '--into', f'commit_id({successor})'] and
                '--use-destination-message' in squashes[0] and facts['diff'] == expected and dirty == reopened,
                'the second launch did not squash the child into the recovered successor and keep files and inodes')


def inspect_package_suite(group, events):
    case, = group['cases']
    name = group['package_suite']
    selected = [event for event in events if event.get('Package') == name]
    ends = [event['Action'] for event in selected if not event.get('Test') and event['Action'] in TERMINALS]
    actual = ends[0] if len(ends) == 1 else 'duplicate' if ends else 'absent'
    passing = [event for event in selected if event.get('Test') and event['Action'] == 'pass']
    problem = '' if actual == 'pass' and passing else f'package terminal {actual}, {len(passing)} passing tests'
    diagnostic = next((line.strip() for event in selected if event['Action'] == 'output'
                       for line in event.get('Output', '').splitlines()
                       if re.search(r'\.go:\d+:|^\s*(?:panic:|fatal error:)', line)), '') if problem else ''
    return [[case['id'], name, case['expect'], actual, diagnostic, problem]]


def inspect_group(group, events, facts, worker_image, *, binary_tree=None, require_merge_receipts=False,
                  t1_rows=(), phase=None):
    if group.get('package_suite'):
        return inspect_package_suite(group, events)
    result = []
    for case in group['cases']:
        name = case['test']
        selected = [e for e in events if e.get('Test') == name]
        ends = [e['Action'] for e in selected if e['Action'] in TERMINALS]
        actual = ends[0] if len(ends) == 1 else 'duplicate' if ends else 'absent'
        first_failure = ''
        problem = ''
        if actual != case['expect'] and not (case['expect'] == 'observe' and actual in ('pass', 'fail')):
            problem = f"expected {case['expect']}, saw {actual}"
        if actual == 'fail':
            output = ''.join(e.get('Output', '') for e in selected if e['Action'] == 'output')
            matched = re.search(case['assertion'], output, re.I | re.M)
            if matched and not re.search(case.get('control_assertion', ''), output, re.I | re.M):
                matched = None
            if matched:
                index = matched.start()
                first_failure = output[output.rfind('\n', 0, index) + 1:].splitlines()[0].strip()
            elif case['expect'] == 'fail':
                problem = 'failure did not reach the named assertion'
        try:
            if worker_image and actual in ('pass', 'fail'):
                check_issue_volume(case['id'], facts[case['id']], worker_image, binary_tree)
            if case['id'].startswith('race-') and actual in ('pass', 'fail') and case['expect'] != 'observe':
                check_concurrent_commit(case['id'], facts[case['id']], actual == 'pass')
            if case['id'] in t1_rows and actual in ('pass', 'fail'):
                check_t1_edits(case['id'], facts[case['id']], 0 if phase == 'red' else 2)
            if require_merge_receipts and case['id'] in (MERGE_PRESENT, MERGE_PRUNED) and actual in ('pass', 'fail'):
                check_collected_merge(case['id'], facts[case['id']], case['expect'] == 'fail')
            if case['id'] == 'gone-later-merge-large-clone' and actual in ('pass', 'fail'):
                observation = facts[case['id']]
                store = observation['object_store_before_open']
                require(store['objects'] > 500_000 and 2 <= store['commits'] < 100_000,
                        'large-clone fixture must exceed the old object cap and stay under the commit cap')
                check_collected_merge(case['id'], observation, case['expect'] == 'fail')
            if case['id'] in ('pending-join-operation-collected', 'streamed-merge-inventory',
                              'merge-commit-detail-overflow') and actual in ('pass', 'fail'):
                check_focused_case(case['id'], facts[case['id']], case['expect'] == 'fail')
            if case['id'] == 'missing-object-retry' and actual == 'pass':
                check_ordinary_fetch(name, events, facts)
            if case['id'].endswith('/git-commit') and actual == 'pass':
                observed = facts[case['id']]
                git_refs = observed['unpushed_git_reachability']
                require(len(git_refs) == 1 and set(git_refs) == set(observed['expected']['unpushed']) and
                        all(ref == 'HEAD' or ref.startswith('refs/') for ref in git_refs.values()),
                        'the unpushed Git commit has no reachable Git worktree HEAD or repository ref')
            if case['id'] == 'readable-sibling-different-tree' and actual in ('pass', 'fail'):
                observed = facts[case['id']]
                before_import = observed['bookmarks_before_recovery_import']
                expected_match = case['expect'] == 'pass'
                require(isinstance(before_import, dict) and
                        (before_import == observed['expected']['bookmarks']) is expected_match,
                        'the shared bookmark state at recovery Git import differs from the selected arm')
                if not expected_match:
                    require('conflict' in before_import['legion/parent'] or bool(before_import['legion/stale']),
                            'the omitted restore did not leave a conflict or revive the deleted bookmark')
            if case['id'].startswith('merge-resume-') and actual in ('pass', 'fail'):
                check_resumed_merge(case['id'], facts[case['id']], case['expect'] == 'fail')
            elif case['id'].startswith('checkpoint-') and actual in ('pass', 'fail'):
                check_checkpoint(case['id'], facts[case['id']], case['expect'] == 'fail')
            elif case['id'] == 'issue-refetch-after-repair-refusal' and actual in ('pass', 'fail'):
                check_post_repair_refetch(facts[case['id']], case['expect'] == 'fail')
            elif case['id'].startswith('issue-maintenance-') and actual in ('pass', 'fail'):
                check_issue_maintenance(case['id'], facts[case['id']], case['expect'] == 'fail')
            elif case['id'].startswith(('issue-launch-', 'issue-files-')) and actual in ('pass', 'fail'):
                check_issue_case(case['id'], facts[case['id']], case['expect'] == 'fail')
            elif actual == 'pass' and case.get('state_evidence'):
                check_facts(case['id'], facts[case['id']])
        except (KeyError, TypeError, ValueError) as error:
            problem = f'{problem}; incomplete state evidence: {error}' if problem else f'incomplete state evidence: {error}'
        result.append([case['id'], name, case['expect'], actual, first_failure, problem])
    return result


def preflight(m, contract, args, t1_rows):
    require(m['phase'] == args.phase and m['runner'] == args.runner, 'manifest belongs to another run')
    require(m['plan_sha256'] == contract['plan_sha256'], 'manifest belongs to another plan')
    require(git('rev-parse', 'HEAD') == m['base'], 'checkout base differs from the pinned manifest')
    if args.phase == 'red':
        require(m['base'] == contract['red_base'] and m['overlay']['test_only'], 'red requires the pinned main tree and a test-only overlay')
    require(SHA.fullmatch(m['subject_tree']), 'manifest has no full Git tree ID')
    fixture = m.get('fixture_overlay')
    require(not fixture or (args.phase == 'green' and fixture.get('test_only')),
            'a separate fixture overlay must be test-only and belongs to green')
    arms = m['arms']
    controls = dict(contract['controls'])
    if args.runner == 'issue-pvc':
        controls.pop('dispatch-binding')
    expected_arms = ['untouched', *controls] if args.phase == 'green' else ['untouched']
    require([arm['id'] for arm in arms] == expected_arms, 'missing, extra, or reordered arms')
    counts = []
    require(arms[0]['tree'] == m['subject_tree'] and not arms[0].get('patch'), 'untouched must run the exact subject')
    required = {f'{route}/{case}' for route in contract['routes'] for case in contract['matrix']}
    required.update(contract['extra'])
    if args.runner == 'portable':
        required.update(contract['portable_extra'])
    else:
        required.remove('unopenable-reports-mismatch')
    if args.phase == 'green':
        required.update(contract['green_extra'])
    if args.runner == 'issue-pvc':
        require(re.fullmatch(r'[^@ ]+@sha256:[0-9a-f]{64}', m['worker_image']),
                'issue-PVC test binary needs a digest-pinned runtime image')
    unavailable = m.get('unavailable', {})
    require(not unavailable or args.phase == 'red', 'green cannot declare unavailable cases')
    require(all(isinstance(reason, str) and reason.strip() for reason in unavailable.values()),
            'each unavailable red case needs a reason')
    for arm in arms:
        require(not fixture or SHA.fullmatch(arm['test_tree']),
                f"{arm['id']}: missing the pinned tree including the test fixtures")
        cases = [case for group in arm['groups'] for case in group['cases']]
        ids = [case['id'] for case in cases]
        require(len(set(ids)) == len(ids), f"{arm['id']}: duplicate case IDs")
        groups = [group['id'] for group in arm['groups']]
        require(len(set(groups)) == len(groups) and all(NAME.fullmatch(g) for g in groups), 'invalid invocation IDs')
        for group in arm['groups']:
            if group.get('package_suite'):
                require(args.runner == 'portable' and arm['id'] == 'untouched' and
                        len(group['cases']) == 1 and group['cases'][0]['test'] == group['package_suite'],
                        'a reviewer package suite must run on the untouched portable tree')
        require(all(c['expect'] in ('pass', 'fail', 'observe', 'absent') and c['test'] and c['assertion'] for c in cases),
                f"{arm['id']}: missing exact test, expectation, or assertion")
        if arm['id'] == 'untouched':
            selected = set(ids)
            declared = selected | unavailable.keys()
            require(selected.isdisjoint(unavailable), 'a case cannot be both selected and unavailable')
            require(declared == required,
                    f'incorrect case inventory: missing {sorted(required - declared)}, extra {sorted(declared - required)}')
            if args.phase == 'green':
                require(all(c['expect'] == 'pass' for c in cases), 'green untouched has a nonpassing expectation')
                require(all(c.get('state_evidence') for c in cases
                            if '/' in c['id'] or c['id'] in contract['extra'] + contract['green_extra']),
                        'green matrix or crash cases omit revision, path, or bookmark evidence')
            else:
                witnesses = [c for c in cases if c['id'] in t1_rows and c['expect'] == 'fail']
                require({c['id'] for c in witnesses} == t1_rows, 'red requires named on-disk edit losses for all T1 rows')
                for witness in witnesses:
                    witness['control_assertion'] = contract['controls']['update-stale-only']['assertion']
        else:
            require(arm.get('patch') and arm['tree'] != m['subject_tree'], f"{arm['id']}: no isolated control patch")
            control = controls[arm['id']]
            expected_controls = set(control.get('cases') or [control['case']])
            if arm['id'] == 'restore-deleted':
                expected_controls = {f'{route}/parent-rewritten' for route in contract['routes']}
            witnesses = [c for c in cases if c['id'] in expected_controls and c['expect'] == 'fail']
            require({c['id'] for c in witnesses} == expected_controls,
                    f"{arm['id']}: missing expected negative controls {sorted(expected_controls)}")
            if control.get('cases'):
                untouched = {c['id']: c['test'] for group in arms[0]['groups'] for c in group['cases']}
                require(all(row['test'] == untouched[row['id']] for row in witnesses),
                        f"{arm['id']}: the control selected a different fixture")
            if arm['id'] == OMIT_MERGE_SEARCH:
                untreated = next(c for group in arms[0]['groups'] for c in group['cases'] if c['id'] == MERGE_PRESENT)
                require(witnesses[0]['test'] == untreated['test'],
                        f'{OMIT_MERGE_SEARCH}: must exercise the same collected-merge test as the untouched arm')
            for witness in witnesses:
                witness['control_assertion'] = control['assertion']
        counts.append(len(cases))
    return counts


@contextmanager
def tested_arm(bundle, manifest, arm):
    with patched(bundle, arm.get('patch'), manifest['subject_tree'], arm['tree']):
        fixtures = manifest.get('fixture_overlay')
        test_tree = arm['test_tree'] if fixtures else arm['tree']
        with patched(bundle, fixtures, arm['tree'], test_tree):
            yield test_tree


def execute(args):
    bundle = args.bundle.resolve()
    out = args.out.resolve()
    out.mkdir(parents=True, exist_ok=True)
    m = json.loads((bundle / 'job.json').read_text())
    contract = json.loads(CONTRACT.read_text())
    baseline = pinned_file(bundle, m['t1_baseline'])
    matrix = {f'{route}/{case}' for route in contract['routes'] for case in contract['matrix']}
    baseline_bytes = baseline.read_bytes()
    baseline_source = json.loads(baseline_bytes)
    t1_rows = read_t1_baseline(baseline_source, matrix, contract['t1_row_count'])
    counts = preflight(m, contract, args, t1_rows)
    require(subprocess.check_output(['jj', '--version'], text=True).strip() == contract['jj_version'], 'incorrect pinned jj version')
    receipt = {'base': m['base'], 'subject_tree': m['subject_tree'], 'phase': args.phase,
               'runner': args.runner, 'manifest_sha256': digest(bundle / 'job.json'), 'cases_per_arm': counts,
               'jj': contract['jj_version'], 'go': subprocess.check_output(['go', 'version'], text=True).strip()}
    receipt['t1_reviewer_main'] = baseline_source['main']
    receipt['t1_baseline_sha256'] = m['t1_baseline']['sha256']
    receipt['unavailable'] = m.get('unavailable', {})
    (out / 't1-baseline.json').write_bytes(baseline_bytes)
    (out / 'receipt.json').write_text(json.dumps(receipt, indent=2) + '\n')
    (out / 'job.json').write_bytes((bundle / 'job.json').read_bytes())
    base_tree = git('rev-parse', 'HEAD^{tree}')
    failures = 0
    with patched(bundle, m.get('overlay'), base_tree, m['subject_tree']), (out / 'cases.tsv').open('w') as report:
        writer = csv.writer(report, delimiter='\t', lineterminator='\n')
        writer.writerow(['arm', 'case', 'test', 'expected', 'terminal', 'first_assertion', 'problem'])
        for key in receipt['unavailable']:
            writer.writerow(['untouched', key, '', 'absent', 'absent', '', ''])
        for arm in m['arms']:
            arm_id = arm['id']
            arm_out = out / arm_id
            arm_out.mkdir()
            with tested_arm(bundle, m, arm) as test_tree:
                worker_image = m.get('worker_image') if args.runner == 'issue-pvc' else None
                for group in (g for g in arm['groups'] if not g.get('package_suite')):
                    name = group['id']
                    path = arm_out / f'{name}.jsonl'
                    facts_path = arm_out / f'{name}.observations.jsonl'
                    env = os.environ | {'COPIES_ARM': arm_id, 'COPIES_PHASE': args.phase, 'COPIES_BUNDLE': str(bundle),
                                         'COPIES_SUBJECT_TREE': test_tree, 'COPIES_OBSERVATIONS': str(facts_path)}
                    if worker_image:
                        env.update(COPIES_WORKER_IMAGE=worker_image, COPIES_JJ_VERSION=contract['jj_version'])
                    argv = sandbox_command(bundle, group) if worker_image else group['argv']
                    with path.open('w') as output, (arm_out / f'{name}.stderr').open('w') as errors:
                        result = subprocess.run(argv, env=env, stdout=output, stderr=errors, timeout=2500)
                    events = read_events(path)
                    if args.phase == 'green' and any(event['Action'] == 'skip' for event in events):
                        failures += 1
                        writer.writerow([arm_id, '', name, '', 'skip', '', 'a selected Go test skipped'])
                    rows = inspect_group(
                        group, events, observations(facts_path), worker_image, binary_tree=test_tree,
                        require_merge_receipts=args.phase == 'green' and arm_id in ('untouched', OMIT_MERGE_SEARCH),
                        t1_rows=t1_rows if arm_id == 'untouched' else (), phase=args.phase,
                    )
                    if result.returncode != 0 and not any(row[3] == 'fail' for row in rows):
                        failures += 1
                        writer.writerow([arm_id, '', name, '', '', '', f'command exited {result.returncode} without a named failed test'])
                    for row in rows:
                        writer.writerow([arm_id, *row])
                        failures += bool(row[-1])
                    report.flush()
            for group in (g for g in arm['groups'] if g.get('package_suite')):
                clean_tree(arm['tree'])
                name = group['id']
                path = arm_out / f'{name}.jsonl'
                with path.open('w') as output, (arm_out / f'{name}.stderr').open('w') as errors:
                    suite = subprocess.run(group['argv'], stdout=output, stderr=errors, timeout=2000)
                clean_tree(arm['tree'])
                events = read_events(path)
                row, = inspect_package_suite(group, events)
                if suite.returncode and not row[-1]:
                    row[-1] = f'package command exited {suite.returncode} after a passing terminal'
                writer.writerow([arm_id, *row])
                failures += bool(row[-1])
                (arm_out / f'{name}.skips.json').write_text(json.dumps(
                    [event['Test'] for event in events if event.get('Test') and event['Action'] == 'skip'],
                    indent=2) + '\n')
                report.flush()
    print(f'{args.phase} {args.runner}: {sum(counts)} scheduled cases, {len(receipt["unavailable"])} unavailable, '
          f'{failures} verification problems')
    return int(bool(failures))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('phase', choices=('red', 'green'))
    parser.add_argument('runner', choices=('portable', 'issue-pvc'))
    parser.add_argument('bundle', type=Path)
    parser.add_argument('out', type=Path)
    args = parser.parse_args()
    try:
        return execute(args)
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError) as error:
        print(f'evidence runner stopped: {error}', file=sys.stderr)
        return 70


if __name__ == '__main__':
    sys.exit(main())
