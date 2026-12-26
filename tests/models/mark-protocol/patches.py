#!/usr/bin/env python3
import difflib
import json
from pathlib import Path

HERE = Path(__file__).resolve().parent
SOURCE = 'tests/models/mark-protocol/mark_copy.qnt'


def main():
    groups = json.loads((HERE / 'checks.json').read_text())
    source = (HERE / 'mark_copy.qnt').read_text()
    original = 'pure val PLANTED_FAULT = "none"'
    if source.count(original) != 1:
        raise ValueError('the baseline must select no planted fault')
    count = 0
    for group in groups.values():
        for fault in group['faults']:
            changed = source.replace(original, f'pure val PLANTED_FAULT = "{fault}"')
            patch = ''.join(difflib.unified_diff(source.splitlines(True), changed.splitlines(True),
                                              fromfile='a/' + SOURCE, tofile='b/' + SOURCE))
            (HERE / 'faults' / f'{fault}.patch').write_text(patch)
            count += 1
    print(f'{count} independent fault patches generated')


if __name__ == '__main__':
    main()
