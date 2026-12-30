from pathlib import Path
import json
import sys

root = Path(__file__).parent
source = root / sys.argv[1]
data = json.loads(source.read_text())
t = data['Totals']
lines = [f'# Coverage: {source.name}', '', f"Complete: `{data['Complete']}`.", '',
         '| Answers | Complete sequences | Candidates |', '| --- | ---: | ---: |']
for n in range(1, 5):
    lines.append(f"| {n} | {t['Sequences'][n]:,} | {t['Candidates'][n]:,} |")
lines += ['', f"Directed sequences: {t.get('Directed', 'not counted')}; compared prefixes: {t['Prefixes']:,}.", '',
          '## Sequences containing each event kind', '', '| Kind | Sequences |', '| --- | ---: |']
for kind, count in sorted(t['Events'].items()):
    lines.append(f'| {kind} | {count:,} |')
for absent in ['answer_unavailable', 'answer_not_allowed', 'answer_unreadable']:
    if absent not in t['Events']:
        lines.append(f'| {absent} | 0 — not checked |')
lines += ['', '## Branch occurrences', '', '| Branch | Occurrences |', '| --- | ---: |']
for branch, count in sorted(t['Branches'].items()):
    lines.append(f'| {branch} | {count:,} |')
lines += ['', '## Question send position against an earlier answer', '', '| Position | Occurrences |', '| --- | ---: |']
for position, count in sorted(t.get('Times', {}).items()):
    lines.append(f'| {position} | {count:,} |')
lines += ['', '## Ending / named-epoch relation / holder cross-product', '',
          'Counts below are sequences containing the combination, including directed cases. Zero cells are explicit.', '',
          '| Ending | Epoch relation | self | same-session process | B | C | hidden | nobody |',
          '| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |']
endings = ['superseded', 'claim_again', 'no_lease', 'refusal', 'release_done', 'higher_epoch']
holders = ['self', 'another process of the session', 'B', 'C', 'hidden', 'nobody']
zero = []
for ending in endings:
    for relation in ['lower', 'equal', 'higher', 'none']:
        counts = []
        for holder in holders:
            key = f'{ending} / {relation} / {holder}'
            count = t['Meets'].get(key, 0)
            counts.append(str(count))
            if not count:
                zero.append(key)
        lines.append(f"| {ending} | {relation} | {' | '.join(counts)} |")
lines += ['', '### Combinations that never met', '']
lines += [f'- {key}' for key in zero]
if not zero:
    lines.append('None within the syntactically valid matrix.')
lines += ['', 'Unnamed refusals have no epoch, so hidden/lower, hidden/equal, and hidden/higher are not wire shapes.',
          'A higher-epoch ending already knows epoch 3 in the directed matrix, so no further higher named epoch exists inside the three-epoch bound.']
dest = source.with_name(source.stem + '-coverage.md')
dest.write_text('\n'.join(lines) + '\n')
print(dest)
