# The engine

`incremental-engine` runs a piece of work again only when something that it used changed.
It knows no language.
A plug-in, which is a program in any language, tells it what work there is, does the work and answers questions about it.

`src/message.rs` defines every message, and `examples/toy.py` is a whole plug-in of 70 lines.
Try it:

```sh
mkdir project && printf 'one\ntwo\n' > project/lines.txt
cargo run -- run --store store --root project -- "$PWD/examples/toy.py"
```

## Write a plug-in

The engine starts your program in the root of the project and talks to it over standard input and output, one line of JSON for each message.
Your program first says which plug-in it is:

```json
{"plugin": {"speaks": 1, "name": "toy", "version": "1"}}
```

Change `version` when an old record can no longer be compared with a new one.
Then your program answers two requests until its input ends.

### `answer`: what is so today?

```json
{"answer": {"asker": null, "questions": [{"own": ["line", "1"]}], "values": []}}
{"answers": ["one"]}
```

An answer is a text, `false` where nothing is there, or `null` where you do not know.
The engine only compares it, so a digest will do.
`null` never equals anything, so it makes the unit run.
If the answer is a list or a set, its text must change when an item comes, goes or moves.

Four questions exist for every language:

- `{"units": null}`: the units of work, and what each needs from other units.
  Give them as a value: `{"value": [{"unit": "upper"}, {"unit": "count", "needs": ["upper"]}]}`.
  For a unit with `"makes": true` the engine asks `{"units": "<its name>"}` once it is settled.

- `{"asks": "upper"}`: which questions are known to matter before this unit runs, and whether they are all: `{"value": {"asks": [{"file": "lines.txt"}], "complete": true}}`.

- `{"may_keep": "upper"}`: may this unit be kept at all?
  Give any text if it may, and `null` if not.
  The engine asks this on every attempt.

- `{"own": ["<kind>", "<of what>"]}`: your own questions.
  Name them by what they ask, not by who asks or how you came to them.

The engine itself answers `file`, `dir`, `tree`, `variable`, `program` and `output`.

You can say more than the answer:

- `{"answer": "one", "rests_on": [{"file": "lines.txt"}], "complete": true}`: the engine keeps the answer, and next time asks only what it rests on.
  Say `complete` only if the list also names the directory or the list that you looked through, and what you looked for and did not find.

- `"value"`: anything that you want back.
  The engine keeps it with the answer.

- `{"first": [{"own": ["package", "p"]}]}`: you need the values of these questions first.
  The engine finds them and asks again, with the values in `values`.

- `{"by_asker": true}`: the answer depends on who asks.
  The engine then asks once for each `asker` that your units name.

To share a long list, make it a question of its own.
If 9,700 declarations rest on 63 packages, let "declaration F of package P" rest on "package P", and only "package P" on its files.

### `run`: do this work

```json
{"run": {"units": ["count"], "jobs": 8}}
{"ran": {"unit": "count", "ended": "done", "outputs": {"count": {"text": "2"}}, "asked": [{"output": ["upper", "text"]}], "complete": true}}
"done"
```

Write one `ran` line for each unit as soon as it ends, and then `"done"`.

- `ended` is `done`, `failed`, or `not_run` if another unit ended the process first.

- `asked` holds each question that the run asked, with the answer that the run got: `[question, answer]`.
  A question that the engine answers can stand alone.

- `complete` says that nothing is missing from `asked`.
  Without it, the result is never used again.
  Give a text instead of `true` to say what is missing.

- `shared` names a `{"shared": {"name": "…", "asked": […]}}` line: questions of the start-up of one process, which count for each unit in it.

- `after` names units of the same process whose traces this one used.
  All that they asked counts for it too.

- A `{"facts": [[question, answer], …]}` line gives facts that `asked` can name by number, from 0 on in one `run`.

## If something else holds the order

A build tool that decides the order itself calls `incremental-engine host` and writes the `Host` lines of `src/message.rs`.
It asks which units hold, runs the others, and says what they did in the same `ran` lines.
