#!/usr/bin/env python3
import json
from pathlib import Path

HERE = Path(__file__).resolve().parent


def entries():
    checks = json.loads((HERE / 'checks.json').read_text())
    result = []
    for invariant, group in checks.items():
        result.append({
            'id': f'mark-protocol-{invariant}',
            'kind': 'quint',
            'protocol': f"Fan-out's mark records, copies, replayed ends, repair and retirement: invariant {invariant.upper()}.",
            'owner': 'INFRA-9512',
            'dir': 'tests/models/mark-protocol',
            'code': ['packages/envoy/internal/fanout/marks', 'packages/envoy/internal/fanout/scan', 'packages/envoy/internal/fanout/store'],
            'quint': {'main': f'mark_protocol_{invariant}.qnt', 'module': f'mark_protocol_{invariant}',
                      'tests': [f'mark_copy_{invariant}_test.qnt']},
            'properties': [{'name': prop, 'kind': 'hold'} for prop in group['properties']],
            'faults': [{'name': fault, 'patch': f'tests/models/mark-protocol/faults/{fault}.patch', 'violates': pair[0]}
                       for fault, pair in group['faults'].items()],
            'depths': {
                'ci': {
                    'limit': '40s',
                    'simulate': {'seed': '0x51a7', 'samples': 200, 'steps': 20},
                    'faults': {'main': f'mark_protocol_{invariant}.qnt', 'module': f'mark_faults_{invariant}', 'samples': 400, 'steps': 25},
                    'legs': [{'name': 'types', 'stages': ['typecheck']},
                             {'name': 'checks', 'stages': ['simulate']},
                             {'name': 'scripts', 'stages': ['test']}],
                },
                'deep': {'simulate': {'samples': 20000, 'steps': 80, 'timeout': '5m'}},
            },
            'inputs': [],
        })
    return result


if __name__ == '__main__':
    print(json.dumps(entries(), indent=2))
