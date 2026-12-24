import pathlib, sys

sb = pathlib.Path('/legion/scratch/tmp/sb24')
head, size, count, seconds = sys.argv[1:5]
old_head = '2e8c04a15b2ba814f1004655394f38d734f91a2f'
text = (sb / 'body-live10.md').read_text()


def swap(old, new, n=1):
    global text
    found = text.count(old)
    if found != n:
        sys.exit(f'{found} matches, want {n}: {old[:90]!r}')
    text = text.replace(old, new)


swap("A round whose read can keep the pod reads in a keep-only probe instead: the probe keeps the pod or logs the cache wait when its read ends first, and drops the read and asks for a walk when the cache turns ready first, so the decision comes within two minutes of the cache clearing.",
     "A round whose read can keep the pod reads in a keep-only probe instead, which tells the controller once when it finds the bound passed under the hold: a read that ends first keeps the pod, or has the probe check the cache again and ask for a walk if it is ready; a cache that turns ready first has the probe drop the read and ask for a walk, so the decision comes within two minutes of the cache clearing. A keep whose record the store refuses leaves the round open.")
swap("A role started in an open round's pod is sent the round's open by the next pass and asked by the pass after it,",
     "A role started in an open round's pod is sent the round's open by the next pass, a walk that holds the round included, and asked by the pass after it,")
swap("564 daemon tests", f"{count} daemon tests")
swap('the rows under "Ruling at be6e937f" among them;', 'the rows under "Findings at 2e8c04a1" and "Ruling at be6e937f" among them;')
swap('Each row under "Ruling at be6e937f" fails under its named mutant of this head\'s code.',
     'Each row under "Findings at 2e8c04a1" fails under its named mutant of this head\'s code, as each under "Ruling at be6e937f" did of its own.')
swap('the cache hold, the probe and the joins are shown by the unit rows under "Ruling at be6e937f", as the architect ruled.',
     'the cache hold, the probe and the joins are shown by the unit rows under "Findings at 2e8c04a1" and "Ruling at be6e937f", as the architect ruled. The tester runs the probe rows with `-count=20` at this head.')
swap('**Size:** 82 files changed, 8435 insertions(+), 433 deletions(-)', f'**Size:** {size}')
swap('| Ask-only pass (`podUpdateAskPass` → `settlePodUpdateAsks`) |',
     '| Walk that holds an open round (`reconcileIssuePodUpdate` → `askOpenRound`: unread or pending drift, two pods, a decided answer) | Does not apply: asks only, with `UnreadUpdateTask` before the mark. | `askRound`, as for the walk. | Does not apply: asks only; `roundOver` skips an ended round, and the join checks the end\'s mark under its lock. | The walk\'s check above, under the same turn. |\n| Ask-only pass (`podUpdateAskPass` → `settlePodUpdateAsks`) |')
swap("-run '^(<564 tests>)$'\n# ok 608.7 s:", f"-run '^(<{count} tests>)$'\n# ok {seconds} s:")
swap('The controls under "Ruling at be6e937f" ran in the same pod, each through `go test -overlay`.',
     'The controls under "Findings at 2e8c04a1" ran in the same pod at this head\'s tree, each through `go test -overlay`, with `GOGC=40` after the pod\'s memory guard stopped a first compile.')
swap('The findings at `b323e1c0`, `5571bd10`, `f89a7097` and `be6e937f` are top-level comments, answered by `5571bd10`, `f89a7097`, `c7862518` and this push;',
     'The findings at `b323e1c0`, `5571bd10`, `f89a7097`, `be6e937f` and `2e8c04a1` are top-level comments, answered by `5571bd10`, `f89a7097`, `c7862518`, `2e8c04a1` and this push;')
swap(old_head, head, text.count(old_head))
swap('### Ruling at be6e937f\n', (sb / 'section-2e8c.md').read_text() + '\n### Ruling at be6e937f\n')
if 'BUSY_ROWS' in text:
    sys.exit('a placeholder is left')
(sb / 'body-new9.md').write_text(text)
print('written', len(text))
