#!/usr/bin/env python3
# Prints the per-pin outcome of the re-handover rows from an unpacked artifacts directory:
# show.py <results dir>
import json
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
for path in sorted(root.glob('native-*/*/report.json')):
    r = json.loads(path.read_text())
    f = r.get('F', {})
    print('== native', r['row'], r['version'], 'outcome', r['outcome'], 'exit', r.get('exit'), 'alive_at_end', r.get('alive_at_end'))
    if r.get('error'):
        print(r['error'])
    print('  controls', json.dumps(r.get('controls')))
    print('  F', f.get('uuid'), 'first_write_t', f.get('first_write_t'), 'second_write_t', f.get('second_write_t'))
    print('  F before second write', json.dumps(f.get('before_second_write')))
    print('  F after second write', json.dumps(f.get('after_second_write')))
    print('  F stand-in requests after second write', json.dumps(f.get('stand_in_requests_after_second_write')))
    print('  F states total', f.get('states_total'), 'transcript rows of F', r.get('transcript_rows_of_F'))
    print('  debug lines naming F:')
    for line in r.get('debug_lines_naming_F', []):
        print('    ', line[:240])
    print('  FNEW', json.dumps(r.get('FNEW')))
    print('  A', json.dumps(r.get('A')))
for path in sorted(root.glob('bridge-*/*-report.json')):
    r = json.loads(path.read_text())
    s = r.get('summary', {})
    print('== bridge', r['row'], r['version'], 'outcome', r['outcome'], 'waits_not_met', r.get('waits_not_met'))
    if r.get('error'):
        print(r['error'])
    print('  stop', json.dumps(s.get('stop')))
    for name in 'EFGN':
        item = s.get(name)
        if not item:
            continue
        print('  %s %s writes_t=%s answer=%s answers=%d requests_t=%s transcript_rows=%d' % (
            name, item['uuid'], item['writes_t'], json.dumps(item['answer']), item['answer_count'], item['stand_in_requests_t'], item['transcript_rows']))
        print('    story', json.dumps(item['story']))
        print('    journal', json.dumps(item['journal']))
        for line in item['bridge_log']:
            print('    log', line[:300])
        for line in item['claude_debug']:
            print('    debug', line[:240])
    print('  tap', json.dumps(s.get('tap')))
    print('  control_responses', json.dumps(s.get('control_responses')))
    print('  results', json.dumps(s.get('results')))
    print('  inits', json.dumps(s.get('inits')))
