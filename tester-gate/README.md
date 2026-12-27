# Wrong builds of catch-up

Each row of a `run-*.tsv` is one wrong build and the test that must fail on it: id, kind, module, package or test file, test pattern, Go tags, patch.

Run a list from the repository root, after `bun install --frozen-lockfile`:

    bash tester-gate/driver.sh "$PWD" "$PWD/tester-gate/run-rem-k00.tsv"

- A row counts as caught only when its test fails at an assertion of its own. Exit 1 alone is no proof: a filter that matches no test also exits 1.

- `load/` holds the wrong builds of the load runs and the script that proves one.

- `followers-pages/` holds two prototypes for the followers read: `p1` drops a session at or before the cursor before it reads its head, `p12` also stops once the page is full. They measure cost and are not the repair.
