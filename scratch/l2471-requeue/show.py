#!/usr/bin/env python3
# Prints each repeat's sign, verdict and sequence from an unpacked artifacts directory:
# show.py <results dir> [--brief]
import json
import pathlib
import sys


def who(entry):
    names = (['F'] if entry.get('names_F') else []) + entry.get('others', [])
    return '[' + ','.join(names) + ']' if names else ''


def fmt(entry):
    src = entry['src']
    if src == 'model':
        return 'model request, %d messages, markers %s, last %s%s' % (entry['messages'], entry['markers_any'], entry['markers_last'], ' HOLDS F' if entry['names_F'] else '')
    if src == 'hook':
        return 'hook %s%s%s %s' % (entry['phase'], ' again' if entry.get('again') else '', ' ' + entry['answer'] if entry.get('answer') else '', who(entry))
    if src == 'driver':
        return 'driver: ' + entry['what']
    line = entry['line']
    if src == 'stdin':
        if line.get('type') == 'control_request':
            return 'stdin control_request %s %s' % (line.get('request_id'), json.dumps(line.get('request')))
        return 'stdin %s %s %s' % (line.get('type'), line.get('uuid'), who(entry))
    kind = line.get('type')
    if src == 'transcript':
        bits = [kind] + [str(line[k]) for k in ('operation', 'reason', 'commandUuid', 'uuid') if line.get(k)]
        if line.get('content'):
            bits.append(json.dumps(line['content'])[:120])
        if line.get('attachment'):
            bits.append(json.dumps(line['attachment'])[:120])
        return 'transcript #%d %s' % (entry['n'], ' '.join(bits))
    if kind == 'command_lifecycle':
        return 'lifecycle %s %s' % (line.get('state'), who(entry))
    if kind == 'result':
        return 'result %s num_turns=%s errors=%s terminal=%s names %s' % (line.get('subtype'), line.get('num_turns'), line.get('errors'), line.get('terminal_reason'), who(entry))
    if kind == 'system' and line.get('subtype') == 'init':
        return 'init ' + who(entry)
    if kind == 'user':
        return 'echo isReplay=%s %s' % (line.get('isReplay'), who(entry))
    if kind == 'control_response':
        return 'control_response ' + json.dumps(line.get('response'))[:200]
    return '%s %s %s %s' % (kind, line.get('subtype', ''), json.dumps({k: v for k, v in line.items() if k in ('prompt_submit_outcome', 'content', 'output')})[:200], who(entry))


def show(label, r, brief):
    v = r.get('verdict') or {}
    print('== %s %s %s r%s outcome %s%s' % (label, r.get('case'), r.get('version'), r.get('repeat'), r.get('outcome'), ' waits_not_met ' + json.dumps(r['waits_not_met']) if r.get('waits_not_met') else ''))
    if r.get('error'):
        print(r['error'])
    sign = r.get('sign')
    print('  F', (r.get('F') or {}).get('uuid') if isinstance(r.get('F'), dict) else r.get('F'), 'sign', None if sign is None else '%s at t=%s' % (sign['kind'], r.get('sign_t')))
    print('  verdict sign_seen=%s reference=%s at t=%s ran_later=%s evidence=%s' % (v.get('sign_seen'), v.get('reference'), r.get('ref_t'), v.get('ran_later'), json.dumps(v.get('evidence'))))
    print('  after the reference: settled=%s near_ref=%s other_rows=%s written_again=%s' % (json.dumps(v.get('settled')), json.dumps(v.get('near_ref')), json.dumps(v.get('other_rows')),
                                                                                             json.dumps(v.get('written_again_after_ref'))))
    if r.get('stop_answer'):
        print('  stop answer', json.dumps({k: r['stop_answer'].get(k) for k in r['stop_answer'] if k not in ('sent', 'mono')}))
    for key in ('A', 'F', 'N1', 'N2'):
        item = r.get(key)
        if isinstance(item, dict) and 'answers' in item:
            print('  %s writes_t=%s answers=%s journal=%s' % (key, item.get('writes_t'), json.dumps(item.get('answers')), json.dumps(item.get('journal'))))
    if brief:
        return
    for entry in r.get('timeline', []):
        print('    %+8.3f %-10s %s' % (entry['t'], entry['src'], fmt(entry)))
    for line in r.get('debug_lines', []) + r.get('claude_debug_cuts', []):
        print('    debug', line[:300])


def table(label, r):
    """One line per repeat: what Claude Code said of F, and the verdict after the reference."""
    v = r.get('verdict') or {}
    lines = r.get('timeline', [])
    f_states = ['%s %+.3f' % (e['line'].get('state'), e['t']) for e in lines if e['src'] == 'stdout' and e['line'].get('type') == 'command_lifecycle' and e['names_F']]
    f_results = ['%s/%s/%s %+.3f' % (e['line'].get('subtype'), e['line'].get('num_turns'), (e['line'].get('errors') or [''])[0][:12], e['t'])
                 for e in lines if e['src'] == 'stdout' and e['line'].get('type') == 'result' and e['names_F']]
    echoes = ['%+.3f' % e['t'] for e in lines if e['src'] == 'stdout' and e['line'].get('type') == 'user' and e['names_F']]
    ref_t = r.get('ref_t')
    models = [e for e in lines if e['src'] == 'model']
    after = [e for e in models if ref_t is not None and e['t'] > ref_t]
    print('%s | %s | %s | r%s | sign %s | ref %s | F states %s | F results %s | F echoes %s | model requests %d, after ref %d, holding F after ref %d | ran later %s | evidence %s' % (
        label, r.get('case'), r.get('version'), r.get('repeat'), r.get('sign_t'), ref_t, f_states, f_results, echoes, len(models), len(after),
        sum(1 for e in after if e['names_F']), v.get('ran_later'), [e['what'] for e in v.get('evidence', [])]))


def main():
    root = pathlib.Path(sys.argv[1])
    brief = '--brief' in sys.argv
    out = table if '--table' in sys.argv else (lambda label, r: show(label, r, brief))
    for path in sorted(root.glob('native-*/*/report.json')):
        out('native', json.loads(path.read_text()))
    for path in sorted(root.glob('bridge-*/*-report.json')):
        out('bridge', json.loads(path.read_text()))


if __name__ == '__main__':
    main()
