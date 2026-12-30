from pathlib import Path
import hashlib
import re

ROOT = Path(__file__).parent
COMPARE = ROOT / 'compare'
LIBRARY = Path('/legion/scratch/tmp/infra9024-r12.Vz7asB/end2/packages/envoy/nativeclient/judge_test.go')
TESTER = Path('/legion/scratch/tmp/t9024/plan360/endings/late/late_orders_test.go')


def declaration(source, name):
    match = re.search(r'(?m)^(?:type ' + re.escape(name) + r'\b|func (?:\([^\n]+\) )?' + re.escape(name) + r'\()', source)
    if not match:
        raise ValueError(name)
    start = match.start()
    pos = source.index('{', match.end()) + 1
    depth = 1
    while depth:
        depth += (source[pos] == '{') - (source[pos] == '}')
        pos += 1
    return source[start:pos] + '\n'


def refresh(label):
    library = LIBRARY.read_text()
    tester = TESTER.read_text()
    lib_names = ['holderName', 'roleCall', 'outgoing', 'knowledge', 'hostWish', 'series', 'judge',
                 'lives', 'wants', 'isOther', 'isSibling', 'endsCall', 'againPause', 'losesLease',
                 'names', 'ends', 'lookAnswered', 'isBarred', 'restores', 'isToldToWait',
                 'mailAnswered', 'claimAnswered', 'held', 'leavesOpen', 'refused', 'nameOf']
    tester_names = ['known', 'lateHolder', 'names', 'ends', 'takes']
    if re.search(r'func refusedFor\(', tester):
        tester_names.insert(2, 'refusedFor')
    lib_preamble = (COMPARE / 'library.go').read_text().split('type holderName', 1)[0]
    test_preamble = (COMPARE / 'tester.go').read_text().split('type known', 1)[0]
    if 'unseenKnown' in tester and 'unseenKnown=' not in test_preamble:
        test_preamble += '\nconst unseenKnown="hidden"\n'
    # lateCall fields are inputs captured at send time, not judge decisions.
    fields = declaration(tester, 'lateCall')
    if 'wasOver' in fields and 'wasOver bool' not in test_preamble:
        test_preamble = test_preamble.replace('raw []byte}', 'raw []byte;wasOver bool}')
    if 'nameless' in fields and 'nameless bool' not in test_preamble:
        test_preamble = test_preamble.replace('wasOver bool}', 'wasOver bool;nameless bool}')
    if 'type holderFact' in library:
        lib_names.insert(0, 'holderFact')
    test_body = '\n'.join(declaration(tester, name) for name in tester_names)
    test_body = test_body.replace('time.Now()', 'answerClock')
    (COMPARE / 'library.go').write_text(lib_preamble + '\n'.join(declaration(library, name) for name in lib_names))
    (COMPARE / 'tester.go').write_text(test_preamble + test_body)
    (COMPARE / f'library.{label}.txt').write_text(library)
    (COMPARE / f'tester.{label}.txt').write_text(tester)
    for name, text in [('library', library), ('tester', tester)]:
        print(f'{name}.{label}.txt {hashlib.sha256(text.encode()).hexdigest()}')


if __name__ == '__main__':
    import sys
    refresh(sys.argv[1] if len(sys.argv) > 1 else 'newest')
