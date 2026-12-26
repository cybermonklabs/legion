#!/usr/bin/env python3
import argparse
import hashlib
import json
from pathlib import Path

from generate import HERE, histories

FOCUS = {
    'copy-batch-without-owner-key': ('deposedCopyRefusedTest', 'resolve("S")', 1),
    'record-put-without-cas': ('deposedRecordRefusedTest', 'resolve("S")', 1),
    'copy-batch-without-owner-key-after-restore': ('deposedCopyAfterRestoreTakeoverTest', 'resolve("T")', 1),
    'retry-writes-second-record': ('retryDoesNotWriteTest', 'fanMark', 2),
    'conflict-writes-back-and-refuses': ('conflictOfSameCreateReanswersTest', 'fanRecord', 1),
    'writeback-tombstone-of-refused-create': ('refusedRetryAnsweredRefusedTest', 'fanWriteBack', 1),
    'claims-end-by-n-alone': ('otherBindingReturnTest', 'rsDecides("S")', 2),
    'replay-retires-new-binding': ('replayedEndKeepsNewBindingTest', 'replayB("S")', 1),
    'replay-rewrites-record': ('replayDoesNotRewriteTest', 'replayB("S")', 1),
    'missing-record-forward-whatever-changed': ('fanoutRepairKeepsDeletedTest', 'reconSettle("S")', 2),
    'fanout-alone-tombstone-deletes': ('tombstoneFanoutAloneTest', 'reconSettle("S")', 1),
    'repair-inside-reconcile-unexempt': ('fanoutRepairInsideMarksReconcileTest', 'repairFanout', 1),
    'prior-of-live-copy-absent': ('replayOverLiveCopyTest', 'fanMark', 2),
    'marks-change-by-marks-identity-alone': ('fanoutRepairAfterMarksRepairTest', 'reconSettle("S")', 4),
    'reconcile-without-tombstone': ('marksRepairDeletesRestoredTest', 'reconSettle("S")', 1),
    'fence-ends-with-live-head': ('fencedApplyWithHeadTest', 'fanDecide("S")', 1),
    'fence-applies-without-head': ('fencedCaseMWithoutHeadTest', 'fanDecide("S")', 1),
    'mark-applies-after-retire': ('retirePreventsLaterMarkTest', 'fanMark', 1),
    'retire-ignores-current-put': ('retireWaitsForCurrentPutTest', 'retireAttempt("S")', 1),
    'retire-ignores-deposed-put': ('retireWaitsForDeposedPutTest', 'retireAttempt("S")', 1),
    'retire-decides-at-arrival': ('retireDecidesAfterHeadsRetireTest', 'retireArrives("S")', 1),
    'restore-same-n-overwrite': ('restoreSameNOverwriteTest', 'restoreOverwriteAttempt("S")', 1),
    'fanout-alone-writes-raise-forward': ('fanoutRepairRaiseBackTest', 'reconSettle("S")', 2),
    'reconcile-leaves-record-without-copy': ('fanoutRepairRewritesCopiesTest', 'reconSettle("S")', 2),
    'core-leaves-record-without-copy': ('coreRewritesCopyTest', 'fanCopyFromRecord("S")', 1),
    'copy-waits-on-refused-write': ('copiesAfterRefusalTest', 'copyMail', 1),
    'checkpoint-held-after-refusal': ('checkpointAfterRefusalTest', 'fanRecord', 1),
    'takeover-waits-on-mark-write': ('takeoverWhileWritePendingTest', 'takeover', 1),
}

BIAS = {
    'fanout-alone-tombstone-deletes': ['reconSettle("S")', 'reconSettle("T")', 'reconNextPass', 'reconFinishes'],
    'repair-inside-reconcile-unexempt': [
        'repairFanout', 'fanStarts', 'reconSettle("S")', 'reconSettle("T")', 'reconNextPass', 'reconFinishes',
    ],
    'prior-of-live-copy-absent': ['fanMark', 'fanCopy'],
    'retire-ignores-deposed-put': [
        'retireAnswersDone("S")',
        'all { M::w.flights != Set(), nondet fl = M::w.flights.oneOf() M::flightLands(fl) }',
    ],
}

TYPES = {
    'Copy': 'key g n ended kind endAt ver term hasPrior prior pend heldEnd delAt rev snapshot priorEnds',
    'MarkRec': 'has g n ended kind endAt ver term rev writeId snapshot priorEnds',
    'Prior': 'tomb g n ver term delAt',
    'Pend': 'has g n op',
    'Held': 'has g n kind endAt ver snapshot',
    'EndKey': 'has g n at ans kind',
    'Marks': 'recs prev fidSeen fidMid seq id',
    'Fan': 'copies prev midSeen recMid recFid endsSeen seq id okRev ctr cp',
    'Ends': 'own op id',
    'Msg': 's g n at',
    'Work': 'has s op step recRev copyRev rec copy wb msg key mg mn',
    'FanOut': 'up okRev term work recon settled listed pendv',
    'Flight': 'kind s rec copy expRev okRev storeId',
    'Own': 'g n phase intent endKind held wake',
    'Head': 'live g',
    'Ans': 's what g n res id',
    'Claim': 'has g n',
    'RS': 'claims seenEnd',
    'Context': 's g seq',
    'EndSnapshot': 's g n kind snapshot',
    'Flow': 'source checkpoint elapsed outcome copy takeover',
    'World': 'mk fn en fo ow heads stream lane flights rs ids nextAns mkFull moved contexts retiredContexts retiring retireAtArrival retireDone flow endWrites',
    'QP': 'hasMk hasFn mk fn',
    'Backup': 'has at order mk fn en',
    'Act': 'name why s n',
    'Ghost': 'appliedAfterAbandon appliedNoHead endedUntrue recordBeforeKey versionLowered deposedCopy releasedWhileStanding mEndWithHead refusedForward refused refusedExempt deleted realEnded copyLost paths acrossRestore priorDropped fault conflictWriteBack retryRewrote replayChanged replayRetiredNew copyBlocked takeoverBlocked order retireOrder allowedId allowedRetire allowedCopy',
}
BY_KEYS = {frozenset(keys.split()): name for name, keys in TYPES.items()}


class Pool:
    def __init__(self):
        self.names = {}
        self.definitions = []

    def value(self, value):
        if isinstance(value, bool):
            return str(value).lower()
        if isinstance(value, (int, str)):
            return json.dumps(value)
        key = json.dumps(value, sort_keys=True, separators=(',', ':'))
        if key in self.names:
            return self.names[key]
        if isinstance(value, list):
            body = 'List(' + ', '.join(self.value(v) for v in value) + ')'
        elif '#bigint' in value:
            return str(int(value['#bigint']))
        elif '#set' in value:
            body = 'Set(' + ', '.join(self.value(v) for v in value['#set']) + ')'
        elif '#map' in value:
            body = 'Map(' + ', '.join(f'{self.value(k)} -> {self.value(v)}' for k, v in value['#map']) + ')'
        elif '#tup' in value:
            body = '(' + ', '.join(self.value(v) for v in value['#tup']) + ')'
        elif any(k.startswith('#') for k in value):
            raise ValueError(f'unknown ITF value: {value}')
        else:
            body = '{ ' + ', '.join(f'{k}: {self.value(v)}' for k, v in value.items()) + ' }'
        kind = BY_KEYS.get(frozenset(value)) if isinstance(value, dict) else None
        if kind is None:
            return body
        name = f'v{len(self.definitions)}'
        self.definitions.append(f'  pure val {name}: {kind} = {body}')
        self.names[key] = name
        return name


def load_call(ident, fault_expr):
    ref = f'S::start_{ident}'
    return f'M::loadState({ref}.w, {ref}.bk, {ref}.qp, {ref}.now, {ref}.act, {ref}.gh, {fault_expr})'


def step_body(group):
    branches = ['M::step']
    for fault in group['faults']:
        if fault not in BIAS:
            continue
        actions = [action if action.startswith('all ') else 'M::' + action for action in BIAS[fault]]
        branches.append(f'all {{ M::faultIs("{fault}"), any {{ ' + ', '.join(actions) + ' } }')
    return 'any { ' + ', '.join(branches) + ' }'


def generate(traces):
    groups = json.loads((HERE / 'checks.json').read_text())
    runs = histories()
    provenance = {}
    for row, group in groups.items():
        pool = Pool()
        starts, fault_inits, base_inits, witnesses = [], [], ['M::init'], []
        for fault, (prop, _) in group['faults'].items():
            run, action, occurrence = FOCUS[fault]
            steps = runs[run]['steps']
            index = [i for i, step in enumerate(steps) if step == action][occurrence - 1]
            trace = traces / f'{run}.itf.json'
            data = json.loads(trace.read_text())
            state = {k.split('::')[-1]: v for k, v in data['states'][index].items() if k != '#meta'}
            ident = fault.replace('-', '_')
            fields = ', '.join(f'{k}: {pool.value(state[k])}' for k in ['w', 'bk', 'qp', 'now', 'act', 'gh'])
            starts.append(f'  pure val start_{ident} = {{ {fields} }}')
            fault_inits.append(load_call(ident, json.dumps(fault)))
            base_inits.append(load_call(ident, 'M::PLANTED_FAULT'))
            witnesses.append(f'  val caught_{ident} = M::faultIs("{fault}") and not(M::{prop})')
            provenance[fault] = {
                'history': run,
                'state': index,
                'next': action,
                'trace_sha256': hashlib.sha256(trace.read_bytes()).hexdigest(),
            }
        source = f'module mark_starts_{row} {{\n  import mark_copy.* from "./mark_copy"\n'
        source += '\n'.join(pool.definitions + starts) + '\n}\n\n'
        modules = [
            (f'mark_protocol_{row}', base_inits, 'M::step', [f'  val {p} = M::{p}' for p in group['properties']]),
            (f'mark_faults_{row}', fault_inits, step_body(group), witnesses),
        ]
        for module, inits, step, properties in modules:
            source += f'module {module} {{\n  import mark_copy as M from "./mark_copy"\n  import mark_starts_{row} as S\n'
            source += '  action init = any {\n    ' + ',\n    '.join(inits) + '\n  }\n'
            source += f'  action step = {step}\n'
            source += '\n'.join(properties) + '\n}\n\n'
        (HERE / f'mark_protocol_{row}.qnt').write_text(source)
        print(f'{row}: {len(group["faults"])} focused starts, {len(pool.definitions)} shared typed values')
    (HERE / 'focused-starts.json').write_text(json.dumps(provenance, indent=2) + '\n')


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('traces', type=Path)
    generate(parser.parse_args().traces)
