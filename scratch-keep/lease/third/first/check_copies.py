from pathlib import Path
import sys
import hashlib
from refresh import declaration

root = Path(__file__).parent
label = sys.argv[1] if len(sys.argv) > 1 else 'original'
p = root / 'compare'
lib_source = (p / f'library.{label}.txt').read_text()
test_source = (p / f'tester.{label}.txt').read_text()
lib_copy = (p / 'library.go').read_text()
test_copy = (p / 'tester.go').read_text()
lib_methods = ['lives', 'wants', 'isOther', 'isSibling', 'endsCall', 'againPause', 'losesLease',
               'names', 'ends', 'lookAnswered', 'isBarred', 'restores', 'isToldToWait',
               'mailAnswered', 'claimAnswered', 'held', 'leavesOpen', 'refused', 'nameOf']
test_methods = ['lateHolder', 'names', 'ends', 'takes']
if 'func refusedFor(' in test_source:
    test_methods.append('refusedFor')
for method in lib_methods:
    if declaration(lib_source, method) != declaration(lib_copy, method):
        raise SystemExit(f'library decision changed: {method}')
for method in test_methods:
    if declaration(test_source, method).replace('time.Now()', 'answerClock') != declaration(test_copy, method):
        raise SystemExit(f'tester decision changed: {method}')
print(f'{len(lib_methods)} library methods exact; {len(test_methods)} tester methods exact except injected time.Now clock')
frozen = (root / 'holder.frozen.go').read_bytes()
live = (root / 'holder.go').read_bytes()
digest = hashlib.sha256(frozen).hexdigest()
assert live == frozen, 'phase-1 holder.go changed after freeze'
assert (root / 'frozen.txt').read_text().split()[0] == digest, 'frozen checksum changed'
print(f'phase-1 files identical; SHA256 {digest}')
