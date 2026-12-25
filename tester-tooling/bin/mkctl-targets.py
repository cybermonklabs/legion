#!/usr/bin/env python3
"""mkctl-targets.py HEAD TAG COMMITS OUT: for each control of COMMITS ("NAME sha"), the Bazel labels at HEAD
whose shard holds the tests the control must fail: rules_go's shard of each top-level test is its index
in the sorted test sources (build-constrained files left out) modulo the target's shards; the store audit's
targets run one test each, in the order of its targets.bzl. Tests are read
from the worktree wt3, which must stand at HEAD with no edits, and matched by the regexes of TESTS
against "NAME | BODY" (the test's name, then its one-line body, storesites. dropped); a control whose
regexes match no test is printed UNMAPPED and gets no Job. Writes "TAG-NAME[-SHARD] sha label [mem]"
lines to OUT and prints each control's tests and shards."""
import re
import subprocess
import sys

H, TAG, COMMITS, OUT = sys.argv[1:5]
WT = '/legion/scratch/tmp/tester9444/wt3'
assert subprocess.run(['git', '-C', WT, 'rev-parse', 'HEAD'], capture_output=True, text=True).stdout.strip() == H, 'wt3 is not at HEAD'
assert not subprocess.run(['git', '-C', WT, 'status', '--porcelain', '--untracked-files=no'], capture_output=True, text=True).stdout.strip(), 'wt3 has edits'
TRUE = {'linux', 'unix', 'amd64', 'gc', 'cgo'}

SA, BUS, TOP, BKT = 'internal/storeaudit', 'internal/bus', 'infra/topology', 'infra/buckets'
LST, DLV = 'cmd/listener', 'internal/dispatch/delivery'
FIRST = r'^TestNoSwitchedProcessWritesOnTheFirstHubIn%s'
WL, DSP, RB, DL = 'TheWebhookListener', 'Dispatch', 'TheReachBackJob', 'TheListenerBesideDispatch'
REL = 'UnderTheReleasesGrant'
TESTS = {
    'switch-mergestate-gate-v2': [(SA, FIRST % (WL + REL))],
    'audit-untagged-create': [(SA, FIRST % (WL + REL) + 'Untagged')],
    'audit-nohook-request-listed': [(SA, FIRST % (WL + REL) + 'Storeaudit')],
    'rows-mergestate-age1h': [(SA, FIRST % (WL + REL))],
    'switch-redelivery-age48h': [(SA, FIRST % (DSP + REL))],
    'audit-no-outbox-event': [(SA, FIRST % (DSP + REL))],
    'switch-ensure-create': [(SA, r'MissingAlone.*\(t, WebhookListener, "KV_envoy_merge_state", untagged'),
                             (SA, r'MissingAlone.*\(t, DispatchListener, "KV_legion_agents", untagged'),
                             (SA, r'MissingAlone.*\(t, Dispatch, "KV_envoy_webhook_redelivery", untagged')],
    'audit-wrong-account': [(SA, FIRST % (WL + REL)), (SA, r'^TestEachSwitchedProcessNamesAStoreOnTheEmptyHubIn' + DSP + REL)],
    'switch-redelivery-norow': [(SA, r'^TestTheMakersMakeEveryNeededStoreIn' + DSP + REL)],
    'audit-sessconsumers-create-listed': [(SA, r'^TestServesOnItsOwnHubIn' + WL + 'Run1' + REL)],
    'audit-start-waits-newbucket': [(SA, r'^TestServesOnItsOwnHubIn' + WL + 'Run1' + REL)],
    'switch-retention-gate': [(SA, r'^TestServesOnItsOwnHubIn' + WL + r'Run\d+' + REL + r'.*ENVOY_NOTIFICATIONS_RETENTION')],
    'audit-dl-health503': [(SA, r'^TestServesOnItsOwnHubIn' + DL + 'Run1' + REL)],
    'audit-dispatch-health503-v2': [(SA, r'^TestServesOnItsOwnHubIn' + DSP + 'Run1' + REL)],
    'f7-dispatch-exits': [(SA, FIRST % (DSP + REL)), (SA, r'^TestServesOnItsOwnHubIn' + DSP + 'Run1' + REL)],
    'f7-dispatch-exits-late': [(SA, FIRST % (DSP + REL)), (SA, r'^TestServesOnItsOwnHubIn' + DSP + 'Run1' + REL)],
    'msg-mergestate-bare': [(SA, r'^TestEachNeededStoreMissingAloneIsNamedIn' + DSP + r'Store\d+.*"KV_envoy_merge_state"')],
    'f8-holder-create-second-listed': [(SA, r'^TestEachNeededStoreMissingAloneIsNamedIn' + DSP + r'Store\d+.*"KV_envoy_sessions"')],
    'msg-cistate-nomaker': [(SA, r'^TestEachNeededStoreMissingAloneIsNamedIn' + DSP + r'Store\d+.*"KV_envoy_ci_state"')],
    'once-pp-writer': [(SA, r'MissingAlone.*\(t, Dispatch, "KV_envoy_private_projects", untagged')],
    'once-agents': [(SA, r'MissingAlone.*\(t, WebhookListener, "KV_legion_agents", untagged'),
                    (SA, r'MissingAlone.*\(t, DispatchListener, "KV_legion_agents", untagged')],
    'once-relays': [(SA, r'MissingAlone.*\(t, WebhookListener, "ENVOY_CI_COPIES", untagged')],
    'health-copies': [(SA, FIRST % (DL + REL) + 'Untagged')],
    'added-stops-serving': [(SA, FIRST % (DSP + REL) + 'Untagged')],
    'added-skips-writer': [(SA, FIRST % (DSP + REL) + 'Untagged')],
    'reconcile-skipped': [(SA, FIRST % (DSP + REL) + 'Untagged')],
    'ci-read-unread': [(SA, r'^TestAddedSettingsRecordWithoutThemIn' + DSP + 'Storeaudit')],
    'run-target-gone': [(SA, r'^TestEachRunHasATopLevelTestOfItsOwn \|')],
    'register-no-agents': [(SA, r'^TestEachRunHasATopLevelTestOfItsOwn \|')],
    't9-before-lacks': [(SA, FIRST % (WL + REL) + 'Untagged')],
    't10-audited-exits': [(SA, r'^TestTheMakersMakeEveryNeededStoreIn' + WL + REL + 'Storeaudit'),
                          (SA, r'^TestEachSwitchedProcessNamesAStoreOnTheEmptyHubIn' + WL + REL + 'Storeaudit')],
    't22-restart-crashes': [(SA, r'^TestEachSwitchedProcessNamesAStoreOnTheEmptyHubIn' + WL + REL)],
    't11-no-reads': [(SA, r'^TestServesOnItsOwnHubIn' + WL + 'Run1' + REL + 'Untagged')],
    't12-no-floor': [(SA, r'^TestServesOnItsOwnHubIn' + DSP + 'Run1' + REL + 'Untagged')],
    't13-blind-reader': [(SA, r'^TestTheAuditRequiresObservedRequestsAndCompleteRuns \|')],
    't16-window-unscaled': [(DLV, r'^TestAShorterPeriodBringsTheWindowsCompleteReadsNoSooner \|')],
    't17-owed-capped': [(DLV, r'^TestAShorterTickLeavesAnOwedDeliverysWaitsAtProductionsInterval \|')],
    't20-no-cap-line': [(SA, r'^TestTheMakersMakeEveryNeededStoreIn' + DSP + REL + 'Untagged')],
    'reduced-grant-rule': [(SA, r'^TestTheAuditRequiresObservedRequestsAndCompleteRuns \|')],
    'own-ensure-nocreate': [(BUS, r'^TestAWatchersStopEndsAtTheDrop \|')],
    'own-keeper-off': [(BUS, r'^TestTheKeeperRaisesTheBucketsItsProgramNamesBackToTheirCopies \|')],
    'r1-second-lookup': [(BUS, r'^TestAnOperatorMadeHandleOpenNamesAMissingBucketsMaker \|')],
    'own-buckets-env': [(BKT, r'^TestBucketsCreateMakesTheCopiedBucketsWithTheVariableSet \|')],
    'apply-base-command': [(TOP, r'^TestTopologyApplyWaitsForALateGrant \|')],
    'apply-bound-per-conn': [(TOP, r'^TestTopologyApplyAdmissionAndGrantWaitsShareOneBound \|')],
    'apply-drop-subject': [(TOP, r'^TestTopologyApplyKeepsItsLastGrantRefusalWhenAdmissionEnds \|')],
}
FIXED = {
    't15-receipt-capped': ['//packages/envoy/cmd/listener:listener_group1_test_shard_2'],  # GROUPS[0] index 529, 8 parts
    'once-pp-refresh': ['//packages/envoy/cmd/listener:listener_missing_store_line_test'],
    'each-session-repeats': ['//packages/envoy/cmd/listener:listener_missing_store_line_test'],
    'once-presence': ['//packages/envoy/cmd/dispatch:dispatch_missing_stream_line_test'],
    'cap-dispatch-bound': ['//packages/envoy/cmd/dispatch:dispatch_period_cap_test'],
    'cap-listener-shorter': ['//packages/envoy/cmd/listener:listener_period_cap_test'],
    'rows-presence-rollup': ['//packages/envoy/topology:topology_test'],
    'list-streaminfo': ['//packages/envoy:code_rules_vet'], 'list-rawinfo': ['//packages/envoy:code_rules_vet'],
    'list-stale': ['//packages/envoy:code_rules_vet'], 'list-rawsnapshot': ['//packages/envoy:code_rules_vet'],
    'list-nomaker': ['//packages/envoy/internal/storesites:storesites_test'],
    'list-start-outside': ['//packages/envoy/internal/storesites:storesites_test'],
    'list-copied-msg': ['//packages/envoy/internal/storesites:storesites_test'],
    'list-nomode': ['//packages/envoy/internal/storesites:storesites_test'],
}
POD = {'list-release-byte', 'list-tag-mgx', 'rows-no-mergestate', 'rows-no-presence', 'scope-msg', 'scope-holdrecord',
       'clist-filters', 'clist-compat', 'clist-inventory-moderate', 'clist-inventory-shards'}
TARGET = {SA: 'storeaudit_test', BUS: 'bus_test', TOP: 'topology_test', BKT: 'buckets_test', LST: 'listener_test', DLV: 'delivery_test'}


def read(path):
    try:
        return open('%s/%s' % (WT, path)).read()
    except FileNotFoundError:
        return ''


def ok(expr):
    py = re.sub(r'\b(go1\.\d+)\b', 'True', expr)
    py = re.sub(r'[A-Za-z_][A-Za-z0-9_.]*', lambda m: m.group(0) if m.group(0) == 'True' else str(m.group(0) in TRUE), py)
    return eval(py.replace('&&', ' and ').replace('||', ' or ').replace('!', ' not '))


maps = {}


def shardmap(pkg):
    if pkg == SA and pkg not in maps:
        ns = {}
        exec(read('packages/envoy/internal/storeaudit/targets.bzl'), ns)
        bodies = {}
        for path in ('toplevel_test.go', 'audit_test.go', 'cluster_test.go', 'verdicts_test.go', 'launch_test.go'):
            for t, b in re.findall(r'^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\) \{([^\n]*\n[^\n]*)',
                                   read('packages/envoy/internal/storeaudit/' + path), re.M):
                bodies[t] = b.strip().replace('storesites.', '')
        maps[pkg] = {'%s | %s' % (row[0], bodies.get(row[0], '')): '//packages/envoy/%s:storeaudit_test%s' % (
            pkg, '' if n == 0 else '_shard_%d' % (n + 1)) for n, row in enumerate(ns['TESTS'])}
    if pkg not in maps:
        target = TARGET[pkg]
        b = read('packages/envoy/%s/BUILD.bazel' % pkg)
        i = b.find('name = "%s"' % target)
        blk = b[b.rfind('go_test(', 0, i):b.find('\n)\n', i)]
        m = re.search(r'shards = (\d+)', blk)
        n = int(m.group(1)) if m else 1
        srcs = sorted(re.findall(r'"([^"]+_test\.go)"', re.search(r'srcs = \[(.*?)\]', blk, re.S).group(1)))
        tests = []
        for s in srcs:
            txt = read('packages/envoy/%s/%s' % (pkg, s))
            bt = re.search(r'^//go:build (.*)$', txt, re.M)
            if bt and not ok(bt.group(1).strip()):
                continue
            tests += [(t, b.strip()) for t, b in re.findall(r'^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\) \{([^\n]*\n[^\n]*)', txt, re.M)]
        lab = lambda k: '//packages/envoy/%s:%s' % (pkg, target if k == 0 else '%s_shard_%d' % (target, k + 1))
        maps[pkg] = {'%s | %s' % (t, body.replace('storesites.', '')): lab(i % n) for i, (t, body) in enumerate(tests)}
    return maps[pkg]


sha = dict(l.split()[:2] for l in open(COMMITS) if l.strip())
lines = []
for name, c in sorted(sha.items()):
    if name in POD:
        continue
    labels, tests = list(FIXED.get(name, [])), []
    for pkg, rx in TESTS.get(name, []):
        hits = sorted((t, lab) for t, lab in shardmap(pkg).items() if re.search(rx, t))
        if not hits:
            print('UNMAPPED', name, pkg, rx)
        tests += [t.split(' | ')[0] for t, _ in hits]
        labels += [lab for _, lab in hits if lab not in labels]
    print(name, '->', ' '.join(l.rsplit(':', 1)[1] for l in labels), '|', ' '.join(tests)[:300])
    for label in labels:
        suffix = '' if len(labels) == 1 else '-' + label.rsplit('_', 1)[-1].replace('test', '1')
        mem = ' 16Gi' if label.endswith(':code_rules_vet') else ''
        lines.append('%s-%s%s %s %s%s' % (TAG, name, suffix, c, label, mem))
open(OUT, 'w').write('\n'.join(lines) + '\n')
print('control jobs', len(lines))
