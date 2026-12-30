"""Compare changed copies of the judges and of the lease part, to see that the comparison sees a wrong decision.

  python3 variants.py planted            three wrong changes in a copy of each of the three
  python3 variants.py mutants [FUNCTION...]
                                         every small wrong change in the part's functions that decide who has the role
  python3 variants.py original           both judges as they were before their corrections

All but the last start from the copies that stand in compare/. Each changed copy of the driver stands under variants/
while it is built, and is removed after that.
"""
from pathlib import Path
import os
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).parent.resolve()
COMPARE = ROOT / 'compare'

LIBRARY, TESTER, PART = "library's judge", "tester's judge", 'lease part'
FIRST_ALONE = 'a refusal counts only the first time that it names a new holder'
ANY_EPOCH = '`done` says nobody against any epoch'
LEFT_OUT = 'a read that went out before the epoch was known, and shows it as released, is left out'

# Of whom, what is wrong, in which file, and the text with its change.
PLANTED = [
    (LIBRARY, FIRST_ALONE, 'library.go', [(
        'who != c.who && !(j.passed && c.at.Before(j.passedBy))', 'who != c.who && !j.passed')]),
    (LIBRARY, ANY_EPOCH, 'library.go', [(
        '\t\t\tj.ends(at, c.epoch, nobodyHas)\n\t\t}\n\tcase native.RoleEndResultSuperseded:',
        '\t\t\tj.over, j.who = true, nobodyHas\n\t\t}\n\tcase native.RoleEndResultSuperseded:')]),
    (LIBRARY, LEFT_OUT, 'library.go', [(
        '\tj.names(at, c, a.HolderEpoch, who)\n',
        '\tif who == nobodyHas && a.HolderEpoch == j.top && c.knew != j.top {\n\t\treturn\n\t}\n\tj.names(at, c, a.HolderEpoch, who)\n')]),
    (TESTER, FIRST_ALONE, 'tester.go', [('!c.q.At.Before(k.refusal)', 'k.refusal.IsZero()')]),
    (TESTER, ANY_EPOCH, 'tester.go', [('c.wasOver && c.knew == k.top && k.over && c.q.Epoch <= k.top && k.holder != mineKnown', 'k.over')]),
    (TESTER, LEFT_OUT, 'tester.go', [(
        'case epoch != 0 && epoch == k.top && holder == nobodyKnown:', 'case epoch != 0 && epoch == k.top && holder == nobodyKnown && c.knew != k.top:\n\t\treturn\n\tcase epoch != 0 && epoch == k.top && holder == nobodyKnown:')]),
    (PART, FIRST_ALONE, 'part/lease_judge.go', [('(isNew || l.isLater(t))', '(isNew && l.known.refusal == 0 || l.isLater(t))')]),
    (PART, ANY_EPOCH, 'part/lease_judge.go', [(
        'case live == epoch, l.isEnded(epoch) && l.endedBefore(epoch, t) && t.knew == l.known.epoch && l.isLater(t):', 'case true:')]),
    (PART, LEFT_OUT, 'part/lease_judge.go', [(
        '\tif !counts {\n', '\tif !counts || a.holder.session == "" && !isNoLease && epoch == l.known.epoch && t.knew != epoch {\n')]),
]

def replaced(text, changes, name):
    for old, new in changes:
        if text.count(old) != 1:
            raise SystemExit(f'{name}: the place to change is there {text.count(old)} times')
        text = text.replace(old, new)
    return text


def built(name, scratch, change=lambda directory: None):
    """The driver over the copies in compare/, after a change to them."""
    directory = ROOT / 'variants' / name
    directory.mkdir(parents=True)
    try:
        for source in COMPARE.glob('*.go'):
            if not source.name.endswith('_test.go'):
                text = source.read_text().replace('"thirdcomparison/compare/part"', f'"thirdcomparison/variants/{name}/part"')
                (directory / source.name).write_text(text)
        shutil.copytree(COMPARE / 'part', directory / 'part')
        change(directory)
        binary = Path(scratch) / name
        env = dict(os.environ, GOWORK='off', GOFLAGS=os.environ.get('GOFLAGS', '-p=2 -buildvcs=false'), GOMEMLIMIT='1GiB')
        subprocess.run(['go', 'build', '-o', binary, f'./variants/{name}'], cwd=ROOT, env=env, check=True)
        return binary
    finally:
        shutil.rmtree(directory)


def changes(file, places, name):
    def change(directory):
        path = directory / file
        path.write_text(replaced(path.read_text(), places, name))
    return change


def play(binary, answers, *more):
    """The tables, the kinds of difference with their shortest orders, and the last line."""
    text = subprocess.run([binary, '-answers', str(answers), *more], check=True, capture_output=True, text=True).stdout
    head, _, rest = text.partition(' kinds of first difference.\n')
    kinds = {}
    for block in rest.strip().split('\n\n'):
        if ' (first in ' in block:
            title, _, events = block.partition(' (first in ')
            kinds[title] = events.partition('\n')[2]
    last = text.rstrip().rpartition('\n')[2]
    if not last.startswith('COMPLETE'):
        raise SystemExit(f'{binary}: the run did not come to its end: {last}')
    return head, kinds, last


def planted():
    missed = 0
    with tempfile.TemporaryDirectory() as scratch:
        base = built('base', scratch)
        known = {n: play(base, n)[1] for n in (1, 2, 3)}
        for i, (whose, wrong, file, places) in enumerate(PLANTED):
            binary = built(f'planted{i}', scratch, changes(file, places, f'{whose}: {wrong}'))
            print(f'## {whose}: {wrong}\n')
            for answers in (1, 2, 3):
                _, kinds, _ = play(binary, answers)
                new = {t: e for t, e in kinds.items() if t.startswith(whose + ':') and t not in known[answers]}
                if new:
                    title = min(new, key=lambda t: len(new[t].splitlines()))
                    print(f'Found with {answers} answers, in {len(new)} new kinds of difference. The shortest:\n\n```text\n{title}\n{new[title]}\n```\n')
                    break
            else:
                missed += 1
                print('NOT FOUND with up to 3 answers.\n')
            sys.stdout.flush()
    print(f'COMPLETE: {len(PLANTED)} wrong changes, {len(PLANTED) - missed} found, {missed} missed.')


# What brings the answers to `judges`, and a mail's end to it.
BRINGS = ['answered', 'goes', 'tried', 'forgets', 'canWin', 'holderOf', 'claimAnswerOf', 'readAnswerOf', 'endAnswerOf', 'isDefinite', 'isRefusal', 'isBarred']


def mutants_driver(scratch, *functions):
    """The driver over a part that has every small wrong change in it, one of which can be set."""
    # `judges` with everything that it calls, and nothing of it left out.
    functions = functions or ['judges...', 'mailEnds', *BRINGS]
    def change(directory):
        subprocess.run(['go', 'run', './mutate', directory / 'part', directory / 'part', *functions], cwd=ROOT, check=True,
                       env=dict(os.environ, GOWORK='off', GOFLAGS=os.environ.get('GOFLAGS', '-p=2 -buildvcs=false'), GOMEMLIMIT='1GiB'))
    return built('mutants', scratch, change)


def mutants(*functions):
    with tempfile.TemporaryDirectory() as scratch:
        subprocess.run([mutants_driver(scratch, *functions), '-mutants'], check=True)


def original():
    import refresh

    def change(directory):
        refresh.copy('original', directory)
        path = directory / 'plays.go'
        path.write_text(path.read_text().replace('k.released', 'false'))
    with tempfile.TemporaryDirectory() as scratch:
        head, kinds, last = play(built('original', scratch, change), 3)
        print(head.rpartition('\n\n')[0] + '\n')
        for title, events in kinds.items():
            if title.startswith((LIBRARY + ':', TESTER + ':')):
                print(f'```text\n{title}\n{events}\n```\n')
        print(last)


if __name__ == '__main__':
    match sys.argv[1:]:
        case ['planted']:
            planted()
        case ['mutants', *functions]:
            mutants(*functions)
        case ['original']:
            original()
        case _:
            raise SystemExit(__doc__)
