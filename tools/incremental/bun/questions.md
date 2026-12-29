# Questions

Each question is written here word for word as it was sent to the lead, with the time from `date -u`
and what I was doing when it came up. The answer, when it came, is under it.

## Q1 — 2026-12-29T15:50:13Z

**Doing:** writing the first answers of the plug-in; I need the JSON form of the engine's own questions.

> Q1. `engine-README.md` line 60 lists the questions that the engine answers itself: `file`, `link`, `dir`,
> `dir_without`, `others_in`, `tree`, `variable`, `variables`, `arguments`, `program`, `host` and `output`. It
> shows the JSON form of only two of them (`{"file": "lines.txt"}`, `{"output": ["upper", "text"]}`). From a
> record that `show` printed I now know `{"dir": "x"}`, `{"link": "x"}`, `{"variable": "PATH"}`,
> `{"variables": null}`, `{"arguments": null}` and `{"host": "cpus"}`. What is the JSON form of `dir_without`,
> `others_in`, `tree` and `program`, and what does each one answer (for `tree`: names only, or content too; for
> `program`: a name looked up along `PATH`, or a path)?

**Answer (lead, 16:22Z): a hole; the texts never give the forms.** The lead wrote them into `texts/engine-README.md`
(lines 68–72 of my copy): `{"dir_without": ["path", ["name", …]]}`, `{"others_in": ["path", ["name", …]]}`,
`{"tree": "path"}`, `{"program": "name"}`, and one more that the list on line 60 leaves out, `{"on_path": "name"}`.
`tree` gives names, the content of every file and where every link points; `program` the file that `PATH` gives
for a name with its content, `on_path` the same without the content. The list on line 60 calls itself the list
and is short by one.

## Q2 — 2026-12-29T15:50:13Z

**Doing:** deciding how the plug-in says what a unit used.

> Q2. Is the acceptance run `incremental-engine run --store <dir> --root project -- <plug-in>` meant without
> `--watch`? Without `--watch` a record can be used only if my plug-in vouches (`observed_by: "plug-in"`). For a
> `bun test` file I can vouch truthfully only by tracing every system call of `bun` and of the programs it
> starts (for example with `strace -f`), which repeats what the engine's recorder does. Is a plug-in whose
> records are usable only under `--watch` enough, or must it also vouch in an unwatched run?

**Answer (lead, 16:22Z): the texts answer it, in the wrong place.** `engine-README.md`, "Let the engine see what
your units use", last lines: "A run without `--watch` still uses the records of watched runs. If your program does
not vouch for its units, such a run makes results and no record that can be used." So a plug-in whose records are
usable only under `--watch` is enough, and for `bun test` the only honest one. The sentence stands about 270 lines
below "Write a plug-in", where the choice is made. The acceptance line in BRIEF.md came from the lead; it means
`run --watch --give … --store <dir> --root project -- <plug-in>`.

## Q3 — 2026-12-29T15:50:13Z

**Doing:** the first watched runs of three test files; the second run with nothing changed ran all three again.

> Q3. `bun test` lists every directory from `/` down to the project, to look for `package.json`,
> `node_modules`, `tsconfig.json` and the like. Under `--watch` the engine puts each whole listing into the
> record as `{"dir": …}`. One of them is `<scratch>`, where about 40 agents make and remove
> directories all the time, so every test runs again in every run ("`{"dir":"<scratch>"}` was
> 030683a3681e…, and is 33a04abed0e7…"). How does a plug-in say that a unit used a listing only to look for some
> names in it? `parts` with a directory hides all that is below it, which is too much, and `--accept` is
> described only for gaps and facts of the machine. Or is the answer to keep projects out of such directories?

**Answer (lead, 16:22Z): a hole.** There is no word for "the unit used this listing only to look for some names in
it". A unit that listed a directory is kept only while every name in it is the same, or while the client accepts
that listing by its path (`--accept "dir: <scratch>"`, and each record says so). The engine names a path
below the root from the root and a path outside it in full, so such an accept covers only what is above the
project (my G2 control showed that; the lead's first draft of the sentence said otherwise). Written into my copy of
`engine-README.md`, lines 166–169. For measurements, put the project in a directory of one's own that is not
below `$TMPDIR`, and say in the README which of the two was chosen and what it costs.

## Q4 — 2026-12-29T16:08:51Z

**Doing:** the first watched runs of all 100 test files; the 10 that start `node bin/count.js` were not kept.

> Q4. The 10 test files that start `node` are never kept under `--watch`: "its record may miss something:
> moved: /proc/meminfo: its content changed while the work ran, or can not be read". With
> `--accept "moved: /proc/meminfo"` they are kept, but now and then one is not: "its record may miss
> something: signal: one ended a call before the recorder took it, in a process whose handler has no
> SA_RESTART" (4 of 10 in one run, 0 in the next three). (a) Is `--accept "moved: /proc/meminfo"` the
> intended way for a file of the machine that changes by itself, which no text names? (b) Is the `signal` gap one
> that a client may accept, or does it mean that the recorder may really have missed a read? (c) Does the
> plug-in have any part in either, for example by how it starts `bun`?

**Answer (lead, 16:22Z): (a) and (b) are holes**, written into my copy of `engine-README.md`, lines 345–347.
(a) Yes, `--accept "moved: /proc/meminfo"`. `--accept moved` alone leaves each such path a question with the answer
the work got; with the path it is no question at all. No text names the kind `moved`. (b) Do not accept `signal`:
the recorder cannot tell which call it was or whose, so accepting it accepts a wrong keep. Unaccepted it costs that
unit a run; report how many units get it and how often. (c) No part for the plug-in; both are the client's
`--accept` list, and the README names them as conditions of use.

## Q5 — 2026-12-29T16:17:41Z

**Doing:** going through the contract's cases one by one, at case 49.

> Q5. Case 49 of `engine-contract.md` says: "the plug-in says once, for all its units, whether a run replaces
> such an output … (Lean says yes; `Plugin::replaces_unread`, 29 December.)" `Plugin::replaces_unread` is a
> name in Rust. How does a plug-in in another language say it over the messages: a key in the first line
> (`{"plugin": {…, "replaces_unread": true}}`?), and what does the engine take when the plug-in says nothing?
> My plug-in names no output with a path (its only output is a text), so I think the case cannot occur for it;
> is that right?

**Answer (lead, 16:22Z): right, and the contract names a word that this engine does not speak.** The first line
of a plug-in at this build takes only `speaks`, `name`, `version`, `takes`, `numbers`, `askers`, `places` and
`load`, and refuses any other key. `replaces_unread` is in no part of this engine; case 49 belongs to a newer one.
Case 49: "cannot occur, and the word it needs is not in this engine".
