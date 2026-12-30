"""Take the two judges, and copy the part that works out who holds the role.

  python3 refresh.py take LABEL     read both judges' files into captures/*.LABEL.txt
  python3 refresh.py copy LABEL DIR write DIR/library.go and DIR/tester.go from those captures
  python3 refresh.py since LABEL    say which copied declarations differ now from the capture
"""
from pathlib import Path
import hashlib
import re
import sys

ROOT = Path(__file__).parent
SOURCES = {
    'library': Path('/legion/scratch/tmp/infra9024-r12.Vz7asB/end2/packages/envoy/nativeclient/judge_test.go'),
    'tester': Path('/legion/scratch/tmp/t9024/plan360/endings/late/late_orders_test.go'),
}

# The lease's part of the library. Its files are taken whole, so nothing of its decisions is copied by hand.
PART = Path('/legion/scratch/tmp/infra9024-r12.Vz7asB/leasepart/packages/envoy/nativeclient')
PART_FILES = ['lease.go', 'lease_judge.go', 'lease_events.go', 'lease_due.go']

# The types, and where an answer comes in. Each method and function that these call is copied too, except the two that
# keep the judge's own record of a play.
RECORDS = ['sees', 'notes']
LIBRARY = ['holderName', 'roleCall', 'outgoing', 'knowledge', 'hostWish', 'series', 'judge',
           'lives', 'mailAnswered', 'lookAnswered', 'claimAnswered', 'nameOf']
TESTER = ['known', 'lateHolder', 'refusedFor', 'takes']

LIBRARY_HEAD = '''// Written by refresh.py from captures/library.%s.txt. Each declaration below is that file's own text.
package main

import (
\t"cmp"
\t"encoding/json"
\t"slices"
\t"time"

\tnative "thirdcomparison/compare/wire"
)

var (
\tnotNamed    = holderName{}
\tnobodyHas   = holderName{session: "nobody"}
\tsomebodyHas = holderName{session: "somebody"}

\tcountsNamedEpochs = true
)

const (
\thearsHeld    = "held"
\thearsLost    = "lost"
\thearsPending = "pending"
\tjudgedSlack  = 250 * time.Millisecond
\tplaceLasts   = 5 * time.Second
\twordIsDue    = 5*time.Second + judgedSlack
\treleaseIsDue = 40 * time.Second
\trepeatIsDue  = 36 * time.Second
)

// The judge's own record of a play says nothing of who holds the role, so it is not kept here.
func (j *judge) sees(string)                     {}
func (j *judge) notes(time.Time, string, ...any) {}

'''

TESTER_HEAD = '''// Written by refresh.py from captures/tester.%s.txt. Each declaration below is that file's own text, with
// time.Now() replaced by answerClock.
package main

import (
\t"slices"
\t"strings"
\t"testing"
\t"time"

\tnative "thirdcomparison/compare/wire"
)

const (
\tmySession   = "self"
\tmyProcess   = "process"
\tnobodyKnown = "nobody"
\tmineKnown   = mySession
\tagainKnown  = "nobody, and the library may claim again"
\ttwinKnown   = "another process of the session"
\tunseenKnown = "a session that this one may not see"
)

type request struct {
\tVerb  string
\tAt    time.Time
\tEpoch uint64
}

// lateCall has the fields that known.takes reads.
type lateCall struct {
\tq       request
\tknew    uint64
\tholder  string
\traw     []byte
\twasOver bool
}

var answerClock time.Time

'''


def declaration(source, name):
    match = re.search(r'(?m)^(?:type ' + re.escape(name) + r'\b|func (?:\([^\n]+\) )?' + re.escape(name) + r'\()', source)
    if not match:
        raise KeyError(name)
    line = source.index('\n', match.start())
    # It goes on to the closing brace, unless its first line is all of it.
    end = source.index('\n}\n', match.start()) + 3 if source[line - 1] == '{' else line + 1
    return source[match.start():end]


def declarations(judge, source):
    out = {}
    names = list({'library': LIBRARY, 'tester': TESTER}[judge])
    for name in names:
        try:
            out[name] = declaration(source, name)
        except KeyError:
            out[name] = None
            continue
        words = dict.fromkeys(re.findall(r'(?<![\w.])\w+\b', out[name]))
        # The heads have their own form of a type that needs less than the file's.
        names += [w for w in words if w not in names and re.search(r'(?m)^type ' + w + r'\b', source) and f'type {w} ' not in LIBRARY_HEAD + TESTER_HEAD]
        if out[name].startswith('func'):
            called = re.findall(r'(?<![\w.])(?:[jk]\.)?(\w+)\(', out[name]) + re.findall(r'(?<![\w.])[jk]\.(\w+)\b', out[name])
            names += [c for c in dict.fromkeys(called) if c not in names and c not in RECORDS and
                      re.search(r'(?m)^func (?:\([^\n]+\) )?' + c + r'\(', source)]
    return out


def copied(judge, source):
    parts = [d for d in declarations(judge, source).values() if d]
    if judge == 'library':
        # These stand in the head, so a new value of one of them would go unseen.
        for name, value in re.findall(r'(?m)^\t(\w+) += (.*)$', LIBRARY_HEAD[LIBRARY_HEAD.index('const ('):]):
            if not re.search(r'(?m)^\t' + name + r' += ' + re.escape(value) + '$', source):
                raise SystemExit(f'the library judge has another value of {name} than {value}')
    text = '\n'.join(parts)
    return text.replace('time.Now()', 'answerClock') if judge == 'tester' else text


def copy_part(label, directory):
    directory.mkdir(parents=True, exist_ok=True)
    for name in PART_FILES:
        text = (ROOT / 'captures' / f'part.{label}' / name).read_text()
        text = text.replace('package nativeclient\n', f'// Written by refresh.py from captures/part.{label}/{name}. Only the package and one import differ.\npackage part\n', 1)
        (directory / name).write_text(text.replace('"github.com/sjawhar/envoy/listenerwire/native"', 'native "thirdcomparison/compare/wire"'))


def note_state(label, directory):
    """The first characters of each file's SHA-256, which every result names."""
    files = [(judge, capture(judge, label)) for judge in SOURCES]
    files += [(f'part/{name}', ROOT / 'captures' / f'part.{label}' / name) for name in PART_FILES]
    text = ', '.join(f'{name} {hashlib.sha256(path.read_bytes()).hexdigest()[:12]}' for name, path in files if path.exists())
    (directory / 'state.go').write_text(f'// Written by refresh.py.\npackage main\n\nconst state = "{text}"\n')


def capture(judge, label):
    return ROOT / 'captures' / f'{judge}.{label}.txt'


def copy(label, directory):
    directory.mkdir(parents=True, exist_ok=True)
    for judge, head in [('library', LIBRARY_HEAD), ('tester', TESTER_HEAD)]:
        text = copied(judge, capture(judge, label).read_text())
        for package in ('cmp', 'slices'):
            if f'{package}.' not in text:
                head = head.replace(f'\t"{package}"\n', '')
        (directory / f'{judge}.go').write_text(head % label + text)


def main(what, label, *rest):
    if what == 'take':
        for judge, path in SOURCES.items():
            text = path.read_text()
            capture(judge, label).write_text(text)
            print(hashlib.sha256(text.encode()).hexdigest(), judge, path)
        kept = ROOT / 'captures' / f'part.{label}'
        kept.mkdir(exist_ok=True)
        for name in PART_FILES:
            text = (PART / name).read_text()
            (kept / name).write_text(text)
            print(hashlib.sha256(text.encode()).hexdigest(), 'part', PART / name)
        # The tester's scripts are only built with its judge, for the fidelity test.
        capture('tester-scripts', label).write_text(SOURCES['tester'].with_name('late_scripts_test.go').read_text())
    elif what == 'copy':
        copy(label, Path(rest[0]))
        copy_part(label, Path(rest[0]) / 'part')
        note_state(label, Path(rest[0]))
    elif what == 'since':
        for judge, path in SOURCES.items():
            then, now = declarations(judge, capture(judge, label).read_text()), declarations(judge, path.read_text())
            changed = [name for name in then if then[name] != now[name]]
            print(judge, hashlib.sha256(path.read_bytes()).hexdigest()[:12], 'changed since:', changed or 'none of the copied declarations')
        changed = [name for name in PART_FILES if (PART / name).read_text() != (ROOT / 'captures' / f'part.{label}' / name).read_text()]
        print('part', 'changed since:', changed or 'none of its files')
    else:
        raise SystemExit(__doc__)


if __name__ == '__main__':
    main(*sys.argv[1:])
