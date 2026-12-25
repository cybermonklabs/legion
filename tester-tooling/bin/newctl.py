#!/usr/bin/env python3
"""newctl.py HEAD OUT [NAME...]: make each new control of Verification v24 as one commit on HEAD, by rule. Each
edit must match exactly once, or the control is reported as STALE and gets no commit. Appends "NAME sha" to OUT."""
import os
import re
import subprocess
import sys
import tempfile

R = '/legion/workspaces/cybermonklabs/legion/infra-9444'
E = 'packages/envoy/'
SA = E + 'internal/storeaudit/'


class Stale(Exception):
    pass


def git(*args, env=None, input=None):
    r = subprocess.run(['git', '-C', R] + list(args), capture_output=True, text=True, env=env, input=input)
    if r.returncode:
        raise SystemExit('git %s: %s' % (' '.join(args)[:200], r.stderr))
    return r.stdout


def swap(old, new):
    def edit(text):
        if text.count(old) != 1:
            raise Stale('%d matches of %r' % (text.count(old), old[:90]))
        return text.replace(old, new)
    return edit


def chain(*edits):
    def edit(text):
        for e in edits:
            text = e(text)
        return text
    return edit


def drop_run(text_tests, text_targets, prefix, store):
    """Take the runs of store out of the generated tests and targets, and move the later stores' numbers down."""
    block = re.compile(r'\nfunc (%s(\d+)(Untagged|Storeaudit))\(t \*testing\.T\) \{\n\t.*"(\w+)".*\n\}\n' % prefix)
    gone = {int(m.group(2)) for m in block.finditer(text_tests) if m.group(4) == store}
    if len(gone) != 1:
        raise Stale('the runs of %s have numbers %s' % (store, gone))
    n = gone.pop()
    text_tests = block.sub(lambda m: '' if int(m.group(2)) == n else m.group(0), text_tests)
    row = re.compile(r'\n    \("%s%d(Untagged|Storeaudit)", .*\),' % (prefix, n))
    if len(row.findall(text_targets)) != 2:
        raise Stale('targets.bzl holds %d rows of number %d' % (len(row.findall(text_targets)), n))
    text_targets = row.sub('', text_targets)
    down = lambda m: '%s%d%s' % (m.group(1), int(m.group(2)) - (int(m.group(2)) > n), m.group(3))
    later = re.compile(r'(%s)(\d+)(Untagged|Storeaudit)' % prefix)
    return later.sub(down, text_tests), later.sub(down, text_targets)


BESIDE = 'TestEachNeededStoreMissingAloneIsNamedInTheListenerBesideDispatchStore'


def register_no_agents(show):
    path = E + 'internal/storesites/sites.json'
    text = show(path)
    i = text.index('"stores": [')
    m = re.compile(r'("name": "KV_legion_agents",\s*"needed_by": \[\s*)\{\s*"process": "dispatch-listener",\s*"settings": \{\}\s*\},\s*').search(text, i)
    if not m:
        raise Stale('the register gives KV_legion_agents no need of dispatch-listener')
    tests, targets = drop_run(show(SA + 'toplevel_test.go'), show(SA + 'targets.bzl'), BESIDE, 'KV_legion_agents')
    return {path: text[:m.start()] + m.group(1) + text[m.end():], SA + 'toplevel_test.go': tests, SA + 'targets.bzl': targets}


def run_target_gone(show):
    """One run's test and target go, with the register unchanged."""
    name = 'TestEachSwitchedProcessNamesAStoreOnTheEmptyHubInDispatchUnderTheReleasesGrantUntagged'
    tests, n = re.subn(r'\nfunc %s\(t \*testing\.T\) \{\n.*\n\}\n' % name, '', show(SA + 'toplevel_test.go'))
    targets, k = re.subn(r'\n    \("%s", .*\),' % name, '', show(SA + 'targets.bzl'))
    if (n, k) != (1, 1):
        raise Stale('%s: %d tests, %d rows' % (name, n, k))
    return {SA + 'toplevel_test.go': tests, SA + 'targets.bzl': targets}


def rows_of(show):
    ns = {}
    exec(show(SA + 'targets.bzl'), ns)
    return ns['TESTS']


TAGS = 'tags = (["no-cache"] if ci and clusters else []) + ([] if ci else ["manual"]) + '


def filters(show):
    """One fault on each of four targets: medium, manual and no no-cache on three of the nine, no manual on another
    audit run; and manual on storesites_test."""
    rows = rows_of(show)
    nine = [n for n, (_, ci, runs) in enumerate(rows) if ci and runs]
    other = next(n for n, (_, ci, runs) in enumerate(rows) if not ci and runs)
    text = swap(TAGS, 'size = "medium" if n == %d else "small",\n        '
                'tags = (["no-cache"] if ci and clusters and n != %d else []) + ([] if (ci and n != %d) or n == %d else ["manual"]) + '
                % (nine[0], nine[3], nine[1], other))(show(SA + 'BUILD.bazel'))
    path = E + 'internal/storesites/BUILD.bazel'
    print('  faults: medium %d, manual %d, cached %d, not manual %d (shard numbers)' % tuple(n + 1 for n in (nine[0], nine[1], nine[3], other)))
    return {SA + 'BUILD.bazel': text, path: swap('name = "storesites_test",\n    size = "small",', 'name = "storesites_test",\n    size = "small",\n    tags = ["manual"],')(show(path))}


def moderate(show):
    n = [i for i, (_, ci, runs) in enumerate(rows_of(show)) if ci and runs][0]
    print('  fault: moderate timeout on shard %d' % (n + 1))
    return {SA + 'BUILD.bazel': swap(TAGS, 'timeout = "moderate" if n == %d else "short",\n        ' % n + TAGS)(show(SA + 'BUILD.bazel'))}


LINUX = '    target_compatible_with = ["@platforms//os:linux"],  # keep\n'

def add_imports(text, *paths):
    block = re.search(r'import \((.*?)\n\)', text, re.S)
    lines = block.group(1)
    for path in paths:
        if '\n\t"%s"' % path not in lines:
            lines = '\n\t"%s"' % path + lines
    head, rest = lines.strip('\n').split('\n\n', 1)
    head = '\n'.join(sorted(head.split('\n')))
    return text[:block.start(1)] + '\n' + head + '\n\n' + rest + text[block.end(1):]


LOW = '''

var auditControlLow atomic.Bool

func watchAuditControlCopies(client *bus.Client, replicas int) {
	for {
		if info, err := client.JS().StreamInfo("KV_envoy_sessions"); err == nil {
			auditControlLow.Store(info.Config.Replicas < replicas)
		}
		time.Sleep(time.Second)
	}
}
'''
HEALTH = '\t\tw.Header().Set("Content-Type", "application/json")\n\t\tif d := deps.Load(); d != nil {\n'
MAIN = E + 'cmd/listener/main.go'
RELAY = E + 'cmd/listener/session_relay.go'

CONTROLS = {
    # c-messages: each wait that wrote its line once writes it once again.
    'once-pp-writer': {E + 'internal/dispatch/privateprojects/privateprojects.go': swap('repeat = w.missingLine.Due(', '_ = w.missingLine.Due(')},
    'once-agents': {E + 'cmd/listener/legion_agents.go': swap('repeat = r.missing.Due(', '_ = r.missing.Due(')},
    'once-relays': {RELAY: swap('repeat = m.missingCopies.Due(', '_ = m.missingCopies.Due(')},
    'once-pp-refresh': {E + 'cmd/listener/private_projects.go': swap('repeat = p.missing.Due(', '_ = p.missing.Due(')},
    'once-presence': {E + 'cmd/dispatch/stream_presence.go': swap('repeat = p.line.Due(', '_ = p.line.Due(')},
    'each-session-repeats': {RELAY: chain(
        swap('repeat = m.missingCopies.Due(', 'run.ownLine.Every = m.missingCopies.Every\n\t\trepeat = run.ownLine.Due('),
        swap('type relayRun struct {\n', 'type relayRun struct {\n\townLine           clock.Repeat\n'))},
    # c-owning: the caps.
    'cap-dispatch-bound': {E + 'cmd/dispatch/loop_periods.go': swap('ciReconcileBound:       ciReconcile,', 'ciReconcileBound:       capped(ciReconcile),')},
    'cap-listener-shorter': {E + 'cmd/listener/periods.go': swap(
        'capped := func(period time.Duration) time.Duration { return clock.Capped(limit, period) }',
        'capped := func(period time.Duration) time.Duration {\n\t\tif limit > period {\n\t\t\treturn period / 2\n\t\t}\n\t\treturn clock.Capped(limit, period)\n\t}')},
    # c-switch.
    'health-copies': {MAIN: chain(
        swap(HEALTH, HEALTH.replace('\t\tif d := deps', '\t\tif auditControlLow.Load() {\n\t\t\twriteHealth(w, healthAnswer{http.StatusServiceUnavailable, listenerwire.Health{Status: listenerwire.HealthUnhealthy, Error: "a bucket holds fewer copies than declared"}}, issuers)\n\t\t\treturn\n\t\t}\n\t\tif d := deps')),
        swap('\topenV1Routes(v1Gate, ready,', '\tif webhookCfg.GitHub == nil && client.StreamsOperatorMade() {\n\t\tgo watchAuditControlCopies(client, cfg.NATSReplicas)\n\t}\n\topenV1Routes(v1Gate, ready,'),
        lambda text: text.rstrip('\n') + LOW)},
    'added-stops-serving': {SA + 'run_test.go': chain(
        swap('if i == 0 && !served.IsZero() {', 'if i == 0 && !served.IsZero() && !r.withoutAdded {'),
        swap('\t\twait := time.NewTimer(time.Until(end))\n', '\t\tif r.withoutAdded {\n\t\t\tend = time.Now()\n\t\t}\n\t\twait := time.NewTimer(time.Until(end))\n'))},
    'added-skips-writer': {E + 'cmd/dispatch/startup_private_projects.go': chain(
        swap('import (\n\t"log/slog"\n', 'import (\n\t"log/slog"\n\t"os"\n'),
        swap('\tif state.natsClient == nil {\n', '\tif state.natsClient == nil || os.Getenv("DISPATCH_TEST_HOOKS") != "1" {\n'))},
    # Without its added settings Dispatch runs no CI reconcile pass, or answers a CI verification read with no read.
    'reconcile-skipped': {E + 'cmd/dispatch/startup_ci_polling.go': swap(
        '\t\t\t\t\tduty.RunLeased(runCtx, s.leases.ciReconcile,', '\t\t\t\t\tif !s.boot.CIReconcileAtStart {\n\t\t\t\t\t\treturn\n\t\t\t\t\t}\n\t\t\t\t\tduty.RunLeased(runCtx, s.leases.ciReconcile,')},
    'ci-read-unread': {E + 'internal/cistore/reader.go': chain(
        lambda text: add_imports(text, 'os'),
        swap('\treader, err := r.bind()\n\tif err != nil {\n\t\treturn State{}, false, err\n', '\tif os.Getenv("DISPATCH_TEST_HOOKS") != "1" {\n\t\treturn State{}, false, nil\n\t}\n\treader, err := r.bind()\n\tif err != nil {\n\t\treturn State{}, false, err\n'))},
    'run-target-gone': run_target_gone,
    # c-list.
    'register-no-agents': register_no_agents,
    'clist-filters': filters,
    # A part takes neither attribute of its own (_SHARED_PART_ATTRS), so these faults are on the rule that parts share.
    'clist-compat': {SA + 'BUILD.bazel': swap(LINUX, LINUX.replace('linux"]', 'linux", "@platforms//cpu:arm64"]'))},
    'clist-inventory-moderate': moderate,
    'clist-inventory-shards': {SA + 'BUILD.bazel': swap(LINUX, '    shard_count = 2,\n' + LINUX)},
    # The findings' own controls.
    't9-before-lacks': {SA + 'fill_test.go': swap('\tbefore := c.streamsOf(t, acc)\n', '\tbefore := c.streamsOf(t, acc)\n\tdelete(before, "KV_envoy_merge_state")\n')},
    't10-audited-exits': {E + 'internal/bus/recorder_storeaudit.go': chain(
        swap('\t"errors"\n', '\t"errors"\n\t"os"\n'),
        swap('func init() { siterecord.UseTransports(recorderTransport) }', 'func init() {\n\tsiterecord.UseTransports(recorderTransport)\n\tif os.Getenv("ENVOY_STOREAUDIT_SITES") != "" {\n\t\tos.Exit(1)\n\t}\n}'))},
    # The first start names the missing stream and ends; the restart crashes at the same place and names nothing.
    't22-restart-crashes': {E + 'cmd/listener/nats_start.go': chain(
        lambda text: add_imports(text, 'os', 'path/filepath'),
        swap('\t\tlines.Print(startFailureLine(err, start, environment))\n', '\t\tmarker := filepath.Join(os.Getenv("HOME"), "tester-control-started")\n\t\tif _, statErr := os.Stat(marker); statErr == nil {\n\t\t\tpanic("tester control: the restart crashes")\n\t\t}\n\t\t_ = os.WriteFile(marker, nil, 0o600)\n\t\tlines.Print(startFailureLine(err, start, environment))\n'))},
    't11-no-reads': {SA + 'launch_test.go': swap('read.count, read.last = read.count+1, began', 'read.count, read.last = 0, began')},
    't12-no-floor': {SA + 'run_test.go': swap('floored.After(end) {', 'floored.Before(s.began) {')},
    't13-blind-reader': {SA + 'cluster_test.go': swap('strings.Contains(line, "Publish Violation")', 'strings.Contains(line, "No Such Violation")')},
    't15-receipt-capped': {RELAY: swap('return relayNakDelayFor(m.nakDelay, relayNakDelayMax, delivered)', 'return m.copyNakDelayFor(delivered)')},
    't16-window-unscaled': {E + 'internal/dispatch/delivery/window_repair.go': swap('return clock.PassesOver(periods, WindowReconcileInterval, r.period)', 'return clock.PassesOver(periods, r.period, r.period)')},
    't17-owed-capped': {E + 'internal/dispatch/delivery/owed_deliveries.go': swap('wait := 2 * r.passTimeout()', 'wait := 2 * r.interval')},
    't20-no-cap-line': {E + 'cmd/dispatch/startup_preflight.go': swap('\tlogPeriodCap(slog.Default(), boot.PeriodCap)\n', '')},
    'reduced-grant-rule': {SA + 'ownhub_test.go': swap('return strings.Contains(strings.ToLower(line), "permissions violation")', 'return false')},
}


def main():
    head, out = sys.argv[1], sys.argv[2]
    names = sys.argv[3:] or list(CONTROLS)
    show = lambda path: git('show', '%s:%s' % (head, path))
    for name in names:
        rule = CONTROLS[name]
        try:
            files = rule(show) if callable(rule) else {p: e(show(p)) for p, e in rule.items()}
        except Stale as e:
            print('STALE', name, e)
            continue
        with tempfile.TemporaryDirectory() as tmp:
            env = dict(os.environ, GIT_INDEX_FILE=tmp + '/index')
            git('read-tree', head, env=env)
            for path, text in files.items():
                blob = git('hash-object', '-w', '--stdin', input=text).strip()
                git('update-index', '--cacheinfo', '100644,%s,%s' % (blob, path), env=env)
            tree = git('write-tree', env=env).strip()
        msg = 'scratch: tester control %s (INFRA-9444, never merge)' % name
        c = git('-c', 'user.name=tester', '-c', 'user.email=tester@invalid', 'commit-tree', tree, '-p', head, '-m', msg).strip()
        print(name, c, git('diff', '--stat', head, c).strip().splitlines()[-1].strip())
        with open(out, 'a') as f:
            f.write('%s %s\n' % (name, c))


if __name__ == '__main__':
    main()
