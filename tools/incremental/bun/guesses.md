# Guesses

Each entry: what I assumed, what I based it on (a sentence of the four texts, quoted with its file, or nothing), and
how I later found out whether it was right.

## G1 — the general recorder sees what `bun` reads

- **Assumed:** under `--watch` the engine sees the files that `bun test` reads, although
  `shared-part-design-v2.md` says under "What stays open": "Programs that read files without the system's C
  library, such as Go programs and `bun`. The record names them. A program that hides this in an unusual way is
  missed in silence."
- **Basis:** nothing; that sentence says the opposite, or says only that the record names `bun`.
- **Found out:** by a run. A watched run of `bun test tests/t000.test.ts` gave a complete record
  (`"complete": true`) that holds `{"file": "src/lib00.ts"}`, `{"file": "src/lib03.ts"}`,
  `{"link": "src/linked.ts"}`, `{"dir": "src"}` and the other files that `strace -f` shows `bun` opening. The units
  were kept on the next run with the reason "the engine saw its run". So the sentence of the design is out of date
  for this engine, or it means something that I do not see.

## G2 — `--accept "<kind>: <start of the text>"` also takes a directory listing

- **Assumed:** `--accept "dir: <scratch>"` makes the engine not compare the listing of
  `<scratch>`, which ~40 agents change all the time.
- **Basis:** `engine-README.md`: "`--accept <kind>` or `--accept "<kind>: <start of the text>"` accepts such a gap,
  or a fact of the machine that is not to be compared, such as `--accept "host: cpus"`." It names gaps and facts of
  the machine, not listings of directories.
- **Found out:** by runs, with a control. With the option, a new directory made by `mktemp -d` in
  `<scratch>` between two runs left three units kept; the record holds
  `{"accepted": "dir: <scratch>"}`. The same change without the option ran all three again, with the
  reason `{"accepted":"dir: <scratch>"} was accepted, and is nothing`. The match is on the start of the
  text, so the option also accepts `dir: <scratch>/<anything below>`; for paths inside the project the
  record names them relative (`{"dir": "data"}`), so these stay compared.

## G3 — marks made by a child process tell units apart that run side by side

- **Assumed:** where the plug-in runs several test files at once, each in its own process, the marks have to come
  from each unit's own process, not from the plug-in's. So each unit runs as
  `sh -c '[ -e "$MARK/begin/<unit>" ]; bun test …; [ -e "$MARK/end/<unit>" ]'`.
- **Basis:** in part. `engine-contract.md`: "When a process does one unit at a time (a warm worker), it says where a
  unit begins and ends by looking at a path … so what the process and its children used in between is that unit's,
  and the rest is shared. Units that run side by side in one process can't be told apart so". And, for `start`:
  "only from the process that made the unit's begin mark or one below it". No text says that the process that
  makes the marks may be another one than the plug-in's.
- **Found out:** by runs. With 4 units at a time, `show` gives `tests/t000.test.ts` the files `src/lib00.ts` and
  `src/lib03.ts` and no file of another unit, and an edit of `src/lib05.ts` ran exactly the 10 test files that
  import it (log.md, case `edit-import`).

## G4 — test files may run side by side

- **Assumed:** the plug-in may run several test files at once, each in a `bun` process of its own.
- **Basis:** `engine-contract.md`: "Units run beside each other only where the language's own tool would run them
  so". Plain `bun test` runs the files one after another in one process; `bun test --help` (bun 1.4.4) has
  `--parallel` ("Run test files in parallel using N worker processes. Implies --isolate."). Nothing in the texts.
- **Found out:** not found out. Nothing in the engine checks it. A test file that passes only after another one left
  something in the same process would pass under plain `bun test` and fail here, as under `--parallel`.

## G5 — leaving out `older` and `beside` because of `bun test --changed`

- **Assumed:** the plug-in may leave out `older` and `beside`.
- **Basis:** `engine-contract.md`: "A plug-in leaves these two out only if its units ask the same things each time
  for the same inputs, or if the language's own tool keeps such a unit in the same way; its README says which". A
  test file can go by the clock or by random numbers, so the first condition does not hold; I took
  `bun test --changed` ("Only run test files affected by changed files according to git", bun's `--help`) as "the
  language's own tool", which keeps a test on its import graph alone.
- **Found out:** not found out. Whether a flag of the test runner counts as "the language's own tool keeps such a
  unit" is a question of reading.

## G6 — a file that a test writes need not be an output

- **Assumed:** `out/t007.txt`, which `t007` writes, need not be named in `outputs`.
- **Basis:** `engine-contract.md`: "What lies at a path when a unit ends is not what the unit saw (draft 30). A unit
  that found nothing there, and then wrote the file itself, runs again in a watched run, unless its plug-in answers
  for that path." That says what the engine does with such a file, not that it need not be an output.
- **Found out:** by runs. The record of `t007` holds `{"file": "out/t007.txt"}` with the content after the run; an
  edit of the file by hand runs `t007` again, which writes it anew (case 9).
