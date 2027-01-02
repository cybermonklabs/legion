# The engine

`incremental-engine` runs a piece of work again only when something that it used changed.
It knows no language.
A plug-in, which is a program in any language, tells it what work there is, does the work and answers questions about it.

`src/message.rs` defines every message, and `examples/toy.rs` is a whole small plug-in, which uses nothing of the engine but its messages.
Try it:

```sh
mkdir project && printf 'one\ntwo\n' > project/lines.txt
cargo build
target/debug/incremental-engine run --store store --root project -- "$PWD/target/debug/toy-plugin"
```

## Write a plug-in

The engine starts your program in the root of the project and talks to it over standard input and output, one line of JSON for each message.
Your program first says which plug-in it is:

```json
{"plugin": {"speaks": 3, "name": "toy", "version": "1"}}
```

Change `version` when your program does the work in another way or names its questions in another way.
Nothing that another version made is used, so with a new version every unit runs once more.

Where a repair touches only some units, leave `version` as it is and name what your program hears or checks now and did not before:

```json
{"plugin": {"speaks": 3, "name": "toy", "version": "1", "abilities": [
  {"name": "compares-the-bytes-read", "lacks": "an earlier version could miss a change of a file after a unit read it",
   "concerns": [{"asked": "{\"own\":[\"opens\",", "answered": "to read: yes"}]}]}}
```

Each record says with which abilities it was made, by their names, and one from before says none.
A record that was made without an ability is not used where the ability concerns it: the unit runs once more, and its reason is what `lacks` says.
An ability concerns a record with a question that fits one of `concerns` with its answer.
`asked` is how the question begins as JSON, `has` is a text somewhere in that JSON, and `answered` is how the answer begins.
What you leave out fits everything, so `{}` fits every record, and an empty list fits none.
All other units stay kept, and the engine asks your program nothing for this.
At the end the run says in one line how many units started once more, and why.
A program that does not name an ability uses the records that were made with it as before.
Everyone who works in a store has to change over to the new version: an older one that still runs there keeps what it did wrong, and puts those results back.

Never give a name a second meaning, and take it out of the list only with a new `version`.
Where you can't say exactly which records an ability concerns, name too many: a unit that runs once more costs time, and a record that is kept wrongly stays wrong.
With `"observed_by": "engine"` an ability concerns only the units whose run the engine observed.
The recorder's own abilities have that, and the engine adds them to yours (`ABILITIES` in `observer/src/lib.rs`).
Then your program answers two requests until its input ends.
The engine waits for each answer as long as it takes.

### `answer`: what is so today?

```json
{"answer": {"asker": null, "questions": [{"own": ["line", "1"]}], "values": []}}
{"answers": ["one"]}
```

An answer is a text, `false` where nothing is there, or `null` where you do not know.
The engine only compares it, so a digest will do.
`null` never equals anything, so it makes the unit run.
If the answer is a list or a set, its text must change when an item comes, goes or moves.
Files can change between two `answer` requests, so look again each time and keep nothing that you read before, unless your program loads the project ([A program that loads the project](#a-program-that-loads-the-project)).

Four questions exist for every language:

- `{"units": null}`: the units of work, and what each needs from other units.
  Give them as a value: `{"value": [{"unit": "upper"}, {"unit": "count", "needs": ["upper"]}]}`.
  For a unit with `"makes": true` the engine asks `{"units": "<its name>"}` once it is settled.
  A unit that needs such a one waits for all that it makes too, and does not run where one of those failed.
  With `"needed_alone": true` beside it, such a unit waits only until those are listed, and names each of them that it needs.
  Use this if running a unit decides which units there are or what they need.
  A unit can say where its run, or a run of the units that it makes, can write or remove something beyond the outputs of its results, as outputs are named: `"writes": ["out/new.txt"]`.
  Do so for a unit that never ran, and for one that makes others and removes the outputs of those that it no longer makes.
  A unit that read there is then decided after it, unless the two wait for each other, and a status says that it waits for it; without `writes`, nobody waits for a unit that never ran.
  A unit can also come after others without needing them: `"after": ["cut"]`. It is then decided once `cut` is settled, as with `needs`, after whatever end and what that end removed, but a failure of `cut` keeps nothing from it, a status does not say that it waits for `cut`, and an order that would close a circle is dropped with a note.
  The engine asks for all units when it starts and again when everything ran, and not in between.

  A unit whose run can take another way each time, such as a test that goes by the clock, can say `"older": 10`.
  It then rests on what its last 10 runs with a complete record asked.
  The record of its next run also holds each question that they asked and this run did not, with today's answer and with how many runs ago it was asked last.
  Such a question makes the unit run when its answer changes, as a question of the run does, and it goes away after 10 runs that did not ask it.
  An earlier record holds only if it has all these questions too, so after a step back to an earlier state the unit can run once more than without the word.
  So use no name between the marks that is new in each run, such as a directory with a random name: that nothing was there is a question too, no earlier record has it, and then every step back runs the unit.
  Without the word, a unit rests only on what the run of its record asked.

  A record that is gone takes no question away, because each later one has what it carries.
  If the file of a unit's last run is damaged, the engine can't know what that run asked, and each unit with the word runs that has no later record.
  If somebody removes that file, or lets `collect --drop-refused` remove it, nothing is left of the run, and the unit is decided as if it had not been.
  A result can hold then that did not hold before.
  So never remove single files of `records` by hand: remove a whole store or nothing of it, and make it smaller with `collect`.
  Say what your own questions rest on: the engine asks a carried one before and after the run, and if nobody can tell whether it changed meanwhile, the record holds for nothing.

- `{"asks": "upper"}`: which questions are known to matter before this unit runs, and whether they are all: `{"value": {"asks": [{"file": "lines.txt"}], "complete": true}}`.

- `{"may_keep": "upper"}`: may this unit be kept at all?
  Give a text that stays the same, such as `"yes"`, if it may, and `null` if not.
  The engine asks this on every attempt.

- `{"own": ["<kind>", "<of what>"]}`: your own questions.
  Name them by what they ask, not by who asks or how you came to them.

The engine itself answers these questions.
Any of them can also be `null`, and every one about a path is `false` where nothing is there, `not readable` where nobody lets this user get there, and `no directory` where the path leads through a file.
What is there and may not be read is `not readable: ` with what it is, its number, its size and the time of its last change, since nobody can say what it holds.

- `{"file": "data.txt"}`: the SHA-256 of the content in hex, with ` x` after it if its owner may execute the file; for anything but a regular file, what it is, such as `directory`.
- `{"link": "data.txt"}`: `link` and where the link at this path leads, or what else is there, such as `file`.
- `{"dir": "lib"}`: a digest of the names in a directory, and of what each is, such as a file.
- `{"dir_without": ["lib", ["made.txt"]]}`: the same without these names.
- `{"others_in": ["lib", ["made.txt"]]}`: the same, and where nothing is at the path, the answer for an empty directory.
- `{"tree": "lib"}`: a digest of all that is below a directory; `null` where a part of it can't be read.
- `{"may": ["data.txt", "write"]}`: may this user `read`, `write` or `run` it? `yes`, `no`, `nobody may` (it can't be changed) or `nobody may there` (the file system is read-only).
- `{"variable": "LANG"}`: a digest of the value of an environment variable; `false` where it is not set.
- `{"variables": null}`: the names of all variables that your program has.
- `{"arguments": null}`: a digest of the arguments that your program has.
- `{"program": "cc"}`: the first file of this name in `PATH` that somebody may execute, and its content as for `file`; `null` where it can't be read.
- `{"on_path": "cc"}`: the path of that file alone.
- `{"host": "cpus"}`: a fact of the machine as text: `uname`, `hostname`, `terminal`, `tty`, `cpus`, `processors`, `memory`, `identity`, `limits`, `nice` or `interfaces`; and `address 10.0.0.5`: `here` or `not here`.
- `{"output": ["upper", "text"]}`: the content of an output of another unit, as it is named there.
- `{"accepted": "host: cpus"}`: `accepted` while the client accepts this gap, else `false`; the engine puts it into a record itself.
- `{"place": "lib"}`: where one of your `places` is, or the root with `""`; the engine puts it into a record itself.
- `{"made": null}` and `{"load": "project"}`: all that the units of this run made, and all that your load of the project read; name them only among what an answer rests on.

The answer for a file says nothing of the other rights, the owner or the times of the file.
If a unit writes to a file that is no output of it, or makes or removes something in a directory, ask `{"may": ["data.txt", "write"]}` too: may this user do that?
For a directory, `read` means to list it, `write` to change the names in it, and `run` to go through it.
The kernel answers `may`, so root gets `yes` whatever the mode is.
A plug-in that asks `may` only after its run gets what is so then.
So where a right went or came while the unit ran, the engine takes the record as not complete, and the unit runs again.
A plug-in that gives its own answer has to give the one from the moment of the use.
A right to a directory that was gone for a while and is back, with a new name in the directory after that, is not seen.
If a unit depends on the owner or the times, ask a question of your own.
`dir_without` and `others_in` both give the names in a directory without some that you name.
They differ where the directory is not there: `dir_without` says so, and `others_in` says that there are no other names.
So ask `others_in` where the unit makes the directory itself.

You can say more than the answer:

- `{"answer": "one", "rests_on": [{"file": "lines.txt"}], "complete": true}`: the engine keeps the answer, and next time asks only what it rests on.
  Say `complete` only if the list also names the directory or the list that you looked through, and what you looked for and did not find.
  Without `complete` the engine asks you again next time, and what you named counts in this run: where another unit writes there after the asker was decided, the asker is decided again.
  An answer on which others rest must change whenever something changes that can change one of them.
  The digest of its value is enough only if the value holds all of that.
  Your program may give an answer from what it read at its start, and a host in the same process from what its load read: the engine keeps an answer for the next run only where nothing that it rests on changed since that start, or since the `loaded_since` of a host.
  So for a host in the same process, an answer that rests on something that changed since its last `loaded_since` is asked again in each run until its next load; nothing runs again for it.

- `"value"`: anything that you want back, or `"file"`: the path of a file that holds it.
  The engine keeps it with the answer.

- `"text"`: what a person reads beside the answer when it is the reason of a run.
  The engine writes it nowhere, since it can show what you were given: of an earlier run a reason has no text.

- `{"first": [{"own": ["package", "p"]}]}`: you need the values of these questions first.
  The engine finds them and asks again, with the values in `values`.

- `{"by_asker": true}`: the answer depends on who asks.
  The engine then asks once for each `asker` that your units name.

An answer that rests on another of your questions is kept only if that one says what it rests on, down to files.

To share a long list, make it a question of its own.
If 9,700 declarations rest on 63 packages, let "declaration F of package P" rest on "package P", and only "package P" on its files.

Keep a chain of answers short, where each rests on the next one, if many askers get answers that rest on it.
The `asker` of a unit is a name that you choose for whoever asks, such as the program that the unit is a part of.
Once the units have run, the engine goes down the whole chain again for each asker: 400 askers over a chain of 400 answers took 0.8 s, 800 over 800 took 3.3 s, and 1,600 over 1,600 took 14 s.
An answer that names all its files itself has no such chain.

If most answers depend on the asker, give each unit a `standpoint`: one question that covers all that makes the view of its asker another one, such as the ordered list of the modules that it can see.
Beside `"by_asker": true` give the answer for all: what every module of the project says of this question, in order.
While the standpoint and the answer for all are the same, the engine asks nothing for this asker.
Say for both answers what they rest on, or the engine has to ask the asker each time.
If they change only when a unit ends, that is `"rests_on": [{"made": null}], "complete": true`.
Such an answer is asked for again after each unit that ends.
If it is also read from something that another one than a unit can change, such as a source file, name that too, or an old answer is used after an edit.
If you leave `made` out, the engine asks more often, and nothing is kept wrongly.
If most of these units change nothing, let the answers for all rest on one more question of your own, which covers all that they are read from, and let only that one rest on `made`.
A unit has ended when you have written its `ran` line, so let your answers change only after that.
An asker is asked in the order of the record, and no further than an answer that differs, so put first in `asked` what changes most often.
The records of units with a standpoint are written together, once a minute at the latest, so an engine that is killed can lose the results of a minute.

### `run`: do this work

```json
{"run": {"id": 0, "units": [{"unit": "count", "why": "no_record"}]}}
{"ran": {"unit": "count", "ended": "done", "outputs": {"count": {"text": "2"}}, "asked": [{"output": ["upper", "text"]}], "complete": true, "observed_by": "plug-in"}}
{"done": 0}
```

Write one `ran` line for each unit as soon as it ends, and then `done` with the number of the request.
A request can hold any units that are ready.
Those with one `asker` come together where they can.
Your program lives until the engine ends, so it can keep workers warm between requests.

- `why` says what is wrong with the last record of the unit: `"no_record"`, `{"changed": …}`, `{"used": …}` or `{"output_lost": …}`, each with what it is about, or `{"excluded": …}` where the record may not be used whatever is found now.
  That one has a `kind` for a program and the same in words: `{"excluded": {"kind": "failed", "why": "it failed"}}`.
  The words can change with any version of the engine, so act on the kind.
  The kinds are `failed`, `incomplete`, `unseen`, `version`, `withdrawn`, `asked`, `load`, `moved` (with `question`), `lacks`, `view` and `output`.
  `incomplete` and `output` also have a `gap`, with what it is about beside it: `{"kind": "incomplete", "gap": "raced", "path": "r/x", "unit": "demo", "why": "…"}`.
  `src/reason.rs` says of each kind and each gap what it means and what stands beside it. A gap that you do not know is one of a later engine.

- `ended` is `done`, `failed`, `not_run` if another unit ended the process first, or `again` if another run in the project may have changed what the unit reads or makes since you got it.
  After `again`, the engine looks at everything anew and decides the unit once more.
  A unit that skipped itself is `done`. It is complete only if the engine watched it: then the record holds what made it skip.
  Give it a text output with the name `word`, such as `"outputs": {"word": {"text": "skip"}}`. The engine then says that word beside the unit when it keeps it: `kept      demo/clean (skip): nothing that it used changed; …`.

- `asked` holds each question that the run asked, with the answer that the run got: `[question, answer]`.
  Give the answer that the run got wherever you can, also for a known question.
  A question that the engine answers can also stand alone, and the engine then looks after the run.
  Do that only if the process read it after you were asked to run the unit, and not if a warm process had read it before.
  If the engine cannot tell that it stayed the same during the run, the record is not used and the next run starts the unit.
  This happens on a first run with a file that was not there, in a directory where the unit writes, or with one below two directories in which it makes something.
  If the unit makes and removes files in a directory that it lists, give the answer to `dir_without` with their names, or it runs each time.
  It happens each time if the unit sets the times of a directory above the file, as `cp -a` and `tar` do.
  A file of which only the time of a change moved while the unit ran, with the same bytes as before, is read once more and counts as the same in two cases.
  One: the run gave its answer for that file, each such answer is the one of before, and the file has at least as many names as before.
  Two: the run gave no answer for it, and the file has more names than before, as where you link an output with the same bytes in its place.
  So give the answer that the run got for such a file: where you remove the old output before you link the new one, the file ends with as many names as before, and without that answer the unit starts in each run.
  The reason: another file at that path for a while, or other bytes written into it in place and then the first ones again with its times put back, all while the unit runs, leave the same names and times, and only the answer that the run got tells.
  In case two, that together with one more name that somebody makes of the file, all while the unit runs, is not seen.

- A unit that ran starts again in the same run only where an output of another unit that it read is another one now: by its path, through one of your own answers, through a list that it named, or through the load of the project.
  It does so once at most, however it ended.
  It starts again too where its result can not be used: somebody withdraws it while the run goes on, no result may be used at all, or it can not be put back.
  That can come again, so a unit has at most 18 starts in a run.
  A unit that would start once more fails, and the run says that it does not come to rest, with the path and who writes there.
  Nothing of that unit is kept, and what does not need it ends as usual.
  Where anything else is wrong with its record, the unit stays as it ended, also as failed.
  Standard error then says once `<unit>: its record is not used: …` or what changed, and that the next run starts the unit.
  What a unit wrote itself never starts it again, and neither does a directory in which another unit made something.

- An answer of yours counts until the end of the whole run, whether the run of a unit gave it or the unit was kept or put back by it.
  Where other units ended after this one was decided, the engine asks your program that question again before the run ends, unless you said on which files and directories all of the answer rests.
  It asks for all units together, and each question once.
  Where you give another answer then, or do not know, a unit that did not run in this run is decided again, so it runs in it.
  One that ran is started by the next run, and this one says so.

- Something can come and go again while the unit runs, and the engine then finds the same as before.
  Where it cannot rule that out, only an answer that the run gives makes a record that is used.
  So give `false` for a file that the run looked for and did not find, and say what each of your own questions rests on.

- For an output of another unit, name that unit in `needs`.
  Without that, the two can run at the same time, and the record is not used.
  Name also each unit whose output one of your own questions can rest on, because the engine cannot see that for you.
  Where a record shows that a unit read an output that it does not name, the next run decides it after the unit that makes that output.

- A path in a question can lead to an output and not say so: by a link, by a directory that is a link, or by `..` after one.
  The engine finds whose output that is, also where a unit of the run points the link elsewhere.
  It does not find it by a second name of the same file (a hard link) or by a mount.
  An output that is a link is that link; what it leads to belongs to no unit.
  A path with `..` leads nowhere while a directory before the `..` is not there, and somewhere once a unit puts something into that directory.
  Where a unit of the run got such an answer and the path leads elsewhere when the units are settled, the engine decides the units once more in the same run.
  A unit that was kept on that answer then runs, and one that ran on it is for the next run, unless what it read is an output of another unit.
  Where that comes again, the run ends as one that read too early: run it again.

- `complete` says that nothing is missing from `asked`.
  Give a text instead of `true` to say what is missing, and the result is never used again.
  If you leave it out, the result counts as complete only if the known questions are all.

- `observed_by` says who saw everything that the process did.
  Say `"plug-in"` only if this unit cannot use anything that you do not see: a file that a started program reads, a raw system call, a connection.
  If you leave it out, nobody vouches for the record and it is never used, even if the known questions are all.

- `shared` names a `{"shared": {"name": "…", "asked": […]}}` line: questions that belong to no unit alone, such as those of the start-up of one process.
  They count for each unit that names them.
  Give each with the answer that the process got: a process that lives through several units read it before most of them were decided, and only you know when.
  A question alone in a `shared` line makes the record of each unit that names it incomplete, and the record says which question.
  Write the line before the `ran` lines that name it, or the results are lost if a time limit ends your program in between.

- `parts` names files that the process opened and used only in part, with one list of questions that stand for them all: `[{"files": ["words.idx"], "asked": [0, 1]}]`.
  These questions count, and the files as a whole do not.
  A directory stands for all that is below it, such as `.my-plugin/cache`.

- If a unit can use what an earlier one in its process left behind, such as a server, the questions behind that are this unit's too.

A unit in the request has the outputs of its newest result, for work that can go on from there.
Use them only if the new result is the same as one from nothing.

- `sets` names questions whose answer the run itself changes.
  For a file that the unit reads and also writes and that is no output, such as a counter, name `{"file": "path"}` there and not in `asked`.
  The engine looks there after the unit ended, and runs the unit where the file is another one in the next run.
  The other use is a question of your own.
  A unit that adds to its last result needs one: which run of it was the last, such as the digest of a file that each run writes anew.
  Ask it in `asks`, give the answer of after the run in `asked`, and name it in `sets`.
  Then only the newest result of the unit is kept, and only while that file is there: without it, the unit begins from nothing.
  Name the output that it reads of its last run in `parts`.

- `own` names the places that are the unit's own doing, for a unit that looks at what it changed itself and does not say so in `asked`:
  `{"changed": ["r/", "r/x"], "seen": ["r/x"], "listed": ["r"], "began": 1798608000000000000, "ended": 1798608001000000000}`.
  `changed` has each path that the unit made, changed, renamed or removed and that is no output.
  A directory that it only made ends with `/`; any other path stands for all below it too.
  `/` alone stands for every place: say that for a unit that wrote where you do not know.
  `seen` has those of them at which it looked after that, and `listed` the directories that it made and then listed.
  `lists` has every directory whose names the unit read, whoever made it, also by a program that it started.
  A directory need not be named if the unit read its names only before it changed anything there itself, those names were still there right before that change, and they are there at the end but for its own.
  Leave `lists` out where you do not know all of them, and give `ended` with it: without that it says nothing.
  A directory that changed later than 10 ms before `ended` was changed by somebody else, so take `ended` before you compare names at the end.
  With it, what a unit adds to a directory that it needs from another unit does not start it again, as long as all else in there is what it was given and it did not read the names of the directory to which it added.
  Those names can have had one of somebody else for a while, and the addition hides that.
  The next run puts the needed directory back as the other unit made it, without the addition.
  A path is where the thing really is, with no link on the way to it, from the root or absolute.
  `began` and `ended` are moments before and after all that the unit did, in nanoseconds of the system clock.
  Without them the time counts from when the engine gave the unit out until it heard of the end, so give them where one process runs several units one after the other.
  `changed_at` gives, for a path that the unit changed, the moment of its last call that changed it, in nanoseconds of the system clock and taken before the call: `{"r/x": 1798608000500000000}`.
  A directory counts where the call made or removed a name in it. With `--watch` the recorder gives it.
  Where the unit read a file and changed it, and the file holds again what the unit read while its time moved, the run is as complete as before only where that time is at most 10 ms after this moment.
  Else somebody else can have put back what the unit read after it wrote there, and a run of the unit on that would write there again, so the next run starts it.
  Without a moment for such a path the next run starts it too, and so it does for a unit that writes a file longer than 10 ms after it opened it.
  On a busy machine that can happen now and then to any unit that writes its own input, and then costs one start.
  A plug-in that says a unit changed a file that it read, and gives no moment for it, gets that start in each run: what nobody can tell runs.
  Somebody else who puts back what the unit read within one tick (`clock::TICK`, 10 ms) after that moment is not seen: the time of a file comes from a coarse clock, so its time is then within those 10 ms, and the run counts as complete.
  Only runs under `--watch` meet this, `run --watch` and `check --beside --watch`: without the recorder no answer that a unit got counts as seen by it.
  A unit that rewrites a file that it read comes to rest where it writes the new text to a file of its own and renames that over the old one, as `sed -i` does.
  Where nobody says whose a change was, a file that the unit declared and that holds at the end of its run what it held at the start, though its time moved, counts as the unit's own write the second time in a row.
  The first run that ends so leaves its record incomplete, and the next run starts the unit; where that one ends so too, with the same files and text, nothing else missing and no run between, its record is complete, and the run says `in was written while own ran and holds the same again`.
  That costs one start after each change of the text. A run between that failed has a record of its own, and one that was ended after it wrote the file left that write, so neither counts as the first.
  It never counts where the recorder saw the run and the unit did not change the file, or where a moment says that somebody else changed it last, or where the run says that it got other text there.
  Somebody who writes other text into such a file while the unit reads it and puts the first text back before the end, in both runs, is not seen where the unit does not say what it got: the unit is kept on what it made of the other text.
  Where another unit that ran at the same time changed such a place, by its own `changed` or by an output, nobody knows what this one saw: its record is not used, the run says so and names the other unit and the place, and the next run starts it with nothing beside it.
  So a unit must not wait for something that another unit does, unless it names that one in its `needs`: alone, it waits without an end. With `--jobs 1` it always did.
  The other unit loses nothing by that, and neither do two units that only write to one place.

- `read` gives files whose bytes you read whole for the unit, so that the engine need not read them again:
  `[{"path": "lib/a.py", "before": {…}, "after": {…}, "at": 1798608000000000000, "written_to": false, "content": "…"}]`.
  `path` is as in a question.
  `before` and `after` are what `fstat` said of the open file right before and right after the read: `device`, `inode`, `size`, `mode`, and `changed` and `modified` as `[seconds, nanoseconds]`.
  `at` is the system clock in nanoseconds right before the `fstat` that gave `before`.
  `written_to` is `true` where somebody had the file open for writing, and also where you cannot tell.
  `content` is the SHA-256 of the bytes in lowercase hex, as the engine writes it, with ` x` behind it where the owner may execute the file.
  The engine takes such a content as its own read only where its own rules let it keep a read for that stamp: `before` and `after` are the same, nobody wrote to the file, and it changed at least 50 ms (on a file system of whole seconds, 2 s more) before `at`.
  That nobody wrote to it is not enough on each file system ([when it is](#when-the-time-of-a-file-is-enough)).
  It reads each other file itself, and only its own look says whether a file still has that stamp, so a content that is given never stands for a look.
  What changed after the unit began counts as before: the record of a unit that read such a file is not used.
  A part that is missing or not as described ends the run with an error that names the file.

- `left` says what the run left at an output, by the output's name, as you saw it once the unit was over: `"left": {"o": {"digest": "…"}, "p": {"stamp": {…}}}`.
  A `digest` is the content as the engine writes it: of a file the SHA-256 of its bytes in lowercase hex, with or without ` x` behind it; of a directory or a link only the engine's own content of it (`tree …`, `link …`).
  A `stamp` is what `fstat` said of a plain file at the place of the output itself, in the form of `before` in `read`, with `changed` and `modified` as `[seconds, nanoseconds]`.
  A stamp never holds for a directory or a link, also not for a link into your cache.
  The engine keeps such an output only where its store reads that there; a stamp has to be that of the file right before the store's read and right after it.
  Else somebody wrote in the place of the output between the end of the unit and that read: the record is not complete (gap `output_not_left`), and the next run starts the unit and says why.
  A name of `left` that is no output of the line, or that of a `text` output, is never what a run left, and makes the record not complete too.
  An output that `left` does not name is kept as the store reads it, as it is without `left`.
  A digest costs nothing more; a stamp costs a look at the open file before the store's read and one after it.

An output that is a symbolic link is kept as the link: its text is the output, and the engine never reads through it to keep it, nor writes through it to put it back.
A link in a directory that is an output is kept the same way.
Where an output is itself a link, what it leads to is one more question of its unit, `file` or `tree` of the path that the link names from its own directory, as a reader of the output gets that; the unit runs when it is another one.
Not where the link leads into another output of the same unit, which comes back with it.
A link that leads nowhere when the unit ends is no output: the unit fails, `it says that it made <path>, which is not there`.
Whoever reads through a link has a question of its own about the path that it read by.
A record of an engine before this one has the content behind such a link: while the link leads to that content the unit is kept, and where it does not the unit runs, and nothing is put over the link.
A link of somebody that stands where the record has a file or a directory looks the same, so the same happens.
A plug-in that answers `"put"` for that place (`before_put`, below) says that what stands there may go, a link too: the output is put back in place of the link, and never through it.
A host that puts links into its own cache in place of outputs names that cache's directories (`checkouts` in the Python module's `settle`): such a link is the host's copy of a content and no result of a unit, so a `ran` line's output that is one is kept as the content it leads to, and an output that is not in its place is put back over it.

Before you write the `ran` line of a unit with a `path` output, wait until the clock of each output's file system has moved past the unit's last write.
To do that, make a file without a name in the output's directory (`O_TMPFILE`) and wait until its change time is later than that of every output.
Where that cannot be done, wait 10 ms, the longest tick of a kernel's clock.
A plug-in in Rust can call `incremental::clock::settle`.
When the line comes, the engine looks at each file of the outputs that nobody may write, then takes the time of each file system that holds an output, and then copies the outputs.
An output with that time or a later one changed after the unit ended, so the record is incomplete.
A file that nobody may write and that has more than one name is the exception only where nothing but its change time moved since that look, it was last written before the line, and either the store moved that time itself, or one read finds the bytes that the store kept of it; then the record stays complete, and the read starts nothing.
The store notes each move that it makes: the look at the file right before its own link or rename, the clock, the link, the clock, the look after, with nothing between them; it counts as its own only where nothing but the change time moved, to a time between the two clocks.
It keeps that note, and the stamp of each of its objects that it found with the bytes of its digest, for later runs: after `rm` of outputs each object is read once before it is linked again, and the next command reads none that nobody touched.
Any other move of a change time, a link that another project or a checkout makes among them, costs one read, and never a start: who makes the file writable, writes it, and puts its times and its rights back moves nothing else either.
The limit that is left: a write, with its times put back, between the look right before the store's link and the link itself.
The store hands out no bytes that are not those of their digest: an object with other bytes goes to `damaged/` in the store, one line says so, and the unit runs or its result is fetched.
For a unit that reads such a file, a change time at or after the moment from which the engine watches the unit counts as a change while it ran.
Where the engine saw the file before that moment, also as the store kept it, and only its change time moved since, the engine reads the file once more: with the bytes that it had then, the record stays complete; with other bytes it does not, and the next run runs the unit again.
A plug-in that does not wait gets such records too, and its units are not kept; `incremental-engine check` lists them.
An edit of an output while its own unit runs, before the line, is taken as the unit's result, and each record says so.
Some file systems give no time to a file without a name, and the store can be on another one; on some the clock moves in steps of 10 ms or more.
Nothing that units write on such a file system is kept, and the engine says so once in each run.

An output that is put back replaces what the engine found at its path as it decided that, so what you had added by then to a directory that is an output is lost.
What somebody saves there after that is not lost.
The output and what is there change places in one step, and only then the engine compares what came out with what it had found.
Anything else stays beside the output as `<name>.saved-1`, or with the next number that is free, a directory with all that is in it.
The engine says so, never removes it, and says that you can:
`<path>: somebody saved something here as the engine replaced this or took it away, or it can't be removed. What was here is <path>.saved-1 now; delete it if you don't need it`.
A unit that lists the directory sees the new name, so it runs once more, and then it is kept.

Files that come back to places where nothing is come several at a time.
Each is written without a name and gets its name once all of it is there, so an engine that is killed leaves no part of one.
A place that is taken by then is not written over: that output comes in the way above, and what somebody saved lies beside it.
A file that is put back has the time of its last write one nanosecond before that write: so each later write in it shows, also in the same step of the clock.

What the engine takes away, as a file that an older result left, or changes for a check, leaves its place in the same way before it is compared.
Anything else than it had found comes back there, or lies beside as `<name>.saved-1` where something new came to its place by then.

If an engine is killed in the middle of such a step, nobody can tell whose the thing is that it had moved.
The next engine in the project puts it back where its place is free, and else gives it the name `<name>.saved-1`, and says which: `<path>: a run was stopped while it replaced this or took it away. ...`.
An output that had not come to its place yet goes.

Two writes go unnoticed:
- A program that has the file open since before the engine moved it, or works in the directory that was moved, and writes after the engine's last look at that file, writes into a file that goes.
  The engine looks at each file of a directory once more right before it removes it, so that is a matter of microseconds.
- A program that writes as many bytes as were there and then sets the time of the last write back is noticed by the time of the last change, which it can't set back.
  The step itself moves that time too, so such a write goes unnoticed in the microseconds between the engine's last look and the step, and in a directory that goes while the engine removes it.
  It also goes unnoticed right after a file was put back, until the clock of its file system moves, 10 ms at most.

If somebody renames a directory on the way to the output within such a step, the engine doesn't find what it had moved there.
It lies in the renamed directory under its name `.incremental-...`, and a line says that name: `<path>: the engine replaced this or took it away, and what it had moved isn't where it was. If you miss something here, look for a file named .incremental-... in this project; a directory may have been renamed`.
The next run says it once more, also after a kill.
If the engine was killed right before it moved the thing or right after it removed it, that line comes too, and nothing is missing.
If the machine itself goes down within such a step, the disk can lack what the engine noted, so the next engine can take what lies there for a half of its own, or leave it there without a line.

Where a symbolic link is on the way to its place, the engine looks at that link first:
- A link that somebody made leads on, as where `out` is a link to a directory on another disk.
  What is at its end is the place of the output then, as without a link.
- Through a link that a result left and that no unit makes now, nothing is put back.
  The unit fails, and the words name the link, where it leads, and the unit whose result left it.
  Delete the link, and the next run puts the output back.
  A link of yours counts as one of these where a result had it as an output, no unit has it now, and it is newer than that run, as after a copy.
  Then make it again with another text, such as with a slash at its end.
- A link that is newer than the run of the result leads on too, as each link in a copy of a project.
  So does one that a unit makes now, or that is there of a unit which the run did not decide about yet.
  But the engine replaces nothing at its end that no result had there with that content: it can be yours.
  The unit fails, and the words name that file and the link.
  Move the file away, or delete the link.

The engine tells this by the change time of the link itself, which no program can set back: a link that is older than each run whose result has it was made by no unit.
A record is written up to a minute after its run, so a link that is not a minute older than the run counts as newer.
If a clock was wrong, a link can look older than it is, and a file of yours at its end is replaced, as without a link.
A run of a unit writes through each link, and the engine can't prevent that: a link that an older result left leads on for each program, and the file to which it leads can be one of yours.
Delete such a link once a line or a reason names it.

Elsewhere the engine removes only files that other results left.
When a result of a unit comes back, a file goes that another result of the unit had where this one has nothing, if it is as that result left it and no unit has it.
A unit that read the file and was kept earlier in that run is decided again; one that ran before the file went starts in the next run, and a line says so.
Where a link or a mount is on the way to such a file, or an output of a unit can be the same file by another path, nobody can tell whose it is.
Then it stays, and the engine says `<path>, which a result of <unit> left, stays: <reason>`; delete it if nobody needs it.
A run of a unit takes nothing away, so what an older result left stays too where the unit runs and does not make it any more, or is kept.
While such a file is there and is as that result left it, no result is kept of a unit that opened it, looked for it or listed a directory above it.
That unit runs each time, its reason names the file and the unit that left it, and that ends once somebody deletes the file.
So it is also where the unit still writes the file and does not name it as an output any more: name it.
Once an older result of that unit is put back, the engine takes such a file away, since a result named it, and whoever reads it finds nothing there.
Where such a file lies in a directory that another unit has as a whole, it stays, since that unit did not empty its directory, and it counts all the same.
So does a link that another unit left, in such a directory or at the path of an output, where a unit writes through it: no result with that link is kept until somebody deletes it.
A file in the directory that a unit has as a whole is that unit's own where only that unit's results had it: a tool can keep it there from run to run.
Delete that directory once if you want it as from nothing.
In the same way a link is a unit's own that one of its own results had, also where the unit writes through it now.
A file that no result ever named is not known to the engine: where a unit wrote one and does not write it any more, whoever reads it is kept with it.
A directory that was an output as a whole goes in the same way, if that holds for each file in it.
Else all of it stays with such a line, as with `stays: not all that is in it is as it was then` once you put something into it.
A directory in which such a file was stays, also where nothing is in it any more, and then the engine says `... stays: it is empty, and nobody can tell who made it`.
A directory that stays counts as a file that stays: until somebody deletes it, no result is kept of a unit that looked at it, at what was left in it, or listed a directory above it.
So a unit that lists an empty directory of yours runs each time too, once a result had a file in it; with a file of yours in the directory it does not.
An empty directory goes too that was an output as a whole, since there a result says that the unit made it.
A unit that writes into a directory of which it only made sure that it is there can fail in that run, if the directory goes meanwhile for another unit; the next run starts it again.
What a unit left that ran or was kept, and was not put back, has no line of its own, only that reason of whoever looked at it.
In a run of a part, or where a unit fails or waits for one that did, the outputs of its last whole result count as its own, though that run did not make them.
A plug-in that read the whole project can say which units that has (`Engine::has_only`).
What a unit left that is not among them stays too, and each run says `<path>, which a result of <unit> left, stays: the project does not have that unit any more; delete it, or declare it as an input`.
It counts as every file that stays, so no result is kept of a unit that looked at it.
A run of a part of the units makes none of the others gone, and without that list nothing of this is said.
Without it the file counts as yours, unless the plug-in has it taken away.
Only a result counts that names this project as the one that made it (`Engine::own_first`), since several projects can have one store; whether a result holds does not depend on that name.
So what a unit left here whose result came from another project is not named.
A project that was deleted and made anew at the same place with the same name is taken for the old one: a file of yours counts there too as what a unit left that only the old one had.
Where something else is now at the place of such a file, the line says `stays: somebody changed it`, and that counts as somebody's own.
What a unit reads and none makes, which the plug-in names with that list, was left by nobody, and the engine never takes it away.
An output has to be below the project, and no two units can have the same one, or one inside the other.
Where an output can not be put back, as in a directory that the engine may not write, its unit fails without a run, `failed    <unit>: its output <name> can not be put back: <path>: <reason>`; a unit that needs it gets `no run`, and all others go on.
A plug-in that keeps files of people beside outputs says, before any output of a unit is put back, what happens to each one that is not in its place (the trait's `before_put`, or that of a Python host; a plug-in program has none): `"put"`; `"link"`, where each file of it is put there as one more name of the store's file where the system lets that name be made and the file's rights fit (nobody may write it, and it may be run exactly where a program is put), and as a copy where not: whoever writes through that name writes the store's file, which the store reads again before it gives it out; `{"refuse": "<words>"}`, where nothing of the unit is put back and it fails with `failed    <unit>: its output <name> is not put back: <words>`; or `{"leave": "<note>"}`, where what is there stays as it is, the engine says the note once in the run, and the unit is kept where it put nothing else back.
Leave only an output that no unit reads, such as a file that the plug-in writes beside a result for itself: the next run asks again.
A status says the same as the run, and a unit whose outputs are all in place asks nothing; a plug-in without it gets each output put back.

Stop all work at once when your input ends.
The engine is gone then, and the next one works in the same directory.

`time_ms` on a unit limits its time.
A request may take as long as its units together.
Then the engine kills your program and starts it again, and asks for each unit that had no end alone.
See to it that what your program started ends with it.
Where the engine ends your program, it ends each process below it first, by the program `kill`.
A process that forked twice and was taken in by init is no longer below it and lives on, and so does each one where `kill` is not on `PATH`.

### `differs`: where do two answers differ?

A unit can use a small part of something large: some names of the modules that it imports.
If each of its names is a question, the engine asks them all again after each change.
If the whole module is one question, the unit runs for each change in it.
There is a third way, for which your program says which *keys* a run used, and never what it found under them.
A key is a pair of numbers that you choose, a kind and a name, such as the hashes of `"type"` and `"Demo.helper"`.
Two names with one number can cost a run, and never a wrong keep.

- In the list of units, `sees` names what the unit uses in part, in the order in which it looks: `{"unit": "greet", "sees": [{"file": "names.txt"}]}`.
  A question that comes again counts where it came first.
  If the unit can see the same thing in several ways, such as with and without its private names, put the way into the question.
- `views` gives lists a name, and `{"view": "name"}` in a list stands for all that the other list has.
  So put together once what a module gives to all who import it: the lists of its own imports, and then itself.
  A name counts in the whole project, for any unit.
  An answer of yours to a known question can rest on a list too, such as `"rests_on": [{"view": "name"}]`.
- An entry `[question, answer]` gives a question with its answer.
  Do that only where the answer cannot change while the engine runs, as for the files of a compiler.
- In the `ran` line, `used` says which keys the run looked for, also those that it did not find: `"used": {"keys": [[[0], [17, 23]]], "list": false}`.
  Each group stands for every pair of one of its kinds and one of its names.
  Say `"list": true` if the run used the list itself: how long it is, or the place of something in it.
  If you leave `used` out, the run used all.

When something that a unit sees has another answer than its run got, the engine asks under which keys the two give something else:

```json
{"differs": [{"question": 3, "then": {"answer": "b5bb…", "file": "/store/objects/b5/bb…"}, "now": {"answer": false}}]}
{"differs": [[[[0], [17]]]]}
```

The unit runs if its run used one of these keys.
Name each key that was added, changed **or lost**, and each whose content you cannot compare.
A side whose `answer` is `false` gave nothing: then name every key of the other side.
`file` is a file with the content whose digest the answer is, where the engine has it: for an output of a unit, and for a file of the project.
Say `null` if you do not know, and every key counts.
Your reply may depend on nothing but the two answers, because the engine keeps it for as long as `version` stays the same.

- A question that joins the list or leaves it gives all its keys.
- A question that stands on another side of others than before counts where the unit used one of its keys, and one of those others gives a used key with the same name.
  So let the keys that a unit puts together share their name: with other names, nobody sees that their order changed.
- If nothing vouches for the content under a key that the run used, say so in `complete`: `differs` cannot show it later, because the answer may stay the same.
- What only several questions together can answer is no key. Make it a question of your own.
- Only a run writes a record. If a unit is kept although something that it sees changed, the engine notes that beside the record.
  `keeps-…` and `differs-…` in the store hold such notes and your replies. They only save time.

`examples/toy.rs` has a unit that does this.

### When there is much to say

- `"takes": 8` in your first line lets the engine have 8 `run` requests open at once, up to its `--jobs`.
  It may ask an `answer` between them.
  A request is open until the engine has taken its `done` line, and the engine takes your lines in the order in which you wrote them.

- Change and delete nothing that the units of a request used until the engine says `{"taken": 7}`, with the number of that request: it still looks at it for their records.
  It says so only where your first line has `"taken": true`, once for each request that ended, and wants no reply.
  A `run` request that comes after your `done` does not show that moment: it can have been on its way.
  What a record names and you change after that is another answer for the next run, as if somebody else had changed it.
  So delete only what no record names.

- With `"all_out": true` in your first line, the engine says `{"all_out": null}` once it gives out nothing more before one of the open `run` requests ends, or another run in the project does.
  It wants no reply.
  So a program that does many units in one process can wait for this line, and then do all that it has at once.
  Without it you can only guess: the engine gives out the first units while it still decides about others.

- `{"names": [question, …]}` gives numbers to questions, from 0 on.
  Later lines can say the number in place of the question.
  With `"numbers": true` in your first line, the engine does the same.
  Each side has its own numbers.

- `{"facts": [[question, answer], …]}` gives numbers to facts, from 0 on.
  `asked` can then hold those numbers.

- With `"askers": true` in your first line, one request can hold the questions of several askers: `{"answer_many": [{"asker": "A", "questions": […]}, …]}`.
  Give all answers in one `answers` line, those for the first asker first.
  You can then find them side by side.

- `"places": {"lib": "build/lib"}` in your first line names directories below the project whose path a setting can change.
  Then name an output there `{"path": ["lib", "words.idx"]}`, and not by its path from the root.
  If the directory is another one next time, the engine puts the kept output there, and the unit does not run.

### A program that loads the project

If your program loads the whole project before it answers, as a pipeline tool reads its pipeline file, its answers rest on all that the load read, and nobody watches your program in an ordinary run.
Name a program that loads the project in the same way:

```json
{"plugin": {"speaks": 3, "name": "toy", "version": "1", "load": {"command": ["toy", "--load"], "leaves_out": [".toy"]}}}
```

- Then say `{"load": "project"}` among what an answer rests on, where the answer comes from your load.
  The engine starts the load program under the [general recorder](../observer/README.md), with the variables and in the directory of your program, at the same time as your program, in each run.
- The load program says the same first line as your program, with the same name and version, then answers `answer` requests until its input ends.
  It runs no unit and marks nothing, and the engine gives it no `INCREMENTAL_MARK`.
- Its standard input is the engine's line, as for your program: give a program that the project starts during the load another one, such as `/dev/null`, or it reads the requests.
- What the load reads at a path of `leaves_out`, or below it, does not count, such as a directory that each run writes to.
  Nor does what the recorder can't see there, such as whether another process holds a lock on a file, or how much space is free.
  A path there that an answer names in `rests_on` counts as any other.
- Once the units ended, the engine asks the load program, in one request, each answer of this run that rests on the load.
  It compares the answer, or the digest of the value, and not the text or what the answer rests on.
- What the load read is known only at the end of a run, and nothing keeps it for the next one.
  So the engine keeps no answer that rests on the load, also not one that rests on it through another answer: each run asks your program each such answer anew.
- A unit that is kept on an answer that rests on the load stands only where the load holds: each answer is the same, the recorder saw all that the load used, and all of it is still as the load read it, also after a unit wrote it or the engine put an output back.
  Where the load does not hold, standard error says `load: nothing that rests on it is kept: …` with why, your program starts anew, and the engine decides the units once more: each unit that was kept on the load runs, after what it needs, and each behind it is decided again.
  A unit that ran before that stays as it ended, unless your program now answers it otherwise because of what another unit made.
  The load program starts once more beside it and ends before a unit runs. It answers nothing: the engine learns from it only what the load reads.
- A unit can make a file anew that the load had read before, so what your program answers can come from the old one.
  Then no further unit starts, the engine waits for those that run, standard error says `load: the units are decided again: …`, and your program loads the project once more in the same run, at most three times.
  Where that isn't enough, as with a chain of units that each make what the load reads of the next one, the run ends with an error that names the unit and the file, and the code 2. It never ends as a success with a result made from the old file.
  Only where the load program does not start or end well does nobody know what the load read: then standard error says that nobody can tell, and such a result can stay until the next run.
  Before your program starts anew, the engine ends the old process and every process that it started, so that a worker of the old one holds no lock that the new one waits for.
  Each start of your program has to say which plug-in it is within two minutes of its start, or within the seconds that `INCREMENTAL_GREETING_S` says. Else the engine ends that process and ends with an error that names it and which start it was. A load program that does not say it in time is a load that does not hold.
  An answer that says it is not all, a null, a gap, or a load that fails is such a reason.
  Where the load program does not start, no unit that rests on the load is kept in that run.
- Your program may answer and run units from what it read at its start: it starts anew where that may be another thing now.
  As for each program, the engine keeps an answer that does not rest on the load for the next run only where nothing that it rests on changed since that start.
  A unit that it runs from what it read at its start gives, in `asked`, the answer that it got for each such question, never the question alone.
  An asker of such a program may not have a standpoint that the engine answers, such as a file: the engine ends with an error that says that it does not support that pairing yet. A standpoint that is a question of your own, `own`, is fine.
- With `INCREMENTAL_PROFILE`, the counts say how long the engine waited for the load program after the units (`load_wait_ms`) and its CPU time (`load_cpu_ms`).
- `status` starts no load program, so it cannot know about a unit whose record rests on the load.
  It says `unknown   <unit>: it rests on the load of the project, which only a run starts`, and a unit behind it waits.

### What does not know where it is

A result can be used in another checkout, and an output in another directory, because a record says what is below a place and not where the place is.
The places are the root of the project and those that you name in `places`.

This is right only for what does not know where it is.
So the engine adds the question `{"place": "lib"}`, or `{"place": ""}` for the root, to the record of each unit that shows that it knows:

- one of its questions names a path in the place, or for the root an absolute path in it, also by a symbolic link that leads there;
- a call of the unit named a file of the place by its whole path, where the engine watched (see below): a path that it read from a file, one that it put together out of pieces, one through `/proc/self/cwd`, one that is not there, and `getcwd`, by which a program asks where it is. What the recorder does to start your program, before it runs, does not count: the path of your program is one of its arguments (below);
- a process of the unit read `cmdline`, `environ`, `maps`, `smaps` or `numa_maps` of itself or of another process of the work in `/proc`, where the engine watched, and the location of the place is in it: in an argument or a variable that this process was started with, or as the path of a file that it has mapped, such as its own program. What the C library reads in `maps` to find the stack, as each program in Rust does at its start, does not count, unless that library is part of the program's own file;
- the unit was given a variable that holds the location of the place, where the engine watched: your program started it with one, or a process of the unit started another program with one.
  The engine sees what each program is started with, and not who reads it, and it doesn't see a variable that a process sets for itself.
  The variables that the engine gave your program do not count here, with the values that they had, since the next line is about them;
- the value of a variable that it used, or an argument of your program, holds the location of the place: whoever has that can make a whole path of its own;
- one of its outputs holds the path in its bytes.

Such a unit runs again when the place is another directory.
A shell gives each program that it starts the variable `PWD`, so a unit whose program a shell starts counts as one that knows where the root is.
If you hear yourself which unit reads such a variable, by whichever way, name the variable in your first line: `"hears": ["PWD"]`.
Then the engine doesn't count what holds it, and you name `{"place": ""}` in `asked` for each unit that read it.
A file that you name in `parts` does not count: you say there which questions stand for it.
An answer that the engine keeps rests on a place in the same way: where its text, each text in its value or its file holds the location, or where a question that it rests on names a path in the place.
It is asked again when the place is another directory.

A store that an engine from before this rule wrote holds records that say nothing of whole paths, and the engine cannot tell which checkout wrote one.
So do not share such a store between two checkouts: begin a new store for that.
A store that this engine wrote is shared as it stands.

Where the engine does not watch, a whole path reaches your program and not the engine, and only your program can see it.
A plug-in that watches by a hook of its own has to look for one itself: for a path that its tool gave the kernel, for a program that the unit started, and for code in the unit that the hook does not see.

The engine knows a place by its real path, with no link in it.
So your program starts in the root by that path, and `PWD` names it, if your program gets `PWD`, also where the engine was started by a link.

The engine cannot see a path that an output holds in another form, such as compressed.
`incremental-engine check --elsewhere ../copy --store new-store -- my-plugin` finds that.
It runs all units in the project and in the copy, and compares each output that it would keep there with the one that a run gave.
Give the copy the same content, and other directories for its outputs if a setting can change them.

## Let the engine see what your units use

With `--watch`, the engine starts your program under the [general recorder](../observer/README.md).
Your program then says nothing of what a unit used: the engine finds the files, links, directories, absent paths, variables and facts of the machine itself, and `observed_by` is `engine`.

```sh
incremental-engine run --watch --give HOME --store store --root project -- my-plugin
```

- Mark where each unit begins and ends: look at `$INCREMENTAL_MARK/begin/<unit>` right before its work and at `$INCREMENTAL_MARK/end/<unit>` right after it, and before you write its `ran` line.
  Nothing is there, and the look itself is what counts.
  Write each byte of the unit's name outside `A-Z a-z 0-9 . _ -` as `%XX`.
  What your program and all that it starts use outside the marks counts for each unit that ends later.

- Do not call the known questions of a unit all (`complete`).
  A run asks more than you know, such as the libraries of the programs that it starts, and its record would not be used.

- Your program gets `PATH` and the variables that `--give` names, and no other.
  Nobody sees which unit reads a variable, so each counts for every unit, and so do the arguments of your program.
  With another list of `--give`, each unit runs once, except if a variable that is not set is the only difference.
  `--give` works without `--watch` too: your program then also gets only those.

- If your program reads much to find out which units there are, or hands the work to other processes, use `--accept plug-in`.
  Then what is used outside the marks counts only for the units of the same family: a program that was started, with the processes that it forked and all that these started.
  What one family hands to another, as an argument, a variable or over a pipe, is on you: ask a question for what matters of it.
  The arguments of your program do not count then either.
  `incremental-engine check --beside 20 --watch --accept plug-in …` finds where you did not.
  It changes 20 files that only your program itself read, one at a time.
  With each change it asks again all that the records rest on, and prints each answer that changed and does not say that it rests on that file.
  Then it runs each unit again that was kept, and prints each that gives something else.
  At its end it puts the old text back into each file that it changed.
  What somebody saves into one of them meanwhile stays, and the command says where the old text is.
  A file that somebody saves right as it is to be changed is left alone and not checked, and the command says that too.
  Still edit nothing in the project while it runs: nobody can say then what it checked.
  Each file is once empty and once has one more line, so your program can stop, as it does where the file no longer compiles.
  If it stops with both, the file is not checked: the command says which files these are and ends with 2.
  Give it a copy of your project and a store of its own.
  If it is killed, the next command with that store puts the file back that it had changed, unless somebody edited the file since, and says so.

- `parts` works as without `--watch`: a file that you name there goes out of what the engine saw.
  Whether a link lies at that path still counts, also where nothing lay there when the unit looked and a file lies there now, as with a cache that it wrote itself: the engine is not told who put it there.
  With `"start": true`, a part goes out only as far as the program used it to start, such as its own file: `[{"files": ["build/unit-test"], "asked": [0], "start": true}]`.
  For that, the program looks at `$INCREMENTAL_MARK/ready/<unit>` right before the unit's own code begins.
  A file that is used after that look or open at it, and each file where the look never comes, counts as if you had not named it.
  Say in `"after"` which questions stand for the bytes of these files, if you can: `"after": [1]`.
  Then such a file goes out also where the unit used it after that look, and the questions in `after` count for the unit beside those in `asked`.
  They have to say all that the bytes depend on. If the location of the project is in them, name that too: a unit that read them can know it.
  If your program makes the marks itself, all that it reads outside the units counts for each later one, and so does the program of another unit.
  Then no question in `after` helps, so let a process of its own do each unit and make its marks.
  That holds only for a file that was one and the same at each use: a file that somebody replaced or wrote to counts as if you had not named it.
  A write of a unit that ran beside this one is one of these, whichever of the two came first.
  If a process does several units one after another, only the first has a start.
  If it does several at once, it looks for each, and the start is over at the first look.
  What lies at the path of such a file goes out too.

  With `"by": ["/usr/local/go/bin/go"]`, a part goes out only as far as these programs used it, such as a compiler's own cache: `[{"files": ["/home/me/.cache/go-build"], "asked": [], "by": ["/usr/local/go/bin/go"]}]`.
  Each program is a file, and what a process uses is a use by the file that it runs at that moment. So a script is its interpreter, a process that was only forked is still the program that made it, and a program that another one starts has to be named too.
  A file that any other program used counts as if you had not named it, and so does one that another program used after one of these made it or wrote to it.
  The record has to have the bytes of each program. It has them if the unit started the program, and if no part leaves its file out.
  You need `--accept plug-in` for this, and each record says for what you answer.
  A file that one of these programs opened and handed to another one while it was open counts as its own use.
  In a record in which something is missing, nothing goes out by its programs: what was not seen can be another program.

  A tool's memory may be left out where it only makes the tool faster.
  Where it can also hold the result of work that nobody watched, name in `unless` the file that shows it: `"unless": ["/home/me/.cache/go-build/testexpire.txt"]`.
  `go test` looks at that file before it takes the result of a test from its cache, and the test does not run then, so nobody sees what it would have used.
  If anything of the unit looked at one of these paths, each file of the part counts that was there when the unit looked, and so do these paths.
  A file that was not there gave the unit nothing.
  So the unit did what it does with an empty memory, and the engine saw what it used for that.
  Such a file goes out if nothing was there at each look of the unit, apart from what the unit made there itself, and if only the programs in `by` looked for it.
  It counts where a unit that ran beside this one changed anything there, whichever of the two came first.
  A link at its path and the listing of its directory count as before.
  Every look counts: by any process, also where nothing is there, and also where the unit made the file itself.
  If you cannot name such a file, do not use `by` for that memory.
  You need `--accept plug-in` for this too, and without a watched run such a part takes nothing out.

- A unit for which nothing runs, such as one that only names other units, has no marks.
  Say `"observed_by": "plug-in"` for it: then your word stands, as without `--watch`.
  Where a unit was marked, what the engine saw counts, whatever you say.

What the engine could not see is the reason in `complete`, and the record is not used.
`--accept` accepts such a gap, or a fact of the machine that is not to be compared.
A gap or a fact is written `<kind>: <text>`, and an accept takes it in one of three ways:

- by its kind alone, such as `--accept moved`;
- by its very text, such as `--accept "host: cpus"`;
- by a beginning of its text that ends with `*`, such as `--accept "moved: /proc/meminfo: *"` or `--accept "file: /cache/*"`.

No other beginning counts: `--accept "network: 127.0.0.1:5432"` takes neither `network: 127.0.0.1:5432: …` nor `network: 127.0.0.1:54321: …`.
An accept that takes nothing in a run while a text begins with it is named at the end of the run, on standard error.
Each record then has the question `{"accepted": "host: cpus"}` with the text that was taken, and it holds only for a client that still accepts that.

Watching costs time, so it is a choice for each run.
A run without `--watch` still uses the records of watched runs.
If your program does not vouch for its units, such a run makes results and no record that can be used.
It works on Linux with an x86-64 processor.

## See what the engine sees

- `incremental-engine status … -- <plug-in>` says of each unit whether it holds now, and why not.
  It runs nothing.
  A unit behind one that has to run only waits, because nobody knows yet if that one's outputs come out equal.
  Of a unit whose record rests on the load of the project it says `unknown`: only a run starts the load.

- `incremental-engine check … -- <plug-in>` asks your program every question that a kept answer spares it, and prints each answer that is another one now.
  Run it after an edit, while you write a plug-in: it finds an answer that rests on too little.
  It can only compare answers that are kept, and an answer is kept once the engine has asked for it, so on a new store run your project twice first.
  With `--rerun 20` it also runs 20 units again that hold.
  It prints each that gives something else, with what the new run asked and the record does not have, and withdraws the record.

- `incremental-engine show --store <dir> <unit>` prints the records of a unit with all that it asked, and with what is never compared, such as the other permission bits of a file.

- `--by <name>=<text>`, such as `--by directory=/work/project`, says who made a record, and is no question.
  A unit kept on a record that was made with another text for a name given now says that text, as in `kept      demo/clean: from directory=/old/project: nothing that it used changed; …`.
  A name that the record does not have says nothing.

- With `INCREMENTAL_PROFILE=1` in its environment, the engine writes one line at its end on standard error: `{"profile": …}`.
  It gives the wall time, the engine's CPU time, the CPU time of the plug-in and all that it started, and the largest memory.
  It splits the time into looks at files, digests of their bytes, reading the records, reading the layers, waiting for the plug-in, and writing to the store.
  The time that is left is the engine's own comparing.
  It also says how long the plug-in took to start and to answer each request, with the number of questions.
  Measure with nothing changed: run twice, and take the second run.
  `paths_looked_at_again` counts the looks at a path that the run had looked at before: with nothing changed it is 0.

- Where nothing has run for ten seconds after a unit ended and the engine still computes, it says so once in the run: how many units have ended, and what it is doing.

## An edit while a run goes on

`incremental-engine run` looks at each path once while no unit runs, and that look serves each later decision of the run until a unit starts.
Where the engine puts an output back in its place while no unit runs, it looks again only at the path of that output, above it and below it.
A link or a mount can lead to the output by another path.
So before the run ends or a unit starts, the engine finds each answer once more that served on after an output was put back.
Where one is another answer now, the engine decides all units once more, and from then on it forgets every look at each output that it puts back.
An edit that somebody makes after the look counts in the next run at the latest: this run may keep a unit on what it saw, and the next run runs it.
Of a unit with several results, the engine asks your plug-in about one first, the newest against which no such look speaks.
Where that one does not hold, all that your plug-in answers for the next one is asked for anew, and only these looks serve on.
A unit runs only where none of its results holds, however many it has: of the older ones, your plug-in is asked about those alone that had today's answers to what it `asks` of the unit and against which no look speaks.
Where a unit read what another one writes and nobody declared that, the two can run in either order, and the result can be out of date as the run ends.
Then the run ends with one line that says how many such results there are, and of the first three which path to declare and who writes it.
A host gets all of them in `out_of_date` and can say it in its own way.
A unit of which the engine knows that it read what is there in the end is not among them, and the exit code is the same as without.
A unit whose last record read where a unit that runs writes waits for that one, though nobody declared the order.
Where nothing else can start or end and that one ran twice its last time, at least 30 s (10 minutes where it has no time), the run lets the unit go and says so on standard error: the unit is decided before that one ends, and where that one then changes what the unit read, the unit runs after it, in this run or the next.
A declared order, `needs` and `after` are never let go; `INCREMENTAL_HOLD_SCALE`, a number above 0 and at most 1, shortens these times for tests.

Somebody can also write a file after the engine looked at it and before the engine reads it: then the new content is in the answer, and the look does not show the write.
So what an answer rests on is looked at once more after it was read, the first time that a record or a decision asks whether it changed.
An engine built from f7f95126e545 or before did not do that.
There a unit could be kept on content that it had never read, where a plug-in named one asker for several units, so that they ran in one request, and two of them read the same file in two ways.
If somebody wrote the file after the engine had made the record of the first unit and before it read the file for the second, the second record named the new content.
Whole runs that were made for it, with the write placed at that moment, showed that for one file by its path and through a symbolic link.
A test of the check alone also showed it for a file and a directory that it is in, so do not count on another shape being safe.
Where you doubt a result from such an engine, run its unit once with `--force` while your files are in the state that you doubt.
The record of that run is the newest, and the engine looks at the newest first.
With your files in another state, an older record can still be the one that holds.

A file whose times changed and whose bytes, kind, permissions and target did not, as when another environment hard-links it from a shared cache, has not changed.
A file that somebody has open for writing, such as a database that a notebook uses, does not run its units: only another content does.
Who has a file mapped in memory can change it without another time, so each run reads such a file once for its decisions, and once more after each unit that had known it before.
That goes on until a run finds that nobody has it open, where [that is enough](#when-the-time-of-a-file-is-enough).
Three things are not seen: what is written through memory while a unit runs and taken back before the unit ends; what is written so while a unit runs that never used the file before, where the engine does not watch; and, on a file system in memory such as `/dev/shm`, what somebody writes so who opened the file after a run had read it.
`status` names each such file in a line that begins with `open`.
A unit whose own output is still open for writing when it ends runs again, as nobody knows what the output will hold.
`status` looks at each path once as well, since it runs nothing, and so do the reruns of `check`, which the engine starts itself.
`host` looks anew for each decision: the host runs the units itself.

### Edits during a run that are still not noticed

These are known, and each needs an edit at the moment that is named.
A unit can then be kept although what it rests on is another thing now.

- A read-only file that is replaced and put back while one unit runs: somebody puts another file that nobody may write at its path, as a hard link, and then the first one again.
- A read-only file with more than one hard link that is changed in place: somebody gives it the right to write, writes another text of the same length into it, sets its time back and takes the right away again.
  The engine then takes it for a file that only got another link.
- Under the recorder, a unit rewrites a file that it also reads, and somebody puts the old text back at most 10 ms after the last call of the unit that changed the file.
  The time of the file can not say then which of the two wrote last, so the unit is kept, and what it had written is not there.

## Running all again

`incremental-engine run --force` runs each unit that it settles, whatever holds, and `status --force` says so of each.
Where such a unit fails and an earlier result of it still holds, the same content gave a result once and none now.
Nobody knows which of the two is right, so the engine withdraws the earlier results, says so on standard error, and the next run starts the unit.
A result of that next run is kept as any other: where nobody saw what the run used, the unit runs each time until a recorded run gives a result.
Where something that the unit uses changed meanwhile, or the unit did not run because of another one, the earlier results stay.
Do not answer `may_keep` with null for this: null means that the unit can never be kept, so it goes into the record of that run, and the next run cannot use that record.

## If something else holds the order

A build tool that decides the order itself calls `incremental-engine host` and writes the `Host` lines of `src/message.rs`.
It asks which units hold, runs the others, and says what they did in the same `ran` lines.
A plug-in can answer the questions, or the host gives the answers itself with `found`.
Without a plug-in, the host has to see to it that its own known questions have the same answers after a run as before it, and in between.

## What is in the store

The store is a directory.
It is the engine's alone, also where it or a directory in it is a link to one elsewhere: that link leads on, and what the engine does not need there goes, so keep no file of your own in it.
`records`, `layers` and `stamps` start with their format and the SHA-256 of what follows, and a file with anything wrong in it is not used at all.
`sound` has such a line for each part that a run added, and is used up to the first part with anything wrong in it.
An engine also reads the `records` of the version before its own, so nothing runs because the engine is newer.
Each question of such a record keeps the meaning that it had there, and one that means something else now counts as changed.
A unit that is kept by such a record gets one in this version, and records that are older still are not read.
`objects` holds outputs under the SHA-256 of their content, and the keys that runs used.
`views` holds the lists of what units saw, each once.
`withdrawals` holds one numbered file for each time that a record was withdrawn, or that all reuse was switched off or on.
`incremental-engine withdraw` writes them.
`stamps` keeps the digest of each file for as long as its time, size and inode stay the same ([when that is enough](#when-the-time-of-a-file-is-enough)).
An engine reads each file once more where an older engine wrote `stamps`, and where another user did (with other groups or capabilities, or in another user namespace): that one could perhaps read what this one may not.
Two users of one store in turn so read each file again at each turn; give each its own `--store`, or as a host its own file of stamps.
One case is not seen: a rule beside the rights, such as Landlock, that keeps the same user from a file that it could read in an earlier run.
It also keeps each "yes" to a `may` for as long as the file, the user and the mounts stay the same, so such a question costs no call.
Another mode, owner or access list moves the time.
One case is not seen: a link on the way that now leads to the same file by another mount, which may only be read.
`sound` keeps, for each object that a run made or read and found to have the bytes of its digest, the time, size and inode that it had then.
While these stay the same, or only the engine's own links moved the time, an object is given out without a read.
`layers`, `stamps` and `sound` only save time, and can be deleted at any moment.
`incremental-engine collect` removes the records that nobody used for 30 days, and the objects that nothing names any more.
It refuses a store that has results of `leanplug`, and removes nothing there.
Of a unit that somebody used, it keeps the 16 newest results of each version of a plug-in.
What a result had that goes stays, in the file `left`: a unit can write elsewhere now while a file that it made still lies in a project, and who reads that file must not be kept.
Where all results of a unit have the same places, this is one short entry for the unit.
Else it is the places and the digests of the files, for the 16 latest of all results with the same places, and for those before them the places alone.
Whatever lies at such a place counts as left then, also a file that a person made: each unit that reads it runs each time, until somebody deletes the file or declares it as an input.
You meet that only where a unit once wrote to a place where it writes nothing now, its results from then are gone, the file still lies there, and another unit looks at it without declaring it.
That one runs in each run, though nothing changed, and says "it looked where `out/b` is, where `one` had a file once, and nobody knows any more whether it is this one".
So `left` does not grow with the number of results that go.
But each new output name costs about 94 bytes in the store and is never forgotten: a unit with a hash in the name of its output adds that much with each new hash.
Only `incremental-engine collect --days 0` empties `left`, and the whole store with it: a file can lie in a project for years, and nobody knows all projects with a store.
After that a file that an older result left in a project counts as your own: nothing takes it away, and a unit that reads it is kept on it.
Where that matters, delete the outputs in the projects as well, or check the projects out anew.
Other engines can use the store meanwhile, and it can be killed at any moment: on the way no result holds that did not hold before.
It also removes `sets` and `loads`, which older engines kept and this one never reads.
One engine at most works in a project directory at a time; another one ends with an error.
Several can share a store.
The engine compares file times, so the store and the project have to be on file systems with the same clock.

### When the time of a file is enough

A program that has a file mapped into its memory can change the file and leave its time as it was.
So before the engine keeps a digest for the time of a file, it asks the kernel whether somebody has the file open for writing.
If somebody has, no digest is kept, and [what that means for the units](#an-edit-while-a-run-goes-on) is another question.
What the answer "nobody" is worth depends on the file system:

- On ext4, XFS, Btrfs and tmpfs it is enough.
- On overlayfs it leaves out a program that closed the file and still has it mapped.
  Where the layer that takes the writes is on a disk, the kernel writes such a change to the disk by itself, and the next change gives the file a new time.
  So a digest is kept there once the file has not changed for 60 seconds.
  Before that each run reads the file again.
  The 60 seconds are `dirty_expire_centisecs` and `dirty_writeback_centisecs` in `/proc/sys/vm` with the kernel's usual values, and 25 seconds more for a disk that is behind.
  To find out whether that layer is on a disk, the engine makes a file on that mount once in each process, changes it through a map, and looks at its time.
- On any other file system, on overlayfs with that layer in memory, and where the kernel can't be asked, nobody can tell.
  A digest is kept there once two reads that are at least a minute apart gave the same.
  Each run says once that nobody can tell, with the first file for which that is so.

The kernel says nothing about a file that belongs to another user, unless the engine has the capability `CAP_LEASE`.
A digest of such a file is kept once a single `write` can't still be going on: ten seconds after its time, and one more for each 4 MB.

These changes are not seen:

- one through a map that a program makes after the engine has kept the digest, on tmpfs and on file systems such as virtiofs, where that does not move the time;
- one through a map on overlayfs, where the disk is further behind than those 25 seconds;
- one through a map that comes after a unit read the file and before the engine read it.
  This is so where the plug-in names the file only after the run and doesn't say what the unit read, as for a stage that reports only the names of its files.
  A recorder closes it, and so does a plug-in that gives the answer itself, from the bytes that the unit read.
  The engine doesn't take each young file for one that may have changed, since after a checkout every file is young and every unit would run twice.

If you think that this happened, end the program that has the file mapped, give the file a new time with `touch`, and run again.
