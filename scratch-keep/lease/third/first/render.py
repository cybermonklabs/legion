from pathlib import Path
import json
import hashlib

ROOT = Path(__file__).parent
KIND = ['send', 'answer', 'mail-end', 'rights']
OP = ['claim', 'read', 'release']
RESULT = ['held', 'refused', 'lease', 'released', 'no_lease', 'done', 'superseded', 'claim_again', 'unavailable']
WHO = ['unknown', 'self', 'same-session-process', 'other-session', 'hidden-session', 'nobody']


def event(e):
    holder = e['Holder']['Name'] or WHO[e['Holder']['Kind']]
    if e['Kind'] == 0:
        details = f"{OP[e['Op']]} #{e['ID']}"
        if e['Op'] == 0:
            details += f" claim={e['Claim']} try={e['Try']}"
        if e['Op'] == 2:
            details += f" epoch={e['Epoch']}"
    elif e['Kind'] == 1:
        details = f"#{e['ID']} → {RESULT[e['Result']]}"
        if e['Epoch']:
            details += f" epoch={e['Epoch']}"
        if e['Result'] in [1, 2]:
            details += f" {holder}"
    elif e['Kind'] == 2:
        details = f"{RESULT[e['Result']]} epoch={e['Epoch']}"
    else:
        details = f"rights={e['Rights']}"
    return f"{e['Time']/1000:g}s {KIND[e['Kind']]} {details}"


def belief(o):
    return f"{o['Top']} / {'over' if o['Over'] else 'not-over'} / {o['Who']}"


def detail_file(source, dest):
    data = json.loads(source.read_text())
    t = data['Totals']
    lines = [f"# Machine difference catalogue: {source.name}", '',
             'Each entry is the shortest differing prefix found for its exact normalized signature.',
             'Renamed holders and propagated states are retained here; the report groups them by cause.', '',
             '| Answer count | Complete sequences | Candidates |', '| --- | ---: | ---: |']
    for n, count in enumerate(t['Sequences']):
        if n:
            lines.append(f"| {n} | {count:,} | {t['Candidates'][n]:,} |")
    lines += ['', f"Complete: `{data['Complete']}`. Directed sequences: {t.get('Directed', 'not counted in this earlier run')}. Prefix comparisons: {t['Prefixes']:,}.", '']
    lines += ['Reported holder identity and own-over are separate fields. A self name with `over` is not a live hold.', '']
    for key, d in sorted(t['Differences'].items()):
        lines += [f"## {key}", '', f"Differing prefixes: {d['Count']:,}.", '', '```text']
        lines += [event(e) for e in d['Events']]
        lines += ['```', '', f"- Library: {belief(d['Library'])}", f"- Tester: {belief(d['Tester'])}",
                  '- Corrected third: ' + '; '.join(belief(o) for o in d['Corrected']),
                  '- Frozen third: ' + '; '.join(belief(o) for o in d['Frozen']), '']
    dest.write_text('\n'.join(lines))
    return data


if __name__ == '__main__':
    import sys
    for arg in sys.argv[1:]:
        source = ROOT / arg
        detail_file(source, source.with_suffix('.md'))
        print(source.with_suffix('.md'))
