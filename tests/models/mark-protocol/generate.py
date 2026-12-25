#!/usr/bin/env python3
import json
from pathlib import Path

HERE = Path(__file__).resolve().parent


def histories():
    data = json.loads((HERE / 'histories.json').read_text())
    replacements = {
        'copyWhileEndWritePendingTest': ['ownerSuspend("S")', 'endStoreStarts("S")', 'copyMail', 'takeover'],
        'copyWhileGateClosedTest': ['takeBackup', 'repairMarks', 'fanStarts', 'copyMail', 'takeover'],
    }
    for name, steps in replacements.items():
        target = 'checkpointReleased' if name.startswith('checkpoint') else 'copyNeverWaits'
        data[name] = {'steps': steps, 'final': target, 'target': target}
    data['replayDoesNotRewriteTest'] = dict(data['replayedEndKeepsNewBindingTest'])
    restored = [
        'ownerSuspend("S")', 'fanMark', 'fanCopy', 'fanRecord', 'fanAnswer', 'hear("S")', 'takeBackup',
        'retireArrives("S")', 'retireLands("S")', 'fanRetire("S")', 'fanCopy', 'fanRecord', 'fanAnswer',
        'retireAnswersDone("S")', 'wholeRestore', 'fanStarts', 'reconSettle("S")', 'reconSettle("T")',
        'reconNextPass', 'reconSettle("S")', 'reconSettle("T")', 'reconFinishes',
    ]
    data['wholeRestoreLosesRetireEndTest'] = {
        'steps': restored,
        'final': 'retiredHasNoMark and rec("S").has and not(rec("S").ended) and gh.paths.contains("restoreWakeStored")',
        'target': 'retiredHasNoMark',
    }
    data['restoreSameNOverwriteTest'] = {
        'steps': restored + ['restoreOverwriteAttempt("S")'],
        'final': 'retiredHasNoMark', 'target': 'retiredHasNoMark',
    }
    return data


HEADER = '''  import mark_copy.* from "./mark_copy"
  action hear(s: str): bool = all {
    w.lane.exists(a => a.s == s),
    nondet a = w.lane.filter(a => a.s == s).oneOf()
    ownerHears(a),
  }
  action land(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    flightLands(f),
  }
  action resolve(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    any { flightLands(f), flightRefused(f) },
  }
  action lose(s: str): bool = all {
    w.flights.exists(f => f.s == s),
    nondet f = w.flights.filter(f => f.s == s).oneOf()
    flightLost(f),
  }
  action check(p: bool): bool = all { p, emit(A("check", "", 0), w, gh) }
  action replayB(s: str): bool = all {
    nondet e = rec(s).priorEnds.filter(e => e.s == s and e.kind == "b").oneOf()
    replayEnd(e),
  }
  action retireAttempt(s: str): bool = any { retireAnswersDone(s), check(not(w.retireDone.contains(s))) }
  action maybeCopy: bool = any { fanCopy, check(not(w.fo.work.has)) }
  action maybeRecord: bool = any { fanRecord, check(not(w.fo.work.has)) }
  action restoreOverwriteAttempt(s: str): bool = any {
    postRestoreOverwrite(s), check(not(faultIs("restore-same-n-overwrite"))),
  }
'''


def render(module, rows):
    text = [f'module {module} {{', HEADER]
    for name, row in rows.items():
        target = row['target'] or 'allInvariants'
        previous = 'init'
        for start in range(0, len(row['steps']), 8):
            final = start + 8 >= len(row['steps'])
            definition = name if final else f'{name}_{start // 8}'
            text.append(f'  {"run" if final else "action"} {definition} = {previous}')
            text.extend(f'    .then({step}).expect({target})' for step in row['steps'][start:start + 8])
            if final:
                text.append(f'    .expect({row["final"]})')
            previous = definition
        text.append('')
    return '\n'.join(text) + '}\n'


if __name__ == '__main__':
    rows = histories()
    (HERE / 'mark_copy_test.qnt').write_text(render('mark_copy_test', rows))
    checks = json.loads((HERE / 'checks.json').read_text())
    for invariant, group in checks.items():
        names = dict.fromkeys(pair[1] for pair in group['faults'].values())
        module = f'mark_copy_{invariant}_test'
        (HERE / f'{module}.qnt').write_text(render(module, {name: rows[name] for name in names}))
    print(f'{len(rows)} scripted histories generated')
