s=open('join50/body-live.md').read(); H='95fb237fba90d3483f9d7ae839fc6366c3204950'
def r(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a[:80]); s=s.replace(a,b)
r('- This is the first of two builds. It reads','''- Where one edit sets a heading's id and holds a text that waits for somebody else's edit, the next version names the writer of that text, also when the writer has closed the page before the text appears. `main` names the writer of a waiting text in a row of its own; here both parts share one row, and the row names the writer too. A text that was refused before it was stored gives no name.
- This is the first of two builds. It reads''')
r("Six commits follow it, up to the head `82ea9f21`. They split","Six commits follow it, up to `82ea9f21`, then two merges of `main`, one commit for the name of a writer, and one for a test. The six split")
r('- **The page of kept edits after a refusal and a Discard:**','''- **The merge with #17319**, which changed how a waiting edit carries the name of its writer: @DOCS@ At `95fb237f` too: [dead code](https://github.com/cybermonklabs/legion/actions/runs/53309733208), [vet with and without the test hooks](https://github.com/cybermonklabs/legion/actions/runs/53309756515), [formatting, the production build and the API description](https://github.com/cybermonklabs/legion/actions/runs/53309775760), [page tests and types](https://github.com/cybermonklabs/legion/actions/runs/53309790874).
- **The page of kept edits after a refusal and a Discard:**''')
r('The page tests, the editor tests, the type checks and the lint are [green at the head](','The page tests, the editor tests, the type checks and the lint are [green at `82ea9f21`](')
r('at `e615a3136c2357369e8c4eda4c503356bac2716d`.',f'at `{H}`.')
r('the files it names are in the table, or are tests, migrations, module files and documents.',f'the files it names are in the table, or are tests, migrations, module files and documents. From there to `{H}`, the same search, with `AppendGuardedUpdate` added: it names the program files of the merge, tests, and one migration of `main` that touches only the project keys of the two tables.')
D=open('join52/docs-result.txt').read().strip(); r('@DOCS@',D)
assert '@' not in D
open('join52/body-new.md','w').write(s)
