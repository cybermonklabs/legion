from collections import Counter
from dataclasses import dataclass
import json
from pathlib import Path
import re
import sys


BUN = 'bun test v1.4.4 (38afee6c8) 4x PARALLEL'
CENSUS = 'Ran 16318 tests across 658 files.'
SEED = ' --seed=2318067091'
FILE_HEADER = re.compile(r'^(web/src/.+\.test\.[cm]?[jt]sx?):$')
ROW = re.compile(r'^\(([a-z]+)\) (.*?)(?: \[\d+(?:\.\d+)?ms\])?$')


@dataclass
class Suite:
    passes: int
    cases: dict[tuple[str, str], set[str]]


def scan(log: str) -> Suite:
    lines = log.splitlines()
    start, end = lines.index(BUN), next(i for i, line in enumerate(lines) if line.startswith(CENSUS))
    lines = lines[start:end]
    assert lines.count(SEED) == 1, 'the suite did not report the matching seed'
    counts = {k: int(n) for line in lines if (m := re.fullmatch(r'\s*(\d+) (pass|fail)', line)) for n, k in [m.groups()]}
    assert counts['pass'] + counts['fail'] == 16318, counts
    details = {}
    summary = Counter()
    file = None
    in_summary = False
    recent = []
    for line in lines:
        if header := FILE_HEADER.fullmatch(line):
            file = header[1]
            recent.clear()
        elif re.fullmatch(r'\d+ tests? failed:', line):
            in_summary = True
        elif row := ROW.fullmatch(line):
            if row[1] == 'fail':
                if in_summary:
                    summary[row[2]] += 1
                else:
                    key = (file, row[2])
                    assert file and key not in details, key
                    details[key] = {item for item in recent if item.startswith('error: ')}
            recent.clear()
        else:
            recent.append(line)
    assert counts['fail'] == len(details) == sum(summary.values()), counts
    assert Counter(title for _, title in details) == summary, 'detailed names disagree with Bun summary'
    return Suite(counts['pass'], details)


def main() -> None:
    candidate_path, baseline_path, output_path = map(Path, sys.argv[1:])
    candidate_input = candidate_path.read_text()
    candidate = scan(candidate_input)
    assert candidate.passes == 16208 and len(candidate.cases) == 110
    assert any(title == 'New message is the last control in the phone bar and returns focus on close' for _, title in candidate.cases)
    try:
        scan(candidate_input.replace('(fail) New message is the last control in the phone bar and returns focus on close', '(fail) injected mismatch', 1))
    except AssertionError:
        pass
    else:
        raise AssertionError('case-name mismatch was not caught')
    baseline = scan(baseline_path.read_text())
    shared = candidate.cases.keys() & baseline.cases.keys()
    common_errors = {key: candidate.cases[key] & baseline.cases[key] for key in shared}
    comparable = sum(bool(errors) for errors in common_errors.values())
    print(f'Candidate {candidate.passes} passes / {len(candidate.cases)} failures')
    print(f'Held writer {baseline.passes} passes / {len(baseline.cases)} failures')
    print(f'{len(shared)} shared failures by file and test name, {comparable} with an identical error line')
    print(f'{len(candidate.cases.keys() - shared)} candidate-only, {len(baseline.cases.keys() - shared)} baseline-only')
    rows = []
    for file, title in sorted(candidate.cases.keys() | baseline.cases.keys()):
        key = (file, title)
        rows.append({
            'file': file, 'test': title,
            'candidate_errors': sorted(candidate.cases[key]) if key in candidate.cases else None,
            'baseline_errors': sorted(baseline.cases[key]) if key in baseline.cases else None,
        })
    output_path.write_text(json.dumps(rows, indent=2, ensure_ascii=False) + '\n')


if __name__ == '__main__':
    main()
