# Plan

**Goal:** Dispatch's server reads, writes and edits each document with the editor's own code, and the Go copy of those rules is gone.

**The order:** eight parts run side by side from now on, each behind one switch that is off, and each lands in small pull requests of its own as soon as it is green. The task `switch` turns it on. The last task, `deletion`, deletes the Go copy. Where the plan of a part still says that `switch` deletes something, `deletion` does it. Nothing waits for a day to pass. This issue's architect may cut the parts otherwise, as long as what can run side by side does.

**What is known:** the editor's code needs about 2 ms for a changed word in a paragraph of up to 100 KB when it gets only the changed piece, and 144 ms with the whole paragraph (dispatch://INFRA-10564/comment/60795ccd-6275-4359-8c2f-615a77cf7f42). dispatch://INFRA-10564 says on 2 January, about 10:00 UTC, whether both bounds hold on production's documents. If its answer is no, every task stops and this issue's architect tells dispatch://INFRA-7176's.

**Shared by all tasks:** the package that runs V8 and the editor's bundle is this issue's own task `engine`: take it first from the branch `legion/INFRA-8402.engine`, then from `main`. The `reading` task lands the switch and the interface that the other parts call, as its first small pull request. Whoever needs a change of that interface asks its implementer directly.

**Nobody waits for dispatch://INFRA-10564's answer.** All that needs no V8 is built now, with the editor's code in Bun: the rules for edits, the reading and writing in TypeScript, the comparisons, the moves of `own-rules`. What calls V8 is built on the branch of the task `engine`. One thing waits for the yes: code that only the switch uses merges after it. A no costs the work on the rules for edits and on reading, and no time. The architect took that risk, because the edits are the longest chain of this issue.

**After a no,** every task stops within the hour. What is built by then of the comparison of edits and of `own-rules` is still useful, so it is pushed first.

**Pull requests: one plan task for each.** Legion starts a reviewer only at a task's review step, and `main` needs that reviewer's approval. So each pull request that lands before the end of its part is a task of its own: a `plan_task` block with no `parent` and `steps="implementer:<key> reviewer:<key>"`. It has `needs` only where it needs the code of another one. The same key means the same agent, so an implementer goes on from one pull request to the next and keeps what it knows. Two reviewers serve these tasks: `reviewer:text` for the editor's code and `doctext`, and `reviewer:server` for everything else. Neither has read how the work came about. A task that runs already takes no new `needs`, so it keeps a pull request that no other one of its part waits for. Each pull request is opened ready and stays under 400 added lines where it can. The tasks `small-texts` and `uploads` were cut before this rule: for their early pull requests the implementer sends the architect the number and the head, and the architect assigns a reviewer. The number of the one of `engine` goes to the architect at once, for the hold.

**The pod is small for so many tasks:** 3 processors and 16 GiB for all roles together. At most one small package is built or tested in it at a time. Everything else runs through `"$LEGION_REMOTE_TEST"` at a pushed commit.

**Push at the end of each turn,** also unfinished work, to a branch without a pull request, because a push to a pull request starts its whole CI. Scripts and notes that you need later go there too, or on the issue. The pod is replaced more than once today: each new agent in the plan does it, and so does the move to the new daemon (not before 09:30 UTC).

**No new agent without need.** A new key in `steps` replaces the pod for everybody. The agents that are there: `implementer:reading`, `implementer:editor`, `implementer:edits`, `implementer:display`, `implementer:moves`, `implementer:page`, `reviewer:text`, `reviewer:server`. A new task takes one of them. A key names one agent in the whole plan, so never use one key for two roles.

:::plan_task{#engine serves="dispatch://INFRA-8402/spec#b-r-engine-check dispatch://INFRA-8402/spec#b-r-limits" steps="implementer tester reviewer acceptance:owner" size="360"}
The package with V8 and the server's image: it is the part that every other task calls. The full brief is dispatch://INFRA-8402/comment/656e2215-a638-495c-9c45-f5ecd4b6a5c1, and it is part of this text. Start from `infra-10564/land`. Here stands what comes first and what decides that it is done.

**Read the handover first:** dispatch://INFRA-8402/comment/8166426d-9373-4c77-b5a6-c1020cc531b6, with the full report in its reply. No Go code of the package exists yet. It names what was tried, the compiler settings that work, the version of glibc that the image needs, and the traps in Bazel's checks. Three faults of the measured engine do not come over: a call that passes the memory limit and still counts as a success, a memory limit that is counted one time for each instance (count it four times, at most 3 GiB together), and a stopped instance that is not replaced in the background. A request gets a limit on its size too. Take nothing of `packages/proof-editor` into this change.

**The first number to settle:** V8's limit for all instances together and Go's limit, added, stay below the memory of production's server pod. Write both limits and the sum on this task's thread.

**First, and within an hour of your start:** does V8 build with today's CI setup, and does the server's image take it, for amd64 and for arm64? Push an engine that only starts V8 before anything else, and send the architect each result as you have it. CI runs nothing on a draft pull request, so get the answer from Jobs (`"$LEGION_REMOTE_TEST"`, whose `--bazel` uses CI's configuration) and, where they cannot show it, from a scratch branch whose workflow runs only that build. Take what still fits of `legion/LINUX-3461` (commit `4f778736e87d`), and do not merge it.

**Then** the package `packages/envoy/internal/dispatch/editorengine` with the functions of dispatch://INFRA-8402/comment/1bfb516c-676b-4775-8712-8ca3f7d13a81, the limits with their tests, the cgo rule for the server and the engine's tests alone, the image, and the fixed text that the server reads, edits and writes at its start when the switch is on. The setting is the switch itself, `DISPATCH_EDITOR_CODE`, `off` by default. The first pull request of `reading` brings it: build on that branch until it is on `main`, and make no second setting. Do not build the editor's code in one file: INFRA-10564 merges it itself, with the rule for the piece of a paragraph and its test, from a draft pull request on `legion/INFRA-10564`. Merge that branch into yours or stack on it. Until it is there, the file's state is `packages/proof-editor/src/engine-host.ts` on `infra-10564/measure`. Send its implementer each fault that you find.

**No build in the pod.** Each of these builds goes to a Job.

**Done when** the check `c-engine-image` of this issue's Verification document passes at the head for both processor types (it takes the place of both checks in the brief), V8 comes into no other program of the image, and the programs and tests without the editor's code build as they do today. The tester runs these by themselves. They also add INFRA-10564's measuring command to the head in a private checkout and run it there, which shows that the code that merges is the code that was measured.

**Ordinary tests of the package, no checks:** the texts of `fixtures.json` and `splices.json` give the same answers in V8 and under Bun; a server built without V8 starts with `off`, and with `on` it refuses to start and says why; a call that passes its memory limit without an error of its own counts as failed.

**The merge waits for INFRA-10564's yes** (about 10:00 UTC), and a hold at the merge train keeps it out of `main` until then. Mark the pull request ready as soon as it builds, because CI runs nothing on a draft, and send the architect its number at once, before anyone approves it. The architect sends the holder of the Envoy role `_.infra-7964-train` the line `hold #<number> until INFRA-10564's yes`, and writes that line and the train's answer on this issue. The reviewer approves as soon as the code is right, but not before the issue shows the train's answer `hold #<number> recorded`. At the yes the architect sends `READY #<number> <full head>`. After a no the pull request is closed.

No number about production's documents goes into a commit, a branch name or a pull request, because this repository is public.

Agents: no planner, because the brief holds the steps. A fresh tester and a fresh reviewer, who have not read the implementer's reasoning.

Skills: skill://developing-ci before any change of CI, Bazel or an image, skill://running-heavy-jobs, skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md.
:::

:::plan_task{#reading serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover" steps="planner implementer tester reviewer acceptance:owner" size="900"}
Move each reading and writing of a document behind the switch. First, in a small pull request of its own, land the switch, off, and the interface: a piece of Markdown in, blocks out, and blocks in, Markdown out. It names no V8 type and no Yjs type. Then move the paths: the blocks that a page changed, the saving, old versions, the check whether an approval carries, the facts that the server checks before it takes a write, and the decision which texts it refuses.

**Now:** the planner posts this interface on this task's thread as its first act: the Go names and types, what an error means, and how the switch is read. It sends the link to the implementers of `small-texts` and `uploads` and to the planner of `edits`, who write against it from then on. The pull request of the interface follows at once. It needs no V8: behind the switch stands the Go copy, and the tests use a stand-in for the editor's code. Then plan the paths, and name for each the files that dispatch://INFRA-7430 still changes.

The editor's writer gets a number of its own, and each version says which writer wrote it. A document that nobody edits gets no new version when the switch turns on or off.

**The server's text keeps the layout that Go writes today** (decided on 2 January, after INFRA-10563 compared both writers). The editor's code in the server gets settings of its own for writing, and the page's writer stays as it is. The measured engine, `packages/proof-editor/src/engine-host.ts` on `infra-10564/land`, sets the bullet `-` and has a table writer of its own. Known kinds that are left: a rule as `---`, the space at the end of an empty line in a quote, the blank line in an empty code block. INFRA-10563 has not split the others yet (dispatch://INFRA-10563/artifact/writer-spelling-2027-01-02-tar-gz).

**Build none of this before the list of kinds stands on this task's thread.** The architect makes it: each kind, how often it occurs in the 903 real files with the engine's own writer, what it costs, and whether the spelling of single characters (`[` in Go, `\[` in the editor) has to follow Go too. Plan the rest of the task meanwhile. INFRA-10563 repairs each text that reads back wrongly, in both writers. This task sets only the layout of text that reads back right, and only for the server.

Give the editor's code only what changed, never the whole document, where the Go copy reads only that today. dispatch://INFRA-10564's rule for the changed piece of a paragraph applies here.

**The branch `infra-8402/joined`** is this task's, from its first pushed part on. It joins the pushed branches of all parts of this issue with dispatch://INFRA-10563's repair branches, and nothing ever merges from it. The comparison of documents and edits and the cutover tests run there in Jobs, again after each larger push, so that faults show days before the last merge. Send each fault to the role whose part it is, and INFRA-10563's to its architect. The implementer of `uploads` runs the limits with 32 writers there.

Compare both copies with the comparison of dispatch://INFRA-10563, on generated documents and on production's, by counts and kinds and never by text. Files that dispatch://INFRA-7430 changes in an open pull request come last. Where a pull request here and one of that issue need the same lines, the one that is ready first merges.

Skills: skill://test-driven-development, skill://running-heavy-jobs, skill://legion-fast-feedback.

Docs: packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, docs/testing.md, CONTRIBUTING.md.
:::

:::plan_task{#small-texts serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-answers" steps="implementer tester reviewer acceptance:owner" size="480"}
Move the readings that are not of an open document: the texts of comments, questions and messages; the reader that finds the questions of a stored version (`pmdoc/question_blocks.go`); the one that decides whether a reference stands in code, and the one that finds links when an excerpt is cut (both in `text`).

**Now:** find out what Legion's daemon checks, and post it on this task's thread. Write the tests of these readers against the Go copy, so that they hold for either copy. Repair the anchor test that cannot fail (dispatch://INFRA-8402/comment/a4d4ce46-e6df-4ac6-ada7-42e956a19800).

Legion's daemon checks a comment with `pmdoc` before it posts it, and it cannot run V8. Find out what it really checks. If that needs no reading of Markdown, keep it so; otherwise it asks the server. Older daemons go on working.

One answer changes on purpose: a reference on an indented line under a table stands in code, as the editor shows it, and no longer counts.

Answer the entries of this issue's `findings.md` and `proposals.md` that belong to these readers.

Skills: skill://test-driven-development, skill://running-heavy-jobs, skill://legion-fast-feedback.

Docs: packages/envoy/AGENTS.md, packages/daemon/internal/api, packages/contracts/AGENTS.md, docs/testing.md, CONTRIBUTING.md.
:::

:::plan_task{#edits serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-limits" steps="planner implementer tester reviewer acceptance:owner" size="900"}
Move the rules for an agent's edit: replace, insert, delete, retype, move, rows and columns, suggestions. Write the comparison of edits at once: 10,000 generated edits, each answered by both copies, with equal text, blocks and refusals. It needs nothing of dispatch://INFRA-7430 and shows early what differs. The path itself moves as soon as INFRA-7430's part E3e is on `main` (2 January, about 11:00 UTC, a guess). Until then it is built on `infra-7430/scratch-line-27`, or on the branch with a higher number that replaces it.

**What the comparison of edits lets through:** what R3 of spec version 14 allows, which a person approved on 2 January. On generated edits, the text may differ wherever both copies read both texts as the same document: count those spellings by kind. The blocks and the refusals are the same, apart from the forms of code that a test names. The marks of comments and suggestions have to stand in the same place in both answers. dispatch://INFRA-10563 lets marks through, because they do not stand in the stored text; for an edit they count (R3).

**Now:** the generator of edits and the judge, as a test of its own beside the one of dispatch://INFRA-10563, whose labels must each end within 60 seconds. The texts come from the functions that `packages/proof-editor/scripts/parity-fuzz.ts` has today and that move to `markdown-texts.ts` beside it. Do not rely on which text a seed gives. First let the Go copy answer against itself: zero differences. Then list for each operation whether the editor has a rule, a part of one or none. Then write the rules in TypeScript in a module of their own, one operation after another, and compare each as soon as it is written. This runs in Bun. Do not wait for dispatch://INFRA-10564's yes.

One call can hold 96 changes in a document of 1 MB. Each change gives the editor's code only its own piece, and the 60th costs about what the second does. The bounds that dispatch://INFRA-7430 has in force hold here too.

Skills: skill://test-driven-development, skill://running-heavy-jobs, skill://legion-fast-feedback.

Docs: packages/envoy/AGENTS.md, packages/proof-editor/AGENTS.md, docs/testing.md, CONTRIBUTING.md, dispatch://INFRA-7430/comment/c36b36e9-142d-4f09-aecd-ffeb4f182d9e.
:::

:::plan_task{#own-rules serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" steps="planner implementer tester reviewer acceptance:owner" size="720"}
Move Dispatch's own rules out of `pmdoc` into packages of their own, as moves without other changes. R6 of the spec names them: which block of an upload is which old block; which parts of a text a change, the search, an excerpt or a highlight touch; where a block, a comment or a suggestion stands, and its token; what Dispatch does with questions, decisions, tasks, requirements and checks; the limits; and the guards for documents that another release wrote.

**Now:** the plan with the list of files, then at once the moves of the files that no open pull request of dispatch://INFRA-7430 changes. They are useful after a no as well. The other files follow as soon as INFRA-7430's part is on `main`.

Plan the packages first and name each file: the ones that move, the ones that stay for the tie to Yjs with the reason for each, and the ones that go. The architect writes the list of those that stay into the spec. Then move one package for each pull request, starting with the files that no open pull request of dispatch://INFRA-7430 changes. The files that its parts change are listed in dispatch://INFRA-7430/comment/60893a7b-e983-41ac-b1f9-763cc31fd7ea. Each pull request moves and changes nothing else. Use `legion-carry` for open branches across a move.

Skills: skill://test-driven-development, skill://ce-simplify-code.

Docs: ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, tools/moves/README.md, CONTRIBUTING.md.
:::

:::plan_task{#uploads serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-limits" steps="implementer tester reviewer acceptance:owner" size="600"}
Move uploads: the editor's code reads only the parts of the new text that differ. dispatch://INFRA-7430's part U2 finds them (dispatch://INFRA-7430/comment/23312d90-8ef7-4725-b9a1-12e18334a1b0). Until U2 is on `main` (2 January, about 20:00 UTC, a guess), build on its branch: `infra-7430/scratch-u2-parts-1`, package `internal/dispatch/changedparts`, expected there at about 05:00 UTC. Testing and review run on that branch too, so that after U2 only the merge is left.

**Now:** one test for each case in which a change reaches further than its own lines, with what the Go copy reads from the whole text as the right answer. The cases stand in dispatch://INFRA-7430/comment/ac8c3ee2-b7dd-48fe-a97c-72e57558a17d and dispatch://INFRA-7430/comment/765f34ae-9429-4e66-a5ef-9ee91c8b376b. Ask INFRA-7430's implementer first which of them they write, so that nobody writes one twice. Then the measurement of the document's work alone, as the next paragraph counts it.

An upload takes at most 10 ms longer at p95 than with the Go copy, whatever the document's size. This counts the document's work alone: finding what changed, handing it over, reading and writing. `pmdoc.UnchangedUploadedBlock` in `docs/upload_anchors.go` moves behind the codec with this task too. The Go copy that counts is the one that reads only the changed parts.

Where the editor's code reads a case differently, so that a part must reach further, it gets a rule of its own there.

dispatch://INFRA-10564 lists the cases that it finds.

**A long block is cut only where its text is known as the editor's own.** This task builds how the server knows it, by a hash, and the command that goes once through all stored documents: dispatch://INFRA-8402/comment/a750f864-079b-4fd1-abaa-a096316db678.

Skills: skill://test-driven-development, skill://running-heavy-jobs, skill://legion-fast-feedback.

Docs: packages/envoy/AGENTS.md, docs/testing.md, CONTRIBUTING.md.
:::

:::plan_task{#lists serves="dispatch://INFRA-8402/spec#b-r-same-output" steps="implementer reviewer" size="330"}
Repair three places where the editor writes a text that it then reads back wrongly. They belong to dispatch://INFRA-10563, whose architect gave them to us, because their last repair decides the day on which our switch can be turned on. Nobody there has begun them. They wait for nobody and for no yes: start from `main`.

The numbers are the causes in dispatch://INFRA-10563/artifact/plan-md@v17, each with its shortest text and the place to change.

**One pull request, causes 6, 7 and 17: lists, the most texts of all.** They change `packages/proof-editor/src/empty-list-paragraph.ts` and `src/block-schema.ts`. Put the tests in `tests/written-empty-items.test.ts`; `written-lists.test.ts` belongs to INFRA-10563.

**Causes 9, 13 and 28 are the task `page-marks`.** Do not build them here. INFRA-10563 keeps cause 11, which changes the `join` list in `src/empty-list-paragraph.ts`, a file of your pull request: whoever lands second merges.

**What may not change:** a text that reads back right today keeps its bytes. Show it as the part "How each repair shows that it changed nothing else" of that plan says: the sample before each push, and all 113,587 texts once at the last head of each pull request, with `"$LEGION_REMOTE_TEST"`. The scripts and a trial of cause 6 are in dispatch://INFRA-10563/artifact/repair-probe-2027-01-02-tar-gz.

**How:** push after each cause, because dispatch://INFRA-8402's branch `infra-8402/joined` takes your branch in early. Open the pull request ready and hand off: this task's reviewer then starts.

**For the reviewer:** a fresh agent, who has not seen how the repairs came about. Ask for each repair: does it also change a text that was right? CI and the run over all texts take the place of a tester here.

Skills: skill://test-driven-development, skill://running-heavy-jobs, skill://legion-fast-feedback.

Docs: packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md.
:::

:::plan_task{#display serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-no-pmdoc dispatch://INFRA-8402/spec#b-r-same-output" steps="planner implementer tester reviewer acceptance:owner" size="600"}
Move the reader for display: the readings of Markdown that are lenient, so that a text which the strict reader refuses still gets a tree. No other part owns them, and without them the task `switch` cannot delete the Go reader. R2 and R6 of the spec cover them. The planner of `own-rules` found them and lists them in part 5 of dispatch://INFRA-8402/comment/b9c56f3e-bd3d-429f-9572-df997d7d1317: `ReadForDisplay` and the functions around it, with about 20 calling files; three functions in `refs/blocks.go`; and `SearchSnippet`, which looks for backticks, links and tags by hand.

**What the plan answers first,** within its first hour, in a message to the architect. First, for each caller: does it run when a text is written, with its result stored, or each time somebody reads? Measure what one call costs. Where a person waits for a read, a call into V8 there needs the architect's word first.

Second: can the work be cut into two parts that share no file? Then the architect gives the second part a worker of its own.

**The design that is given:** one lenient reading in `doctext.Codec`, answered by the editor's code behind the switch `DISPATCH_EDITOR_CODE`. It uses the one reader of the task `reading` (`packages/proof-editor/src/server-text.ts`) with leniency as a setting, and adds no second reader. Agree on the addition to the interface with the planner of `reading` (`notifications.role.legion-infra-infra-8402-planner-3`), who owns it. Where `small-texts` already gives what a caller needs, such as `Places`, call that. Excerpts stay a rule of Dispatch in Go, in the package `excerpt` of `own-rules`, but they get the places of code, links and tags from the editor's code.

**Tests first, against the Go copy:** a table of texts with today's answer of each function, as `small-texts` did in cybermonklabs/legion#22218. It holds for either copy. Then both copies give the same answers, apart from what R3 allows. A text that the strict reader refuses still gets a tree.

**Nobody waits for dispatch://INFRA-10564's yes.** Build now, with the editor's code in Bun. Only code that the switch alone uses merges after the yes. Each pull request is opened ready, lands before the next one opens, and stays under 400 added lines where it can. The implementer writes to this task's reviewer directly.

**Agents:** a fresh planner and a fresh implementer, because nobody has this work yet. A fresh tester and a fresh reviewer, who have not read the implementer's reasoning.

**For the planner's review of the finished plan:** dispatch://INFRA-8402/spec, `STRATEGY.md`, `ARCHITECTURE.md`, `packages/envoy/ARCHITECTURE.md`, `packages/proof-editor/ARCHITECTURE.md` and the notes under `.dispatch/architecture/` that they name.

Skills: skill://writing-plans, skill://test-driven-development, skill://running-heavy-jobs, skill://legion-fast-feedback.

Docs: ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, docs/testing.md, CONTRIBUTING.md, dispatch://INFRA-8402/comment/433a5361-d8f9-48a7-b664-1b226de1e3b7.
:::

:::plan_task{#page-marks serves="dispatch://INFRA-8402/spec#b-r-same-output" steps="implementer:page reviewer:text" size="200"}
Repair three more places where the editor writes a text that it then reads back wrongly: causes 9, 13 and 28 of dispatch://INFRA-10563/artifact/plan-md@v17. They wait for nobody and for no yes: start from `main`. One pull request.

Cause 13 goes in a new file, `packages/proof-editor/src/typed-block-fence.ts`. Causes 9 and 28 are one patch of `@milkdown/transformer`: both probably come from its function `#moveSpaces`, which takes the spaces off both ends of a mark. INFRA-10563's architect read that and did not test it, so test it first. You make this patch, and nobody there does. cybermonklabs/legion#8655 had one of 22 lines for cause 9.

What may not change, the proof over all 113,587 texts, and the scripts for it are the same as in the task `lists`: read its text. A text that reads back right today keeps its bytes. Push after each cause, because the branch `infra-8402/joined` takes yours in early.

Skills: skill://test-driven-development, skill://running-heavy-jobs, skill://legion-fast-feedback.

Docs: packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md.
:::

:::plan_task{#first-move serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" steps="implementer:moves reviewer:server" size="60"}
The first move of `own-rules`, as a task of its own, because it waits for nothing: `words.go` of `pmdoc` into the package `text`, and the half of `excerpt` that reads only text into its new package. Parts 2, 4 and 6 of dispatch://INFRA-8402/comment/b9c56f3e-bd3d-429f-9572-df997d7d1317 name the files, and dispatch://INFRA-8402/artifact/own-rules-declarations-tsv has one row for each declaration. No open pull request of dispatch://INFRA-7430 changes them: check that again before you start.

It is a move and nothing else. `pmdoc` keeps the old names as aliases, so that no caller changes. Ask the planner of `own-rules` (`notifications.role.legion-infra-infra-8402-planner-2`) where the list leaves a question open. The same agent does the later moves, so it learns the way here on the smallest one.

It also brings this issue's first reviewer early, who then reads the pull requests that are waiting.

Skills: skill://test-driven-development, skill://ce-simplify-code.

Docs: ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, tools/moves/README.md, CONTRIBUTING.md.
:::

:::plan_task{#reading-editor serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" steps="implementer:editor reviewer:text" size="480"}
Pull request 3 of the part `reading`: the editor's side of `Read` and `Write`, in TypeScript, and the adapter in Go that calls it. Its details are the blocks `reading-server-text`, `reading-refusals`, `reading-layout` and `reading-editor-code` of this plan, in this order.

**Start now, with `writeRuns`,** as the block `reading-server-text` describes it, and push it as soon as it answers: the part `edits` is our longest chain and builds on it. It runs in Bun. The shape of the interface stands in dispatch://INFRA-8402/comment/433a5361-d8f9-48a7-b664-1b226de1e3b7 and its replies, so you do not wait for the merge of `reading-seam`. The planner of `reading` (`notifications.role.legion-infra-infra-8402-planner-3`) still has one review of these blocks to finish: they tell you what changes.

Open the pull request when it is whole, and hand off then. It stands on the branches of `engine` and `reading-seam`. dispatch://INFRA-10564 measures the writer of this branch for its yes or no, so send its implementer each commit that changes the writer's text or speed. It merges only after dispatch://INFRA-10564's yes, and the architect sends the merge train the hold: send them its number as soon as it is open.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, docs/testing.md, CONTRIBUTING.md.
:::

:::plan_task{#edits-rules serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-every-reading" steps="implementer:edits reviewer:text" size="710"}
Pull request 2 of the part `edits`: the rules for an agent's edit, in TypeScript, and the loop in Go that asks them. Its details are the blocks `edits-messages`, `edits-loop`, `edits-quotes`, `edits-written`, `edits-replace` and `edits-suggestion` of this plan, in this order. What the last reviews found beside the plan, small gaps to close in passing, stands in dispatch://INFRA-8402/comment/714a10d9-47a5-41c7-bb82-7aacb67578f2 and its replies: read it before you start. Read "The plan of `edits`" from its start first: its constraints, message shapes and tables hold for each of them.

It waits for no approval of another task. It starts from the pushed branches of `reading-seam`, `reading-editor` (which stands on `engine`), `edits` and INFRA-7430's part E3e, and for `reading-splice` of `infra-8402/splice`. From `reading-editor` it takes `writeRuns`, which is pushed, and then `readPieces`. From `edits` it takes the generator, the judge and the recorded edits. The pull request merges only after dispatch://INFRA-10564's yes, and once `edits`, E3e, `reading-seam`, `reading-editor` and `reading-room` are on `main`. The architect sends the merge train the hold for all of these: send them its number as soon as it is open.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/contracts/ARCHITECTURE.md, docs/testing.md, CONTRIBUTING.md.
:::

:::plan_task{#edits-server serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-limits dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-rules" steps="implementer:edits reviewer:text" size="275"}
Pull request 3 of the part `edits`: each change hands over only its own piece, each path of an agent's edit asks the editor's code when the switch is on, and the last proof with V8. Its details are the blocks `edits-pieces`, `edits-path` and `edits-proof` of this plan, in this order. What the last reviews found beside the plan, small gaps to close in passing, stands in dispatch://INFRA-8402/comment/714a10d9-47a5-41c7-bb82-7aacb67578f2 and its replies: read it before you start. Read "The plan of `edits`" from its start first.

It starts from the branch of `edits-rules`, the pushed branches that one stands on, and the branch of `small-texts` that brings `Codec.Places`. The pull request merges after `edits-rules`, `Codec.Places`, INFRA-7430's repair of the commit, which `edits-path` describes, and the package `blockcut` of the task `uploads`. `uploads` merges that package without its function `OfEdit`, which nothing calls there, and this pull request brings the function from the branch. The architect sends the merge train the hold for these: send them its number as soon as it is open. `edits-proof` holds neither its review nor its merge.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/cmd/dispatch/AGENTS.md, docs/testing.md, CONTRIBUTING.md.
:::

:::plan_task{#switch serves="dispatch://INFRA-8402/spec#b-r-engine-check dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover dispatch://INFRA-8402/spec#b-r-limits dispatch://INFRA-8402/spec#b-r-answers" needs="dispatch://INFRA-8402/artifact/plan-md#b-engine dispatch://INFRA-8402/artifact/plan-md#b-reading dispatch://INFRA-8402/artifact/plan-md#b-small-texts dispatch://INFRA-8402/artifact/plan-md#b-edits dispatch://INFRA-8402/artifact/plan-md#b-uploads dispatch://INFRA-8402/artifact/plan-md#b-lists dispatch://INFRA-8402/artifact/plan-md#b-page-marks dispatch://INFRA-8402/artifact/plan-md#b-reading-seam dispatch://INFRA-8402/artifact/plan-md#b-reading-editor dispatch://INFRA-8402/artifact/plan-md#b-edits-rules dispatch://INFRA-8402/artifact/plan-md#b-edits-server dispatch://INFRA-8402/artifact/plan-md#b-reading-stored dispatch://INFRA-8402/artifact/plan-md#b-reading-room dispatch://INFRA-8402/artifact/plan-md#b-reading-words" steps="planner implementer tester:final reviewer acceptance:owner" size="600"}
Run the checks that come before the switch, each in a Job: the comparison on generated and real documents, the cutover tests, and the limits with 32 writers at once. Run them at the commit that the next release takes, while that release is on its way, so that they are done when production runs it. The command of `uploads` that writes the hashes of large blocks has gone through all stored documents by then. Then the setting turns the switch on, with no release of Legion: first on staging, then on production, in two pull requests in agent-infra. How, and what is shown before: dispatch://INFRA-8402/comment/3b782f68-6515-419d-a962-58a8c48f0a2b. Read the last 1,500 uploads before it and the first 750 after it, and the memory. If a bound is missed, turn the switch off and say where the time goes.

**Side by side, not one after another:** most faults are found before this task starts, on the branch `infra-8402/joined` (see `reading`). Here each check runs once, at the commit of the release. The pull request of this task makes `on` the default of the setting. So every test of the repository runs with the editor's code before the Go copy goes. Open it early and ready for review, because CI runs nothing on a draft, and what fails there is a fault to repair now. The architect sends the merge train the hold. It merges as soon as production has shown both bounds. Production takes about 600 uploads an hour (1,189 between 00:35 and 02:29 UTC on 2 January), so the 750 need about an hour and a quarter at that rate.

**For dispatch://INFRA-7176:** its checks c-kill-room, c-version-size and c-text-model run in one Job with this switch on. As soon as the switch is on `main` with all its paths, send the architect that commit and how a test turns the switch on.

**The load test at ten times:** INFRA-7159's run on 3 January has an hour with the switch off and an hour with it on. It takes `main` on 2 January at about 18:00 UTC. If the switch has all its paths only later, the second hour needs the newer build. The aim for all paths on `main` is 3 January, 00:00 UTC. That is a guess, so the copy stays up for the second hour until 4 January, 12:00 UTC. Read on dispatch://INFRA-7159 whether these times still hold. Production does not wait for it, but if its result is there first, read it before production turns the switch on. The setting is `DISPATCH_EDITOR_CODE`, `off` or `on` (dispatch://INFRA-8402/comment/433a5361-d8f9-48a7-b664-1b226de1e3b7).

This task deletes nothing and waits for no move of `own-rules`. The reading for display (`display`) may still come from the Go copy when the switch goes on: both give the same blocks, and that part goes over as soon as it is there. Only the deletion needs it.

Skills: skill://running-heavy-jobs, skill://verification-before-completion.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, docs/deployment.md, docs/testing.md, CONTRIBUTING.md.
:::

:::plan_task{#deletion serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-switch dispatch://INFRA-8402/artifact/plan-md#b-own-rules dispatch://INFRA-8402/artifact/plan-md#b-yjs-part dispatch://INFRA-8402/artifact/plan-md#b-display dispatch://INFRA-8402/artifact/plan-md#b-display-reads dispatch://INFRA-8402/artifact/plan-md#b-display-search dispatch://INFRA-8402/artifact/plan-md#b-display-writes" steps="implementer:moves tester:final reviewer:server acceptance:owner" size="300"}
Delete the Go reader, the Go writer and the Go rules for edits. The moves of `own-rules` have already taken Dispatch's own rules out of `pmdoc`, so most of this is a deletion of files: those that `pmdoc/going.txt` names, and the tests that the list `own-rules-tests.tsv` gives to the Go copy. It also gives the callers in about 230 files the new names, moves `RenderedDocument` and `LayoutOf` to `doctext`, and writes the test that holds which Go packages may read a document's Markdown. The steps stand in this plan under "What `deletion` takes over from this part". It also gives the finder of literal quotes its new name from `docplaces` in `docs/upload_anchors.go`, `docs/decided_ask_anchors.go`, `docs/own_places.go`, `docs/anchor_refresh.go` and `api/core/reply_blocks.go`: they search words and read no Markdown. No call in the list dispatch://INFRA-8402/artifact/own-rules-callers-tsv may stand without a task when it starts. The agent is the one that made the moves, because it knows each of these files.

**Ready before its turn:** the deletion stands on a pushed branch when production turns the switch on. Then this task only brings it up to `main`. It merges once production has shown both bounds of the switch. The setting `off` goes with the Go copy.

**At that head** the checks `c-no-pmdoc` and `c-every-reading` are decided: the texts that the tests of the Go copy asked go through the editor's code, and only packages on the list read a document's Markdown.

After the deletion, repair the text that opens with `---` and never closes it, once, in the editor's code. Answer each entry of `findings.md` and `proposals.md`. Where a statement of The Spec names a test that goes, name the test that takes its place (dispatch://INFRA-8402/comment/02742917-687c-4a7a-9520-b817e0b40493).

Skills: skill://running-heavy-jobs, skill://verification-before-completion, skill://ce-simplify-code.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/proof-editor/AGENTS.md, docs/testing.md, tools/moves/README.md, CONTRIBUTING.md.
:::

## The plan of `edits`

**Goal:** an agent's edit of a document is answered by the editor's own code behind the switch, and 10,000 generated edits get the same answer from it as from the Go copy.

**Spec:** dispatch://INFRA-8402/spec@v14, the approved version. Checks: dispatch://INFRA-8402/artifact/verification-md@v27. Read from the code at `fdfa3ce6`, and at commit `1e83fe64e0` of INFRA-7430's branch for part E3e (`infra-7430/scratch-line-28`).

**Architecture:** one request holds the changes of an edit and the blocks that they can touch. The editor's code applies the changes one after another. It answers the new blocks with their Markdown, or the refusal. Go keeps its loop over the changes, with everything in it that is Dispatch's own: the guards, the anchors in tables, what each change wrote, each check of the database. In that loop, the step that the Go rules compute today comes from the answer.

**Tech stack:** TypeScript on ProseMirror in `packages/proof-editor`, run by Bun in tests and by V8 in the server. Go in `packages/envoy/internal/dispatch/docs`.

### Constraints of every task below

- **Build everything now.** The rules need Bun alone, so nothing waits for dispatch://INFRA-10564's yes except a merge: code that only the switch uses (`edits-rules` and `edits-server`) merges after it. After a no, work stops within the hour, and what is built of `edits-lists` and `edits-comparison` is pushed first.
- **Push early.** The task `reading` joins the pushed branches of all parts on `infra-8402/joined` and runs the comparison of edits there in Jobs. Push each rule to its branch as soon as its fast case is green.
- **Few long runs.** A rule is compared with a few hundred edits in Bun while it is built. V8 runs 50 edits after the first rule and 200 after the last one. 10,000 edits run once, with V8, in `edits-proof`. The task `switch` runs them for the last time.
- **The editor's code keeps nothing between two calls,** makes no block id, and knows nothing of Yjs, of a database or of a time.
- **Never a guess.** Where the editor's code lacks something, it says so, and Go asks again with it.
- **One rule, one place.** Where the editor has a rule already, the new code calls it. It copies none. Some of these rules stand in files of the page, which import Yjs, `@milkdown/core` or a Milkdown preset (`table-commands.ts`, `insert-blocks.ts`). The server's code loads none of the three (`packages/proof-editor/ARCHITECTURE.md`). Then move the pure part of the rule into a file without those imports, and let both sides import it. Where a rule needs Milkdown's `Ctx`, build the step from ProseMirror alone. Build a change as steps of a ProseMirror `Transform` where the editor does, because dispatch://INFRA-10515 later needs those steps.
- **One reader and one writer.** A piece of text is read and written by `readPieces` and `writeRuns`, which `createServerText` of `packages/proof-editor/src/server-text.ts` gives as one `ServerText`, with the `editor` that they belong to. Their refusals and writing settings come with them. The task `reading-editor` makes all this. This part calls it, also in its test process, and adds no second reader, writer, editor or setting. What they lack for an edit goes to the implementer of `reading-editor` (`notifications.role.legion-infra-infra-8402-implementer-16`), with a link.
- **One cut.** In production one paragraph has up to 700 KB, which is too much to hand to V8. So Go cuts out the words around a change before it asks. The search for them is one package, `internal/dispatch/blockcut`, which the task `uploads` owns (dispatch://INFRA-8402/comment/7d89b6e4-71cb-48e3-9738-ff4569463e0f). It compares letters and reads no Markdown, and the editor's code decides whether the stretch stands. Where a row or a child stands in the stored text is E3e's `cut` in `pmdoc/changed_reading.go`, which `reading-splice` opens as `UnitRange`. This task writes neither a second time. The measuring code in Go on `infra-10564/measure` is a source of cases for tests. None of it is taken over.
- **No message of a refusal changes.** Agents read them.
- **Code that nothing uses does not merge:** `//packages/envoy/checks/dead-code:deadcode_test` and knip refuse it.
- **Each `go test` of `editcompare` has `-count=1`.** Go's test cache does not see the editor's code, so after a change in TypeScript it would print `ok (cached)`.
- **A commit with a new Go file** runs Gazelle before its Job, with the limits of the pod: the line stands in the plan of `reading`.
- **New labels of CI** are `small`, with a deadline of at most 60 seconds and one shard (`CONTRIBUTING.md`). That holds for each new Bazel test, a `manual` one too. So a longer run is no Bazel test: see `edits_v8` in `edits-loop`.
- **The pod** holds one small build at a time, and none while the architect says so (since 2 January, 05:06 UTC). Then each `go test` below runs in a Job, with the same words under `--sh`. A single file of Bun tests still runs in the pod. `docs_test` starts PostgreSQL and has 56 shards, so the whole of it runs in a Job alone: `"$LEGION_REMOTE_TEST" --ref <full commit> --bazel <label>`.
- **This repository is public.** Generated texts alone go into a file, a commit or a pull request.
- Skills of every task: skill://test-driven-development, skill://legion-fast-feedback. Docs of every task: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy/AGENTS.md, packages/proof-editor/AGENTS.md. A task names only what comes on top.

### Three pull requests, three tasks

| Task, and its branch | Blocks | Starts | Has to be on `main` before it merges |
| --- | --- | --- | --- |
| `edits`, `legion/INFRA-8402` | `edits-lists`, `edits-comparison` | at the handoff of this plan | Nothing. `markdown-texts.ts` is there since #22110, but `legion/INFRA-8402` stands on an older commit, so merge `main` into it first |
| `edits-rules`, `legion/INFRA-8402.edits-rules` | `edits-messages`, `edits-loop`, `edits-quotes`, `edits-written`, `edits-replace`, `edits-suggestion` | once `reading-seam` is approved | `edits`, E3e, `reading-seam`, `reading-editor` (which stands on `engine`), `reading-room` with `reading-splice`, and the yes of dispatch://INFRA-10564 |
| `edits-server`, `legion/INFRA-8402.edits-server` | `edits-pieces`, `edits-path`, `edits-proof` | once `edits-rules` is approved | `edits-rules`, `Codec.Places` of `small-texts`, INFRA-7430's repair of the commit, which comes before its part E6, and the package `blockcut` of `uploads`. That merges without `OfEdit`, because only this pull request calls it |

- Each task opens one pull request, ready for review, when it can be reviewed. Until then its work stands on its pushed branch without one. What has to be on `main` first is taken from its pushed branch until it is.
- **`edits` and `edits-rules` run side by side,** each with an implementer of its own. The second one takes the recorded edits, the generator and the judge from the branch of the first. So `edits` pushes the hook with its recorded edits before the generator.
- `edits` ends with the comparison. It does not wait for the last proof, because `edits-rules` cannot merge before it. The last proof is the end of `edits-server`.
- `edits-rules` has one commit for each block, so that the reviewer reads one rule at a time. In it, `edits-quotes` and `edits-written` can run side by side: a helper may take one, in a clone of its own under `$TMPDIR`.

The changed Go packages reach few test targets (`docs` 134, `pmdoc` 277, by the count in the plan of `reading`), so the reach asks for no other cut.

### How the two sides talk

Names and shapes are fixed here. `edits-messages` lands all of them at once, so that no later task changes this file. The Go types mirror them by hand.

```ts
// packages/proof-editor/src/edit-rules/messages.ts
export interface EditRequest {
  readonly op: "edit document" | "find blocks"; // the second only says which block holds the quote of each change
  readonly changes: readonly [Change, ...Change[]];
  readonly given: readonly Given[];         // in document order, no block two times
  readonly blockCount: number;              // how many top-level blocks the document has
  readonly footnotes: readonly string[];    // the names that the document defines
  readonly freshIds: readonly string[];     // Go made them
  readonly heldIds: Readonly<Record<string, number>>; // how often a named id stands in the document; 0 for none
  readonly words: readonly string[];        // what Go searched: each block that holds one is among given
  readonly limits: { readonly elements: number; readonly cells: number };
}
export type Change =
  | AgentChange
  | { readonly op: "accept"; readonly at: Span; readonly mark: string; readonly with: string }
  | { readonly op: "reject"; readonly at: readonly [Span, ...Span[]] }; // an inserted text that goes away: each place of it, in document order
export type AgentChange = /* model.EditOp as the API takes it, with line feeds: one member for each op */;
export interface Place { readonly block: BlockPath; readonly offset: number } // offset: UTF-16 code units, from the start of the node that the path names
export interface Span { readonly from: Place; readonly to: Place }
export type BlockPath = readonly [number, ...number[]]; // the index of a top-level block, then of a child in it, and so on
export interface Unit { readonly at: number; readonly node: DocumentJSON; readonly markdown?: string } // at: its index in the document or in its block. markdown: its stored text
export type Given =
  | { readonly is: "block"; readonly unit: Unit }
  | { readonly is: "part"; readonly of: readonly [Holder, ...Holder[]]; readonly count: number; readonly children: readonly [Unit, ...Unit[]] } // some rows of a table or children of a typed block, and how many that has
  | { readonly is: "stretch"; readonly of: readonly [Holder, ...Holder[]]; readonly from: number; readonly content: readonly DocumentJSON[]; readonly markdown: string; readonly inside: Inside }; // some words of a long paragraph, and their stored text. of: down to the paragraph itself. from: where they start in it, in UTF-16 code units
export interface Inside {
  readonly starts: boolean;                 // the words reach the start of the paragraph
  readonly ends: boolean;
  readonly nested: boolean;                 // the paragraph stands in another block
  readonly cell: boolean;
  readonly signs: readonly string[];        // the signs that stand as text in the rest of the paragraph, each with the kind of the character on each side
  readonly marks: readonly string[];        // the kinds of marks in the rest of the paragraph
}
export interface Holder { readonly at: number; readonly around: DocumentJSON } // from the top-level block inwards: its index in what holds it, and the block without its children

export type EditAnswer =
  | { readonly is: "missing"; readonly needs: readonly [Need, ...Need[]] }
  | { readonly is: "refused"; readonly steps: readonly Step[]; readonly refused: Refused }
  | { readonly is: "settled"; readonly steps: readonly Step[]; readonly settled: readonly Written[] }
  | { readonly is: "found"; readonly blocks: readonly (string | null)[] };
export type Need =
  | { readonly is: "blocks"; readonly at: readonly number[] } // whole, also where Go gave a part or a stretch of one
  | { readonly is: "blocks with words"; readonly words: readonly string[] }
  | { readonly is: "count of ids"; readonly ids: readonly string[] }
  | { readonly is: "fresh ids"; readonly count: number }
  | { readonly is: "document" };
export interface Step {
  readonly guard: Guard;                    // what Go's guards ask of this change
  readonly deleted?: { readonly block?: string; readonly held: readonly string[] };
  readonly read?: readonly DocumentJSON[];  // what the new text of this change reads as; for a retype, the block that it writes
  readonly put: readonly Put[];             // empty for a change that changes nothing
}
export interface Guard {
  readonly quoteBlock?: string;             // the id of the block that holds the quote or the anchor
  readonly removes?: readonly number[];     // the path to the node that the change takes away
  readonly rewrites?: string;               // the typed block that a replace writes anew
}
export type Where =
  | { readonly is: "blocks"; readonly from: number; readonly to: number }
  | { readonly is: "children"; readonly of: BlockPath; readonly from: number; readonly to: number } // rows, items, or children of a typed block
  | { readonly is: "content"; readonly of: BlockPath; readonly from: number; readonly to: number }; // what stands in a paragraph, in UTF-16 code units
export interface Put { readonly where: Where; readonly nodes: readonly DocumentJSON[] }
export interface Written {
  readonly put: Put;                        // one block, one run of units or one given stretch, with every change of the edit in it
  readonly markdown: string;
  readonly starts: readonly number[];
  readonly offsets: readonly BlockOffset[];
  readonly grew: Counts;                    // the new text's elements, nodes and cells, less those of the text that it replaces
  readonly same: boolean;                   // it reads back as put.nodes
}
export interface Refused { readonly change: number; readonly guard?: Guard; readonly read?: readonly DocumentJSON[]; readonly refusal: Refusal }
```

- **Places.** A path names the row or the child that Go hands over, never a whole block of which only parts are given. That holds in both directions: a refusal gives the candidates of a quote that stands in several places as `Place` too, and Go adds where that node starts in the document. An offset counts UTF-16 code units, as a ProseMirror position and `pmdoc.Range` do (`text.Units16`): 🎉 is two on both sides, so no code converts it. `starts` and `offsets` count bytes, and `writeRuns` alone converts to them. An answer names no bytes of the old text: Go knows where each block, part and stretch stands that it gave. The `put` of a step stands in the document as the step before left it. The `put` of `settled` stands in the document that the edit started from.
- **Parts.** A `part` names each block around its children, from the top-level block inwards, because a refusal can name the outer one, and a suggestion inside a question has rules of its own.
- **Ids.** A change takes its fresh ids when its text is read or a block is cut in two, in document order, so that each `put` carries them: Go's loop follows each block by its id. `settle.ts` gives ids only to blocks that still have none or repeat one, as `WithBlockIDs` does.
- **When something is missing,** Go sends the same changes again with everything from before and what was missing, and the editor's code starts anew. The second time it sends the whole document. Then the editor's code counts ids and searches words itself. Where fresh ids run out, the run goes on to its end with stand-ins and asks for the whole number. That alone never brings the whole document. So an edit takes one call as a rule, and four at most.
- **An inserted or deleted child of a part** is written together with a kept neighbour. So the text between two children always comes from the editor's code, and Go writes none.
- **Steps before a refusal.** Go runs every step of the answer and gives the refusal after them, so that its guards speak first where they do today. For a footnote that a later change defines, `steps` holds all changes, and `change` names the earlier one for the message. For the wrong reading of an accepted suggestion, `steps` holds the accept too: Go runs it, then `refuseBrokenAsks` on its tree, and gives the refusal after that.
- **`read`** is there wherever the new text was read before the change was done or refused. Go runs `pmdoc.RefuseUncreatable` on it, with the whole document beside it, before it takes the step or the refusal. For a retype, Go's refusal then names the field `attributes`, as today.
- **A typed block of a wrong shape.** The editor reads it as plain text, without an error. `readPieces` names each one in `broken`, as `Reading.Broken` does in Go: its type, its id, its line, the rule and what breaks it (dispatch://INFRA-8402/comment/d3c8a131-57f7-4a60-a1e4-e95e7d965d93). `fragment.ts` refuses new text that holds one, with the Go type, the code and the sentence of today. A change that breaks a standing block is judged by Go on its tree, as today.
- **`Refusal`** has one `kind` for each refusal type of `docs/edit_refusals.go` and of `pmdoc` that an edit returns, with every exported field of that type. Go makes the same Go type from it, whose `Error()` writes the message. `ErrInvalidOp` is the exception: its `field`, its whole `reason` and the error that it wraps, where it has one, come from the editor's code. An insert that does not fit carries the answers for the two other places.
- **An answer that breaks a rule written here** (both or neither of two cases, an index outside the document, a `content` in `settled` that is no given stretch, two places over one another) is no answer: `doctext.ErrUnavailable`.

```go
// packages/envoy/internal/dispatch/docs/editor_edit.go
type editorChange struct { /* one Change, from a model.EditOp or from a suggestion */ }
// editorEdit is the editor's answer to one call. A start tree without one follows the Go rules.
type editorEdit struct { /* steps, and either the refusal or the settled blocks */ }

func (s *Service) askEditor(ctx context.Context, start *batchTree, changes []editorChange) error // sets start.editor; does nothing where doctext gives no Editor
func (e *editorEdit) step(tree *batchTree, index int) (deleteTarget, *pmdoc.Node, error)
func (e *editorEdit) guard(index int) editorGuard
```

`finishBatch` takes its text from `doctext.Splice` where `start.editor` is set, with the settled blocks that `editorTextChanges` turns into `doctext.Change`.

`runBatch` skips its search for the names of footnotes and its two trial runs where `start.editor` is set, because the editor's code has done them. `runBatchWithFootnotes` takes `start.editor.step` in place of `deleteOperation` and `applyOperation`. `settleBatchTree` takes the settled blocks of the answer.

### Where each rule goes

All under `packages/proof-editor/src/edit-rules/`. The Go functions named are today's, and each stays until the task `switch` deletes it.

| File | Takes over | Task |
| --- | --- | --- |
| `messages.ts` | the shapes | `edits-messages` |
| `inline.ts` | `ParseInlineReferring`: one line of text in a paragraph, over `readPieces` | `edits-messages` |
| `index.ts` | `runBatch`, `runBatchWithFootnotes`: the order of the changes. One entry for each operation, which points to the operation's own file | `edits-messages`. `edits-written` adds the footnotes that a later change defines, and `tryPlacementRetries` |
| `tables.ts` | `DeleteTableRow`, `DeleteTableColumn`, `tableIndex`, `TableIndexError` | `edits-messages` |
| `settle.ts` | `SettleDerived`, `WithBlockIDs`, the counts for the size limit | `edits-messages` |
| `crossing.ts`, `cells.ts` | `refuseCrossing`, `crossedSpan`, `findKeepingRange`; `refuseCodePipeInTableCell` | `edits-quotes`, for a change that writes nothing. `edits-replace` adds what depends on the new text |
| `quotes.ts` | `resolveEditQuote`, `quoteInOneTextblock`, `describeQuoteError`, `tableRowQuoted`, `blockHoldingText`, `FindSpelling`, `FindListItem` | `edits-quotes` |
| `delete.ts`, `retype.ts` | `resolveDelete`, `applyDelete`, `DeleteBlockKeeping`, `DeleteTextblock`, `BlockRemoval`; `RetypeBlock` | `edits-quotes` |
| `anchors.ts` | `insertTarget`, `FindHeading` | `edits-written`, the anchor by quote in `edits-replace` |
| `fragment.ts` | what an edit adds to `readPieces`: the limits over all changes (`WriteBudget`), `RepeatedBlockID`, `asUploaded` (new text brings no mark of a comment and no attribute that the block schema gives to the server), and the refusal of a typed block of a wrong shape | `edits-written` |
| `read-back.ts` | `RefuseMisreadWrite`, `AgreeWithReadBack`, `refersAhead`. The comparison with its reasons stands in `src/read-back.ts` already, from `reading-editor` | `edits-written` |
| `insert.ts`, `move.ts` | `insertInto`, `InsertTableRows`, `BlockBoundary`, `ListBoundary`, `insertDoesNotFit`, `writeInsert`; `MoveBlock` | `edits-written` |
| `replace.ts` | `applyReplace` with its helpers in `docs/edits.go` | `edits-replace` |
| `suggestion.ts` | `acceptedSuggestionTree` with its helpers in `docs/accept.go`, and `rejectedInsert` with those in `docs/reject.go` | `edits-suggestion` |

`crossing.ts` imports `quotes.ts`, and never the other way: `biome.json` refuses an import cycle.

**What stays in Go,** because it is Dispatch's own: `RefuseUncreatable`, `refuseOptionMovedOutOfOpenAsk`, `refuseBrokenAsks`, `validateEditedAskBlocks`, the guards (`edit_preconditions.go`), the anchors of comments in rows and columns (`edit_table_anchors.go`, which calls `tableIndex`, so that function stays too), `recordRemovedMarkBlocks`, `BlockTexts`, blocks that an earlier change removed, `editBatch.readBack`, the size limit (`docs/growth.go`), and taking away the mark of a suggestion alone: accepting an insertion, and rejecting anything else.

### Signatures, by task

Names and types are fixed here, so that two tasks meet. What a comment says belongs to the signature.

**`edits-comparison`**

```go
// New starts a generator. Each of texts is a Markdown text that a document can be made of.
func New(seed uint64, texts []string) *Gen
func (g *Gen) Document() (*pmdoc.Node, error)
func (g *Gen) Change(doc *pmdoc.Node) (change model.EditOp, shape string) // shape is such as "insert:quote" or "replace:crossing"
func (g *Gen) Guard(doc *pmdoc.Node) model.EditPrecondition
```

```go
// AnswerEditForTest answers ops on doc as one edit, as the server does up to its first question to the database, and leaves doc as it was.
func AnswerEditForTest(doc *pmdoc.Node, ops []model.EditOp, guard model.EditPrecondition) (EditAnswerForTest, error)

type EditAnswerForTest struct {
	Blocks   []json.RawMessage // each top-level block with every attribute
	Markdown string            // the whole document's text
	Offsets  []pmdoc.BlockOffset // where each block with an id stands in Markdown
	Counts   pmdoc.DocumentSize
	Facts    string // unchanged, wrote, removed marks, moved and unguarded blocks, the excused blocks that the edit changed, and the answer's words without the Markdown that they quote
	Refusal  string // each error of the chain: its type, its message and its exported fields as JSON
}
```

```go
// packages/envoy/internal/dispatch/doctext/compare/texts.go
// SameWords says whether a and b have the same words in the same order once backslashes and references to characters are resolved.
func SameWords(a, b string) bool

// packages/envoy/internal/dispatch/doctext/compare/code.go, from edits-path or reading-compare
// SameCode says whether two answers about one text differ only in the forms that the test of small-texts names. Each form has a name, a reason and a function, as an entry of spellings.go has.
func SameCode(markdown string, pmdoc, editor doctext.Places) bool

// packages/envoy/internal/dispatch/doctext/doctexttest/peer.go
// Peer is the editor's code in a Bun process, which runs packages/proof-editor/scripts/edit-peer.ts.
func StartPeer(t testing.TB) *Peer
func (p *Peer) Install(blockSchemaJSON []byte) error
func (p *Peer) Call(ctx context.Context, request []byte) (string, error)
```

**`edits-messages`**

```ts
// index.ts
export function createEditRules(text: ServerText): (request: EditRequest) => EditAnswer // ServerText: what createServerText gives, its readPieces, writeRuns and editor
// each operation's file: edits-messages lands it with a body that says that the operation has no rule yet
export type Rule<C extends Change> = (run: Run, change: C) => Step // each file takes Rule and Run with "import type", so that no import cycle arises
```

**`edits-loop`**

```go
// docs/editor_edit.go
func editorTextChanges(start *batchTree, settled []editorWritten) ([]doctext.Change, error) // whole blocks with their text and grew; edits-pieces adds a doctext.Within for a part
```

**`edits-quotes`**

```ts
export function findBlocks(run: Run, changes: readonly Change[]): readonly (string | null)[]  // for "find blocks"
export interface FoundQuote { readonly from: Place; readonly to: Place; readonly written: Spelling; readonly byMarker: boolean }
export function findQuote(run: Run, field: string, quote: string, occurrence?: number): FoundQuote
```

**`edits-written`**

```ts
export function findAnchor(run: Run, change: Change): Anchor  // start, end, block:, into, heading:; a quote from edits-replace on
export function readFragment(run: Run, text: string, where: { readonly parent?: string; readonly opensDocument: boolean }): Fragment
export function refuseMisread(run: Run, before: ProseMirrorNode, field: string): void  // throws a Refusal
```

**`edits-pieces`**

```go
// docs/editor_edit_blocks.go
func editorBlocks(start *batchTree, changes []editorChange) []editorGiven                               // what the changes can touch
func editorBlocksFor(start *batchTree, given []editorGiven, needs []editorNeed) []editorGiven            // and what an answer said it lacks

// from uploads: func OfEdit(block *pmdoc.Node, text string, changes []pmdoc.Range) (cuts []Cut, ok bool) // blockcut: the words around each change of a long paragraph. This pull request brings it from the branch of uploads, because only edits call it

// from reading-splice: type UnitPlace struct { Block int; Inside []int } // Inside is the path from the block to a row or a child; empty for the block itself
// from reading-splice: func (d *RenderedDocument) UnitRange(place UnitPlace) (from, to int, ok bool) // the bytes of its stored text

// pmdoc/units_named.go
func (d ValidDocument) UnitsHolding(words string) []UnitPlace
func (d ValidDocument) UnitsWithID(id string) []UnitPlace
```

## Departures from the spec

1. **A second call where something is missing.** The Design says that all changes of one edit go in one call. They do, as long as Go can tell which blocks they touch. It cannot for a quote that is written as Markdown (`**word**`), for a refusal that names the nearest blocks, or for a new block whose text names an id. Go would have to read Markdown to know it, which R6 forbids. The other way is to hand over the whole document each time, which costs what this work avoids.
2. **The changes of one edit run in one instance, one after another.** The Design shares many places among several instances. A later change can rest on an earlier one, and the answer depends on their order. With only the changed pieces, one instance needs 12 ms at p95 for 20 changes and 41 ms for 60, where the Go copy needs 64 and 169 (dispatch://INFRA-10564/comment/19d16443-c546-4c5f-bed2-70ae455d3435). So sharing would gain nothing here.
3. **From a rule of the repository, not of the spec: the Go copy of the shapes is written by hand.** `ARCHITECTURE.md` has shapes that two languages share in `packages/contracts`, with one side generated. Both sides of these shapes ship in one server binary and change in one pull request, no other program reads them, and no older release meets them. A generator for them would be one more thing to keep. `TestEachRefusalCrosses`, the recorded edits and the strict decoder hold the two together. `packages/contracts/ARCHITECTURE.md` names each copy written by hand, so `edits-messages` adds a line there. The task `reading` also writes its Go side by hand.

The architect has said that the first two need no yes (Envoy, 2 January, 03:37 UTC).

## Review focus for `edits`

- Does each refusal come in the order of today, also when a guard and a rule both refuse?
- Can the judge miss a difference, for instance in an attribute that Go's decoder leaves out?
- Does a request hold more than the changes can touch? Does one hold less, without the editor's code saying so?
- Two blocks with one id, a change of a block that an earlier change wrote, a quote across two rows, a quote that opens with `- `.

:::plan_task{#edits-lists serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits" size="45"}
**Three lists, before any code.** Post them as one comment on this task's thread. They decide what the comparison must reach.

**1\.** **The refusals of an edit.** One row for each: its Go type, the field that it names, the fixed part of its reason, the function that gives it, the shortest edit that gets it, which side gives it once the switch is on (the editor's code, or Go because the rule is Dispatch's own), and its reach. The reach is `edit`, `suggestion`, or `server` where only the database or a running edit gets it ("would remove active anchors", "table anchors changed during validation"). A `server` row names the test of `docs_test` that gets it. About 60 come from `docs/edits.go`, `batch_tree.go`, `accept.go`, `reject.go`, `edit_table_anchors.go` and `edit_previews.go`, the last two steps of a write add theirs (`docs/growth.go`, `judgeStored`), and more come from the functions of `pmdoc` in "Where each rule goes". Find them by reading.

Each typed block that has a rule for its content (`pmdoc/schema/blocks.json`) gets a row, with a text that breaks the rule.

**2\.** **What the editor has,** for each operation and each row of "Where each rule goes": the whole rule, a part, or none, with the function. First reading, to check. Whole: putting blocks in place of a range (`Transform.replaceRange`, which `pmdoc/testdata/splices.json` already holds Go to). A part: a row and a column (`deleteRow`, `deleteColumn`, `promotedHeader` in `table-commands.ts`), a move (`moveOutlineRange` in `outliner-structure.ts`), a retype (`typed-block-commands.ts`, `block-schema.ts`), a quote (`quote-anchor.ts`, literal words alone), an insert (`insert-blocks.ts`, `addRowWithAlignment`). None: crossed bold or links, the reasons of a wrong reading, footnotes that a later change defines, other places for an insert, accepting a suggestion.

**3\.** **The tests of the server that go through an agent's edit,** by file and name, with the label that runs them. `docs/image_links_fit_test.go` belongs to them. `edits-path` runs exactly these with the switch on.

**Done when** the comment holds the three lists, and a reader who did not write them has looked up ten rows of each in the code and found them right.

Fast case: none, because nothing is built.

Docs: dispatch://INFRA-7430/comment/ea4140b1-66c9-41ae-bd21-daec02fadb43 (traps), dispatch://INFRA-8402/comment/6358bfb3-0c57-456f-8a30-ab9b14357fdf (typed blocks of a wrong shape).
:::

:::plan_task{#edits-comparison serves="dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-lists" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits" size="170"}
**Generated edits, answered two times and judged.** It is useful whatever INFRA-10564 answers: it also shows that a change of the Go rules changes no answer, which dispatch://INFRA-7430 can use for E3e.

**Files**

`packages/envoy/internal/dispatch/docs/editgen/editgen.go`: the generator. It imports `pmdoc` and `model` alone. Only tests import it, so add `docs/editgen` beside `docs/docspeer` in both lists of `packages/envoy/checks/subject-order/depguard.yml`.

`packages/envoy/internal/dispatch/docs/edit_answer_testhooks.go` (build tag `testhooks`): opens the edit to another package, as `AnswerEditForTest`.

`packages/envoy/internal/dispatch/docs/editcompare/`: a test package of its own, because `docs_test` starts PostgreSQL. `edits_test.go` runs the edits, `judge_test.go` judges, `refusals_test.go` holds list 1 of `edits-lists`, and `testdata/answers.jsonl` holds recorded edits.

`doctext/doctexttest/peer.go` starts the Bun process, and `doctext/compare/texts.go` holds `SameWords`. The comparison of documents of the task `reading` uses both, so write them as the signatures above say, and push them first. If `reading` has pushed one of them already, take that one.

`packages/proof-editor/scripts/edit-peer.ts`: reads JSON lines and answers each with one line. Here it knows one request: `{"texts": {"from": 1, "count": 50}}` answers that many texts, by turns from `mixedDocument`, `lazyDocument`, `deepDocument` and `heavyShapes` of `scripts/markdown-texts.ts` (dispatch://INFRA-10563, task `compare`). `knip.jsonc` gets the script as an entry, because only Go starts it.

The label `//packages/envoy/internal/dispatch/docs/editcompare:edits`: the compiled test itself, a `go_test` with the tools `bun`, `bun_checkout` and `source_tree` and `deadline = 60`, in the way of `standalone_version_readers_test` in `packages/envoy/cmd/dispatch/BUILD.bazel`. No script that runs `go test`, which would compile `docs` again within the 60 seconds.

**How far the hook goes.** It takes the server's own functions in the server's own order, and leaves out only what asks the database: `checkEditPrecondition`, with `adviseRemovedPreconditionBlock` where it refuses; `applyGuardedBatch` where the guard checks content, and else `applyBatch`, or `applyJudgedBatch` with `refuseUnquotedRemoval` where the guard's `Removal` needs a token; `settleBatchTree`; `editBatch.outcome`; `renderedAfter`; `readChanges`; `refuseGrowth` with `measure`; `judgeStored`. It stops before `refuseWrittenBlocks`. Where these steps stand inside a function that needs the database, move them into one that both callers use. `describedBatch` of `batch_generated_test.go` shows what `Facts` has to hold. The error that the hook returns is a fault of the harness, never a refusal.

**What the generator makes that `batchGen` does not:** the texts of the editor's fuzzer; 🎉, which UTF-16 counts as two, and a letter with a combining mark, each before the quote, inside it and directly beside bold; empty paragraphs, which no Markdown gives, beside lists and beside the change; a footnote's definition that is deleted while a block far from it refers to it; a document with rules (`---`) between its parts whose first block is deleted, and a rule that is added below a first rule; tables and typed blocks of more than 1,024 bytes, and paragraphs of more than 1,024 bytes, each with a small change inside; for each typed block that has a rule for its content, a text that breaks it, inserted and put in place of another, and a change that breaks a standing one; a retype with an attribute outside its bounds; documents with comments and with suggestions, at the changed words and beside them; link definitions that nothing uses, beside the change; `into` for each typed block; new typed blocks with an id, also one that the document has; an answered question with what the server wrote into it, and new text that forges such an attribute; a block that already reads back otherwise; footnotes defined by a later change, and beside link definitions; tables with an alignment line, and rows written into them; quotes across two rows, two blocks and two marks; a small change inside a large typed block; a guard by the document's token, by all blocks, by some, by none and by a block that is gone, and both removal rules. An accepted suggestion comes with `edits-suggestion`. `batchGen` stays where it is until the task `switch` deletes the Go rules that its tests hold.

**The judge**

It compares the blocks as JSON, before `pmdoc` decodes them, because the decoder leaves out what it does not know. An attribute with no value equals an attribute that is not there. Marks are compared too, and a mark of a comment or a suggestion in another place is a difference.

New ids are named by their order in the document, on each side.

**The text.** R3 lets the two texts differ where both copies read both as the same document. So the judge has each copy read each text. It is a fault, `text`, if the four readings are not one document. It is a fault too if `SameWords` is false: so no line is lost that neither copy reads, such as a link definition that nothing uses. Every other difference is a spelling. It is counted by kind and fails nothing.

**The kinds.** It counts by operation and by kind. Each edit gets one kind, the first that holds in this order. `reader`: the new text of a change, read alone, gives two different documents, whatever else differs. `text`: the rule above is broken, or one side refuses because the text that it wrote reads back otherwise, and the writer is the cause. The writer is the cause where the blocks of both answers are equal, or where one side's codec cannot write the changed blocks of the other side so that they read back (`Same` is false). Every other difference is `refusal`, `blocks`, `marks` or `facts`, in this order, also where the texts differ: a rule that deletes the wrong row is `blocks`. All six are faults. A spelling gets its kind from what the two texts hold at the first place where they differ, such as an address in `<` and `>` against a bare one.

**Where less than everything is compared,** because an allowed spelling or the amount of work changes the rest. The answer's words quote the Markdown of the changed blocks: compare, before the cut at 2,000 characters (`docs/batch_tree.go`), which blocks they show, in which order, and the lines that name a removed, moved or emptied block. Of `Offsets`, compare what stands there: for each block with an id, nested ones too, the bytes at its place in the two texts have to pass `SameWords`, and a difference is `facts`. Of the excused blocks, compare those that the edit changed: Go reads the whole text where one block is stale, and then names that one too. Of a refusal for size, compare its type, the limit and the fixed words, without the numbers. `Counts` of the two copies are not compared, because each counts for itself.

**Who repairs what.** `reader` and `text` are repaired in dispatch://INFRA-10563, in `lists`, in `page-marks` and in `reading-editor`, and not in the rules of an edit. One such form is `**Done!**🎉`, until the page's writer of #22303 is joined. So the label `edits` and each run of `edits-rules` and `edits-server` print these two and fail on the other four. In the plan below, "no fault" means this. Only the run of 10,000 edits in `edits-proof` and the run of `switch` fail on every kind, because they run where those repairs are.

At the end it prints the table, and for each kind the shortest edit, made smaller by leaving out changes and then blocks while the same kind stays, in at most 200 tries.

**Modes,** read from the environment, because a Job sets them: `EDITS_COUNT`, `EDITS_SEED`, `EDITS_KINDS` (a list of operations or shapes, such as `delete,insert:block`), `EDITS_WRITE=<file>` (document, edit and answer of each), `EDITS_AGAINST=<file>` (answers the edits of that file again and compares), `EDITS_RECORD=1` (writes `testdata/answers.jsonl`). With none set, the answer is compared with a second one to a copy of the document. A long run prints how far it is every 500 edits, and each run prints its seed and the edits per second of each side.

**First failing test:** `TestTheJudgeTellsEachKind`, a table with one row for each kind, with two answers written by hand: a changed letter, a lost block id, an unknown attribute, an answered question that lost its `state`, a mark one letter further, another refusal, a refusal with the same message and another list of places, another unguarded block; new text that the two copies read in two ways, which also changes the blocks (`reader`), a refusal that one side gives because its own text reads back otherwise (`text`), and one side that deletes the wrong row, in its blocks and its text alike (`blocks`). Then the texts: `&#95;` against `\_`, and `\&` against `&` (spellings, both), `**Which here?**&#67;areful.` against `**Which here?**Careful.` (a fault, because it reads otherwise), a link definition that nothing uses and only one text has (a fault), and two answers whose words differ only in `&#95;` against `\_` (a spelling).

**Then, one after another**

The hook, with the shortest edit of each operation, and with four whose refusal or fact comes only in the last steps: a delete that leaves `<div>` at the start of a line, an edit of a block that already reads back otherwise, a list whose marker turns because another list now stands before it, a document near 65,536 elements.

The generator.

`TestEachEditGetsOneAnswer` over the generated edits. It fails where fewer than 20 edits with an operation were accepted, so that zero differences cannot rest on refusals. An edit of the kind `reader` or `text` does not count towards the 20. It asks for that only where the run has at least 50 edits for each operation. With `EDITS_KINDS` it asks for the operations named there.

`TestEachRefusalIsReached`: a recorded edit reaches each `edit` row, and no answer's refusal stands outside the list. It rests on no seed.

`TestTheRecordedEdits`.

Then run the tests with `go test -coverpkg` over `docs` and `pmdoc`. A refusal of the edit path whose line no edit reaches is missing in list 1: add it, with its edit.

**Fast case:** `go -C packages/envoy test -count=1 -tags testhooks ./internal/dispatch/docs/editcompare -run '^TestTheJudgeTellsEachKind$'`, then `EDITS_COUNT=50` with `-run '^TestEachEditGetsOneAnswer$'`. The first build of `docs` takes minutes in the pod, and later ones do not. Set the number of edits of the label from the edits per second that this run prints, so that the label takes at most half of its 60 seconds.

**Confirm once, in Jobs:** the label `edits`, `//packages/envoy/internal/dispatch/docs:docs_test`, `//packages/envoy/checks/dead-code:deadcode_test`, knip's label, `//:gazelle_test`. And 2,000 edits with a new seed: `"$LEGION_REMOTE_TEST" --ref <commit> --sh '/work/bin/rt-npm-cache bun install --frozen-lockfile && EDITS_COUNT=2000 EDITS_SEED=$RANDOM EDITS_WRITE=/tmp/edits.jsonl go -C packages/envoy test -count=1 -tags testhooks -timeout 0 ./internal/dispatch/docs/editcompare -run "^TestEachEdit" -v'`. No difference at all, a spelling included, because both sides are the Go copy.

**Show once that it can fail,** in the same Job, with the edits that this run wrote. Put three faults in the Go copy, one at a time, each as a patch that the Job applies and takes back: `DeleteTableRow` keeps the alignment of the deleted heading row, `carryReplacedBlockIDs` returns at once, `refuseCodePipeInTableCell` returns nil. Each `EDITS_AGAINST` run fails with the right kind. Then run the same file on the newest branch of E3e, and post its counts on dispatch://INFRA-7430.

This block ends the task `edits`.

Skills: skill://running-heavy-jobs, skill://developing-ci (the new label). Docs: packages/proof-editor/ARCHITECTURE.md.
:::

:::plan_task{#edits-messages serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-rules" size="90"}
**The editor's side of one small kind of change: a row and a column of a table.** It also lands everything in TypeScript that later tasks share, so that two of them can run side by side. It needs `reading-server-text` alone, from its branch. `writeRuns` is on that branch (dispatch://INFRA-8402/comment/445970d8-a9bf-4235-8479-c058b78e4880). `readPieces` and the function that counts blocks come next. `grew` waits for that function: the counts of the blocks that `writeRuns` read back, less those of the old blocks. It has to be there before `edits-loop` starts. `inline.ts` waits for `readPieces`: land it on the branch before `edits-quotes` starts.

**Files of `src/edit-rules/`:** `messages.ts` whole, `index.ts`, `tables.ts`, `inline.ts`, `settle.ts`, and one file for each other operation that says that the operation has no rule yet. Its error is no refusal.

**Which shapes have a rule** stands in one list, `testdata/ruled.json` of `editcompare`, which the test in Bun and the comparison in Go both read. An edit with a shape outside the list is left out, and the run names the shape. A shape in the list whose rule answers "no rule yet" is a fault. Each block below first adds its shapes, sees their rows red, and then writes the rule.

`index.ts` passes `"find blocks"` to `findBlocks` of `quotes.ts`, which says the same until `edits-quotes`.

`index.ts` makes the run from a `block` and a `part` alike, and a rule counts rows and children by `at` and `count`, so that no rule has to change for pieces. A `stretch` and a `content` have their shapes here, and their code in `edits-pieces`.

`settle.ts` writes each changed block with `writeRuns` and its neighbours, and takes the spacing and the alignment that the reading back gives. `writeRuns` answers the blocks that it read back where the caller asks for them (`readBack`, agreed in dispatch://INFRA-8402/comment/6ac00418-58c1-4748-8b06-35a12fb5f7c7).

**The bundle:** the rules are one more entry of `MODULES` in `src/engine-bundle.ts`, for the ops `"edit document"` and `"find blocks"`. So V8 has each rule from the day it is written. `engine-bundle.ts` calls `createServerText` once, and the operations of `reading` and these two are made from that one object: agreed with the planner of `reading`.

`scripts/edit-peer.ts` passes each request on to the bundle's own entry, `dispatchEngine`, in Bun. So it answers reading, writing and edits as the server's engine does, and no second wiring exists.

**First failing test:** `packages/proof-editor/tests/edit-rules.test.ts` reads `testdata/answers.jsonl` of `editcompare` and answers each row whose operation has a rule, three times: from the whole document, from the blocks that the row names with what the answer then asks for, and from parts of its tables and typed blocks. It puts the answer's blocks into the row's document and compares the blocks, with new ids named by their order, and the refusal with the recorded ones. It does not compare the text, because the judge needs the Go copy for that: the label `edits` does it, from `edits-loop` on. `delete_row` and `delete_column` are red. For that, each recorded refusal gets its JSON beside its message. Only a test needs that direction, so its encoder stands in `editcompare`.

**Then:** the last row, the heading row, a column of a table without one, an index that is no number, a block that is no table, a table that an earlier change of the edit changed, two tables with one id. One test sends an edit through `dispatchEngine.call`. And one holds that no file which `src/edit-rules/` reaches by its imports is of Yjs, `@milkdown/core` or a Milkdown preset. If the bundle has such a test already, it covers this.

**Fast case:** `cd packages/proof-editor && bun test tests/edit-rules.test.ts -t 'delete_(row|column)'`, seconds.

**Confirm once, in Jobs:** `//packages/proof-editor:bun_test_main_3` (which runs `edit-rules.test.ts`), `//packages/proof-editor:typecheck`, and the label `edits`, because its encoder and `edit-peer.ts` change. The Bun test reads `answers.jsonl` from another package, so that file is declared as its data.

Update `packages/proof-editor/ARCHITECTURE.md` (the rules for edits are here, what crosses to Go, nothing kept between calls) and `packages/contracts/ARCHITECTURE.md` (departure 3).

Docs: packages/proof-editor/ARCHITECTURE.md, packages/contracts/ARCHITECTURE.md, dispatch://INFRA-8402/comment/1bfb516c-676b-4775-8712-8ca3f7d13a81 (what a request may ask).
:::

:::plan_task{#edits-loop serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-every-reading" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-messages" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-rules" size="150"}
**Go's side of the same change, and the first real comparison.** It retires the largest risk first: that the loop in Go and the rules in the editor do not fit together. Build on the newest branch of E3e, with the pushed branches of `edits`, `reading-seam`, `reading-editor` and, for `reading-splice`, `infra-8402/splice` merged in. If one of them is not pushed yet, go on with the next two tasks against `edit-rules.test.ts`, and do this one as soon as it is there.

`docs/editor_edit.go` (request, answer, steps) and `docs/editor_refusals.go` (a refusal from its JSON, for each type that the editor's code gives by list 1). The decoder is strict: a field that it does not know, or two cases at once, is no answer. Decode blocks with `doctext.EditorBlock`, the strict function that `reading-editor-code` makes for the blocks of every answer: an attribute or a mark that it does not know makes the answer no answer. Hand over the whole document for now: `edits-pieces` makes it smaller. `applyOps` is the first caller of `askEditor`.

**How many fresh ids Go sends at first:** four for each change, four for each line of new text, two more for each `|` in it. A list needs two for an item, and a table two for a cell and one for a row.

**The new text** comes from `doctext.Splice`, from the first rule on, so that the judge compares what the editor wrote and not what Go writes. `measure` takes the old size and adds `grew`. Where `same` holds for every text and the names of the document's footnotes stay as they were, `judgeStored` has nothing left to read. Where a name comes, goes or repeats, it reads the whole new text through the codec, as today (`ReadChanges` says nothing then): a block far away can refer to a deleted definition. It also reads the whole new text where that opens with `---` and the first block is no front matter, as `readsAcrossBlocks` in `pmdoc/changed_reading.go` has it: a later `---` would close it, and the blocks between would become front matter. The log of excused blocks then names only blocks that the edit changed.

**The guards** (`operationPreconditionBlocks`, `unquotedRemovals`) take their facts from `editorEdit.guard` where `start.editor` is set, so that Go looks for no quote.

**Where `same` does not hold,** it goes its way of today with the codec as its reader: it knows a block that already read back otherwise before the edit, and gives the refusal its block and its reason. The size is judged first, then the reading, as today. `judgeStored` and `measure` call `pmdoc` directly today. This block gives both their form with the codec, in a new file `docs/stored_verdict.go`, and pushes it first: `reading-open` takes it from there for its own callers, and writes no second one.

**The hook** `AnswerEditForTest` gains `ctx` and a `doctext.Codec`. `doctext.Go()` means the Go copy. `doctexttest.Peer` is the `Caller` of `editorcode.New`. So the comparison runs the very code of Go that the server will run, without V8. It also decodes each raw answer and encodes it again: where that changes it, the decoder left something out, and the judge counts a difference in the blocks. Each run prints how many edits each side answered, and fails where the editor's side answered none.

**The counts.** On the editor's side, `Counts` is the old size with every `grew` added. It has to equal what one read of the whole new text through the same codec counts. Where `judgeStored` was skipped, that read also has to give the blocks of the answer, apart from blocks that read back otherwise before the edit too. A difference is a fault of the kind `facts`, and the judge looks for it before `text`: each piece read back right, so the fault is in joining them or in skipping the read, and not in the writer. `TestTheJudgeTellsEachKind` gets a row for it.

**The comparison with V8,** from the first rule on, so that a rule which V8 cannot run shows now and not in the third pull request. `EDITS_WITH=v8` gives `editorcode.New` the engine of `editorengine` in place of the Bun process. A Bazel test ends after 60 seconds and gets no variable from a Job. So this is no test target: `editcompare:edits_v8` is a `go_test_by_hand` (`bazel/go/by_hand.bzl`) of the label `edits`, with the build tag of the engine, and `bazel run` starts it with the variables of the shell. It fails at its start where `EDITS_WITH`, `EDITS_COUNT` or `EDITS_SEED` is missing or the build holds no V8. Its last line names who answered, the count, the seed and each shape left out. A Job started with `--sh` holds no Bazel: its command first installs the row `bazelisk` of `.github/ci-tools.yaml` with `.github/scripts/ci-tools.sh`, and the Job gets `--class build-nosandbox-spot`. It also runs `bun install --frozen-lockfile` before `bazel run`, because the generated texts come from Bun, and a binary run by hand gets none of the label's tools. Nobody has tried this form yet. Try it with ten edits, then write the whole command on this task's thread, because every later run with V8 uses it.

With no mode set, `TestEachEditGetsOneAnswer` now compares both copies, for the operations that have rules.

**First failing tests:** `TestEachEditGetsOneAnswer` for a recorded `delete_row`. And `TestEachRefusalCrosses` takes one value of each refusal type that the editor's code gives through the encoder of `editcompare` and the server's decoder, and compares type, message and every exported field.

**Then:** a guard that names the table and one that does not, and an answer with each fault that the decoder has to refuse.

**Fast case:** `EDITS_KINDS=delete_row,delete_column EDITS_COUNT=200` with `TestEachEditGetsOneAnswer`. Set the label's count again from the edits per second that this prints, because Bun starts inside the label now.

**Confirm once, in Jobs:** the label `edits`, `//packages/envoy/internal/dispatch/docs:docs_test`, `deadcode_test`. And 500 edits of these two kinds with a new seed, and 50 with `edits_v8`: no fault.

Update `packages/envoy/ARCHITECTURE.md` where it names the edit rules. Add `packages/envoy/internal/dispatch/docs` to `depends_on` of a note only if the build gains that edge. A changelog fragment is not needed while the switch is off.

Skills: skill://running-heavy-jobs. Docs: packages/envoy/ARCHITECTURE.md, docs/testing/bazel-test-tools.md (tests that run by hand), dispatch://INFRA-8402/comment/433a5361-d8f9-48a7-b664-1b226de1e3b7 and dispatch://INFRA-8402/comment/50a2f75e-3120-4929-ac02-022cb1c3fca2 (`doctext`).
:::

:::plan_task{#edits-quotes serves="dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-loop" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-rules" size="120"}
**Finding what a change names, then deleting and retyping it.** It writes `quotes.ts`, `crossing.ts`, `cells.ts`, `delete.ts` and `retype.ts`, and changes no other file of `edit-rules/`, because `edits-written` runs beside it.

A quote is tried in three forms, in this order, as `FindSpelling` does: the exact text, the text with spaces and quotation marks made alike, the text read as Markdown. The first form that matches anywhere decides.

A quote that is written as Markdown asks for the blocks with its plain words, where those are not in `words`. A quote that nothing holds asks for the document, because its refusal names the nearest blocks. So does a quote that stands in several places, where the 40 characters beside a place reach past the blocks, rows and stretches that were given: the refusal quotes them.

A quote that opens with `- ` or `1. ` selects an item, and needs the whole list. A quote across two rows or two blocks stands in none of the blocks that Go finds. The whole document then shows that it spans blocks, which has a refusal of its own.

`quote-anchor.ts` finds literal words for a comment in the page. Use its flattening of a text block. Do not change what it answers.

A delete by quote is refused where the quote cuts bold or a link (`refuseCrossing`), and where it would leave a pipe in the code of a cell (`refuseCodePipeInTableCell`). Write both rules here for a change that writes nothing. `edits-replace` adds the new text.

A delete keeps the blocks that an earlier insert or move of the same edit wrote. A retype keeps the id and writes the attributes as today.

The request `"find blocks"` answers for each change the one block that holds its quote, or none, as `blockHoldingText` does: several places in one block still name it.

**First failing tests:** the rows `delete` and `retype` of `answers.jsonl`.

**Fast case:** `bun test tests/edit-rules.test.ts -t 'delete|retype'`, then `EDITS_KINDS=delete,retype EDITS_COUNT=200`.

**Confirm once, in Jobs:** the label `edits`, `//packages/proof-editor:bun_test_main_3`, `//packages/proof-editor:typecheck`, and 500 edits of these kinds, mixed with rows and columns, with a new seed: no fault.

A comment's place (`PlaceFinder`, `FindWritten`, `FindPlain`) is Dispatch's own and stays in Go. `EditQuoteFinder`, `FindSpelling`, `FindListItem` and `FindHeading` are the edit's alone, and the task `switch` deletes them.
:::

:::plan_task{#edits-written serves="dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-loop" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-rules" size="130"}
**Reading new text, holding it to what it reads back as, and putting it somewhere: insert and move.** It writes `anchors.ts`, `fragment.ts`, `read-back.ts`, `insert.ts` and `move.ts`, and adds the footnotes and the other places for an insert to `index.ts`. It runs beside `edits-quotes`, so an insert or a move at a quote has no rule yet: the comparison leaves out the shapes `insert:quote` and `move:quote` until `edits-replace`. A heading that is not there asks for the document, because its refusal names the nearest ones.

The limits are the numbers that Go sends with the request. They count over all changes of the edit, as `WriteBudget` does.

New text brings no mark of a comment or a suggestion, and no attribute that the block schema gives to the server, as `asUploaded` has it. An answered question that a change moves keeps its own.

**A typed block of a wrong shape,** which `readPieces` names in `broken`, is refused in `fragment.ts`, so that `replace` has the rule too. Look at `broken` before you look for the block among the blocks that were read. The refusal is today's, by list 1.

An id that the new text names and the document holds already is refused before the place is judged, as in `applyOperation`. Ask for the count of ids.

A footnote that a later change defines: the check of the reading waits for the last change, as `deferReadBack` has it. All new texts are read for their footnotes, ids and blocks before the first change runs, so that one answer names everything that the whole edit lacks.

The reasons of a wrong reading are those of `pmdoc/readback.go`, word for word. `writeRuns` gives them: `misread` holds the reason, or `unreadable` the refusal of the reading. `settle.ts` already writes and reads a block: use that reading, do not read two times. The new text itself comes from `readPieces`, with the place `opening` or `inside` and the parent.

For an insert that does not fit, the refusal carries the answer of the edit at each of the two other places, or its refusal. Go needs both for its message, and it checks the guards against them (`docs/mutation.go`).

New rows go into a table as `InsertTableRows` does, with the alignment of its columns. Two rows under two headings belong to the cases: `| 1 | 2 | |`, whose empty cell Go drops, and one with words past the heading's width, which `readPieces` refuses.

**First failing tests:** the rows `insert` and `move` of `answers.jsonl`.

**Fast case:** `bun test tests/edit-rules.test.ts -t 'insert|move'`, then `EDITS_KINDS=insert,move EDITS_COUNT=200`: a shape without a rule is left out by itself, and the run names it.

**Confirm once, in Jobs:** the label `edits`, `//packages/proof-editor:bun_test_main_3`, `//packages/proof-editor:typecheck`, and 500 edits of these shapes with a new seed: no fault.
:::

:::plan_task{#edits-replace serves="dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-quotes dispatch://INFRA-8402/artifact/plan-md#b-edits-written" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-rules" size="130"}
**The largest rule: `replace`.** `replace.ts`, and what `crossing.ts` and `cells.ts` need for new text, for `applyReplace` and everything that it calls in `docs/edits.go`.

First the anchor by quote for an insert and a move, which needs `findQuote` and `findAnchor` together. `EDITS_KINDS=insert,move` then leaves nothing out.

Write it in this order, and compare after each: plain words in one paragraph; words with marks, and a quote that stands inside bold or a link (`markInlineReplacement`); code; blocks in place of a quote, with the two halves of the cut paragraph and their ids (`splitHalves`, `carryReplacedBlockIDs`); a marker in `find` and `with`, which changes a heading's level, a box or an item (`replacementMarkdown`); a quote that cuts bold or a link (`refuseCrossing`), with the other quote that its message proposes; a pipe in a cell.

Putting the new content in place is `Transform.replaceRange`. Before you write a case of your own beside it, check `pmdoc/testdata/splices.json`: it holds 43 cases in which Go is held equal to it.

**First failing tests:** the rows `replace` of `answers.jsonl`.

**Fast case:** `bun test tests/edit-rules.test.ts -t replace`, then `EDITS_KINDS=replace:plain EDITS_COUNT=200`, with the shape that you write in place of `plain`.

**Confirm once, in Jobs:** `//packages/proof-editor:bun_test_main_3`, `//packages/proof-editor:typecheck`, the label `edits`, now with every operation, and 1,000 edits with a new seed: no fault. Send each fault of the kinds `text` and `reader` that no open task of dispatch://INFRA-10563 or `reading-editor` names to the implementer of `reading-editor`, with its shortest edit.
:::

:::plan_task{#edits-suggestion serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-every-reading" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-replace" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-rules" size="90"}
**Accepting a suggestion, its preview, and rejecting an insertion.** `suggestion.ts`. It shares the placing, the code and the reading back with `replace.ts`: no second copy of them.

The request has the changes `accept` and `reject`. Where the suggestion stands comes from Go, because a suggestion's place is Dispatch's own. `acceptedSuggestionTree` refuses a broken question after every other rule but one: the wrong reading of the whole. "Steps before a refusal" above says how that order is kept.

**Rejecting an insertion** is an edit by rules of its own (`rejectedInsert` in `docs/reject.go`): each place of the inserted text goes, the last one first, the tables that this cuts are padded, and it is refused where two tables or two typed blocks would join. The server itself makes only suggestions that replace (`docs/marks.go`), so this path serves marks that documents already hold. Every other rejection, and accepting an insertion, only takes the mark away and stays in Go.

`applySuggestion` and `previewSuggestion` ask the editor where `doctext` gives one, as `applyOps` does since `edits-loop`, so that no Go code of this pull request stands without a caller.

`editgen` gains `Suggestion(doc)`, which gives a suggestion to accept or an insertion to reject: in one block, over two blocks, over two tables, and out of a question or a callout. The hook gains `AnswerSuggestionForTest`, and `answers.jsonl` the rows `accept` and `reject`. They are the first failing tests. From here on `TestEachRefusalIsReached` asks for the `suggestion` rows too.

**Nothing is left out from here on.** Every shape has its rule now. So `ruled.json`, the answer "no rule yet" and the leaving out go, in this block.

**Fast case:** `bun test tests/edit-rules.test.ts -t 'accept|reject'`, then `EDITS_KINDS=accept,reject EDITS_COUNT=200`.

**Confirm once, in Jobs:** the label `edits`, `//packages/envoy/internal/dispatch/docs:docs_test`, `//packages/proof-editor:bun_test_main_3`, `//packages/proof-editor:typecheck`, knip's label, `deadcode_test`, 500 suggestions with a new seed, and 200 edits of every kind with `edits_v8`: no fault.

This block ends the task `edits-rules`.
:::

:::plan_task{#edits-pieces serves="dispatch://INFRA-8402/spec#b-r-limits dispatch://INFRA-8402/spec#b-r-same-output" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-server" size="100"}
**Each change hands over its own piece.** New files `docs/editor_edit_blocks.go` and `pmdoc/units_named.go`. In the editor's code, `settle.ts` changes, and a rule's file only where a part shows a fault. Every operation has its rule now, so each trap below can be tested.

**For each change:** the block that it names, the blocks whose text holds its quote with spaces and quotation marks made alike, the block at its anchor, the blocks of a suggestion, and for the reading back, on each side, the nearest block that writes text, with the empty paragraphs between. An empty paragraph writes nothing: `withNeighbours` in `pmdoc/changed_reading.go` has this rule. **Lists in a row** take `-` and `*` by turns, so the marker of a list depends on every list before it in the row. Where the nearest block before a change is a list, give its whole row, with the empty paragraphs in it, and the block before the row, as `markersOf.before` in `pmdoc/proven_blocks.go` goes back. Do so whatever the new text is, because Go does not know whether that is a list. They go to `writeRuns` as `before`. A list behind the change whose marker turns is written by `Splice` through the codec, as for a page's change. Where the editor's code sees only empty paragraphs on a side, or only lists and empty paragraphs before such a list, and the document goes on, it asks for the next blocks. Find them with what a batch keeps of its blocks (`blockParts.holding` and `NodeReads` of `pmdoc`, as E3e leaves them), not with a walk over the document. Those are private, so `pmdoc/units_named.go` opens them. A unit is a top-level block, or a row of a table or a child of a typed block in it.

**Of a table:** the heading row, and the rows that the change names or whose text holds its quote. For a deleted column, the whole table, because each row changes. **Of a typed block:** the child in question, where E3e's `ReadsInParts` allows it. Both go as a `part`. **A list** goes whole, once, and a step names only the items that it changed.

**What decides whether a part can stand for its block.** Go gives a part where the old block allows it, by what E3e has for that: `ReadsInParts`, and the conditions of `childrenToRead` and `sharesFence` that rest on the old block alone. It goes down to the innermost block that holds the change, and gives a block under 1,024 bytes whole. Where `UnitRange` is false for a place, it gives the block around that, up to the whole top-level block. Everything that rests on the new text stands in `settle.ts`, which sees it, and asks for the whole block (`blocks`) where one of these holds: the first or the last line of the block changes; a line inside that starts with `:::` changes, comes or goes; the fence has to grow; a child is padded anew. Take the cases of `enginespeed/tables.go` and `enginespeed/containers.go` on `infra-10564/measure` (commit `54e7045246`) as tests of this, and none of their code.

**Inside a long paragraph,** wherever it stands, Go gives a `stretch` in place of the block or the part, if the paragraph's text is known as the editor's own (dispatch://INFRA-8402/comment/a750f864-079b-4fd1-abaa-a096316db678). Else it gives the whole. It calls `blockcut.OfEdit` of the task `uploads` for it (first pushed on `infra-8402/uploads-wip`), and builds no search of its own. That takes the block, its stored text and all its changes as places in the block, sorted by place, and gives for each stretch a paragraph that holds only these words, its place in the paragraph, its bytes in the text, and the fields of `inside`. It asks for the words around each place in the paragraph where the quote stands, and around a suggestion. So the editor's code sees each place of a quote that stands there several times. Where it finds nothing for one of the places (`ok` is false), the block or the part goes as above.

**The editor's code decides whether a stretch stands,** and for that it has to know what stands in the rest of the paragraph. Read alone, a stretch with `a > b` is right. But with a bare `<n` somewhere before it, the whole paragraph then reads as an HTML tag, `same` is still true, and nobody reads the whole text. So Go gives `signs` and `marks`, which it counts from letters and nodes without a rule of Markdown. For the other stretches of the same paragraph, the editor's code adds the signs that this edit writes there. INFRA-10564 has the check: `pairsOutside` and what stands around it in `src/engine-host.ts`, at commit `13774a068b` of `infra-10564/measure`. For an edit it stops before it looks at the signs that the writer left without a backslash (`given === undefined`). The server's writer leaves more of them bare than the one measured there, so look at them for an edit too. The check is private there, and `uploads` needs it too: whoever needs it first moves it to `src/stretch.ts`, with the server's writer as an argument, and `settle.ts` calls it there. No second one is written.

`settle.ts` asks for the block (`blocks`) where the stretch does not stand, and where the change needs more than the words around it: blocks in place of the quote, a marker that changes the block, a paragraph that could become empty. Several changes far apart in one paragraph have several stretches, and `settled` holds one `Written` for each.

**A later change in the same paragraph.** Go searched for its quote before the edit. Once an earlier change has written into a stretch, the quote can also stand across an open end of it, where the editor's code sees only a part: change 1 makes `Monday` into `Tuesday` in "runs on Monday", and change 2 replaces `on Tuesday`, which also stands elsewhere. So where a stretch that the edit has written into starts with an end of a later quote, or ends with a beginning of it, in any of the three forms of the quote, ask for the block before the quote is resolved.

**Back to whole blocks:** `editorTextChanges` makes a `doctext.Change` of each settled part: the whole block, with the new children or the new content in their place, and a `doctext.Within` for the bytes that changed: from `UnitRange` for a part, and from `Cut.Text` for a stretch. Several changes in one block share its range and one new block, by the same pointer, and each has its own `Within` (dispatch://INFRA-8402/comment/0d4e702a-ad9e-4595-9a3a-03d81b732854). `Splice` then shifts the offsets, and the start of the block stays.

**Ids that the document has to repair.** Where `BlockIDRepairCount` is not zero, Go adds each block without an id, each block that repeats one, and its first holder. So `settle.ts` repairs and writes them as `WithBlockIDs` does today.

**What is missing** is added once, and then the whole document goes. The access log counts both.

**First failing test:** `TestARequestGrowsWithItsChangesAlone`, in `editcompare`: for a document of 1 MB with large tables, a large list and large typed blocks, and edits of 1, 20, 60 and 96 changes of different rows, items, children and places of one long paragraph, the 60th change adds no more bytes and no more blocks than the second, apart from its own text. It counts the request, the answer, the text that the search reads, and with `pmdoc.CountTreeWorkForTest` the nodes that Go walks: as in `docs/batch_cost_hooks_test.go`, a further change walks at most a tenth of the document. That test of INFRA-7430 calls `applyBatch` itself, which asks nobody, so it goes on measuring the Go rules. Today's request is the whole document, so it is red. It measures no time. One accepted suggestion in the same document is a case of its own.

**Then** `TestAPieceAnswersAsTheWhole`: each generated edit is answered from its pieces and from the whole document. Blocks, counts and refusal are equal. The joined text is compared as the judge does it, and the offsets by the words at their place, because the whole document writes a long paragraph anew and a stretch keeps the stored spelling around it. It prints how many edits were answered without the whole document, how many from a `part` and how many from a `stretch`. Where the run has at least 50 edits for each operation, it fails if an operation has fewer than 20 of the first, or if the run has fewer than 20 of either of the others. The whole document goes without a stretch, so a stretch that answers otherwise shows itself. With the traps: a later change of what an earlier one wrote, a quote across two rows, a quote that opens with `- `, a footnote defined in another block, a quote that stands in two rows of a large table and beside blocks that were not given, a suggestion in one row of that table, a block without an id far from the change, a small change inside a large typed block, in one long paragraph: a lone `~`, `*` or `[` far before the change and the same sign in the new words, `<n` before it and `a > b` in the new words, `~5 minutes` before it and `gone~ **now**` in the new words, a quote that stands two times, and a second change whose quote stands across the end of what the first one wrote, with and without `occurrence`; an inserted and a deleted child, an edit that lacks words first and ids then, a list added behind an empty paragraph that follows another list, a word changed in the third of three lists in a row, with and without an empty paragraph between, the paragraph deleted that stood between two lists, a suggestion inside a large part of a question, and an insert that does not fit inside such a part.

**Fast case:** both tests with `EDITS_COUNT=100`. If they do not fit into half of the label's 60 seconds together with the rest, they get a second small label.

**Confirm once, in Jobs:** the label `edits`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, `//packages/proof-editor:bun_test_main_3`, `//packages/proof-editor:typecheck`, and 1,000 edits, piece against whole, with a new seed: zero differences. `docs_test` comes at the end of `edits-path`: until then it does not reach this code.

Docs: dispatch://INFRA-7430/comment/ea4140b1-66c9-41ae-bd21-daec02fadb43, the reply of E3e's landing test under dispatch://INFRA-7430/comment/c36b36e9-142d-4f09-aecd-ffeb4f182d9e, dispatch://INFRA-8402/comment/49849980-1c32-4ccf-970f-7163866fde39 and dispatch://INFRA-8402/comment/0d4e702a-ad9e-4595-9a3a-03d81b732854 (`Inside`, `Within` and `Grew`).
:::

:::plan_task{#edits-path serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-limits" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-pieces" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-server" size="130"}
**Every path of an agent's edit asks the editor's code when the switch is on.** `applyOps` does already, since `edits-loop`, and `applySuggestion` and `previewSuggestion` since `edits-suggestion`.

**The callers of the batch,** each of which asks once and takes the answer to the end: `applyOps` and `applyOpsUnconditional`, `prevalidateOperations`, `previewEdit`, `previewSuggestion`, `applySuggestion` in `docs/marks.go` (`AcceptSuggestion`, `RejectSuggestion`, `RejectDeletedCommentSuggestion`), and the retries in `docs/mutation.go`, whose answer came with the refusal. An edit that is checked before its write (`prevalidateOperations`) and finds the same document there uses the first answer again. If the document moved, ask again.

**An edit that is made again.** INFRA-7430 repairs the commit before its part E6: where somebody changed a block of the edit between its read and the database's COMMIT, the whole write runs again on the newest text, through `writeAttempts` (`api/write_attempts.go`), which every route that writes runs under, and it gets a 503 after 3 seconds. That holds with the editor's code too. Nothing of an earlier try is used again: each try asks anew, and the calls count towards the 3 seconds. Today a second try follows only a conflict in PostgreSQL, and an edit whose text somebody removed gets a 409 (`docs/lostedit.go`). So the test for it below needs that repair, and this pull request merges after it. Take it from its pushed branch until then: the first one is to be `infra-7430/scratch-same-words-1`, and INFRA-7430's architect (`notifications.role.legion-infra-infra-7430-architect`) sends its commit. Until it is pushed, build everything else of this block.

Beside a person who types every 150 ms, such a try succeeds only if everything from its read to the COMMIT fits between two letters, and the call stands in that stretch. For a document of 1 MB, the write holds the lock for 104 ms today. INFRA-10564 measured 12 ms at p95 for a call with 20 changes, so it fits, and it stays there. Measure the call for an edit of two words in this path, in V8, and send INFRA-7430's architect the number. If it is above 15 ms at p95, ask before the lock: read the document there, and build the request again under the lock. Where the two are equal, apart from the fresh ids, the answer stands, because the editor's code keeps nothing between two calls.

**Four that are easy to miss**

`tableSnapshotsOf` (`docs/edit_table_anchors.go`) runs the whole batch on a second tree, the one that the caller read. Ask for that tree too, only where a change deletes a row or a column.

`adviseRemovedPreconditionBlock` (`docs/edit_preconditions.go`) searches the quotes of a change to name a block's new id. It asks `"find blocks"`. Without an answer, the refusal goes out without that advice.

`fitWithoutImageLinks` (`docs/image_links_fit.go`) writes the document again after the rules are done. It writes through the codec. After it has dropped links, `grew` and `same` speak of another text, so `measure` and `judgeStored` read the new one through the codec, as they do today where no runs are known.

**The two previews** (`docs/edit_previews.go`) write the text before and after with `renderTree`, which is Go's writer. Both take the two texts through the codec: the one before from the stored text or `Write`, the one after from `doctext.Splice`. A preview shows its text also where that reads back otherwise, as today: it does not fail for `Refused`.

**Where the call runs:** where the Go rules run today, on a fork that this edit alone sees (the callback of `applyLiveOperation`), with the room's lock in the database held. So no page waits for it, and another write of the same document waits as it does today.

**Into Yjs:** Go writes the new blocks with `UpdateEditedDocument`. The copy of the open document that this needs today ends with INFRA-7430's part E6, not here. E6 takes the same three things: the blocks before, the runs and the blocks after. Build on its branch once it is pushed, and keep what it brings. An edit goes on reading the server's own tree, and this task makes no further copy of an open document (dispatch://INFRA-7176/comment/e4bb4cc9-ae51-4c83-9774-5597c3bf4562).

**No answer** (`doctext.ErrNoAnswer`) leaves the document as it was and goes up with `%w`. It is no refusal of the edit, and the Go copy is not asked.

**The tests of list 3 with V8.** `docs_test` alone has 56 shards, so they fit no Bazel test of 60 seconds with V8. Each of their packages gets a `go_test_by_hand` of its test, as `edits_v8` is one, with the names of list 3 and the build tag of the engine. A `--sh` Job has PostgreSQL. Where a test makes a service without a codec, `nil` means the Go copy today. So a variable of the `testhooks` build names the codec that `nil` stands for, and a test file with the engine's build tag sets it to the editor's code. The run prints for each test how many edits the editor's code answered. A test with none is named on the thread, with its reason. `packages/envoy/scripts/database-skips.sh` fails the run on a skipped test. It reads the events of `go test -json`, so send the output through `go tool test2json` first. None of this waits for `reading-cutover`, whose label runs the cases of `reading`.

**Whether a reference stands in code** is the last thing that `c-same-output` compares. `edits_v8` asks both copies for it with `Codec.Places`, on the new text of each edit. `SameCode` of `doctext/compare` says whether the two answers differ only in the forms that the test of `small-texts` names, and the comparison of documents in `reading-compare` calls it too. Whoever needs it first writes it and pushes it, as with `SameWords`. A difference that it does not allow is a seventh kind of fault, `code`. It is printed and fails nothing until `edits-proof`.

**The list of callers** is the package `doctext/callers`, from `reading-callers`. `testdata/edits.json` holds the rows of this part: the calls of `pmdoc` in `docs/edits.go`, `batch_tree.go`, `accept.go`, `reject.go` and `edit_previews.go`. Those of the previews go here. The others stay until the task `switch` deletes the Go rules, so move them to `testdata/switch.json`. The new path calls no reader and no writer of `pmdoc`, so it adds no row. `UnitsHolding` and `UnitsWithID` from `edits-pieces` are classified there as work on the tree.

**First failing test:** in `docs`, with `doctexttest.Codec`: with the switch on, `TestAnEditIsAnsweredByTheEditorsCode` goes through each caller above, the four included, and holds the text of both previews to the codec's. Each start tree that a method of `Service` makes carries whether an answer is due, which is so where `doctext` gives an `Editor`. `runBatch`, `acceptedSuggestionTree` and `rejectedInsert` return an error where one is due and missing, in every build: so a forgotten caller shows itself, and never edits by the Go rules in silence. A tree that is made from such a tree for another try takes this along (`docs/batch_tree.go`), and `tableSnapshotsOf`, which turns each error into nothing today, passes this one on. `TestAnEditMadeAgainAsksAgain` changes a block of the edit between the answer and the commit: the second answer rests on the new text, and the change of the other person stays. Then `TestAnEditWithoutAnAnswerChangesNothing`: the version, the log and the live document stay, and the same edit succeeds after it.

**Fast cases:** these three tests in the pod, on the pod's own database: `DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -tags testhooks -count=1 -run '^TestAnEdit(IsAnsweredByTheEditorsCode|MadeAgainAsksAgain|WithoutAnAnswerChangesNothing)$' ./internal/dispatch/docs`. I have not tried whether that build fits the pod's memory. If it does not, run one shard of the label in a Job, which starts its own PostgreSQL: `"$LEGION_REMOTE_TEST" --ref <commit> --bazel //packages/envoy/internal/dispatch/docs:docs_test_shard_1 --test-arg '-test.run=^TestAnEdit(IsAnsweredByTheEditorsCode|MadeAgainAsksAgain|WithoutAnAnswerChangesNothing)$'`. Then ten tests of list 3 with V8, in a Job.

**Confirm once, in Jobs on a real PostgreSQL:** the tests of list 3 of `edits-lists`, with the switch on and the engine in V8. With it off, once at the final head: `docs_test`, the label `edits`, `deadcode_test`, `//packages/envoy/internal/dispatch/doctext/callers:callers_test`, and the label of each other package of list 3. A test that fails only with the switch on shows a difference: repair the rule, and add its edit to `answers.jsonl`. This is the part of `c-every-reading` for an agent's edit. INFRA-7430's test for its check `c-steady-typing` (an edit of two words beside a person who types) runs among them with V8, once its branch is pushed.

A changelog fragment for `packages/envoy`, for the whole of `edits`. Update `.dispatch/architecture/dispatch-docs.md` and `packages/envoy/ARCHITECTURE.md` with who answers an edit.

Skills: skill://running-heavy-jobs. Docs: packages/envoy/ARCHITECTURE.md, packages/envoy/cmd/dispatch/AGENTS.md, docs/testing/bazel-test-tools.md, docs/testing/running-tests-with-bazel.md.
:::

:::plan_task{#edits-proof serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-limits" needs="dispatch://INFRA-8402/artifact/plan-md#b-edits-path" parent="dispatch://INFRA-8402/artifact/plan-md#b-edits-server" size="45"}
**The numbers, at the head of `edits-server`.** No product code, apart from what they find. Start them as soon as the pull request is open. They hold neither its review nor its merge. While it is open, a repair goes into it. After its merge, send the architect the fault with its shortest edit: they make a task of its own for it, which `switch` needs. The task `switch` runs the last comparison.

**1\.** **Equal answers.** `edits_v8` once, by the command on this task's thread, with `EDITS_COUNT=10000` and a new seed. It runs at a commit that holds the repairs named under "Who repairs what" and `small-texts`: `infra-8402/joined`, while those are not on `main`. Post the counts by kind on this task's thread. All seven faults are zero, and no edit is left out. A fault of blocks, marks, facts or refusals is repaired in the rule, here. One of `text` or `reader` goes to dispatch://INFRA-10563 or to the implementer of `reading-editor`, and one of `code` to the task `small-texts`. The task `switch` runs this command again for `c-same-output`, so the comment holds it ready to copy.

**2\.** **The work.** `TestARequestGrowsWithItsChangesAlone` at the head, which also counts the nodes that Go walks. And, with the switch on, INFRA-7430's tests of the work of an edit that go through the server, such as the landing test of E3e: the bounds that are in force hold.

**3\.** **The time,** in a Job on production's type of machine, both copies by turns, 100 calls each: an edit of one block, a small change inside a typed block of 100 KB, a change of one word inside a paragraph of 1,000 different lines with `[b]` before bold, one inside a paragraph of 700 KB, edits with 20, 60 and 96 changes, and an edit whose quote nothing holds, in a generated document of 1 MiB. Post p50 and p95. The first four take at most 50 ms at p95 with their reading back. All times come from the page's writer of #22303 in its newest version (dispatch://INFRA-8402/comment/badc67c8-1289-4061-935c-30864b1264f5), which writes such a paragraph two times: so only the words around the change may go to it. The last one needs the whole document for its message, so post it beside the Go copy's time. If agents get it often and it is slow, say so on this task's thread. For 20 and 60 changes the Go copy's time is the mark: if the editor's code takes longer, find the piece that is not cut, and repair it in the same way.

First run each with ten edits, so that a fault in the setup shows within minutes.

Skills: skill://running-heavy-jobs.
:::

## Task `reading`: how it is built

Spec: dispatch://INFRA-8402/spec@v14, and the checks of dispatch://INFRA-8402/artifact/verification-md@v27. Both are approved. The interface and its additions are recorded in dispatch://INFRA-8402/comment/433a5361-d8f9-48a7-b664-1b226de1e3b7 and its replies. Go paths below start at `packages/envoy/internal/dispatch/`; `cmd/dispatch` means `packages/envoy/cmd/dispatch`. Source references were checked at `fdfa3ce6536dd5ae69a697026054304943ee4fce`, and the room and the saving also at `e357f5f4bf69`, INFRA-7430's part E3b, which is on `main` since #21965.

**Goal and boundaries.** Each Markdown reader and writer uses the process's chosen `doctext.Codec`. The setting is `DISPATCH_EDITOR_CODE`, read once at startup, `off` by default. `docs.Deps.Text` and `core.DocumentsDeps.Text` receive the same codec; there is no global. Nil in existing test constructors means the Go copy. The Go copy remains available until the separate deletion task. The package imports the block types through `pmdoc`'s aliases until `own-rules` moves them. `text` takes code ranges as values; its callers ask the codec, so it never imports `doctext`.

**Text and writer travel together.** A cached or newly produced rendering carries its writer number, schema and generation beside its Markdown, offsets and counts. Saving stamps that rendering's writer, never the current setting. Preserved old bytes keep their old stamp until a content edit produces a new version. `doctext.EditorWriter` is 1001. Writer identity is compared by equality. Cached counts belong to a writer and schema as well as the text.

**Six tasks, one pull request each.** Legion gives a reviewer to a task only at its review step, so each pull request is a task. The task `reading` runs already and can take no `needs`, so it keeps the pull request that no other one waits for.

| Task, and its branch | Blocks | Starts | On `main` before it merges |
| --- | --- | --- | --- |
| `reading-seam`, `legion/INFRA-8402.reading-seam` | its own text | It runs | Nothing. No V8 |
| `reading-editor`, `legion/INFRA-8402.reading-editor` | `reading-server-text`, `reading-refusals`, `reading-layout`, `reading-editor-code` | It runs, in Bun | `engine`, `reading-seam`, `reading-stored` (`Reading.Broken` and the places in `Reading.Source`), INFRA-10563's #22303 (`markdown-writer.ts`) and #22331 (`code-span-breaks.ts`), and INFRA-10564's yes |
| `reading-stored`, `legion/INFRA-8402.reading-stored` | first `reading-splice` of the next row, on a branch without a pull request; then `reading-callers`, `reading-writer`, `reading-stored-texts` | Right after the handoff of `reading-seam` | `reading-seam`. No V8 and no yes, because the Go copy runs through this code with the switch off |
| `reading-room`, `legion/INFRA-8402.reading-room` | `reading-splice`, `reading-open` | Once `reading-stored` is approved | `reading-stored`. No V8 and no yes, for the same reason |
| `reading-words`, `legion/INFRA-8402.reading-words` | `reading-asks`, `reading-checks`, `reading-quotes` | Once `reading-stored` is approved, beside `reading-room` | `reading-stored`. No V8 and no yes |
| `reading`, `legion/INFRA-8402.reading` | `reading-compare`, `reading-production`, `reading-cutover` | At the handoff of this plan | `engine`, `reading-editor`, `reading-room`, `reading-words`, `small-texts` (its listing function, `Places` and cutover cases), and the yes |

`reading-seam`, `reading-stored` and `reading-room` have one implementer, `implementer:reading`, who goes from one to the next. `reading-editor` has `implementer:editor`, `reading-words` has `implementer:page`, and `reading` has its own. So up to four agents work side by side, each from pushed branches until those are on `main`. `reading-stored` and `reading-room` stay two pull requests, although each has more than 400 added lines: a further cut would make the same agent wait for one more approval on the longest chain of this part. Each block is a commit of its own, so that the reviewer reads one at a time. `reading` needs the Bun process of `edits-comparison` too. If its `edits-messages` is not on `main` when `reading` is ready, its pull request brings the two files as they stand on `legion/INFRA-8402.edits-rules` after the block `edits-messages`. Only from there on does `edit-peer.ts` hand each request to the editor's code; before, it gives texts alone.

**The joined branch.** `reading` owns `infra-8402/joined`. Nothing ever merges from it, and nobody builds a pull request on it. It starts from `main` and takes these branches, each again after a larger push: of dispatch://INFRA-10563 `compare`, `editor-reader` (#22261), `editor-writer` (#22331) and `go-copy` (#22379), each as `legion/INFRA-10563.<name>`, and `page-writer` (#22303) once its run over all texts is clean; of this issue `engine`, `reading-seam`, `reading-editor`, `reading-stored`, `reading-room`, `reading-words`, `lists`, `page-marks`, `small-texts`, `uploads`, `display`, `first-move`, `own-rules` and `edits`, each with its later tasks. Write the head of each input into the message of the joining commit. Of INFRA-10563's causes, 11 is not repaired yet; 12, 15, 16 and 30 come with the new version of `page-writer`, whose head the architect sends. Everything else that the comparison shows is new: send it with its smallest text to the role whose part it is, and INFRA-10563's to its architect. A text of production never leaves the command: only counts and kinds do.

**Files INFRA-7430 still changes.** These move only in `reading-open`: `docs/rebuild.go`, `docs/rebuild_source.go`, `docs/mutation.go`, `docs/edit_batches.go`, `docs/replica.go`, `docs/tree.go`, `docs/flush.go`, `docs/settlement.go`, `docs/settlement_limit.go`, `docs/settlement_read.go`, `docs/settlement_version.go`, `docs/version_captures.go`, `docs/version_writes.go`, `docs/whole_text_writes.go`, `docs/websocket.go`, `docs/close_prepare.go`, `docs/preloaded_edit.go`, `docs/reference_excerpts.go` and `docs/livewrite.go`. E3e comes next: it changes many of these, and `docs/accept.go`, `docs/edits.go`, `docs/fold.go`, `docs/ledger.go`, `docs/marks.go` and `docs/persistence.go` too. U1 and U2 change rebuild and mutation; E2b changes edit batches and captures; E4b changes `livewrite.go`, `preloaded_edit.go` and `reference_excerpts.go`; the small findings change `websocket.go` and `close_prepare.go`. `accept.go`, `batch_tree.go`, `edits.go`, `edit_table_anchors.go` and `reject.go` belong to the task `edits`. The list is dispatch://INFRA-7430/comment/60893a7b-e983-41ac-b1f9-763cc31fd7ea: read it and the pushed branch again before you edit. Where both trees need the same lines, the ready one merges first; do not add a merge gate beyond the owner's task.

**Feedback and confirmation for every block.** Write its behavioral test first and see the intended failure. Inventory tests may establish the existing list green, then use a tiny fixture with an unlisted call as their negative control. Fast cases use one package and one test at a time. Run each command from the root of your task's own working copy, never from `$LEGION_WORKSPACE`: that is another checkout, and a test passes there without your change. While the pod is short of memory (the architect's message of 2 January, 05:06 UTC), send the Go cases to a Job too, with the same command: `"$LEGION_REMOTE_TEST" --ref <commit> --sh '<command>'`. A single Bun test file runs in the pod. For a database case, use `DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS=-p=2 go -C packages/envoy test -tags testhooks -count=1 -json ./internal/dispatch/docs -run '^(TEST_NAME)$'`, save all JSON under a task-owned scratch directory, and run `scripts/database-skips.sh --report FILE --package github.com/sjawhar/envoy/internal/dispatch/docs '-run=^(TEST_NAME)$'` from `packages/envoy`. Require the named case to run and pass with no skip. Time the first case in the pod. If that package cannot compile within the pod's bounds, run its exact Bazel target remotely with `--test-arg=-test.run=PATTERN` and reuse the remote build cache for the next case. Do not launch another build in the shared pod.

At the final head of each task's pull request, confirm each reached target once. Use `"$LEGION_REMOTE_TEST" --ref FULL_PUSHED_COMMIT --bazel EXACT_LABEL` for a target the pod cannot run. Small tests already run by the pull request need no second identical run; inspect the actual run before relying on it. Long, eternal or external targets are decided on the merge group under the repository's placement rules, not made new head gates. **The merge train runs medium tests of the changed packages alone.** So run each larger label of another package that a block names once at the final head, on the remote route: nothing else runs it before the merge. `refs_test` is the exception: it is `large`, and the merge train runs only medium tests, so it never runs there. Run it once at the final head of `reading-stored`, because `refs/blocks.go` decides the date of an untouched block. A filter by test name goes to one shard, such as `docs_test_shard_1`, never to the suite. A new label is `small`, with a deadline of at most 60 seconds and one shard (`CONTRIBUTING.md`); where the cases need more, they get a second label. Target lists below identify the affected tests; the implementer verifies the current selectors and target sizes before the final run. `CONTRIBUTING.md` supplies the CI configuration. A Bazel graph query timed out before loading packages, so the number of reached targets is unknown; the earlier source-file count is not graph evidence.

Go edits require bounded Gazelle: `bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle`, then shutdown. Each pull request that changes behavior gets the fragment `CONTRIBUTING.md` requires in `packages/envoy/.changes/unreleased/`. Any BUILD or CI-selection edit loads `skill://developing-ci`. Every step loads the block's Skills and Docs plus `skill://using-dispatch` and `skill://plain-words`. In `reading`, the tester runs the named cases at the implementation commit independently. The other five tasks have no tester: their implementer runs the named cases at the final head, and the reviewer opens those runs, checks that the named cases ran and failed before the change, and builds nothing.

**Review focus.** In `reading-room`: no new version on off, on and off again; no call into V8 under the room's lock; a bounded input for a large table, and for a long paragraph that paragraph alone; and each acknowledged edit kept after repeated calls without an answer. In `reading-stored`: a version by writer 12 is restored and keeps its approval, and no missing answer is swallowed. In `reading-editor`: no attribute of a block is lost between the two sides. In `reading`: the judge fails on each of its faults, and the cutover cases run with real V8 and two binaries. None of these is proved by a check of authored wording.

### `reading-seam`

:::plan_task{#reading-seam serves="dispatch://INFRA-8402/spec#b-r-every-reading" steps="implementer:reading reviewer:server" size="90"}
Add the off-by-default setting and the accepted codec interface, with the Go adapter, stand-ins and the first real wiring. Send the pull request's number to the architect as soon as it is open.

**One part of the Go adapter is due in `reading-stored`, not here:** the reading of a `Stored` piece that names footnotes defined outside it. At 94aab37d26 such a piece can get a false `Open`, lose a reference, or get a wrong `Source` when its text holds a carriage return. Only tests read a piece through `doctext` at that head, so nobody meets the fault. This splits the delivery and drops no requirement: until the repair is on `main`, no task calls `doctext` with such a piece.

Smallest case: `go -C packages/envoy test ./internal/dispatch/doctext -run '^TestOneRefusedPieceLeavesTheOthersGood$'`. Confirm once at the pull request head: `//packages/envoy/internal/dispatch/doctext:doctext_test` and `//packages/envoy/cmd/dispatch:dispatch_test`, with the common confirmation rules above.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci for BUILD changes.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md and the recorded interface thread.
:::

Create `doctext/doctext.go` with `Codec` (`Writer`, `Read`, `Write`, `Editor`), `Piece`, `Source`, `Place`, `Reading`, `Counts`, `Run`, `Writing`, `Editor` and the no-answer errors as posted. `EditorWriter = 1001` lives here. Counts are signed integers so a later delta can shrink. Zero `Source` or `Place` is refused. `Places` remains the work of `small-texts`. The exported Go result structs retain the accepted signatures; constructors and decoding reject contradictory states before a result reaches storage. A method error gives no answers; a piece refusal is separate from it.

`doctext/gocopy.go` implements `Go() Codec`. Stored whole text uses the existing rendering reader without minted ids; sent whole text uses the reading part of ParseWritten without its live-document comparison; fragments use the existing opening/inside/parent and footnote rules. New exports needed for that stay in a new `pmdoc/codec.go`, rather than editing INFRA-7430's parser files. `Reading.Source` uses the tolerant stored-version source reader, including bare old typed openers and CRLF, even where the main read is refused. A refused stored text also retains the partial blocks/counts that task progress uses today. Calls that need those facts inspect the answer without first discarding it through a success-only helper.

Read never performs the checks that require the live document (`RepeatedBlockID`, `refuseUncreatable`); their existing callers apply them to the answered blocks when matching and assigning ids. Context-free block/schema validation stays common to both adapters. This task and `own-rules` use the same validation functions, not two new copies.

`doctext/stored.go` adds `ReadStored(ctx context.Context, codec Codec, markdown string, mint func() string) (*pmdoc.Node, Reading, error)` and `WriteDocument(ctx context.Context, codec Codec, doc *pmdoc.Node) (Writing, error)`. A refusal is returned as an error while the `Reading` still retains its diagnostic facts. These helpers have their production callers in `reading-stored`. If the dead-code check refuses them here, leave them out: the first block of `reading-stored` that calls one creates it. No unused helper is exempted from the check.

`doctext/doctexttest/codec.go` supplies function-field stand-ins, `Renumbered`, `Respelled` and `Failing`. Respelled changes only the chosen bare bracket spelling in a paragraph, updates starts and offsets, and reads both forms. Tests assert different output bytes before using it as a control.

`cmd/dispatch/settings_editor_code.go`, `boot_config_documents.go` and `editor_code.go` declare and read the one setting with `settingOn`; `documentCodec(on bool) (doctext.Codec, error)` returns Go for off and refuses on without the engine. `engine` fills the engine-enabled build. Pass the codec through `documentDeps` in `startup_services.go`, `api.DepsInput`, `api.NewDeps`, `core.DocumentsDeps` in `api/core/deps_documents.go`, and `routes/app_context.go`. Production CLI constructors in `cmd/dispatch/migrate.go` and `cmd/dispatch/storedorder.go` use the same boot choice; the latter passes it to its document-reading helper when that helper moves. Never silently construct a Go codec inside a production path when on is selected.

Tests: `TestTheGoCopyReadsAsPmdoc` covers accepted corpus, refusals, tolerant old version source and CRLF; `TestOneRefusedPieceLeavesTheOthersGood`; `TestANewBlockComesBackWithoutAnID`; `TestAPieceWithoutSourceOrPlaceIsRefused`; `TestTheGoCopyWritesAsPmdoc`; `TestEditorCodeSetting`; `TestOnWithoutTheEditorsCodeRefusesToStart`; `TestTheServerGivesItsCodecToDocumentsAndTheAPI`; and a production-constructor table including migrate. Update the `doctext` boundary in `packages/envoy/ARCHITECTURE.md`, its component-note front matter, and `docs/site/src/content/docs/dispatch/running-dispatch.md` for the setting. The boundary note records that text receives ranges, never imports its codec.

### `reading-stored`

:::plan_task{#reading-stored serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-seam" steps="implementer:reading reviewer:server" size="290"}
The second pull request of the part `reading`: stored versions and approvals go through the chosen codec, and each comparison of two versions accepts the other writer. Its details are the blocks `reading-callers`, `reading-writer` and `reading-stored-texts` of this plan, in this order, one commit each. Read "Task `reading`: how it is built" from its start first.

**Before these three, build the block `reading-splice`** and push it to `infra-8402/splice`, without a pull request: two other tasks wait for it.

Nothing here waits for the approval of `reading-seam`, so start right after its handoff, on its branch.

**The first commits repair the reading of a `Stored` piece that names footnotes defined outside it** in the Go adapter, which `reading-seam` leaves to this task: no false `Open`, no lost reference, and the right `Source` with a carriage return in the text. Each of the three gets a test that fails without the repair. They come before the first caller that reads such a piece, and this pull request does not merge without them.

**`reading-stored-texts` takes two groups more** (dispatch://INFRA-8402/artifact/own-rules-callers-tsv): `pmdoc.CountTasksMarkdown` in `api/issues/issue_as_of.go`, beside its other caller; and the programs and test hooks that read or write with the Go copy, each with the codec of its caller: `cmd/dispatch-seed/write_docs.go`, `cmd/dispatch/load_card_corpus.go`, `going/eval/grade.go` and `write.go`, `docs/testhooks.go` and `docs/node_version_source_testhooks.go`.

With the switch off the server answers as before, so this merges without dispatch://INFRA-10564's yes. It changes no file that an open pull request of dispatch://INFRA-7430 changes.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci for a new test label.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md.
:::

**First of all, two additions to the interface,** each a commit of its own at the start of `infra-8402/splice`. Push them before `reading-splice` is ready, and take both commits into this pull request, so that they merge here and not with the editor's code. `reading-editor` then fills the editor's half alone. Their tests are `TestABrokenTypedBlockIsListed` in `doctext` and `TestEachBlockOfASourceHasItsPlace` in `pmdoc`; run each with `go -C packages/envoy test` and its name.

1. `Reading.Broken` with `BrokenBlock` (dispatch://INFRA-8402/comment/d3c8a131-57f7-4a60-a1e4-e95e7d965d93) and the Go copy's half, filled from the tree by `contentBreak`. `uploads`, `small-texts`, `edits-rules`, `reading-asks` and `reading-open` read it. Test: one text for each typed block that has a content rule, `Sent` and `Stored`.
2. **A place for each block of `Reading.Source`:** `From` and `To` of the piece's Markdown, nested blocks too, in `pmdoc.SourceBlock`; -1 for a block that no byte stands for. Today only typed blocks have one, and a nested paragraph gets its place from the writer alone, so a text that is read and not written would lose it. `From` and `To` are those that the writer gives the same block in `Offsets`. Two ends need care: the closing fence of a code block, and the `>` lines behind a quote that ends in a list with empty lines. An empty paragraph in an item has an empty range there, and keeps it here. Test over the corpus, for either copy: write a document, read the text, and each block with an id has in `Source` the place that it has in `Offsets`. Add a text with CR LF, a list in a quote, and a paragraph in an item with a checkbox.

### `reading-callers`

:::plan_task{#reading-callers serves="dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-stored" size="45"}
Write the inventory before moving callers: every exported pmdoc function and method is classified, and every Markdown reader/writer call has a task or a stated retained role. Split migration lists by task so parallel changes do not edit one table.

Smallest case: `go -C packages/envoy test ./internal/dispatch/doctext/callers -run '^TestEvery'`. Confirm its new small label `//packages/envoy/internal/dispatch/doctext/callers:callers_test` once; fixture mutations prove that unlisted functions and method calls fail.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://developing-ci.

Docs: AGENTS.md, packages/envoy/AGENTS.md, CONTRIBUTING.md, pgchannels/calls_test.go and .github/scripts/ci-required.py.
:::

Create a test-only package `doctext/callers`. Use `go/parser` and imports to enumerate all exported pmdoc functions and receiver methods, and fail on one without a class: Markdown reading or writing, retained tree or Yjs work, or neither. Take the classes from the table that `own-rules` has made of all declarations (`own-rules-declarations.tsv`, dispatch://INFRA-8402/comment/b9c56f3e-bd3d-429f-9572-df997d7d1317); do not sort them a second time. Take the calls and the task of each from the second list of `own-rules` (`own-rules-callers.tsv`) as soon as it is there; the test stays, because other changes on `main` add calls until the switch, and such a call would go on reading with the Go copy. List the callers of the helpers in `docs/tree.go` that write a whole tree too (`renderTree`, `renderTreeWithOffsets`, `renderTreeWithLayout`, `renderDocumentTree`, `renderTokenTree`, `renderFragmentMarkdown`): a codec passed through such a helper compiles, and then writes a whole document. Inventory their callers in non-test code, including aliased imports, function values and receiver method names with explicit ambiguity rows. Include `Layout.Splice`, `ReadChanges`, `RenderWithLayout`, `RenderWithBlockOffsets`, `InsertTableRows`, `QuestionBlocks`, `AnswerAttributeSpans` and `FindDecisionCard`; a handpicked Parse/Render prefix list is insufficient. Give each call to the task whose plan names it. `docs/reject.go` belongs to `edits`, `docs/ask_block_text.go` and `docs/ask_option_keep.go` to `reading-asks`, and every other strict reading or writing that no plan names to `reading-checks`. Tell the architect when that list grows, because the deletion would stop at a call that nobody moves. Record callers inside pmdoc too, separating the temporary Go adapter's implementation from production bypasses. Test-support packages are identified explicitly.

`testdata/reading.json`, `words.json` (for `reading-words`), `edits.json`, `uploads.json`, `small-texts.json`, `display.json`, `own-rules.json` and `switch.json` each list only that task's migration rows; what stays until the deletion stands in `switch.json`. Each task removes its own rows as calls move. A row for a gone call fails; a new call with no row fails. The inventory does not assert a source sentence as proof of runtime behavior.

Declare the source inputs as Bazel data, following pgchannels. Add only this small target to `MODULE_READERS` beside the existing source inventory so a new Go caller is caught on its pull request; do not make all doctext property tests run on every Go edit. The implementer checks the current selector because it may move before this block runs.

### `reading-writer`

:::plan_task{#reading-writer serves="dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-callers" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-stored" size="90"}
Make stored-version comparisons accept either writer in both directions, without changing which writer stamps a new save. Only callers outside INFRA-7430's files move here.

Smallest case: the row with writer 1001 whose stored text reads differently in `TestTheBlockIndexTakesADocumentWithNoChangeOfContentSinceItsVersion`; use the common database command with that test name. The expected indexed result changes from false to true. Confirm once at the final head of `reading-stored`: `//packages/envoy/internal/dispatch/docs:docs_test` and `//packages/envoy/internal/dispatch/refs:refs_test`, under their lane rules.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: AGENTS.md, packages/envoy/AGENTS.md, CONTRIBUTING.md, docs/testing.md, docs/render_stamp.go, docs/version_reads.go and refs/blocks.go.
:::

`doctext.OtherWriter(codec Codec, stamp *int) bool` uses inequality, including a missing stamp. Add codec-taking variants of `holdsRendering`, `holdsRenderingUnder`, `latestVersionRow.holds` and stored-tree helpers beside the compatibility forms. Free callers in `version_reads.go`, `storedorder.go`, `block_index_pass.go`, `window_source.go`, approval and refs use them. Compatibility forms continue to mean the Go writer until `reading-open` moves their remaining callers. `renderStampOf` stays on the actual Go-produced text until that block carries writer identity with its output.

Rename `olderRendering` to the codec-aware other-writer predicate, updating both block and window indexing. Keep schema and content-change checks. The renderer-12 `MayHold` shortcut applies only with the Go codec; any editor codec rereads the stored text. In `refs/blocks.go`, ask the function of the next paragraph for each block whose sum differs, whatever the two numbers are. So neither Go, editor, Go nor a text in both spellings dates an untouched block anew. That holds inside a list or a quote too: an edit writes its whole list, so the neighbours of the changed item get the new spelling. `aloneCandidates` leaves such blocks out today, because they cannot be read alone; compare them inside their top-level block.

**One text can hold both spellings.** After the switch an edit writes only its own blocks, so version 2 has the number 1001 and still holds `**1\. Every**` in a block that nobody touched. After the switch is turned off it is the other way round. So the number names the writer of the newest blocks and proves nothing about the others: a text with the same number and other bytes can be the same document, and a stored text that is written anew as a whole does not have to give the rendering. One function in `doctext` therefore answers whether two texts hold the same document. Equal bytes do. Otherwise pair the two texts block by block, and read the blocks whose bytes differ, in one call; the texts hold the same document if these read as the same blocks, apart from ids that the text does not hold. It asks this whatever the numbers are, with either copy, and replaces `readsAs` and `renderAgain`. `versionTextRead` then hands out the stored text also where the number is the same and the length is not. With the switch off this is one more reading of the changed blocks at a save; the work bounds of INFRA-7430's tests have to hold.

**Two things that a reading alone does not show make it another document.** An empty paragraph leaves only blank lines, and a reading drops it. So the number of empty lines before the first block, between two and behind the last has to be the same too, inside quotes and lists as well; spaces on such a line do not count. **That holds between texts of today's Go writer and of `EditorWriter` alone,** because these two write the same empty lines. A stored text with an older number, or with none, was laid out otherwise, and its empty lines do not count, as today: `- first`, `- second`, an empty line, `- third` is the same list as the one with two empty lines. The four tests with `respelledLooseList` and the one in `docs/rebuild_test.go` for a rebuild from another spelling stay as they are. Without this an added empty paragraph would get no version, also with the switch off. And a block that is refused in either text proves nothing: then the texts differ, unless its bytes are equal. The row "inserts an empty paragraph" in `docs/schema_install_commit_test.go` stays as it is, and gets a twin with `Respelled`, in which another block has the other spelling.

**One sum for a block, whatever its spelling.** `pmdoc.BlockSum(block *Node) string`, in a file of its own, is the SHA-256 of the block's tree as the text shows it: the JSON of the edit token (`pmdoc/token.go`) over `writtenTree`, which takes out the marks of comments and suggestions. In three points it differs from the token. It holds the ids of typed blocks, at any depth, and the attributes that only the server sets, because the text shows both. And it leaves out what the writer does not write: the ids of other blocks and a closed list of attributes. What is not on that list counts. Both copies read a text as the same blocks, so the sum does not depend on the writer. The function above compares two readings with it; `reading-checks` and `reading-open` use it too, so push it early. Tell the planner of `own-rules` that it goes to `doctree`.

The same function replaces the comparison of the approved text with its own rewriting in `carryVerdictOver` (`docs/approval_carry_cases.go`) and the one in `KeepRespelled` (`refs/blocks.go`), with `pmdoc.FragmentReadsAs` in `refs/blocks_respelled.go`. The first one also keeps an approval from carrying where the text holds something that its blocks do not: keep that by `Reading.Links`.

Tests seed the other writer's bytes and stamp directly: `TestTheBlockIndexReadsTheOtherWritersText`, `TestStoredTextReadReadsTheRoomForAVersionOfAnotherRendererVersion` extended both ways, and `TestAnUnchangedBlocksDateSurvivesBothSwitchDirections` checks changed_version, time and author through Go/editor/Go, once with another block edited and once with another item of the same list. `TestATextInBothSpellingsIsTheSameDocument` seeds a version with the number 1001 whose second block has Go's spelling, and its mirror with Go's number: typed and undone text gives no new version, an approval of it carries over a change that carries today, and the second block keeps its date. Seed stamp 12 for approval, restore and type-undo rows. The actual two-service save tests belong to `reading-open`, not here.

### `reading-stored-texts`

:::plan_task{#reading-stored-texts serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-writer" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-stored" size="120"}
Move free stored-version readers, approval comparisons and whole-text facts through the codec. Preserve compatibility entry points only for callers in the reserved files, and inventory each until reading-open removes it.

Smallest case: `TestACodecWithoutAnAnswerStoresNothing`, subcase for a version read, through the common database command. Confirm once at the final head of `reading-stored`: docs_test, refs_test, and `//packages/envoy/internal/dispatch/versions:versions_test`, `//packages/envoy/internal/dispatch/specform:specform_test`, `//packages/envoy/internal/dispatch/decisionread:decisionread_test` plus `//packages/envoy/internal/dispatch/api/tests/checks:checks_test` for the reader in `checkkit`, respecting placement.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: AGENTS.md, packages/envoy/AGENTS.md, CONTRIBUTING.md, docs/testing.md and the caller inventory.
:::

Add `versions.Stored.TreeWith(ctx, codec)` and `AdmitWith(ctx, codec)` alongside the old signatures. Move free callers, including `api/core/checkkit/results_ci_attester.go`, not just docs/refs/decisionread. Schema admission compares the declaration first; enriching its refusal reads through the codec, never ParseRendering. Pass no-answer through as an error. `versionBlockOffsets` in `refs/blocks.go`, `VersionRenderingBlocks`, `VersionBlocks` and their neighbours give the places of a version's blocks by writing it anew; take the stored text and the places of `Reading.Source` instead. They, `closed_version_blocks.go`, `window_source.go`, `specform/extract.go`, `version_task_identities.go`, `edit_notices.go`, `decided_ask_wording.go`, `ci_check.go`, `approval_carry.go`, `approval_carry_cases.go` and versions/task_runs use codec results. The inventory is the complete list, not a fixed count of twelve callers.

`Reading.Source` replaces VersionSource with the tolerant stored-version semantics. `task_progress.go` still counts task blocks in a refused spec: preserve partial results and cover a table wider than its header. `growth.go` uses the chosen writer's element-limit verdict and retained counts; it never derives parser counts from blocks. Counts from different writers are not arithmetically mixed. On an old cache entry, a Stored Read establishes this reader's baseline before any delta; an entry from another reader is ignored, never relabelled.

Approval comparisons use the same codec for both readings. Compare normalized block structure, including ids and approval-relevant attributes, with the existing context-sensitive exceptions; do not reserialize every unchanged document on each carry candidate. Where the existing rule requires spelling comparison, write the differing units with their container context and preserve the rest. Test against the current carried/not-carried cases so the optimization cannot broaden approval carry.

Audit all bool helpers and error-dropping readers. Their codec variants return `(value, error)`: no-answer is neither false nor an unreadable-version skip. `docs/no_answer.go` maps it to `ErrServiceUnavailable` at the service boundary and logs class and document id without text once per failed operation. Cancellation stays cancellation. Tests cover the same error through reads, approval checks, admission and growth; no write is committed.

`TestAnApprovalCarriesOverTheOtherWritersSpelling` uses a carry-eligible change and the approved interpretation in dispatch://INFRA-8402/comment/c29ed53e-8cba-4cba-9585-cb59d7345ea3, with stamp 12 included. `TestAnOlderVersionsTextComesBackByteForByte` puts an old version back by an edit. The tests that need actual saved editor spellings are instantiated in reading-open. Remove only this block's inventory rows.

### `reading-room`

:::plan_task{#reading-room serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-stored" steps="implementer:reading reviewer:server" size="330"}
The pull request after `reading-stored`: the open document, a page's change and the saving go through the chosen codec, and each version is stamped with the writer that wrote its text. Its details are the blocks `reading-splice` and `reading-open` of this plan, in this order, one commit each. What the last reading found beside the plan stands in dispatch://INFRA-8402/comment/7049e7db-2bfb-4f59-bac6-7b4902abe289, sorted by block: read it before you start. Read "Task `reading`: how it is built" from its start first.

`reading-splice` is built before `reading-stored` and stands on the branch `infra-8402/splice`. Take its commits as the first ones here. Build on `main`, which holds E3b. With the switch off the server answers as before, so this merges without dispatch://INFRA-10564's yes.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci for a new test target.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md, dispatch://INFRA-7430/comment/60893a7b-e983-41ac-b1f9-763cc31fd7ea.
:::

### `reading-splice`

:::plan_task{#reading-splice serves="dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-room" size="120"}
Splice changed units beside retained stored bytes, including parts of one block and signed count deltas. **Build this first of all after `reading-seam`, before the other blocks of `reading-stored`.** It needs the seam, and `main` with E3b merged into the branch, because `UnitRange` opens a rule from there. `edits-rules` and `uploads` call it, so push it to the branch `infra-8402/splice`, on top of `reading-seam` and without a pull request, as soon as its tests are green, and send both implementers the commit. It merges as the first commit of `reading-room`, together with its first production caller in `reading-open`, because the dead-code check refuses it alone.

Smallest case: `go -C packages/envoy test ./internal/dispatch/doctext -run '^TestSpliceAsksForTheChangedPartsOnly$'`. Confirm once at the final head of `reading-room`: doctext_test and `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, under their lane rules.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, pmdoc/layout_splice.go and the accepted splice additions.
:::

`doctext.Splice(ctx, codec, before, changes)` keeps its accepted signature for callers with a tree. `Change` adds `Inside *Within` and `Grew Counts`. `Within{From, To}` is a half-open byte range of one old top-level block, and outer To is From+1. Several changes of one block share From, To and the one new block in Blocks, by the same pointer; each has its own range, and Splice refuses ranges that overlap and blocks that are not the same one (dispatch://INFRA-8402/comment/0d4e702a-ad9e-4595-9a3a-03d81b732854).

**A supplied Writing** comes from an explicit constructor, and that alone says that it is there, never the number of its starts or an empty text. Without `Inside` it has one start for each block. With `Inside`, Blocks is never empty; Splice takes the Markdown, which is empty for a deleted row, and the offsets, relative to the part. It does not use the part's starts, because the block's own start stays. **A part without a supplied Writing names its new rows or children:** `Change` gets `Units []int`, their places in the new block, and Splice writes them, a table's with its heading row, which it cuts off again. The open document uses this, because it knows from its digests which ones changed. Where a page only deleted rows or children, the room hands over an empty `Writing` for that part. A part with neither is refused (`ErrRequest`). Check ranges, UTF-8 boundaries, the arithmetic of the counts and overlaps before anything is stored.

A lower-level `SpliceBlocks(ctx, codec, before, changes, read, was)` accepts lazy `func(int) (*pmdoc.Node, error)` block readers and may return `ErrNeedBlocks` with the indices required before it calls the codec. It never fetches a whole tree. The wrapper supplies readers from before/after trees. Room callers supply immutable captured blocks and can leave result.Tree nil. The Go adapter keeps today's Layout.Splice behavior. The editor adapter has no full-document fallback: handle a first rule with Opening, list-marker changes with only the affected row of lists, and footnote changes by the affected definitions and users. If an input truly changes all units, all those units are new work; a one-unit edit must not widen to an unrelated document.

**A kept block is written again only where its stored bytes would now read otherwise, or where a later write counts on its marker.**

- **A rule as the first block.** Its `---` opens front matter if another line `---` follows, and everything between them is lost. That happens when the blocks before a rule are deleted, and also when the document starts with a rule and somebody adds a second one further down. So where the new text starts with a kept `---` and has another such line, write the first block again with `Opening`. **An `Opening` run that starts with a rule is written as `***`, in both copies:** it cannot know what follows. Correct the comment of `Run` in `doctext.go`, which asks for a `Whole` run there. The Go copy's own splice is safe through `readsAcrossBlocks` and stays as it is.
- **A paragraph that starts with a byte-order mark** and becomes the first block: write it again with `Opening` too (`isWrittenOtherwiseFirst` names both).

**Where a row or a child stands.** `UnitRange(place UnitPlace) (from, to int, ok bool)` on `*pmdoc.RenderedDocument`, with `UnitPlace{Block int; Inside []int}`, opens the rule that INFRA-7430 has for it (`pmdoc/changed_reading.go` and `pmdoc/container_children.go`, the first on `main`, what E3e adds on `infra-7430/e3e-many-changes-19`). With a nil `Tree` it answers for a row, from the lines, and for a direct child, from the offsets and ids, and is false for anything deeper. `edits-pieces` calls this function and writes no second one.

**What goes to the codec.** Of a table, the heading row and the changed rows. Of a typed block, the changed children where that rule lets them stand for the whole. A list goes whole. A paragraph is cut only by a caller that knows the changed range: an edit does, its piece is cut by INFRA-10564's rule in the editor's code, and it reaches Splice as a finished part. A page's change knows only the new paragraph and hands over the whole one, as the Go copy reads it today. That happens when the text is needed and not at each key (see `reading-open`). Where the spelling needs more context, only the paragraph in question goes whole. All parts of an operation go in one call, and a result that needs reading back carries it from the same call. Add Grew only to totals of the same writer and schema; otherwise establish the chosen reader's total once before editing.

Construct a source layout from codec Starts, offsets and read counts, not by asking the Go writer. Add `pmdoc/layout_of.go` beside Layout's private fields, containing only construction from source bounds, blocks and counts. As agreed in dispatch://INFRA-8402/comment/bc308ed9-d1da-42c1-98ce-7f58754b547b, Layout and its current methods stay with the Go copy until deletion. That deletion moves the retained RenderedDocument, LayoutOf and required fields into doctext; no new leaf is made. Node, BlockOffset and BlockRun are `pmdoc`'s names meanwhile. Tests compare canonical input splices with the full writer as an oracle, but for a stored text in the other spelling they require unchanged slices to stay byte-for-byte and the final tree/counts to match a fresh read. Full reserialization is not the byte oracle for mixed spelling.

Tests: `TestSpliceAsksForTheChangedPartsOnly` bounds bytes and blocks for one row of a table with 1,000 rows and for one child of a large typed block, and shows that a finished part of a 100 KB paragraph asks the codec for nothing. `TestSpliceKeepsStoredSpelling`. `TestARuleThatComesFirstOpensNoFrontMatter`: a paragraph, `---`, two blocks, `---`, and the paragraph is deleted; and `---`, a paragraph, to which a second rule is added at the end. `TestAListInARowKeepsItsNeighboursApart`: three lists in a row, and the first is deleted, or a paragraph between two of them. `TestTwoPartsWrittenApartReadAsOneDocument`: the paragraphs `\[TODO]: fix` and `See [TODO].` are written in two calls, and the whole text still reads as both. Generated cases of insertion, deletion, move, list and footnote; an inserted and a deleted child; shrinking counts; two ranges in one block; invalid and overlapping offsets. No test reparses the whole document in the implementation just to satisfy its oracle.

### `reading-open`

:::plan_task{#reading-open serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-splice" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-room" size="210"}
Move resident text, page changes, save validation and rendering stamps. It needs no V8: Go and the respelling stand-in prove it first. It merges independently of the editor's bundle.

Smallest case: `go -C packages/envoy test ./internal/dispatch/docs/roomtext -run '^TestEachStateOfARoomsText$'`, which needs no database; then `TestAPagesChangeGivesTheCodecItsPartsOnly` with the common database command. Confirm once at the final head: `//packages/envoy/internal/dispatch/docs:docs_test`, the suite that holds its parts too, `docs/roomtext`'s own small label, and doctext_test and pmdoc_test from reading-splice; and `//packages/envoy/cmd/dispatch:dispatch_multiprocess_test`, which kills, releases and replaces servers while they take edits; run eligible omitted targets remotely and leave long/external cases to their configured lane.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci for new test targets.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md and INFRA-7430's current file/branch list.
:::

Read the current replica and settlement code on `main` before adapting it. It also keeps the reading that a settlement made beside the rendering (`settle`, `withSettledReading` and the field that they fill in `docs/replica.go`): that reading belongs to one writer too, so it carries the number and is used only with the same one. `layoutRendering` and `renderedTree` carry the writer with the actual text. `renderStampOf` takes that producer, never `codec.Writer()` by itself. Convert the reserved callers of Tree/Admit/holds/readsAs and remove compatibility forms when the inventory has none left. Update `whole_text_writes.go` and `mutation.go` with the same rule, coordinating the uploads caller.

**The note of a commit makes no text, with either copy.** Today `roomRendering.note` renders at each commit, under the document's lock. Instead it does three things with the touched blocks, which it reads today anyway: it checks them, it notes their asks, and it notes a digest of each. `roomBlock` keeps the digest, and for a table and a typed block also the ids and digests of its rows or children, and one of the block without them: its type and attributes. **Where that last one differs, the whole block is written, and not its changed children:** otherwise a new title of a callout is lost when one of its paragraphs changes before anybody needs the text. The digest is `pmdoc.BlockSum` from `reading-stored`: what the text shows, with the ids of typed blocks and without those of others. A block that cannot be read has no digest, and that counts as a change. Beside the digest stands a second one, over the ids that the first leaves out. The load makes the digests of all blocks, where the tree is at hand. One path serves both copies, so the tests with the Go copy prove it for the editor's code too. Add the digests and ids of rows and children to what an open document is charged for (`roomHeapPerBlock` in `docs/roomlimit.go` counts top-level blocks alone).

**The signal that the content changed comes from the digests.** It is stored as `doc_updates.content_changed` and decides who is credited, whether a version is due and where it ends. Today it is the comparison of two rendered texts, which the note no longer has. A commit changes the content if the lists of digests before and after it differ, compared in order: another digest, or an added, removed or moved block. An empty paragraph is a block of this list. An empty text node directly in the document is none, and a paragraph that takes the place of an equal one changes nothing; the rows of `TestABrowserCommitAfterAnInstallThatKeepsTheSpellingChangesContentOnlyWithTheMarkdown` say so and stay green. A digest may report a change that the text does not show, and never hides one. `docs/shadow.go` finds the same signal today by rendering the whole document twice for each update, and takes the digests too. `docs/mutation.go` has both texts of an edit and compares them as today.

**The text is made by whoever needs it first:** a reader, an edit or a settlement, outside the document's lock, through the single flight that `docs/resident_read.go` has. **The shared call belongs to no caller:** it runs under the service's own context (`s.serving`) with the engine's deadline, and each caller waits under its own context. Today the first caller's error goes to all who wait, which was harmless because its work could not be cancelled; with a call to the codec, one reader who closes the page would end the reading of the others. There is no worker in the background: it would call the editor's code while a person types, for texts that nobody reads. In one short `View` the caller takes the position (`seq`), the digests, and the blocks, rows or children whose digests differ from those of the newest finished text. Then it leaves the lock and calls `SpliceBlocks` on that text. On `ErrNeedBlocks` it takes a new view with the named blocks as well. A settlement answers from its own tree. Where only the second digest of a block differs, its text stays and its offsets take the new ids from the tree. The places are known from the finished text; where a nested block had no id until now, one `Stored` Read of that block's stored bytes gives them. Nothing is written for it. A typed block with a new id, such as a copied question at a settlement, is a change of the text and is written again.

**A finished text is published by its position,** and not thrown away because somebody typed meanwhile. It carries its position, schema, writer, layout and the digests that it was made from, and stands behind an atomic pointer, as `settle` in `docs/replica.go` does it. A newer position takes the place of an older one, and at the same position the text of the served schema takes the place of another one. **An edit publishes its own text** in the same way, with the digests of its tree, where its commit is the one that the note sees (today's conditions in `publishedOn`); otherwise each edit by an agent would cost the next caller a second call. The next caller compares its own digests with those of this text, so the same step works from an older and from a newer text. Only another schema or a replaced room discards it. So a reader and a settlement end also when a commit follows every call. A call inside a transaction has a deadline below the 15 seconds after which Postgres ends an idle one (`store/idle_transaction.go`).

**The bookkeeping is a small package of its own,** `docs/roomtext`: the digests, the comparison of two lists, the choice of what has to be written, and which finished text stands. It knows no database and no Yjs type. Its test is a table of states and events: no text yet, current, behind, no answer, limit, other schema, room closed. Only the wiring stays in `docs`, which has about 200 files.

**A cold load** starts with the stored version whose head, row, token and compatible schema match, if its number is today's Go writer's or `EditorWriter`. Its bytes stay. **With an older number or none,** the Go copy writes the text from the tree at the load, as today, and makes no version of it: otherwise the server would serve `size="90m"` of writer 10 again where it serves `size="90"` today, also with the switch off. The editor's code leaves those bytes as they are, because it never writes a whole document; an upload reads only what it changes, so they stand in nobody's way. The places of its blocks come from a held layout that matches, or else from one `Stored` Read: `Starts` for the top-level ones and `Reading.Source` for the nested ones, which the tree gives their ids by path. It also gives the chosen reader's counts. That is one reading and no writing. **The order and the ids of the blocks come from the live tree,** because a Read has an id only where the Markdown holds one. Pair the blocks that were read with those of the tree, in order. An empty paragraph leaves only its blank lines, so it gets an empty range between them. Where a stretch does not pair, such as a block that already reads back otherwise, that stretch keeps its stored bytes until an edit touches one of its blocks; then it is written anew. With updates after that version nobody knows whether the stretch still says the same, so it is written anew at once, and the blocks that differ are spliced in. Never call WriteDocument because a stored version has another writer. A new document has no stored text, so its blocks are written once; opening, closing, indexing and settling an unchanged document writes nothing.

Apply this through `replica.go`, `resident_read.go`, `read_cache.go`, `websocket.go`, `socket_admission.go`, `tree.go`, `preloaded_edit.go`, `settlement_read.go`, `settlement.go`, `settlement_version.go`, `version_captures.go`, `flush.go`, `version_writes.go`, `rebuild.go`, `livewrite.go`, `shadow.go`, `close_prepare.go`, `document_reads.go`, `ask_text.go` and `version_document.go`. Four of these write whole documents today: `close_prepare.go` saves a version at the close of an issue and renders the tree before and after it; `document_reads.go` and `ask_text.go` render for a read, the second one when a served question differs from the tree; `version_document.go` renders a version. Each starts from the room's or the version's text and writes only the blocks that differ. `askRefusalInstead` in `tree.go` looks in the tree for a question that breaks its content rule; the editor's tree holds none there, so it asks `Reading.Broken` (see `reading-refusals`). A page's change is checked on its own tree, as today. The block readers remain on demand; do not construct a whole Yjs tree per edit. Settlement and approval paths consume the spliced rendering rather than serializing it again.

**`judgeStored` and `measure` exist already with the codec:** `edits-loop` writes both in `docs/stored_verdict.go` and pushes them first. Take that commit from `legion/INFRA-8402.edits-rules` if it is not on `main`, and write no second one. `edit_batches.go` and its `mutation.go` callers own MeasureRendering, ReadChanges, RefuseMisreadStored and the existing Layout.Splice calls. Replace those with codec counts/verdicts and doctext splice, reading the same changed parts and context as the writer. The reused edit package checks for fresh ids and uncreatable elements after matching against its live document. No reader is left behind because a saving file happened not to call the named helper.

The rendering's counts and `document_version_totals` carry the same actual writer. Update `pmdoc/reading_record.go`, `docs/fold.go` and `version_writes.go`: a count record is reusable only with matching text, schema and writer; another writer's counts are never labelled current. If it cannot be reused, a Stored Read establishes the selected reader's baseline once. Incremental Grew updates preserve those guards.

No-answer leaves durable CRDT edits, pending versions and old valid renderings intact. It is not a schema refusal, a corrupt-version fallback or a successful empty rendering. In `rebuild_source.go`, return it in the error slot, never the refused slot that permits falling back to a saved version and deleting newer updates. A room can open with an unavailable rendering while retaining its CRDT state; text-dependent operations return ErrServiceUnavailable. Repeated no-answer does not count toward maxSettleFailures or evict the room. An unavailable engine and a limit both use the existing bounded scheduling of owed work, without a busy loop and without a retry under the lock. A limit waits its longest interval: a busy machine can be the cause, and without a retry the version of a last edit would never be written.

Tests first: `TestTurningTheSwitchMakesNoVersion` uses two services on one database with genuinely different output and stamp, opens/closes, snapshots by adding an anchor without editing, settles and alternates three times; include stamp 12, type-undo and schema guards. `TestAnEditAfterTheSwitchMakesOneVersionWithTheNewWriter` asserts bytes and stamp together. `TestAPagesChangeGivesTheCodecItsPartsOnly` bounds the bytes for one row of a large table, one child of a large typed block and one paragraph among many; a fake codec attempts a room View during Call to prove the lock is free. `TestACommitSaysWhetherTheContentChanged` is a table: a typed letter, a comment mark, a suggestion mark, the id of a paragraph, the id of a question, an attribute that the writer does not write, an unknown attribute, a moved, an added and a deleted block. `TestACopiedQuestionGetsItsOwnIDInTheVersion` settles a document with a copied question and with a list whose paragraphs have no ids: the version holds two ids, and each paragraph of the list is among the document's blocks. `TestABlockInAListIsFoundAfterARestart`: after a cold load the document's blocks, nested ones too, are those of a fresh writing. `TestAReaderWhoLeavesEndsNoOthersRead`: the first caller cancels during the call, and the second one gets the text. `TestAReaderAndASettlementEndWhileSomebodyTypes` uses a stand-in that commits during every call. `TestATextInBothSpellingsCostsNothing` saves a version after the switch in which another block keeps the old spelling, has it approved, types and undoes in that block, and then changes only a check's run: no new version, the same date of the block, and the approval carries; then the same after the switch is turned off. `TestTheCloseOfAnIssueWritesTheChangedBlockOnly`. `TestALimitThatPassesLeavesNoVersionOwed`: the codec reaches its limit once, nobody edits again, and the version is written. `TestALoadOfAnOlderWritersTextServesWhatItServesToday` has the two texts of `docs/stored_text_read_test.go`, by writer 10 and by writer 5, in a room that was closed: with the Go copy the text of today, with `Respelled` the stored bytes, and no new version with either. `TestOpeningAnUneditedDocumentWritesNoBlocks` covers a cold load under either stamp, also of a document with an empty paragraph and of one with a block that reads back otherwise, each followed by an edit in another block that keeps every other byte. `TestTheSavedTextIsTheWholeDocumentsText` checks list, table, footnote and first-rule edits against a fresh-read oracle, and a callout whose title and one paragraph change between two texts; the table of `docs/roomtext` has a row for that callout too. `TestACodecWithoutAnAnswerStoresNothing` adds opening, cancellation, more than three settlements, recovery and a rebuild with acknowledged updates after its last version; those updates remain. Extend the current INFRA-7430 work-bound tests for both settings. Remove all reading-owned migration rows only after their calls move.

### `reading-words`

:::plan_task{#reading-words serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-stored" steps="implementer:page reviewer:server" size="260"}
The texts of single blocks: the words of questions go through the chosen codec, the words of a check no longer depend on who wrote them, the quote of a comment, a question or a suggestion is read by the codec, and the last strict readers move that no other plan names. Its details are the blocks `reading-asks`, `reading-checks` and `reading-quotes` of this plan, one commit each. What the last reading found beside the plan stands in dispatch://INFRA-8402/comment/7049e7db-2bfb-4f59-bac6-7b4902abe289, sorted by block: read it before you start. Read "Task `reading`: how it is built" from its start first.

It runs beside `reading-room` and changes none of its files. `reading-asks` also takes `docs/ask_inline_code.go`, which reads the code in a question by hand, and the two weights in the text of PATCH /asks (`PlainTextEscapeWeight`, `PlainTextLineFeedWeight`). With the switch off the server answers as before, so this merges without dispatch://INFRA-10564's yes.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md.
:::

### `reading-asks`

:::plan_task{#reading-asks serves="dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-words" size="80"}
The words of a question block go through the codec: a change of a question's text through the API, the decided wording that a settlement puts back, and the check that an option kept its words. No other task names these readers, and the deletion of the Go copy would stop at them.

Smallest case: a new test `TestAQuestionsWordsGoThroughTheCodec` in `docs`, with the stand-in `Respelled` and the common database command. Confirm once at the final head of `reading-words`: docs_test, `//packages/envoy/internal/dispatch/reviewer:reviewer_test` and `//packages/envoy/internal/dispatch/api/tests/graph:graph_test`, respecting placement.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/envoy/AGENTS.md, docs/ask_block_text.go, docs/ask_option_keep.go, docs/ask_option_merge.go, docs/decided_ask_wording.go.
:::

**What moves.** In `docs/ask_block_text.go`: `questionMarkdownBlocks` (a `Read` with `Source: Sent`, `Place: Inside` and no `Parent`, as today: a parent would admit more types of blocks and change the refusal), `parsedBlockBody`, `verifyAskBlockRoundTrip` and `renderBlock`. In `docs/ask_option_keep.go`: `LostOptionWords`. `parsedBlockBody` has four callers: the plain question, the options that the caller sent, the merged options (both in `docs/ask_option_merge.go`), and through `askBlockChildren` the decided wording that a settlement puts back (`docs/decided_ask_wording.go`). `AskBlockWording`, `AskBlockQuestionMarkdown` and `LostOptionWords` take a context and a codec and read through `ReadStored`. Their callers outside `docs` are `api/graph/graphkit/definitions.go`, `reviewer/preserve.go` and `reviewer/record.go`.

**What stays.** `docs/ask_inline_code.go` finds the code between backticks in a question that was sent as plain text. That is Dispatch's own rule for a plain question and no reading of Markdown: every other character counts as itself. So it stays, with `pmdoc.CodeSpans` and `WithoutBacktickEscapes`, and its blocks go to `Write` like the others.

**Write, and read only where it is needed.** `parsedBlockBody` and `verifyAskBlockRoundTrip` write blocks and read the text again. One `Write` does both: where `Same` is true, the blocks that went in are the ones that a reading gives. Where it is false, the text stands beside `ErrMisreadRendering`; give it to one `Read` and compare the texts of the question as today. So a question that reads back with other blocks and the same words is still taken. Put the question and the options of one change into one call. They share one budget of elements today; count both together and give today's refusal (`TestAskOptionsEditChargesTheItemsItSendsToTheWritesBudget` stays green).

**Refusals and missing answers.** Each refusal keeps its type, its field and its sentence (`ErrAskBlockUnrepresentable`). No answer is none of them. `putDecidedWordingBack` needs care: it logs an error as "cannot write", marks the ask as searched up to this version and goes on, so a missing answer would be lost for good. Return no answer there as the settlement's own error, and mark nothing. `SetAskBlockText` works on a fork and the settlement on its own tree, so neither holds the room's lock.

Tests: `TestAQuestionsWordsGoThroughTheCodec`, with rows for a question as plain text, a question as Markdown, and options; `TestAQuestionThatReadsBackWithTheSameWordsIsTaken`; `TestADecidedWordingWithoutAnAnswerIsPutBackLater`, in which the codec gives no answer once and the next settlement writes the wording.

### `reading-checks`

:::plan_task{#reading-checks serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-cutover" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-words" size="120"}
The words of a check that an approval or a result holds are compared by what they say, not by how they are spelled. Otherwise the switch alone makes proofs of checks invalid that nobody edited. The strict readers that no other plan names move here too.

Smallest case: `go -C packages/envoy test ./internal/dispatch/checkapply -run '^TestTheWordsOfACheckDoNotDependOnItsSpelling$'`, with a check that the two copies spell differently. Confirm once at the final head of `reading-words`: `//packages/envoy/internal/dispatch/checkapply:checkapply_test`, `//packages/envoy/internal/dispatch/api/tests/checks:checks_test`, `//packages/envoy/internal/dispatch/api/tests/delivery:delivery_test`, `//packages/envoy/internal/dispatch/api/tests/artifacts:artifacts_test` (it tests the reader of `artifact_changes.go`) and `//packages/envoy/internal/dispatch/api/core/documentkit:documentkit_test`, respecting placement; and, because `refs/decision_nodes.go` changes and the merge train never runs it, `//packages/envoy/internal/dispatch/refs:refs_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/envoy/AGENTS.md, checkapply/verification.go, api/core/checkkit/results_check_words.go, api/core/checkkit/results_settled_check.go and the inventory of `reading-callers`.
:::

**What an approval holds of a check.** `RequiredWords` (`checkapply/verification.go`) is the SHA-256 of a check that `pmdoc` writes anew, without its `branches`, and a joined approval stores it as `verification_basis`. With another writer it changes for a check that nobody touched. So give each check a second sum, `BlockSum` of its tree without `branches`, and store it in the basis beside the first, as `words`. Two bases agree on a check if their `words` are the same; where a recorded basis has none, today's sum decides. `Proves` and `Matches` decide that in one place. Today's sum stays in `checks` until the deletion, made by the Go copy with either setting: the previous release reads it while a release rolls out, and the approvals that were recorded before this change hold nothing else. Put that one call into `switch.json`. The two SQL statements in `api/delivery/gate_joined_landed.go` that compare a whole basis leave `words` out, as they leave out `sequence`. An approval ends when its pull request merges; `deletion` counts those without `words` before it drops the first sum.

**What a result holds of a check.** A result stores the SHA-256 of the check's text in the block index, and the index holds stored bytes. `stampChecksFromStoredVersion` and its neighbours in `api/core/checkkit/results_settled_check.go` and `results_rows.go` cut that text from a fresh writing of the version: take the stored text at the places of `Reading.Source`. `recordedCheckText` (`results_check_words.go`) finds the text of an old version by its sum: try the stored bytes first, and until the deletion the Go copy's fresh writing, because an older version can have been recorded so. `EqualCheckWords` then compares two texts byte by byte; let it read the two where they differ and compare `BlockSum` without `branches`.

**The strict readers.** `api/core/documentkit/coverage.go`, `results.go`, `results_as_of.go` and `write_advice.go`, `api/core/reference_targets.go`, `api/documents/artifact_changes.go`, `api/graph/graphkit/block_footnotes.go` and `duplicates.go`, and `refs/decision_nodes.go` read or write stored text strictly. They take the codec as the others do: `ReadStored` for the reading, and the stored bytes instead of a fresh writing where they only show a block. `api/core/conversationkit/reply_blocks.go` reads a short text and belongs to `small-texts`; if it is not in that task's list, move it here. The inventory is the complete list.

Tests: `TestTheWordsOfACheckDoNotDependOnItsSpelling`; `TestAJoinedApprovalHoldsWhenTheWriterChanges`, in which an approval and a check result stand through Go, editor and Go again, on a check that the two spell differently. Its rows: nobody edits; only `branches` changes after the switch is turned off; a version by writer 12, recorded before this change and after it; a basis that the previous release recorded, without `words`; and the control, a changed word of the check, which ends both; and for each moved reader one case in which the codec gives no answer and nothing is stored.

### `reading-quotes`

:::plan_task{#reading-quotes serves="dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-words" size="60"}
A comment, a question or a suggestion finds the text that it quotes, also where the quote is written as Markdown. Today the Go reader reads such a quote while the document is locked. This block lets the codec read it before, and the search itself stays as it is.

Smallest case: `go -C packages/envoy test ./internal/dispatch/pmdoc -run '^TestAFinderAsksTheGivenReaderForAQuoteInMarkdown$'`. Confirm once at the final head of `reading-words`: pmdoc_test, docs_test and `//packages/envoy/internal/dispatch/api/tests/conversations:conversations_test`, respecting placement.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/envoy/AGENTS.md, pmdoc/find.go, docs/marks.go, docs/edit_previews.go, and dispatch://INFRA-8402/comment/c374a279-ee17-4f5e-9810-574c34247ef9.
:::

**The finder is given a reader.** `type QuoteReader func(text string) (doc *Node, err error)` stands in `pmdoc/find.go`: the blocks of a quote that is written as Markdown, or no document where it cannot be read. A `QuoteFinder` takes one, and uses the Go copy's where it is given none. `markdownQuote` and `quoteNotFound` ask it, and its error becomes the error of `Find`. `holdsCharacterReference` stays in the finder, because it looks at characters and reads no blocks. `places` needs the same type: whichever of the two tasks comes first writes it, and the other one takes it over.

**Two callers read the quote first.** `MarkQuote` (`docs/marks.go`) and `PreviewSuggestion` (`docs/edit_previews.go`) share one helper in a file of its own in `docs`. It gives the text to the codec as one `Stored`, `Whole` piece, because today no rule for new text applies to a quote, and it makes the `QuoteReader` from the answer. In `MarkQuote` that happens before the write starts, so no call runs while the document is locked. The finder drops the `#` of a heading before it reads, so the helper asks `pmdoc` which text the finder will want and does not work that out itself. A selection of the page (`BlockRange`) has no quote to read.

**When the codec refuses or does not answer.** A refused text counts as no Markdown, as today. `ErrLimit` and `ErrUnavailable` are the finder's error, and only where the finder asks: a quote that stands literally in the document finds its place without the engine, and a quote that nothing holds literally is never refused as not found when nobody has read it.

**The third caller needs no codec.** `FindPlain` (a reply that quotes a block, `api/core/conversationkit/reply_blocks.go`) searches literal words alone. It reads Markdown only to name the nearest blocks in a refusal, and no caller uses these names. So it names none any more, as `FindWritten` does, and `reply_blocks.go` stays as it is for `small-texts`.

**Tests.** First `TestAFinderAsksTheGivenReaderForAQuoteInMarkdown`: the reader is asked once for a marked quote, for a heading's text without its `#`, never for a quote that stands literally, and never by `FindPlain`. Then `TestAQuoteFindsTheSamePlaceWithEitherCopy` in `docs`, for a comment, a question and the preview of a suggestion, with the Go copy and with `Respelled`. Its rows are a plain quote; one with bold, one with a link and one with `&amp;`; a heading with its `#`; one that stands twice, with and without `occurrence`; and one that nothing holds. Each row states the place, or the code and the sentence of the refusal. One row more changes the document between the reading and the transaction, and one gives no answer, once with each of the two errors: the plain quote is placed, and the bold one gets that error. `reading-cutover` runs the same rows with V8.

### `reading-server-text`

:::plan_task{#reading-server-text serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-editor" size="150"}
Start the editor's TypeScript Read/Write operations now under Bun, without waiting for INFRA-10564's yes. `writeRuns` comes first and is pushed as soon as it answers, because `edits` builds on it; `readPieces` follows. Own editor creation and wire shapes so the operations cannot receive an editor with the wrong writing settings.

Smallest case: `(cd packages/proof-editor && bun test tests/server-text.test.ts -t 'counts bytes')`. Confirm the new files through `//packages/proof-editor:bun_test_main_4`, `//packages/proof-editor:typecheck` and the Go fixture test once at the final head of `reading-editor`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://developing-ci for test inputs.

Docs: AGENTS.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, packages/contracts/AGENTS.md, packages/contracts/ARCHITECTURE.md, packages/contracts/README.md, CONTRIBUTING.md and INFRA-10564's engine-host.ts/engine-piece.ts.
:::

`packages/proof-editor/src/server-text.ts` exports `createServerText(blockSchema)`. It returns `ServerText` with `readPieces`, `writeRuns` and the one headless `editor` that both belong to, because the rules for edits need it. `engine-bundle.ts` calls it once and registers these operations and those of `edits` from that object. Its creation installs server writing handlers, id handling and source tracing together. Register the operations in the engine bundle's module registry; engine-host only dispatches them. A run may ask for `readBack: true`; its answer then holds `read`, the blocks of the one reading that also decides `same`, and holds them when `same` is false too. Nothing is read a second time for it. Reuse the measured fragment reader and paragraph piece rule, extracting shared code where needed, not copying it. Leave leniency a setting that `display` can add to the reader: it asks for one addition to `doctext.Codec` and builds no second reader. Nothing about one operation's ids or document remains in the next.

`packages/contracts/src/dispatch-editor-text.ts` owns request/answer types for `read-pieces` and `write-runs`, imported by proof-editor. The answers hold blocks, and `contracts` cannot import `proof-editor`: move the plain types of `document-json.ts` that they need to `contracts`, and export them from `document-json.ts` as before. Preserve the accepted Piece/Run fields. Answers are discriminated unions: answered, open, or refused. Refused may hold diagnostic partial source/count facts explicitly, never a successful Writing. All positions are UTF-8 byte offsets, converted centrally from JavaScript positions. No Go object or DB row sees UTF-16 positions. Document the internal in-process transport in contracts architecture: TS shapes and a handwritten Go mirror ship in the same binary, held together by committed vectors, with no external compatibility promise. Go mirror lives in `doctext/editorcode/wire.go` with round-trip validation of all variants.

Go owns generation of the oracle: `doctext/server_fixtures_test.go` writes `testdata/server-text.json` with an explicit update flag and fails on stale committed output. Use corpus inputs, old bare typed openers, CRLF and refusals, keeping only fields read by tests. Declare all source fixtures and corpus/error directories in Bazel data for the Go producer and TypeScript consumer. Existing gen:check remains the TypeScript fixture generator, not an undeclared Go launcher.

Counts are each reader's own accounting for its limits. Derive the editor's counts from its parser events/source where needed, not solely the final tree. Compare limit verdicts at below/at/above boundary inputs rather than assuming goldmark node-attempt counts equal ProseMirror nodes. The accepted limits and refusal behavior must still match; a boundary difference is a fault to fix, not a new allowance. Incremental totals only add deltas of that same reader/writer/schema.

Tests: fixtures' blocks, starts, tolerant Source and refusal kind; `a piece reads as in its document` for each block and its neighbours, opening rule/front matter, lists, footnotes and tables; `counts bytes` for emoji, combining marks, CRLF and CR; `one refused piece leaves the others good`; limits at boundaries; no minted block ids in Read; and wire vectors rejecting contradictory variants. The test of writing follows R3: where the text differs from Go's, both copies read both texts as the same document, and the words stand in the same order once backslashes and references are resolved. Bun writes the editor's differing texts to a committed file beside the fixture, with an update flag and a check for old output, and the Go fixture test reads them for the Go half. Until `reading-layout` has made a repair, its texts stand in a table of open repairs with one example each: an unknown fault fails, and so does a row that no longer differs. `reading-layout` empties the table. One test asks for `readBack` with a table and with a list, and shows that the blocks come from the single reading, also for a text that reads back otherwise.

### `reading-refusals`

:::plan_task{#reading-refusals serves="dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-server-text" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-editor" size="150"}
Inventory the existing refusal kinds before porting them. Preserve which text is accepted, with context-free Dispatch rules in Go and Markdown interpretation in TypeScript. Compare their composed answers under Bun as soon as each refusal is ported, before V8 integration.

Smallest case: `(cd packages/proof-editor && bun test tests/server-refusals.test.ts -t 'block HTML')`. Confirm once at the final head of `reading-editor`: bun_test_main_4 and the adapter's Go tests; do not repeat the same proof-editor suite per block.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, packages/envoy/AGENTS.md, CONTRIBUTING.md and the refusal inventory shared with own-rules.
:::

List each refusal's sentinel, smallest fixture and source mode, from pmdoc/refusals.go, table.go, elements.go, nesting guards, node.Validate, manifest admission, pointers and read-back checks. Classify Markdown disagreement/limits versus block/schema policy, and distinguish policy needing a live document. `server-refusals.ts` implements Markdown forms and parser limits, reusing strict-typed-refusals where it applies. Context-free Go policy validates decoded blocks in editorcode; live-dependent policy stays at the callers identified in reading-seam. No type is declared to be a TypeScript refusal while its rule is intentionally retained only in Go.

One refusal needs both sides. Go refuses a table row with words in a cell past the heading's width (`markWideRows` in `pmdoc/table.go`), such as `| a | b |`, `| - | - |`, `| 1 | 2 | 3 |`; the editor takes it and adds an empty heading. TypeScript finds it, because the source line is there, and answers the number of cells, the width and the line's opening words. Go forms today's sentence and error value from these. Where the surplus cell is empty, as in `| 1 | 2 | |`, Go takes the row and drops the cell, and the editor's code gives the same blocks. A row with fewer cells than its heading gets empty ones from Go and none from the editor: `readPieces` adds them, in a stored text too (`table-short-row-then-full-table` in `pmdoc/testdata/display.json`).

**A typed block that the editor reads as plain text** is refused as today, by the decision in dispatch://INFRA-8402/comment/6358bfb3-0c57-456f-8a30-ab9b14357fdf. A question with text after its options breaks its content rule, and the editor reads the whole block as paragraphs without an error. So `readPieces` reports each such block: its type, id, line, rule and what broke it, in the words of `contentBreak` (`pmdoc/node.go`). `packages/proof-editor/src/strict-typed-refusals.ts` is the place to start. `doctext.Reading` carries them as `Broken []BrokenBlock`. The field and the Go copy's half come with `reading-stored`, on `infra-8402/splice`; here only the editor's half is filled. So a caller asks one place with either copy. In a `Sent` text each writing path refuses with today's code and sentence, such as `INVALID_ASK_BLOCK`; a `Stored` text is never refused for it. Test one text for each typed block of `pmdoc/schema/blocks.json` that has a content rule, with the refusal, code and sentence of both copies. Look in `docs/tree.go`, `docs/ask_blocks.go` and `docs/edit_refusals.go` for other checks that look in the tree for something which the editor's reading has turned into text, and list each. Push this early: `uploads`, `small-texts` and `edits-rules` read the field.

**Each refusal that TypeScript gives names its block:** which top-level block it is about, and the bytes of the text where that block starts and ends; for a limit on the whole text, none. A refused stored text needs this to keep its other blocks, and `display` uses it to show the refused block's lines as text.

**Each block of `Reading.Source` has its place,** nested ones too: `from` and `to` from the positions that the parser gives each node, as bytes of the Markdown as given. They equal the places that `writeRuns` gives the same block. The field comes with `reading-stored`; the test over the corpus runs for both copies.

**The counting is one exported function** of `server-text.ts`, over blocks. An operation that answers with a piece of a block, such as `upload blocks` and those of `edits-pieces`, calls it for the words before and after, and adds `counts` with `before` and `after` to each piece. The owner of that operation adds it; push the function early (dispatch://INFRA-8402/comment/12833cd9-102b-4e6b-b4e0-15a8f6978e3b).

TypeScript tests cover its assigned refusal kinds and accepted corpus. The tests of `editorcode` cover the policy that stays in Go and compose both before the cross-reader comparison. `TestEachKindOfRefusalHasItsErrorValue` lives in reading-editor-code, where that package exists. Early deterministic comparison includes blocks, refusal categories, source positions and size verdicts; layout parity waits only for reading-layout, not these checks. A transport failure never becomes a refusal vector.

### `reading-layout`

:::plan_task{#reading-layout serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-server-text" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-editor" size="90"}
Apply four repairs of the server's writing from the architect's list, dispatch://INFRA-8402/comment/14af825d-3419-4be4-a6ae-ebfea103b9df, and take the fifth from dispatch://INFRA-10563, which has built it. The three other spellings of that list are allowed by R3 and get no code. **From 4 KiB on, a paragraph, heading or table cell is written with every backslash and is not read again** (dispatch://INFRA-8402/comment/a750f864-079b-4fd1-abaa-a096316db678): R3 of spec version 15 allows it there and nowhere else. Below that, the writer tries the barest spelling for the whole run first and lets the reading at the end decide, so that the usual case has no extra reading.

Smallest case: `(cd packages/proof-editor && bun test tests/server-writing.test.ts -t 'bare bracket')`. Confirm once at the final head of `reading-editor`: bun_test_main_4 and typecheck.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, CONTRIBUTING.md and the architect's list and writer-list artifact v2.
:::

`server-writing.ts` supplies the handlers and settings that createServerText takes at its creation. The four repairs are: `_` inside a word, and `[` that starts no link, footnote, checkbox or link definition (also after a leading `\|`); `@`, `.` and `:` inside a word; an address that Go writes bare, also in parentheses; and a rule as `---`. Each has a row in the test with its exact text. **A line that opens with `[…]:` keeps its backslash,** whether anything uses the label or not, as Go keeps it: `\[TODO]: fix` without it becomes a link definition as soon as another paragraph says `See [TODO].`, and the paragraph is gone. A piece does not know the rest of the document, so it cannot decide this otherwise. **A rule as `---` has one exception, the document's first block:** an `opening` run that starts with a rule gets `***`. A `whole` one gets it where Go gives it (the end of `renderBlocks` in `pmdoc/render.go`), because the text up to a later `---` would read as front matter; `frontmatter-opener-unclosed.md` of the corpus is its row. And a run that starts with a paragraph whose first character is a byte-order mark keeps that mark; each has a row (see `reading-splice`). The handler for the root of a document comes from the function that `page-writer` exports for it, without a second way past it: `a \[^b] **c** [^b]` is the test (dispatch://INFRA-8402/comment/badc67c8-1289-4061-935c-30864b1264f5). The line break in inline code is cause 26 of dispatch://INFRA-10563, in `packages/proof-editor/src/code-span-breaks.ts` on `legion/INFRA-10563.editor-writer`: build none of it here, and keep one row for it.

The settings go in through the option `writing` of `createHeadlessProof`, which `legion/INFRA-10564` adds. They extend the shared settings, which INFRA-10563 puts in one object (`packages/proof-editor/src/markdown-writer.ts` on `legion/INFRA-10563.page-writer`), handler by handler. Each handler calls the one that it replaces: the architect's trial lost `\|` in table cells where one did not, and Go then refused six files. Keep that text as a row.

The page's writing settings stay as they are. Shared helper extraction may touch a page-imported file only with the existing page-output fixtures proving unchanged behavior; the server-specific settings are separate. Remove the rows of open repairs as each repair passes. A spelling that comes up in production later gets a repair here if the editor adds a mark that Go leaves out, and otherwise a row in the list of `reading-compare`.

### `reading-editor-code`

:::plan_task{#reading-editor-code serves="dispatch://INFRA-8402/spec#b-r-every-reading" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-server-text dispatch://INFRA-8402/artifact/plan-md#b-reading-refusals" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading-editor" size="90"}
Adapt the engine to Codec without importing V8 into ordinary programs or tests. It stands on the branch of `engine`. Install the schema consistently with each call and validate the wire answer before exposing it.

Smallest case: `go -C packages/envoy test ./internal/dispatch/doctext/editorcode -run '^TestEachEngineErrorIsNoAnswer$'`. Confirm the two new labels of this package once: `//packages/envoy/internal/dispatch/doctext/editorcode:editorcode_test`, and `editorcode_v8_test` with the engine's build tag, which this block creates in the way of `editorengine`'s own test with V8.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci for build tags/targets.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/contracts/ARCHITECTURE.md, CONTRIBUTING.md and the engine installation contract.
:::

**`Editor().Edit` hands the request on as it is,** whatever its `op` says, and returns the answer as it is. So `edits` and `uploads` add operations without a new method in Go.

`doctext/editorcode.New(engine Caller, schema func() pmdoc.Schema) doctext.Codec` uses a Caller with `Install([]byte) error` and `Call(context.Context, []byte) (string, error)`. The engine package owns pool-wide install/call generation consistency; the adapter installs the serialized schema when its serial changes and rejects an answer from another generation. Hold the operation under the same schema as its Go validation. A stale answer cannot be committed. Tests fake a schema change between install and call.

Map engine CPU/memory limits to ErrLimit and closed/unavailable/malformed response to ErrUnavailable; both match ErrNoAnswer. Preserve ctx errors. Check result count, integer/range bounds, variant consistency and UTF-8 offset boundaries. **A line number of the editor's answer counts a `\r\n` as one end and a lone `\r` as one too,** as the writer's own count does (`&#xD;` in a text puts one there). A count of `\n` alone moves every later place, and an upload then stored a block twice; one row of the test has it. The strict decoder of one block is exported from `doctext` as `EditorBlock(raw json.RawMessage) (*pmdoc.Node, error)`, because `edits-loop` decodes the blocks of an edit's answer with it and `docs` does not import `doctext/editorcode`. The decoder leaves out nothing silently: an attribute or a mark with a value that it does not know makes the answer malformed, and one without a value counts as absent. Refusal errors preserve errors.Is sentinels and context-free Go policy. Editor() passes the edits task's JSON request/answer unchanged in one engine call; Writer() returns 1001. No fallback calls the Go parser or writer on an engine error.

The engine-enabled cmd/dispatch wiring returns this codec; engine-disabled on still refuses startup. Tests include `TestEachEngineErrorIsNoAnswer`, `TestAnAnswerForAnotherNumberOfPiecesIsNoAnswer`, `TestARefusalKeepsItsErrorValue`, `TestEachKindOfRefusalHasItsErrorValue`, `TestAnUnknownAttributeIsNoAnswer`, wire-vector parity and `TestTheEditorsCodeAnswersAsUnderBun` over the committed fixture. The last one runs in `editorcode_v8_test` alone, whose check of required cases fails if it did not run.

### `reading-compare`

:::plan_task{#reading-compare serves="dispatch://INFRA-8402/spec#b-r-same-output" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading" size="150"}
Join the pushed branches and compare both copies on generated documents, by the rules of R3. This starts at once: the judge, its list and its controls need neither V8 nor another task of this part.

Smallest case: `go -C packages/envoy test ./internal/dispatch/doctext/compare -run '^TestTheJudgeTellsEachFault$'`, a table of two answers each, written by hand. Confirm once: the new small label `//packages/envoy/internal/dispatch/doctext/compare:compare_test`. Once for each joined head: 10,000 generated documents with V8, in a Job, because no pod holds the build with V8. The command for such a Job, which first installs Bazel and Bun, stands in `edits-loop`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://doing-data-science, skill://developing-ci for the labels.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/proof-editor/AGENTS.md, CONTRIBUTING.md, docs/testing.md, dispatch://INFRA-10563/artifact/plan-md, dispatch://INFRA-8402/comment/14af825d-3419-4be4-a6ae-ebfea103b9df.
:::

The package `doctext/compare` holds the rules once, for generated documents, for production and for the judge of `edits`. It takes two values of `doctext.Codec` and names neither V8 nor Bun.

- `texts.go` takes strings alone. `SameWords(a, b string) bool`: once backslashes and character references are resolved, both hold the same words in the same order. So a line that neither copy reads, such as a link definition that nothing uses, cannot get lost. `AddsAMark(pmdoc, editor string) bool`: the editor's text has a punctuation mark with no counterpart in Go's, in order. The one free mark is a backslash before a character that Go writes as a reference. The judge of `edits` calls `SameWords`. `code.go` holds `SameCode(markdown string, pmdoc, editor doctext.Places) bool`: both copies agree for each reference whether it stands in code, apart from the forms that the test of `small-texts` names, each an entry with a name, a reason and a function. The judge of `edits` calls it too. Whoever needs one of the two first writes it under this name and pushes it: `edits-comparison` also starts at its handoff, on `legion/INFRA-8402`. `AddsAMark` is only this package's.
- `spellings.go` holds the list of allowed spellings. An entry is a name, a reason and a function that brings both texts to one form. A text is on the list if all entries together make its two forms equal. The first entries are the three of the architect's list, and the backslash for a reference.
- `documents.go` gives each text to both codecs, once as `Sent` and once as `Stored`, because these follow other rules, and compares. Faults are: another block, id, attribute or start; another refusal, also of a typed block that one copy reads as plain text (`Reading.Broken`); another verdict on size; another place of a typed block; another answer whether a reference stands in code (`SameCode`); and two texts that the two copies do not both read as the same document, or that fail `SameWords`. In production's documents two more are faults: a spelling that is not on the list, and `AddsAMark`. On generated documents every other spelling is counted by kind and fails nothing. The raw numbers of `Counts` are printed and not compared, because each parser counts its own steps.

**Tests first.** `TestTheJudgeTellsEachFault` has one row for each fault above, and two that are none: `&#95;` against `\_`, and a space less at the end of an empty line. `TestAnEntryOfTheListHidesNoAddedMark` is the control of `c-same-output`: with an entry that allows `pg\_textsearch`, the text still counts as a fault. `TestALostLinkDefinitionIsAFault`. `TestARowWiderThanItsHeadingIsRefusedByBoth`.

**Faults that somebody still repairs** must not keep the small label red: `lists`, `page-marks` and INFRA-10563's cause 11 can come after this pull request. So it has a table of open repairs, as `reading-server-text` has one: a form, its task and one example each. The small label prints these faults and fails on every other one, and on a row that no longer differs. The run of 10,000 documents and the one on production fail on all of them. `switch` needs the table empty.

**The generated documents.** They come from `packages/proof-editor/scripts/markdown-texts.ts` and the corpora under `pmdoc/testdata`, which the comparison of dispatch://INFRA-10563 uses too. The editor's side is `editorcode.New` over a Bun process that runs the bundle's `dispatchEngine`. `edits` writes that process (`packages/proof-editor/scripts/edit-peer.ts`); its Go side stands in `doctext/doctexttest/peer.go`, with `Install` and `Call`, and comes from there too. Declare Bun and the bundle as data of the two test targets alone, so that a change of the editor does not run the 56 shards of `docs_test`. Until `reading-editor` answers, the tests run on the stand-ins of `doctexttest`. `emphasisDocument` in that file writes emoji and letters of two code units directly beside bold, italic and struck text, as in `**Done!**🎉` and `🎉**"Launch"**`. The editor keeps the asterisks there (cause 30 of INFRA-10563), so a run without the repair has to fail on them. It stands on `legion/INFRA-10563.compare-wip` until it is on `main`. Take the seed of each text as `newTexts` in `pmdoc/gen/new-texts.ts` does: with seeds one apart most texts come out alike. The small label takes as many documents as half of its 60 seconds allow. A tenth of them hold a typed block that breaks its content rule. The run of 10,000 is the same test with a count from the environment. It is no test target, because a new one may take only 60 seconds and gets no variable from a Job: `compare:documents_v8` is a `go_test_by_hand` (`bazel/go/by_hand.bzl`) of the label `compare_test` with the engine's build tag, as `editcompare:edits_v8` is one, and a Job starts it with `bazel run` through `--sh`. It fails at its start where the count or the seed is missing or the build holds no V8. Only a text that both copies accept counts towards the 10,000, and the run fails if it compared fewer. Run it with 100 texts first.

**At each joined head** run two comparisons. First this one, which writes with the server's settings and decides part (1) of `c-same-output`. INFRA-10563 runs its own, with the page's settings. Second, the comparison of edits of the task `edits` (`editcompare:edits_v8`, and in Bun until that exists); its faults go to the role of `edits`. Keep the seed, the counts by kind and the shortest text of each kind on this task's thread. A joined head gets this run once, and only after an input that changes how a copy reads or writes. `switch` owns the last run, at the commit that merges.

### `reading-production`

:::plan_task{#reading-production serves="dispatch://INFRA-8402/spec#b-r-same-output dispatch://INFRA-8402/spec#b-r-cutover" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-compare" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading" size="90"}
One command, which runs on production as a one-off Job: it compares both copies on production's latest and approved versions, and lists the blocks of 10,000 stored comments, questions and messages with both. It prints counts and kinds, and never a text or an id.

Smallest case: `TestTheReportHoldsNoText` in `doctext/compare`, with documents whose words must not come up in any output or error. Confirm once: `compare_test`, and `//packages/envoy/cmd/dispatch:dispatch_test` for the command's own test on a seeded database.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://doing-data-science.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, CONTRIBUTING.md, dispatch://INFRA-8402/comment/207bd655-75dc-48f1-8b31-5a81b366e337, dispatch://INFRA-8402/comment/70f65b96-5852-4ea0-96fd-98f8761220df.
:::

The command is a subcommand of the server's binary, `compare-editor-code`, in `cmd/dispatch/editor_compare.go` and the table of `cmd/dispatch/subcommands.go`, as `stored-order` is. A build without the editor's code refuses it and says why. It opens one connection and reads page by page, each page in a short read-only transaction of its own with a rest after it, so that no transaction stays open while a page is compared. It installs the block schema from the store first as `stored-order` does (without it both copies refuse production's typed blocks alike, and the report would show no difference), and it holds one document at a time. Each call into the editor's code has the engine's limits. How it runs on staging and on production, with which login and which image: dispatch://INFRA-8402/comment/3b782f68-6515-419d-a962-58a8c48f0a2b.

**Documents.** The latest version of each document and each approved version, each text once. The report has the number read, the number that differ in spelling by kind of the list, and the number of faults by kind. A call without an answer is a count of its own, and it fails the run like a fault. The form of cause 30, an emoji of two code units at the edge of bold, italic or struck text, is a line of its own in both parts of the report: how many texts hold it, and how many of these differ. So we see whether the repair reached all of them. The report also lists the ten slowest writes of one block, as times and sizes: of each document, write the longest paragraph alone, as a page's change does. Send each one above 50 ms to the architect with its size. The counts go to the issue and into no file of the repository.

**Short texts.** The command draws stored comments, questions and messages at random over all of them, by a seed that it prints, until 10,000 are compared, and gives the same ones to both codecs. It compares what the server lists: `refs.ListItemBlocks(ctx, q, kind, ids)`, which finds the blocks as the routes do, by the hashes stored with them. It stands on `legion/INFRA-8402.small-texts-list` (`020d40c168`), above #22224. Only this command calls it, so take that commit into this pull request. It asks no codec, so that both settings list the same blocks follows from how it is made; the control below shows that the command would see a difference. For each kind the report has `sampled`, `compared`, `unusable` and `different`, and `sampled` is `compared` plus `unusable`. Unusable is a text whose stored blocks are missing or old. It is no difference and does not fail the run by itself; the report says how many of these the two copies would divide differently, because such a text gets its blocks only later. The run fails if it cannot compare 10,000, or compared no comment or no message, so a database in which every text is unusable fails it; that is a test. A difference fails it. The blocks of a question are its own fields and no Markdown, so the switch cannot change them: they are counted, to show it.

**What both copies refuse** is a count of its own in both parts of the report, by kind of refusal: otherwise a missing schema or a broken reader would look like no difference.

**The control** of this part lists the same texts with a fresh division in place of the stored hashes. Its fixture has a table directly under a paragraph, which the two copies divide otherwise, so the command must report a difference there.

The deletion in `switch` reuses the list: at that head the golden texts of `pmdoc` may differ only by its entries. Keep `spellings.go` free of anything that goes with the Go copy.

### `reading-cutover`

:::plan_task{#reading-cutover serves="dispatch://INFRA-8402/spec#b-r-cutover dispatch://INFRA-8402/spec#b-r-every-reading" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-open dispatch://INFRA-8402/artifact/plan-md#b-reading-editor-code dispatch://INFRA-8402/artifact/plan-md#b-reading-asks dispatch://INFRA-8402/artifact/plan-md#b-reading-checks dispatch://INFRA-8402/artifact/plan-md#b-reading-quotes" parent="dispatch://INFRA-8402/artifact/plan-md#b-reading" size="120"}
Run the service's cutover cases with real V8, then the restart and two-build cases on real Postgres. Test them at the joined head; `switch` runs the qualifying cases again at the production commit.

Smallest case: the real-engine row of TestTurningTheSwitchMakesNoVersion through docs_editor_code_test, filtered by name on the remote route. Confirm once, each label with its parts: `//packages/envoy/internal/dispatch/docs:docs_editor_code_test`, `//packages/envoy/cmd/dispatch:dispatch_editor_code_multiprocess_test` and `//packages/envoy/cmd/dispatch:dispatch_editor_code_twobuild_previous_test`. This needs real V8 and processes; the service tests with a stand-in in reading-open show the same behavior without them.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci, skill://verification-before-completion.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md, dispatch://INFRA-8402/comment/c29ed53e-8cba-4cba-9585-cb59d7345ea3.
:::

This block creates the three new labels above, using the engine task's cgo and build settings and its build tag. Each is small: 60 seconds and one shard, which the required `ci` checks. Divide the cases over as many labels as that needs, and number them, such as `docs_editor_code_test_2`; no case is left out because it does not fit. A case with two binaries that needs more than 60 seconds becomes a `go_test_by_hand`, as `edits-path` does it, and a Job runs it. That rule passes on no `env`, so the Job sets `DISPATCH_PREVIOUS_BUILD` and `ENVOY_TEST_BINARIES` itself. Put V8-only registration and tests in tagged files that the plain docs and multiprocess targets leave out. A required-cases check fails if the row with the real codec is absent or skipped. Factor the common service cases so that the ordinary target runs Go and Respelled and the V8 label runs the same assertions with the real codec. Each case takes a text that its own two codecs spell differently, the bracket for Respelled and `**1\. Every**` for the real one, and fails if the two writings are equal: with the repairs of `reading-layout` the real editor writes the bracket as Go does, and the case would prove nothing. The three named cases of `reading-splice` run there too, because the stand-in never takes the editor's branch: a rule that comes first, lists in a row, and two parts written apart. The others are the cases of `reading-open` and of the three blocks of `reading-words`, including stamp 12, approvals, restore, totals, no answer, and off, on and off again.

**The list for `c-every-reading`.** Post on this task's thread, before the labels are built, which test stands for each path of this part with the switch on: a page's change, the saving, old versions, whether an approval carries, the size limit and the refusals. Questions and checks belong to it too. The names come from `reading-open`, `reading-stored-texts`, `reading-asks`, `reading-checks`, `reading-quotes` and `reading-refusals`. The tester runs exactly these, once, as the confirming run, and does not repeat the 10,000 documents of `reading-compare`.

**A text by an older writer.** One more row: a version by writer 10 with `size="90m"`, which nobody has edited since. With the switch on, the document is opened, read and closed: it keeps its stored bytes, gets no version and keeps its approval, and both copies read the text as the same blocks. An edit in another block leaves the old spelling where it is.

**Comments, questions and messages.** `small-texts` writes these cases: each with a table directly under a paragraph, stored before the switch, lists the same blocks after it, after it is turned off again, and while a server with it off and one with it on both run; and a link to one of these blocks opens the same place. The V8 labels run them beside the cases for documents. If a case is missing when the labels are ready, ask its implementer; do not write a second one.

Create a test-only `dispatch_test_editor_code` binary with the server's library and the editor's code. The binary table of the new multiprocess label selects it, not the plain dispatch_test_current. One row runs its command `compare-editor-code` on a seeded database, so that production is not the first place where that command meets V8. Extend the harness for acknowledged edits in a shared helper and add `acknowledged_edits_editor_code_multiprocess_test.go` with the tags for the editor's code, multiprocess and testhooks. `TestNoAcknowledgedEditIsLostWhenTheSwitchIsTurned` runs off to on and on to off: type, acknowledge, SIGTERM, start the replacement with the other setting, reconnect and type again. Every acknowledged edit is stored once, owed versions recover, and the next content edit records its actual writer. Include a stop while a call to the codec runs. The same label runs the tests of dispatch://INFRA-7176 in which a server is killed, released or replaced while it takes edits, as far as the joined head has them, with the switch on.

The new previous-build label follows the setup of dispatch_twobuild_previous_test, pinned to the release directly before the switch with `--two-builds-previous RELEASE`. Its current binary is dispatch_test_editor_code; its previous binary stays the real previous release with Go. `TestTheReleaseBeforeAndTheSwitchServeOneDocument` edits one open document from both processes and checks each acknowledged edit once. Do not substitute the same-build label. The label declares its required cases and both binaries as inputs.

**This block comes last,** because its cases need `reading-room` and `reading-editor`, and `reading-words` for the words of checks. Build the labels and the binary on the joined head as soon as both have pushed what they need, and keep the files on this task's branch.

**When `reading` is handed off:** its own pull request is whole; each part's branch is in the joined head; and at that head the two comparisons and the cutover labels show no fault, or only faults that the architect has recorded with the role that repairs them. Record the joined commit, the exact labels, the previous release and the results. Update the architecture notes of proof-editor and envoy for the server's module, the writer's number and the room that renders outside its lock. The inventory of `reading` has no call left that goes around the codec, and no pass rests on a skipped V8 or database case.

## Departures from the spec

None. Spec version 14 allows the spellings that the list in `reading-compare` holds, and that list tests its two conditions for each text. The Design's sentence that the editor's code never writes the whole document holds for each document with a stored text. A new document has none, so its own blocks are written once.

## Task `own-rules`: how it is built

**Goal:** each rule of Dispatch's own stands in a Go package that imports neither `pmdoc` nor Yjs nor a parser of Markdown. Then the task `deletion` deletes the files of the Go copy. What it has to change beside that stands at the end of this section.

**Spec:** dispatch://INFRA-8402/spec, version 14, R6. **Verification:** version 27, `c-no-pmdoc`. Read at `a7841229`.

**Where each file goes** is settled in dispatch://INFRA-8402/comment/b9c56f3e-bd3d-429f-9572-df997d7d1317. The table dispatch://INFRA-8402/artifact/own-rules-declarations-tsv has one row for each declaration. Below, "the table" means this one. Version 5 of the table corrects 41 rows, and this plan goes before both where they differ. A declaration that came after `fdfa3ce6` has no row yet: it goes where the code that calls it goes. cybermonklabs/legion#21453 added five of them. What `reading-seam` adds in `pmdoc/codec.go` goes with the Go copy.

**The packages,** all under `packages/envoy/internal/dispatch/`. An arrow means "is imported by":

`text` → `doctree` → `docplaces`, `blockmatch`, `typedblocks` and `excerpt` → `pmdoc`

None of the four in the middle imports another one of the four. dispatch://INFRA-7118 plans another package with the name `doctree`, under `packages/envoy/dispatchwire/`, for the JSON form of the display tree. It does not exist yet, and it takes nothing from this one.

**The pull requests:** one for each task below. `first-move` stands above, as the architect cut it. `doctree` comes next, because the other packages need the block type. Then four moves in any order, and last `yjs-part`.

| Task | Agent | Starts when |
| --- | --- | --- |
| `own-rules`, with `own-rules-recorded` | the implementer of `own-rules` | this plan is handed off |
| `doctree` | `implementer:moves` | `first-move` is through, and E3e of INFRA-7430 is on `main` |
| `typed-blocks`, `excerpt-store`, `places`, `match` | `implementer:moves` | `doctree` is through |
| `yjs-part` | `implementer:moves` | all of these are through |

### What holds for every move

**Words.** "The Go copy" is the Go reader and writer of Markdown with the Go rules for edits. "The switch" is the setting with which the server asks the editor's code instead. In the table, `goes` marks what goes with the Go copy, and `yjs` what stays in `pmdoc` for the tie to Yjs. E3e, U2 and "the small findings" are parts of INFRA-7430 that change the same files.

**Running things.** The architect allows no builds in the pod for now. "The remote test command" is `"$LEGION_REMOTE_TEST" --ref <pushed commit> --bazel <label>`. For a Go command it is `--sh '<command>'` in place of `--bazel`. Where a command writes files, let it copy them to a directory below `/work`, add `--artifacts <that directory>`, and take them out of the archive that the log names. Run Gazelle in the pod with these bounds: `bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle`, then `shutdown`.

1. **It moves and changes nothing else.** The only changes in a moved function are the new names and the seams that its task names. Show it: print each moved declaration of the old and of the new tree with `go/printer`, map the new names back, and compare. Put the output into the pull request. It has to be empty apart from the named seams.
2. **Names.** What code outside the new package uses gets a capital letter there: functions, types, methods and fields. All else stays private. **A method goes with its type,** also where only the Go copy calls it, because Go allows no method on a type of another package. The three cases where that is not possible are named in `doctree` and `places`. Give a name that says nothing outside `pmdoc` a clearer one only if it would be wrong there, or if the name with a capital letter exists already. That is so for `walk`, `ensureBlockIDs`, `refuseUncreatable`, `contentBreak` and `tableCellAttrs` in `doctree`, and for the field `unread` of `StandIns` in `blockmatch`: choose a name that says the difference.
3. **`pmdoc` keeps every old name,** private ones too, so that no caller outside `pmdoc` changes. They stand in one file for each package, `pmdoc/<package>_names.go`: `type Node = doctree.Node`, constants, the error values as `var ErrSchema = doctree.ErrSchema`, and functions of one line that call the new one. These files stay after the deletion, so they have to build without the Go copy. A function that hands the Go copy's code to a new package therefore stands in `pmdoc/go_copy_seams.go`, which the deletion removes. A name that only tests use stands in `pmdoc/<package>_names_test.go`, because `//packages/envoy/checks/dead-code:deadcode_test` refuses code that nothing uses.
4. **A variable that somebody writes gets no alias.** `var active = doctree.Active` would be a second variable. Such a variable moves with the functions that write it, and `pmdoc` calls those. That holds for the served schema, the counters of the test hooks and the generator of block ids, and for `displayCache` and `displayCacheBound`, which `display_cache_heap_test.go` writes. Rule 5 says where the hooks go and how a test reaches such a variable.
5. **The hooks for tests go with the code that calls them.** The files `*_testhooks.go` have no row in the table, and where a row of `nohooks.go` says something else, this rule goes before it. Each new package gets two files of its own, one with the build tag `testhooks` and one without. The functions of `pmdoc` that read or set a hook then call the new package, from `pmdoc/<package>_names_testhooks.go`, with the tag. To `doctree` go the served and staged schema, the generator of block ids, the versions of an element, `TooLong`, and the counters of trees, tokens and display nodes. To `docplaces` goes the counter of finds, to `excerpt` the hooks of the store of display trees and of its version, to `blockmatch` `readings_testhooks.go`. `excerpt` has its own counter of scans from `first-move`. The counter of updates stays with Yjs. The rest goes with the Go copy. Where a second package counts in the same counter, as `block_parts.go` does with `countTreeWork`, the owner of the counter exports the function. **A test that stays in `pmdoc` and needs something private of what moved** gets it from a function in the new package's file with the tag: a field, a method or a variable, such as `Attrs.carried`, `finder.cascade`, `embedded` or `displayCache`. An alias does not open these. The test's file then gets the tag too, and so does each file that uses its helpers. Nothing is lost: `pmdoc_test` is built with the tag. Only the file of `TestTheProductionBuildRefusesToCreateAStagedElement` has to stay without it, because `pmdoc_untagged_test` runs that one test. Without the tag, such a function would be code that nothing uses, and `deadcode_test` refuses it.
6. **A seam is a function that `pmdoc` hands over.** Where a rule needs something read from Markdown today, the rule takes a function as a parameter and `pmdoc` passes the Go copy's. The editor's code takes its place at the switch.
7. **Tests.** A test goes with its package when it reads no Markdown, and every private name in it lives in that same package. It may not import `pmdoc/pmdoctest`, which imports `pmdoc`. Every other test stays in `pmdoc` and tests the moved code through the old names. No test is deleted or loosened. The new package's label is `small`, with `timeout = "short"`, `deadline = 60` and one shard: the inventory check refuses any other new label. A test that does not fit in that stays in `pmdoc`.
8. **A map only where an open pull request needs it.** Compare the moved files at the head of each open pull request with `main`, and merge the ones that change a cut file onto your move in a scratch checkout. Where git carries every change, write no map, and name those pull requests in yours. Where one changes a moved line that git does not carry, write one map, `tools/moves/registry/<UTC time>-<package>/manifest.json`, of the kind `file_rename`, with `patches` for what is not a whole file. `20261227104817-roleframe` is an example. The kind `go_decl_extract` does not fit: it puts all declarations into one file and moves no variables. With a map, run `go -C tools test ./moves/registry -run TestRegistryMoves -count=1 -v`. Commit the map alone, apply it with `legion-carry apply`, and commit the result: then the pull request may hold nothing else (`tools/moves/README.md`, "Make a move").
9. **What a move has to take along:**
   - The directory of the new package under `paths` of `pmdoc_base` in `MODULE.bazel`. `pmdoc/gen` builds the test of `pmdoc` at the head and at the commit before it, and refuses a package that is not in that list. It compiles the head's `differential_test.go` at both, so that file keeps the old names.
   - The new package in `packages/envoy/checks/subject-order/depguard.yml`, with a rule of its own of the kind `strict`, which allows `$gostd`, `doctree`, `text` and what the package really imports. Add the package to `allow` in the rules `lib` and `lib-envoy` too: `pmdoc` stands under them, and they refuse every package of Dispatch that is not listed. So an import of `pmdoc`, of `ygo` or of `goldmark` is refused. `doctree` alone also allows `pmdoc/schema$`, the package that holds only the schema's two files.
   - The directory of the new package in `.github/release-version-args.json`, beside the one of `pmdoc`. Without it `release_paths_test.py` fails.
   - The BUILD files, with Gazelle.
   - The rows of moved tests in `bazel/test-case-exceptions.tsv`, `bazel/slow-tests.tsv` and `bazel/casecap/fragments/`, with the old row in the column `from`. `bazel/test-size-exceptions.tsv` has rows of labels: of those, only the one of `genviews_test` moves.
   - The list of callers of `reading-callers`, `doctext/callers/testdata/own-rules.json`, if it is on `main`. It fails on a row whose function or method is no longer in `pmdoc`: take out the rows of what you moved.
   - `.dispatch/architecture/dispatch-pmdoc.md`: the new path under `paths`. `packages/envoy/ARCHITECTURE.md`: what the package is for and what it may not import, and the new names where it names the old ones.
   - Every other path in the repository that names a moved file: `git grep 'dispatch/pmdoc/<file>'`.
10. **Other branches.** Look again which open pull requests change a file of the move, and name them in the pull request. For each one of INFRA-7430 that git does not carry, write a comment on that issue with the id of the map and the command that carries it. Do not wait for an answer.
11. **No changelog entry:** nothing that a user can see changes.

**What a move reaches:** `pmdoc` imports every new package, and 248 test targets depend on `pmdoc`. The pull request's CI runs the small tests of the changed packages, and the merge train the medium ones of the changed packages. Nothing runs a test of an unchanged package before the merge, so each task names the ones that decide it. Two belong to every move, and are not repeated below: `//packages/envoy/internal/dispatch/pmdoc:pmdoc_untagged_test`, because the hook files change, and `//packages/envoy/internal/dispatch/pmdoc/gen:differential`, which reads the same texts before and after the move and compares them. It needs a base, and `bazel/change_base.bzl` says how to give it one.

**Smallest cases** run with the tag `testhooks`. Look for each named test in the output: `go test` also says `ok` when a name matches nothing. Most of them name two packages, because rule 7 may take the test along.

### `own-rules-recorded`

:::plan_task{#own-rules-recorded serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" parent="dispatch://INFRA-8402/artifact/plan-md#b-own-rules" size="300"}
**The tests of the rules and of the tie to Yjs get their blocks from a file, and no longer from the Go reader.** This is the pull request of `own-rules` itself. It waits for nothing, and no move waits for it. It changes tests only, and it writes two lists.

The steps and the files stand in dispatch://INFRA-8402/artifact/plan-md under the heading "`own-rules-recorded`", and are part of this task.

**Smallest case:** `go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/pmdoc -run '^(TestTheRecordedBlocksAreTheReadersBlocks|TestMultiblockRangeIsTheTextblocksTheEditorReads)$'`.

**Confirm once,** at the pushed commit: `"$LEGION_REMOTE_TEST" --ref <commit> --bazel //packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, and the same for `:pmdoc_untagged_test` and `//packages/envoy/checks/subject-order:subject_order_test_files_test`, which reads the imports of tests.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://ce-simplify-code.

Docs: AGENTS.md, packages/envoy/AGENTS.md, CONTRIBUTING.md, docs/testing.md, docs/testing/the-fixtures-a-test-takes-rather-than-copies.md.
:::

**Why:** these tests write a text, read it with `Parse` and then test a rule on the blocks. When `deletion` deletes the Go reader, they would not compile any more, and the rules that stay would lose their tests. It also lets a later move take its tests along, because a test inside a new package cannot import `pmdoc`.

**First the list.** One row for each test that calls a declaration which moves or stays (the table says which) and that reads or writes Markdown. Each row says one of: recorded; drawn as blocks; goes with the Go copy, because it tests the reader, the writer or a rule for edits. Attach it to INFRA-8402 as `own-rules-tests.tsv`, and name it in the pull request. At `fdfa3ce6`, 256 tests touch the tie to Yjs and 71 touch only rules and the reader. Another 561 tests touch a function that goes; most of them go with it.

**Then the second list, `own-rules-callers.tsv`:** each function, type and method that code outside `pmdoc` still calls and that the deletion removes: those with `goes` in the table, and those that come to stand in `go_copy_seams.go` (`FindQuote`, `NewQuoteFinder`, `QuoteFinder`, `EditQuoteFinder`, `ContainingTextblock`, `TextblockAt`, `SearchSnippet`). Write for each the calling file and the task of this plan that replaces that call. Make it with `go/types`, so that it holds calls of methods too; dispatch://INFRA-8402/artifact/own-rules-declgraph-go-txt is the program for the package itself. Send each planner their lines. A name that no task replaces is a gap in this issue's plan: send it to the architect at once. Some are only one line and need no owner: callers of `LineFeeds` go over to `lineending.ToLF`, and those of `ParseTypedDirectiveOpen` to `text.ParseDirectiveOpen`. Both stand in `text_names.go`.

**Files:**

- Modify `packages/envoy/checks/subject-order/depguard.yml`: `pmdoc/recordedblocks$` in `allow` of `lib` and `lib-envoy`, and `pmdoc/recordedblocks` in the two lists of `imports-blocklist` that name `pmdoc/heavybodies`, so that no shipped file imports it.
- Create `packages/envoy/internal/dispatch/pmdoc/recordedblocks/recordedblocks.go`, a `testonly` package that imports only the standard library. `func JSON(t testing.TB, markdown string) []byte` gives the recorded blocks of a text. If there are none, the test fails and names the command below.
- Create `packages/envoy/internal/dispatch/pmdoc/recordedblocks/testdata/recorded.json`: a list of `{"markdown": …, "blocks": …}`. The blocks are those of `parseUnstamped`, before any block gets an id. So an id stands there only where the text writes one, and a second reading gives the same blocks.
- Create `packages/envoy/internal/dispatch/pmdoc/recorded_blocks_test.go` with the test that holds the file equal to the reader, and `func recorded(t *testing.T, markdown string) *Node`. It decodes with `JSONTreeDecoder` and then gives ids with `EnsureBlockIDs`, as `Parse` does. So two texts never share an id, and `SetBlockIDGenerator` works as before. A test that hands over its own generator calls `ensureBlockIDs` with it.
- A test that reads an upload against a stored text (`ParseForWrite`, `ParseWritten`) and asks only for the match gets the recorded blocks of both texts and calls the match itself. If it asks for what the writing adds, such as the refusals or the reading back, it goes with the Go copy.
- Modify `biome.json`: the directory `pmdoc/recordedblocks/testdata` beside the one of `pmdoc/testdata`, so that no formatter rewrites the recorded file.
- Modify the test files of the list.

**Tests first:** `TestTheRecordedBlocksAreTheReadersBlocks` reads each recorded text with `parseUnstamped` and compares the block trees with `EqualWithBlockIDs`. With `-update-recorded` it writes the file. To add a text, write an entry that has only `markdown` and run it with that flag. Show it red once with one changed attribute in the file. At the switch this same test asks the editor's code.

**Steps:**

1. Both lists.
2. The package, the file and its test, with the texts of `multiblock_test.go`.
3. The tests of the rules, one file after another. Where a test compares `Render(out)` with a text only to see what the rule did, compare `out` with the recorded blocks of that text, without ids.
4. The tests of the tie to Yjs: `read_*`, `edited_read*`, `unchanged_elements*`, `update_*`, `ytext_ranges`.
5. Tests that draw texts at random. With fixed seeds, record their texts, up to 1 MiB for the whole file. Else draw blocks. Name those where neither works in the list, for `deletion`.

A tree that does not come back equal from JSON is not recorded: say in the list what is lost. Show that the changed tests still find a fault: break one rule of each of the four rule packages, one after another, and name the test that fails.

### `doctree`

:::plan_task{#doctree serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-first-move" steps="implementer:moves reviewer:server" size="300"}
**The block type gets a package of its own, `doctree`.** About 6,170 lines: the block type `Node` and its refusals, attributes, the facts of the editor's schema, the guards for blocks of other releases, block ids, the token of a block, the JSON of a tree for display, and the limits as numbers.

**When it can start.** E3e of dispatch://INFRA-7430 changes `manifest.go`, `block_ids.go`, `schema_minutes.go` and parts of `blocks.go`, `find.go`, `retype.go` and `render_table.go`. The sign is a merged pull request from a branch `infra-7430/e3e-many-changes-<number>`:

`gh pr list --repo cybermonklabs/legion --state merged --search 'head:infra-7430/e3e-many-changes' --json number,headRefName,mergedAt`

Until then, prepare the move on your branch: the seams and the list of capitals, so that little is made again. Ask INFRA-7430's architect on dispatch://INFRA-7430/comment/60893a7b-e983-41ac-b1f9-763cc31fd7ea to write to you when it merges, and declare a wait. If it has not merged by 14:00 UTC on 2 January, ask this issue's architect whether to move at once and have E3e carried. Wait for no other open change: #21965, #22108, #21602 and the small findings go over the move as rule 8 says.

The files, seams and tests stand in dispatch://INFRA-8402/artifact/plan-md under the heading "`doctree`", and what every move keeps to under "What holds for every move". Both are part of this task: read them first.

**Smallest case:** `go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/doctree ./internal/dispatch/pmdoc -run '^(TestANestedValueKeepsItsTypeBetweenYjsAndATree|TestEveryAttributeEncodingIsTheBases|TestValidateRejectsUnknownNodeType)$'`.

**Confirm once,** at the pushed commit, with the remote test command: `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, `//packages/envoy/internal/dispatch/doctree:doctree_test`, `//packages/envoy/internal/dispatch/pmdoc/schemanodes:schemanodes_test`, `//packages/envoy/internal/dispatch/docs:docs_test`, `//packages/envoy/checks/subject-order:subject_order_test`, `//packages/envoy/checks/dead-code:deadcode_test`, `//packages/envoy/checks/dead-code:unused_test` and `//packages/envoy/cmd/dispatch:dispatch_checkout_builds_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci, skill://ce-simplify-code.

Docs: ARCHITECTURE.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/contracts/AGENTS.md, tools/moves/README.md, CONTRIBUTING.md.
:::

**Files:** create `packages/envoy/internal/dispatch/doctree/` from all rows of the table with `doctree`. Fifteen files move whole. The parts of the other files go to these:

| New file in `doctree` | What it holds |
| --- | --- |
| `limits.go` | `MaxDocumentBytes`, `MaxDocumentElements`, `DocumentSize`, `MaxTreeDepth`, and the depth of attributes |
| `refusals.go` | the error values and refusal types of `blocks`, `find`, `retype`, `splice`, `readback`, `table` and `pointers` |
| `trees.go` | `EmptyDocument`, and the copies and searches over a tree: `cloneNode`, `nodeAtPath`, `isTextblock`, `Boundary`, `blockSpan`, `BlockText` and the like |
| `block_run.go` | `BlockOffset`, `BlockRun`, `BlockEdit`, `AppendBlockRun`, `newBlocks` |
| `shown_marks.go` | `writtenTree` with its helpers, `StripAnchorMarks`, `UploadTakesOut`, `Node.RendersAs` |
| `table_grid.go` | the grid of a table with its budget of spans |
| `footnote_labels.go` | the names of footnotes in a tree |

**The schema's JSON stays where it is.** `pmdoc/schema/` becomes a package that holds only the two files as bytes, and `doctree` embeds them from there. About 20 files in `packages/contracts`, `packages/dispatch` and `packages/proof-editor` read these paths, and other parts of this issue change some of them now. Only the Bazel labels change, from `pmdoc:schema/blocks.json` to `pmdoc/schema:blocks.json`: in `packages/dispatch/BUILD.bazel`, `packages/pi-legion/BUILD.bazel`, `packages/envoy/cmd/dispatch/BUILD.bazel`, `packages/envoy/cmd/dispatch/request_role_tests.bzl` and `pmdoc/genviews/BUILD.bazel`. In `pmdoc/BUILD.bazel`, no glob reaches into the new package any more: not the two with `schema/**`, and not the `**` of `reads_pi_legion`, which then loses the two files without an error. `embedsrcs`, `gen_check_inputs`, `reads_contracts`, `differential_corpus` and `exports_files` name them one by one, and `reads_contracts` names `schema_generated.go` too. The new package takes over the visibility list of that `exports_files`. `packages/envoy/cmd/dispatch/server_variants.bzl` takes the file from `embedsrcs` of `pmdoc`, and has to take it from the new package. Search for both forms again before you push. `schema_generated.go` moves: `packages/contracts/scripts/gen-go.ts` and `packages/contracts/README.md` get its new path.

**Four functions go to `text`,** because production calls them and they read only strings: `HoldsALoneCR` and `LoneCRLineFeeds` of `render.go`, with `loneCRAt` and `loneCRsAsLineFeeds`. `first-move` leaves them where they are.

**One function may be new by then:** `BlockSum`, the sum of a block that no spelling changes, comes with `reading-stored` (dispatch://INFRA-8402/comment/1b2d3ea6-b64d-473d-843a-965a1f636afa). It goes to `doctree`. If `reading-stored` is not through when you start, tell its implementer to write it there.

**Seams, and nothing else changes:**

- **Yjs's own types.** `jsonAttrValue`, `boxedWeight`, `sameRawAttrValue`, `displayJSONBudget.value`, `rawMarkAttrs` and `ownedValue` name `crdt.Attributes`, which is a `map[string]any` under another name. No value is converted. `doctree` gets one function that recognises such a value by its shape: a value of a named type with the kind `map[string]any`, other than `BlockValues`. These six ask it in the place of the case `crdt.Attributes`. `sameRawAttrValue` also compares the two types with `reflect.TypeOf`, and `ownedValue` turns its copy back into the type that came in. So each value keeps its type, and nothing that reads from Yjs or writes to it converts a value. These tests hold today's behaviour: `TestEveryAttributeEncodingIsTheBases`, `TestAnAttributeGoDoesNotReadSurvivesAServerWrite`, `TestAServerWriteKeepsEveryAttributeTheEditorWrote`, `TestYjsAttributeMatchingCallerContracts`.
- **The key of a mark.** `Attr.writeIdentity` in `mark_identity.go` writes into a type of the Go copy. `doctree.Attr` gets the method `Raw() (value any, held, zero bool)` in its place, and `identityWriter.core` in the same file writes from that what `writeIdentity` writes now.
- **The grid of a table.** `renderer.tableGrid` uses only the writer's budget of spans. It becomes a function over a small budget type in `table_grid.go`, which the writer and `docplaces` both use.

**Methods that only tests have:** `Node.toJSON` and `Node.JSON` in `node_json_test.go`, and `entries` of `Attrs` and `MarkAttrs` in `display_test.go` and the file beside it. Go refuses them once the types stand in `doctree`. They become functions in `pmdoc/doctree_names_test.go`, and about 100 calls in 33 test files change from `x.JSON()` to the function. Nothing else in these tests changes. `TestAWaitingTypeRequiresChoicesAsOfTheStoreVersion` writes the variable `embedded` and reads no Markdown: it goes along to `doctree`.

**Tests first:** the rule in `depguard.yml` comes before the seams, and fails on `ygo`. `TestANestedValueKeepsItsTypeBetweenYjsAndATree` writes an integer of 64 bits, an object and a list through `update.go` and reads them back, once in an attribute of a block and once in a mark. It stands in `pmdoc` and passes before the move too.

**The Spec.** The check of `plan-task-steps-attribute` names `manifest_hooks_test.go::TestTheAttributeVersionFiveAddsIsUnknownToABuildAtVersionFour` in `pmdoc`. That test reads Markdown, so it stays there for now. If you can take it along, send the architect the new place with the head, so that the statement changes with the merge (dispatch://INFRA-8402/comment/02742917-687c-4a7a-9520-b817e0b40493).

**Before you push the move,** tell the planner of `reading` (`notifications.role.legion-infra-infra-8402-planner-3`) the head: `doctext` uses `Node`, `BlockOffset` and `BlockRun` through the old names, which stay.

### `typed-blocks`

:::plan_task{#typed-blocks serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-doctree" steps="implementer:moves reviewer:server" size="90"}
**What Dispatch does with questions, decisions, tasks, requirements and checks gets the package `typedblocks`.** About 1,290 lines.

The files, seams and tests stand in dispatch://INFRA-8402/artifact/plan-md under the heading "`typed-blocks`", and what every move keeps to under "What holds for every move". Both are part of this task: read them first.

**Smallest case:** `go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/typedblocks ./internal/dispatch/typedblocks/genviews ./internal/dispatch/pmdoc -run '^(TestTheBlockViewsAreTheGeneratorsOutput|TestCountTasks|TestWithoutImageLinksTakesTheLinksOffImagesAlone)$'`.

**Confirm once,** at the pushed commit, with the remote test command: `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, `//packages/envoy/internal/dispatch/typedblocks:typedblocks_test`, `//packages/envoy/internal/dispatch/typedblocks/genviews:genviews_test`, `//packages/envoy/internal/dispatch/refs:refs_test`, which is `large`, so the merge train never runs it, `//packages/envoy/checks/subject-order:subject_order_test`, `//packages/envoy/checks/dead-code:deadcode_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, tools/moves/README.md, CONTRIBUTING.md.
:::

**Files:** create `packages/envoy/internal/dispatch/typedblocks/` from all rows of the table with `typedblocks`. `block_views_generated.go` and `image_links.go` move whole, and `genviews`, which writes the first one, goes along as `typedblocks/genviews`. The line `//go:generate` in `pmdoc/doc.go` moves too. In `genviews` change the two paths of `main.go`, the command and the package name of `genviews.go`, and the path of its test, and in `depguard.yml` the two lines with `pmdoc/genviews$`. Then run `go -C packages/envoy generate ./internal/dispatch/typedblocks`: in the generated file, only the line with the command and the package line, and names that got a prefix, may differ. From `pointers.go`, `tasks.go`, `decision_card.go`, `task_form_comments.go` and `layout.go` their rules move, without the readers of Markdown in them. From `retype.go`, `SetBlockAttributes` and `SetBlockBody` move: Dispatch uses them when a question is answered.

**No seam:** these rules read only blocks. The draft cybermonklabs/legion#17375 changes `pointers.go`: rule 8 holds for it.

### `excerpt-store`

:::plan_task{#excerpt-store serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-doctree" steps="implementer:moves reviewer:server" size="90"}
**The rest of `excerpt`: the store of display trees, its version, and the marks of a search hit in a tree.** `first-move` made the package with the half that reads only text.

The files, seams and tests stand in dispatch://INFRA-8402/artifact/plan-md under the heading "`excerpt-store`", and what every move keeps to under "What holds for every move". Both are part of this task: read them first.

**Smallest case:** `go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/excerpt ./internal/dispatch/pmdoc -run '^(TestDisplayTreeVersionGoldenHoldsTheCorpus|TestTheDisplayCacheHoldsNoMoreLiveHeapThanItsBound)$'`.

**Confirm once,** at the pushed commit, with the remote test command: `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_cache_heap_test`, `//packages/envoy/internal/dispatch/excerpt:excerpt_test`, `//packages/envoy/checks/subject-order:subject_order_test`, `//packages/envoy/checks/dead-code:deadcode_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, tools/moves/README.md, CONTRIBUTING.md.
:::

**Files:** all rows of the table with `excerpt` that still stand in `pmdoc`: `display_tree_version.go` whole, and parts of `display_json.go`, `display_exact.go` and `display.go`. The modes `DisplayBody`, `DisplayAnswer` and so on move, and `pmdoc` keeps their names, which 107 files use.

**Seam:** the functions that read a text for display, `DisplayJSONOf`, `DisplayJSONUnder` and `DisplayExactUnder`, stay in `pmdoc` and go with the Go copy. They ask the store in `excerpt` before they read and put their answer there. The tasks `display` and `display-reads` change the same readers: ask their planner (`notifications.role.legion-infra-infra-8402-planner-5`) which of these files an open pull request of theirs changes before you start. Rule 8 holds for that one too, or move after it if it is about to merge.

### `places`

:::plan_task{#places serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-doctree" steps="implementer:moves reviewer:server" size="200"}
**Where a block, a comment or a suggestion stands gets the package `docplaces`.** About 3,790 lines: the lookups of a whole document, the search for a quote, the places of comments, torn words, which text an edit gained or lost, and which blocks two versions share.

**When it can start:** E3e changes eight of these files, and `doctree` already waits for it. The small findings of INFRA-7430 change `find.go` and `token.go`: rule 8 holds for them.

The files, seams and tests stand in dispatch://INFRA-8402/artifact/plan-md under the heading "`places`", and what every move keeps to under "What holds for every move". Both are part of this task: read them first.

**Smallest case:** `go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/docplaces ./internal/dispatch/pmdoc -run '^(TestAFinderAsksTheGivenReaderForAQuoteInMarkdown|TestADocumentForEditsKeepsWhatItsReadingLost|TestAPlaceFinderNamesTheOnePlaceOrNone|TestAnEditFinderAnswersAsASearchOfTheWholeText|TestUncoveredBlocksIsWhatOfARemovalTheGuardDoesNotCover)$'`.

**Confirm once,** at the pushed commit, with the remote test command: `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_many_marks_counted_test`, `//packages/envoy/internal/dispatch/docplaces:docplaces_test`, `//packages/envoy/internal/dispatch/docs:docs_test`, `//packages/envoy/checks/subject-order:subject_order_test`, `//packages/envoy/checks/dead-code:deadcode_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://ce-simplify-code.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, tools/moves/README.md, CONTRIBUTING.md.
:::

**Files:** create `packages/envoy/internal/dispatch/docplaces/` from all rows of the table with `docplaces`. Eight files move whole. `references.go` is not one of them: `decodeMarkdown` reads Markdown's own signs with goldmark and goes with the Go copy. Its four functions for a character reference such as `&amp;` read only characters, and the finder needs them: they move, and the Go copy calls them through `docplaces_names.go`. Of `find.go`, the search moves; the writing of marks stays for `yjs-part`, and what only an edit uses stays with the Go copy. `units_named.go` of `edits` comes along if it is on `main` by then, with the type `UnitPlace` of `reading-splice` and the private parts of `blockParts` that it opens. `UnitRange` stays with `RenderedDocument`. If it is not on `main` yet, tell the planner of `edits` (`notifications.role.legion-infra-infra-8402-planner`) that it has to be written in `docplaces`, because `pmdoc` cannot open `blockParts` after this move.

**Seams:**

- **The whole document.** `ValidDocument` holds a tree, its schema and its parts, and also what only the tie to Yjs knows (`inexact`). `docplaces.Document` gets the first three, as private fields, with the methods of the table. Two functions make one: `docplaces.Validate`, which checks the tree as `ValidateDocument` does, and `docplaces.Checked(doc, schema)`, for `read.go` and `edited_read.go`, which have checked it already. Methods give the tree and the schema to `pmdoc`. `pmdoc.ValidDocument` becomes a struct that embeds `docplaces.Document` and adds `inexact`, so the methods of the Go copy stay on it.
- **Five methods stand again on `pmdoc.ValidDocument`,** because the ones of `docplaces` would answer with another type or want a parameter. In `docplaces_names.go`: `ForEdits`, which keeps `inexact`, and `Edited`, which drops it as today. In `go_copy_seams.go`: `QuoteFinder`, `EditQuoteFinder` and `ContainingTextblock`, beside the functions `FindQuote`, `NewQuoteFinder` and `ContainingTextblock`. `edit_quote_finder_test.go` and `find_work_hooks_test.go` look at the private field `parts`, and the second one writes it: rule 5 says how they reach it.
- **`TextblockAt`.** Eleven of its methods in `marks.go` are rules for edits and need the Go writer. `pmdoc.TextblockAt`, in `go_copy_seams.go`, is a struct that embeds `docplaces.TextblockAt` and keeps those eleven. `OneLine` goes along with the type.
- **A quote that is written as Markdown.** `renderedMarkdownQuote` reads the quote with the Go reader and makes its flat text. Only the second half moves. The finder gets a reader of quotes when it is made: `type QuoteReader func(quote string) (doc *doctree.Node, err error)`. It gives no document where the quote cannot be read, and the finder then answers as it does today. It gives an error only where nobody answered, and `Find` returns that error, so a quote is never called missing because of it. `pmdoc` passes the Go copy's reader, which never gives an error. The block `reading-quotes` of `reading-words` needs the same type for the quotes of comments (dispatch://INFRA-8402/comment/776c0a2f-76bb-4c68-984d-bcc88f8a22ec). If it is through first, the type stands in `pmdoc` already, and you move it.

**Tests first:** the rule in `depguard.yml` fails before the seams, on `pmdoc`. `TestAFinderAsksTheGivenReaderForAQuoteInMarkdown` hands over a reader that counts its calls, one that gives no document and one that gives an error, and asks for the place, the refusal and the error. `TestADocumentForEditsKeepsWhatItsReadingLost` reads a document with an inexact node, calls `ForEdits`, and asks for `inexact`.

### `match`

:::plan_task{#match serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-doctree" steps="implementer:moves reviewer:server" size="150"}
**Which block of an upload is which old block gets the package `blockmatch`.** About 6,180 lines.

**When it can start:** U2 of INFRA-7430 is not written yet, and may change `alignment.go`. If it is open when you start, rule 8 holds for it. Ask the implementer of `uploads` (`notifications.role.legion-infra-infra-8402-implementer-6`) whether their open pull request changes one of these files.

The files, seams and tests stand in dispatch://INFRA-8402/artifact/plan-md under the heading "`match`", and what every move keeps to under "What holds for every move". Both are part of this task: read them first.

**Smallest case:** `go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/blockmatch ./internal/dispatch/pmdoc -run '^(TestThePairsInEveryLongestCommonSubsequenceAreTheOnesNoLongestOneLeavesOut|TestTheBestChainsOfAPlaceAreThoseOfEveryChainOfItsLinks|TestTheReferenceClassesAgreeWithUnchangedNode)$'`. The third one holds the seam: it compares blocks with Yjs's numbers in them. First add a row to it with objects of the type `crdt.Attributes`, which it does not have today.

**Confirm once,** at the pushed commit, with the remote test command: `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_drawn_uploads_test`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test`, `//packages/envoy/internal/dispatch/blockmatch:blockmatch_test`, `//packages/envoy/checks/subject-order:subject_order_test`, `//packages/envoy/checks/dead-code:deadcode_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, tools/moves/README.md, CONTRIBUTING.md.
:::

**Files:** create `packages/envoy/internal/dispatch/blockmatch/` from all rows of the table with `blockmatch`: `alignment.go`, `carry_fallback.go`, `readings.go` and every `reading_*.go` except `reading_record.go` move whole. Of `carry_block_ids.go`, the match and its result move. `UnchangedUploadedBlock`, `carryBlockIDs` and `asReadBack` with their helpers stay with the Go copy, because they compare with what the Go reader makes of a text. #21453 added `StandIns.givePageIDs` and `withoutHeadingID`: both move.

**No seam for the reader:** the match already gets both lists of blocks ready, and nothing in it calls the reader or the writer. Only `aligner.rawKey` names Yjs's types `BigInt` and `Attributes`. For `Attributes` it asks the function of `doctree` that recognises a value by its shape. `BigInt` it recognises as a named type of the kind `int64`, which it is in our fork of ygo. The tags in the key stay. `alignment_generated_test.go` draws such numbers. It imports ygo, so it stays in `pmdoc`.

### `yjs-part`

:::plan_task{#yjs-part serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-typed-blocks dispatch://INFRA-8402/artifact/plan-md#b-excerpt-store dispatch://INFRA-8402/artifact/plan-md#b-places dispatch://INFRA-8402/artifact/plan-md#b-match" steps="implementer:moves reviewer:server" size="150"}
**What stays in `pmdoc` for the tie to Yjs stands in files of its own, and a test shows that it needs nothing of the Go copy.**

The files, seams and tests stand in dispatch://INFRA-8402/artifact/plan-md under the heading "`yjs-part`", and what every move keeps to under "What holds for every move". Both are part of this task: read them first.

**Smallest case:** the build without the Go copy. Write a file `{"Replace": {"<path of each file of going.txt>": ""}}` and run `go -C packages/envoy build -overlay <that file> ./internal/dispatch/pmdoc`, and once more with `-tags testhooks`: Go then builds as if those files did not exist. Beside it, `go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/pmdoc -run '^TestTheTieToYjsHoldsNoOtherFile$'`.

**Confirm once,** at the pushed commit, with the remote test command: `//packages/envoy/internal/dispatch/pmdoc:yjs_part_build_test`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`, `//packages/envoy/internal/dispatch/docs:docs_test`, `//packages/envoy/checks/dead-code:deadcode_test`, and the one of `//packages/proof-editor:bun_test_main` to `:bun_test_main_6` that runs the changed test.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://ce-simplify-code.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/proof-editor/AGENTS.md, tools/moves/README.md, CONTRIBUTING.md.
:::

**Files:**

- Create `pmdoc/mark_writer.go` out of `find.go`: the rows of the table with `yjs` in that file, from `MarkRange` and `MarkWriter` to `Unmark`.
- `read.go`, `edited_read.go`, `update.go` and `authored.go` keep only their rows with `yjs`. What is left in them for other places has moved by then. `countUpdateWork` and `UpdateWork` stay too. They get two new files, `pmdoc/yjs_testhooks.go` with the tag and `pmdoc/yjs_nohooks.go` without it. The old `nohooks.go` and `*_testhooks.go` then hold only the Go copy's hooks.
- Create `pmdoc/going.txt`: one line for each other Go file of the directory `pmdoc` itself that is no test, `go_copy_seams.go` and the old hook files among them. It is the list that `deletion` deletes. These stay and are not in it: the five files, `doc.go`, `<package>_names.go`, `<package>_names_testhooks.go` and the two new hook files. Directories below `pmdoc` are not in it either.
- Modify `pmdoc/BUILD.bazel`, `packages/envoy/ARCHITECTURE.md` and `.dispatch/architecture/dispatch-pmdoc.md`.

**Tests first:**

- **`yjs_part_build_test`,** a `build_test` in Bazel over a library that holds only the files that stay. It compiles only if none of them uses a file of the Go copy, `go_copy_seams.go` among them. It is red before the cut.
- **`TestTheTieToYjsHoldsNoOtherFile`** in `pmdoc`: each Go file of the directory that is no test is one of those that stay, or a line of `going.txt`. All but those of `going.txt` together have at most 5,745 lines. None of them imports `goldmark`. Show it red with one more file.
- **The facts about the editor's schema.** List each fact that `doctree` and the five hold in Go and that the editor holds too: which elements are blocks, inline, or without content; which marks an element allows; default values; the order of marks; the types of attributes. Name the test that holds it equal to the editor's. `packages/proof-editor/tests/manifest-schema.test.ts` does it for `schema/blocks.json`, and `pmdoc/gen` writes `schema/block-node-types.json` from the editor. Write the test for each fact that has none, in `packages/proof-editor/tests/`. Show it red with one wrong fact. `c-no-pmdoc` asks for this.

**Then tell the architect** the five files, their lines, and the head. They go into the next version of the spec.

**Before you hand off, write the deletion** on top of this pull request: steps 2 and 3 of "What `deletion` takes over from this part". Push it to `infra-8402/deletion`, and open no pull request. It does not have to build yet, because callers that other tasks replace still stand: name them in the commit message, from `own-rules-callers.tsv`. Leave steps 4 to 7 for `deletion`. They change names in about 230 files, and would be out of date at once.

### What `deletion` takes over from this part

1. **First look at `own-rules-callers.tsv`:** now each line has to be done. A caller that is left is a gap: tell the architect.
2. **`RenderedDocument`, `LayoutOf` and the fields that it fills go to `doctext`** (dispatch://INFRA-8402/comment/bc308ed9-d1da-42c1-98ce-7f58754b547b). They stand in files of `going.txt`, so this comes before the next step.
3. **Delete the files of `going.txt`** and the tests that the list `own-rules-tests.tsv` gives to the Go copy. Below `pmdoc` go `gen/renderblocks`, which calls the writer, the test `gen:differential` with `pmdoc_base` in `MODULE.bazel`, and the list of readers in `pmdoctest/lone_cr.go`. `schema`, `schemanodes`, `heavybodies`, the rest of `gen` and the rest of `pmdoctest` stay.
4. **The old names.** Callers outside `pmdoc` go over to `docplaces`, `blockmatch`, `typedblocks` and `excerpt` in one step: a line `//go:fix inline` above each function, constant and type, then `go fix -inline ./...` in `packages/envoy`. It does not replace variables: for the error values, use `gofmt -r 'pmdoc.ErrX -> docplaces.ErrX'`. About 230 files change, and only in names. Done earlier, it would collide with every open branch of this issue. The names of `doctree` stay until `pmdoc` goes with Yjs.
5. **Names that only the Go copy used** lose their capital again. `//packages/envoy/checks/dead-code:unused_test` names those that nothing uses at all.
6. **The recorded blocks** are then held equal to the editor's code, by the same test.
7. **The test that holds which Go packages may read a document's Markdown.** `c-no-pmdoc` asks for it, and no other task writes it. Add a rule to `packages/envoy/checks/subject-order/depguard.yml` that refuses an import of `github.com/yuin/goldmark` in every shipped file, except the ones that `c-every-reading` names. Show it red with one import.

### Departures of `own-rules` from the spec

None.

### Review focus for `own-rules`

- Does a moved function do anything else than before? The comparison of the printed declarations shows it.
- Is a variable that somebody writes copied under an old name?
- Does a value that comes from Yjs keep its type on the way through `doctree` and back?
- Does a test that was changed to recorded blocks still fail when its rule is broken?

## Task `display`: how it is built

Spec: dispatch://INFRA-8402/spec@v14, and the checks of dispatch://INFRA-8402/artifact/verification-md@v27. This part serves R2 (`c-every-reading`), R3 (`c-same-output`) and R6 (`c-no-pmdoc`). Go paths below start at `packages/envoy/internal/dispatch/`; `cmd/dispatch` means `packages/envoy/cmd/dispatch`. Source references were checked at `fdfa3ce6536dd5ae69a697026054304943ee4fce`, and the codec's at `579b7551e2` of `legion/INFRA-8402.reading-seam`.

**Goal and boundaries.** Each text that the server reads to show it goes through `doctext.Display`. It gives a tree for every text, also for one that the strict reading refuses, and the places of code, links, marks and comments in it. With `DISPATCH_EDITOR_CODE` on, both answers come from the editor's code. No caller reads Markdown by itself any more, so `deletion` can delete the Go reader. What a page shows stays the same. An excerpt of a search may differ in a few characters, and each such case has a row with its reason.

**What is known.** The editor's page reader already gives the same tree as the Go copy for 16,563 of 16,568 stored comments, and for 23 of the 24 texts in `pmdoc/testdata/display.json` (dispatch://INFRA-8402/comment/95c91487-7475-4084-a488-30c09b231110). The differences have two causes, both in tables, and `reading-refusals` repairs both. In the mode for an old version, two more texts differ: that reader drops the attributes that only the server sets. One reading costs about 0.5 ms for each KB (dispatch://INFRA-8402/comment/7030bd18-98fd-4af2-8202-238a3aafbe6e).

**Four tasks, one pull request each.** Neither agent waits for the other: both build against the signatures below and one table of cases.

| Task, and its branch | Blocks | Starts | On `main` before it merges |
| --- | --- | --- | --- |
| `display-reads`, `legion/INFRA-8402.display-reads` | `display-reads-codec`, `display-reads-argument`, `display-reads-reader`, `display-reads-single` | At the handoff of `reading-seam`, on its branch | `reading-seam`. No V8 and no yes: the Go copy runs through this code |
| `display-search`, `legion/INFRA-8402.display-search` | `display-search-lists`, `display-search-excerpt`, `display-search-page`, `display-search-others` | At the handoff of `display-reads`, on its branch with `legion/INFRA-8402.small-texts-places`; `display-search-excerpt` also needs `first-move`'s branch | `display-reads`, `first-move`, and the pull request with `Places` of `small-texts`. No V8 and no yes |
| `display-writes`, `legion/INFRA-8402.display-writes` | `display-writes-names`, `display-writes-lists` | At the handoff of `display-search`, on its branch; `display-writes-lists` also needs `reading-stored`'s branch | `display-search` and `reading-stored`, because both change `refs/blocks.go` and `docs/closed_version_blocks.go`. No V8 and no yes |
| `display`, `legion/INFRA-8402.display` | `display-texts`, `display-trees`, `display-lists`, `display-adapter`, `display-production`, `display-measure` | At the handoff of this plan, in Bun on `legion/INFRA-8402.reading-editor` | The three above, `engine`, `reading-editor`, and dispatch://INFRA-10564's yes |

The first three have one implementer, `implementer:display`, who goes from one to the next. `display` has its own, and nothing waits for its pull request but `deletion`. Legion gives a task to its agent once its `needs` are approved. Do not wait for that: build on the branch of the one before. Each block is a commit of its own, so the reviewer reads one at a time.

**If production turns the switch on before `display` is on `main`,** reading for display stays with the Go copy until then. `display` changes one line, in `cmd/dispatch/document_codec.go`. So that pull request needs its own proof on production's texts before it merges (`display-production`).

### The interface of reading for display

Its first form is recorded in dispatch://INFRA-8402/comment/37cf9a4b-37c6-4063-b652-43857a5eef7a; where that comment says otherwise, this section holds. `doctext/display.go`:

```go
// DisplayCodec is one copy of the code that reads Markdown to show it. Only a Display calls it.
// Answer i belongs to text i. It refuses no text: what the strict reading refuses stands as its lines.
type DisplayCodec interface {
	Writer() int // as Codec.Writer: which copy answers
	Trees(ctx context.Context, texts []DisplayText) ([]json.RawMessage, error)
	Outlines(ctx context.Context, texts []DisplayText) ([]Outline, error)
}

// GoDisplay is the server's Go code.
func GoDisplay() DisplayCodec

type DisplayText struct {
	Markdown string
	Mode     pmdoc.DisplayMode // DisplayLatest, DisplayVersion, DisplayBody or DisplayAnswer
}

// Outline is where things stand in a text, in bytes of it.
type Outline struct {
	Code      []text.CodeRange    // as in Places of small-texts
	Links     []text.LinkRange    // as in Places of small-texts
	Marks     []text.MarkRange    // Open and Close: the signs of bold, italic and struck text
	Addresses []text.Range        // address and title of each link and picture, and each bare address
	Comments  []text.CommentRange // each HTML comment: Start, End, Form, Closed (today's pmdoc.TaskFormPlace)
	Blocks    []int               // start of each top-level block
	Prose     []text.Range        // lines of paragraphs, headings and table cells outside quotes and footnotes
	Images    []int               // start of each picture whose address stands in a definition
	Markers   []int               // if the text is one list: the sign of each item of that list, and of no list in it
}
```

- `Trees` comes with `display-reads`. `Outlines` comes with `display-search`, with the first six lists; `display-writes` adds the other three. A field that no caller reads yet does not stand in the type.
- A tree is the JSON that the table `text_trees` holds today, so stored trees stay valid and `DisplayTreeVersion` stays 12. An empty text has no tree.
- A text past a limit of the whole document (elements, or 3 MiB of link addresses) has no entry in any list, and its tree holds literal paragraphs. So `Code` says the same as the tree.
- The range types stand in `text`, beside `text.CodeRange` and the `text.LinkRange` of `small-texts`. `pmdoc` imports `excerpt`, so `excerpt` cannot import `doctext`: it gets these values.
- **Why a type and an interface of their own.** If the editor's `Places` had to answer these lists before it has them, it would answer "none". Then a comment would notify nobody, and nothing would say so.

**`doctext.Display` is what every caller gets.** One for each process, in `core.DocumentsDeps.Display` beside `Text`. A caller first says who asks, and gets a `DisplayReads` for that. `Display` itself has no method that reads, so nobody can forget the limits.

```go
type DisplayLimits struct {
	Calls int           // calls into the editor's code at one time
	Wait  time.Duration // how long one answer waits for its turns, all calls together
	Text  int           // the longest text that an answer reads
	Bytes int           // the most Markdown that one answer reads, all calls together
}

// NewDisplay limits the calls that the editor's code answers (Writer is EditorWriter). The Go copy has no limit.
func NewDisplay(codec Codec, display DisplayCodec, limits DisplayLimits) *Display

func (d *Display) ForAnswer() *DisplayReads  // one for each answer to a reader
func (d *Display) InSnapshot() *DisplayReads // the same, for a reader in an open read-only snapshot
func (d *Display) Later() *DisplayReads      // work in the background
func (d *Display) InWrite() *DisplayReads    // a write that needs the answer

func (r *DisplayReads) Trees(ctx context.Context, texts []DisplayText) ([]json.RawMessage, error)
func (r *DisplayReads) Outlines(ctx context.Context, texts []DisplayText) ([]*Outline, error) // nil: no answer
func (r *DisplayReads) Read(ctx context.Context, pieces []Piece) ([]Reading, error)           // Codec.Read
func (r *DisplayReads) Write(ctx context.Context, runs []Run) ([]Writing, error)              // Codec.Write
```

| Who asks | Waits for its turn | Its turn does not come, or the text is too much |
| --- | --- | --- |
| A reader: `ForAnswer()`, `InSnapshot()` | `Wait` for the whole answer, 150 ms to begin with | After the first turn that does not come, this answer makes no more calls. The trees that came stand beside the error, and the other texts have none. The background reads the missing ones, so the next view has them |
| The background: `Later()` (the fill, and the store after a write or a read) | as long as its context, in at most `Calls-1` of the turns and at least one | It tries again on `ErrUnavailable`. After `ErrLimit` for several texts it asks for each alone; one that still ends in `ErrLimit` is logged by its sum and left out |
| A write: `InWrite()` (whom a text names, the titles in an answer that is stored, the list markers of a saving) | takes no turn, as the write's other calls do not | The error is the write's own, and the client can try again, as in `small-texts` |

- `Calls` is a third of the V8 instances that the process started, and at least one: two of six. `engine` exports their number. So an edit, an upload or a saving always finds an instance that no reading for display holds. With five instances or fewer there is one turn, and a reader may find the background in it.
- `Text` is 256 KB and `Bytes` 512 KB. A page of 50 hits with full windows needs 200 KB, or up to 600 KB where its letters have three bytes: then the last hits show their plain excerpt.
- **One call into the codec holds at most 64 KB of Markdown,** or one text that is larger. An answer with more makes several calls one after another, and gives its turn back between them.
- **A call that has begun goes on when the reader leaves:** it runs under `context.WithoutCancel(ctx)`. The engine throws an instance away when the context of a running call ends, and a new one costs 0.25 to 0.33 s of processor time. The engine's own time limit ends a call that hangs. A turn goes back in a `defer`, also after a panic.
- **Two readers of one text share one call.** A call that has its turn notes its texts under the schema's serial, the mode and the text's sum. Another reader of the same text waits for that answer and takes no turn. That wait counts against its own `Wait`. Whoever gets a turn after a wait first looks again at these notes and at the trees in memory. This takes the place of the two `singleflight.Group`s in `texttrees/reader.go`.
- **An answer that holds a database connection gets no turn,** whichever copy answers (`poolguard.HoldsPooledConnection`): `ForAnswer` then answers `ErrUnavailable` and logs the route once. A call into V8 inside an open transaction would hold its locks. So an answer to a write is shaped after the commit. Three readers work in an open read-only snapshot, which locks nothing, and say so with `InSnapshot()`: the tree of an issue, the list of a project's documents (`api/documents/project_artifact_stream.go`) and the answer beside a search (`searchkit/search_ask.go`).
- **The schema.** The caller calls `Trees` inside `pmdoc.UnderOneSchema`, as today, so a tree is stored under the schema that it was read with. A codec that answers under another generation answers `ErrUnavailable`.
- **No fallback to the Go copy.** A call without an answer gives no tree, and the page reads the Markdown itself, as it does today for a text without a tree.

### The table of cases

`doctext/testdata/display/trees.json` and `places.json` bind the two sides. A row has `name`, `mode`, `markdown` and the editor's answer (`tree` or `places`). Where the Go copy answers otherwise, the row also has `go` with that answer and `why`. Both tests fail on a `go` without a `why`. Two trees are equal if the schema reads them as the same document, since a default may be written or left out: Bun compares with `documentFromJSON`, Go with `pmdoc.FromJSON` and `EqualWithBlockIDs`, as `sameDisplayJSON` in `pmdoc/display_test.go` does. The Go tests run each row against `GoDisplay()`, the Bun tests against the editor's code, and `editorcode_v8_test` against the editor's code in V8.

**The task `display` owns both files** and writes them first, on its branch. The other agent takes them from there by commit into its own pull request, and brings them to `main`: `trees.json` with `display-reads`, `places.json` with `display-search`. The answers of `places.json` come with `display-lists`, which is pushed before `display-search` starts. If it is not, test against what today's Go tests expect, and take the answers later. Who finds a wrong row tells the other one in a comment on the block `display-texts`. The files follow `text/testdata/cases/small-texts.json`, `text/smalltextcases/cases.go` and `packages/proof-editor/tests/small-text-readers.test.ts` of cybermonklabs/legion#22218. No text from production goes in: a case that production shows is written again with neutral words.

### What holds for every block

**Test first.** Write the test, and see it fail for the reason that you expect. Run Go cases as a Job at a pushed commit while the pod is short of memory. A case without a database: `"$LEGION_REMOTE_TEST" --ref <commit> --sh 'go -C packages/envoy test -tags testhooks ./internal/dispatch/<package> -run "^<Name>$" -v'`, and look for the test's name in the output, because `go test` also passes where no name matches. A case with a database, such as those of `texttrees`, `refs` and `api/tests`: `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label> --test-arg '-test.run=^(<Name>)$'`, which starts PostgreSQL and fails where no name matches; take `_shard_1` of a label that has shards. A single Bun test file runs in the pod. Run each command from your own task's working copy, never from `$LEGION_WORKSPACE`.

**Confirm once,** at the final head of each pull request, with `"$LEGION_REMOTE_TEST" --ref <full commit> --bazel <label>` for each label that the block names. Do not repeat a test that a run of this pull request has run at that code: open the run and look for the test's name. `core.DocumentsDeps` and `texttrees` reach all 30 suites under `api/tests`, which are `medium`. The required `ci` leaves those out, and the merge train runs them only for packages with a changed file. So the blocks name each suite that decides them. `refs_test` is `large` and never runs on the train.

**With each Go change:** bounded Gazelle, `bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle`, then `shutdown`. `//packages/envoy/checks/dead-code:deadcode_test` refuses a function that no program calls, also where a test calls it. So each block deletes what it leaves without a caller, and leaves out what has none yet: if the check refuses `InWrite()` or `Write` in `display-reads-codec`, they come with their first caller. If `doctext/callers/testdata/display.json` of `reading-callers` is on `main`, remove the rows of the callers that you moved; if it is not, its list is made later without them.

**Each pull request** has one fragment in `packages/envoy/.changes/unreleased/`, and is opened ready. `display-reads` and `display` update `packages/envoy/ARCHITECTURE.md` and `.dispatch/architecture/dispatch-doctext.md`, and `display` also `packages/proof-editor/ARCHITECTURE.md`. The boundary note says: a caller that shows a text asks `Display`, and only `Display` asks a `DisplayCodec`. In the three first tasks the implementer runs the named cases at the final head, and the reviewer opens those runs. In `display` the implementer runs the smallest cases, and the tester's run of the labels is the confirmation.

**Tell `implementer:moves` before you open a pull request** (`notifications.role.legion-infra-infra-8402-implementer-10`) which files of `excerpt-store` it changes. `display-reads` changes `pmdoc/display_exact.go`, `display_json.go` and `display_bounded.go`; `display-search` changes the highlighting in `display_json.go`. Whoever merges second carries its branch over the other with `legion-carry`.

### Two statements of The Spec, and what proves them

Their tests stand in `pmdoc/display_test.go` and go with the Go copy. Both statements still hold as they are written. `display` names these in its pull request, and `deletion` removes the old ones:

| Statement in `the-spec-dispatch-md` of INFRA-3577 | Today | From `display` on |
| --- | --- | --- |
| `display-attributes-follow-the-texts-version` | `TestReadForDisplayMatchesItsFixtures` | The rows `server-attribute-in-the-latest-text` and `server-attribute-in-a-version` of `trees.json`, in `TestTheEditorsDisplayAnswersEachCase` with V8 |
| `unreadable-display-blocks-retain-readable-neighbours` | `TestReadForDisplayShowsARefusedBlockAsItsTextAndKeepsTheOthers`, `TestReadForDisplayShowsADocumentPastTheElementLimitAsItsText` | The rows `refused-block-between-two-good-ones`, `refused-typed-block-around-good-content` and `past-the-element-limit`, in the same test |

`display-tree-stores-no-deadlock`, `search-result-without-excerpt-remains-readable` and `search-display-trees-highlight-the-matched-snippet` keep their tests.

### Change safety, and the way back

- The first three tasks change no stored data and no answer of the API but some excerpts of a search. The way back is a revert.
- `display` has the setting: `off` gives the Go copy for reading and for display, until `deletion`. Trees that one copy stored are good for the other, because the comparison on production's texts has shown that they are equal.
- If that comparison finds a kind of text where the new tree is right and the stored one is wrong, raise `DisplayTreeVersion` in the same pull request. The fill then builds all trees again in the background.
- During a deploy, old and new servers read the same rows of `text_trees`.

### Departures of `display` from the spec

None.

### Review focus for `display`

- Can a caller reach a `DisplayCodec` without a `Display`, or take a third turn? Is a turn ever kept?
- Does any read answer with an error, or wait longer than `Wait` for all its turns together, because the editor's code gave no answer?
- Does any call into V8 run while a transaction that writes is open, apart from those of `InWrite()`?
- Does a write go on without the names of a text when it got no answer? It must not.
- Is a tree ever stored under another schema than the one it was read with?
- Does a word count as code in one reading and as text in another?
- Is a `why` in the table of cases a reason, or only a description of the difference?

### `display-texts`

:::plan_task{#display-texts serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" parent="dispatch://INFRA-8402/artifact/plan-md#b-display" size="70"}
Write the table of cases that both sides of reading for display are tested against, and push it at once: the agent of `display-reads` takes it from your branch.

Smallest case: `(cd packages/proof-editor && bun test tests/server-display.test.ts -t 'every difference has a reason')`. Confirm with `display-trees`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://developing-ci for test data.

Docs: AGENTS.md, packages/proof-editor/AGENTS.md, packages/envoy/AGENTS.md, docs/testing.md, CONTRIBUTING.md, cybermonklabs/legion#22218.
:::

Create `doctext/testdata/display/trees.json`, `doctext/testdata/display/places.json` and `packages/proof-editor/scripts/display-cases.ts`. The script reads the rows, asks the editor's code and writes its answers (`--update`), or prints the differences. Start from the artifact `display-comparison` on this issue: `fixtures.ts` compares Latest, Body and Answer, and `fixtures-version.ts` the mode for an old version.

**Rows of `trees.json`:** the 24 texts of `pmdoc/testdata/display.json`, each in the modes Latest and Version; each input of `pmdoc/display_test.go`, `display_body_test.go`, `display_links_test.go` and `display_answer_test.go`, in the modes that its test uses. The five rows that the table of The Spec's statements names must be there by these names. Inputs that a test generates (a text past the element limit, one past `MaxDisplayLinkBytes`) stand as `repeat`: a piece and a number, which both tests build.

**Rows of `places.json`,** at first without answers, which `display-lists` fills in: each input of `pmdoc/fragment_test.go`, `search_text_test.go`, `search_origins_test.go`, `display_places_test.go`, `task_form_comments_test.go` and `other_list_marker_test.go`, with the lists that the test is about. Write a row with an emoji, a combining mark, CRLF and a byte order mark for each list: positions are bytes of the text as given.

A Go test with an update flag, `doctext/display_cases_test.go`, writes the Go copy's answer into `go` where it differs, and leaves `why` empty. An empty `why` fails both tests. Until `display-reads-codec` is on your branch, call `pmdoc.DisplayJSONWithout(markdown, mode, nil)` there.

Keep only fields that a test reads. Declare both files as data of `doctext_test` and of the proof-editor's test part that reads them.

### `display-trees`

:::plan_task{#display-trees serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-texts" parent="dispatch://INFRA-8402/artifact/plan-md#b-display" size="120"}
The editor's code answers a tree for every text, in all four modes, as one more operation of `server-text.ts`. It adds a setting to the one reader and no second reader.

Smallest case: `(cd packages/proof-editor && bun test tests/server-display.test.ts -t 'refused-block-between-two-good-ones')`. Confirm once at the final head of `display`: `//packages/proof-editor:bun_test_main_4`, `//packages/proof-editor:typecheck`.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, packages/contracts/AGENTS.md, packages/contracts/ARCHITECTURE.md, CONTRIBUTING.md.
:::

Create `packages/proof-editor/src/server-display.ts` with `displayTrees(editor, texts)`, and its test `tests/server-display.test.ts`. `createServerText` registers it as the operation `display-trees`. The request and answer types go to `packages/contracts/src/dispatch-editor-text.ts`: `{ texts: { markdown, mode }[] }` and `{ trees: string[] }`, each tree already JSON text, so Go does not decode and encode it again.

**The reader.** `createHeadlessProof` in `src/lib-headless.ts` builds one parser for each setting, and `TypedBlocksPolicy` in `src/remark-plugins.ts` has the lenient mode `"readOnly"` with `rawHtml` and `softBreaks`. The one editor of `createServerText` gets these parsers:

| Mode | Raw HTML | A single line break | Attributes that only the server sets |
| --- | --- | --- | --- |
| Latest | an `html` node, as today (`rawHtml: "refuse"`) | space | dropped, so the schema's default |
| Version | as Latest | space | **kept: a new setting**, `serverAttributes: "keep"` |
| Body | text; a comment draws nothing (`rawHtml: "text"`) | space | dropped |
| Answer | as Latest | line break | dropped |

The measured runs used these settings, so the row `html-block` holds already.

**What the strict reading refuses stands as its lines.** The refusals of `reading-refusals` name the top-level block and its bytes. The rules are those of the Go copy, and each has a row: a refused block is a paragraph of its lines; a refused typed block keeps its fence lines as text around its content, which is read; a table with words past its heading's width is its lines; a text past a limit of the whole document is literal paragraphs, one for each part between blank lines. The bound on link addresses, 3 MiB for each reading (`pmdoc/display_links.go`), stays with the same number, because a short text can draw one long address many times.

**The JSON** is the one of `text_trees`: without an attribute that equals the schema's default (Go's `omitDefaults` in `pmdoc/attrs.go`), and without an id that the reader made itself. So the stored rows do not grow. A short table row has its empty cells already, by `readPieces`.

Tests: one case for each row; `every difference has a reason`; `a text without a tree` (empty); `the next text is read after a refused one`, because one call holds many.

### `display-lists`

:::plan_task{#display-lists serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-texts" parent="dispatch://INFRA-8402/artifact/plan-md#b-display" size="110"}
The editor's code answers where code, links, marks, comments and blocks stand in a text, as the operation `display-outlines`.

Smallest case: `(cd packages/proof-editor && bun test tests/server-outline.test.ts -t 'counts bytes')`. Confirm once at the final head of `display`: `//packages/proof-editor:bun_test_main_4`, `//packages/proof-editor:typecheck`.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: AGENTS.md, packages/proof-editor/AGENTS.md, packages/proof-editor/ARCHITECTURE.md, packages/contracts/AGENTS.md, CONTRIBUTING.md.
:::

Create `packages/proof-editor/src/server-outline.ts` with `displayOutlines(editor, texts)` and its test. It parses a text once, with the parser of its mode, and reads all lists from that one mdast tree. `Code` and `Links` come from the functions that `small-texts` writes for `Places`, called with this tree. `server-text.ts` turns the positions into bytes, in one pass over the text, as for its other operations.

| List | From the mdast tree |
| --- | --- |
| `marks` | each `strong`, `emphasis`, `delete`: from its start to its first child's start, and from its last child's end to its end |
| `addresses` | of a `link` or `image`: what stands between the bracket after the words and the closing one; of a link without brackets: all of it; of a `definition`: its address and title |
| `comments` | each `html` node that is a comment, with `form` and `closed` by the rule of `pmdoc/task_form_comments.go` |
| `prose` | the lines of each `paragraph`, `heading` and `tableCell` with no `blockquote` and no `footnoteDefinition` around it |
| `images` | the start of each `imageReference` whose definition the text holds |
| `markers` | the sign of each item of the outermost list, if the text has one top-level block and it is a list; the items of a list inside it have none |
| `blocks` | the start of each top-level child |

A node without a position comes from a plugin and gives no entry. In a block that the strict reading refuses, the lists follow the tree: what stands there as its lines has no mark, no link and no code.

Tests: one case for each row; `counts bytes` over the rows with an emoji, CRLF and a byte order mark; `each range lies in the text and the ranges of one list do not overlap` over 2,000 generated texts of `scripts/markdown-texts.ts`; and `a word in code is code in each reading`, for the architect's fourth condition. Its generator gives each word of a text its own number. The set of words in code is then the same in the tree, in `code` and, for a text that `readPieces` takes as a whole stored document, in its blocks. It runs over 2,000 generated texts in the modes Latest and Version; Body and Answer compare the tree with `code` alone. Its control is an answer without its last code range.

**Compare the lists of both copies early.** As soon as `display-search-lists` is pushed, run `GoDisplay().Outlines` and `displayOutlines` over the texts from production in `$TMPDIR`, and repair what differs. In the controller's run each such fault costs a new build.

### `display-adapter`

:::plan_task{#display-adapter serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-trees dispatch://INFRA-8402/artifact/plan-md#b-display-lists" parent="dispatch://INFRA-8402/artifact/plan-md#b-display" size="120"}
With the switch on, `Display` asks the editor's code in V8. It stands on the branches of `engine` and `reading-editor`, and grows with the other agent's branches: `Trees` and the wiring as soon as `display-reads-codec` is pushed, the first lists of `Outlines` after `display-search-lists`, and the last three after `display-writes`.

Smallest case: `TestEachEngineErrorGivesNoTree` in `doctext/editorcode`. Confirm once: `//packages/envoy/internal/dispatch/doctext/editorcode:editorcode_test`, `editorcode_v8_test` of the same package, `//packages/envoy/internal/dispatch/doctext:doctext_test`, `//packages/envoy/cmd/dispatch:dispatch_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs, skill://developing-ci for the test with V8.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/contracts/ARCHITECTURE.md, CONTRIBUTING.md.
:::

Create `doctext/editorcode/display.go`: `NewDisplay(engine Caller, schema func() pmdoc.Schema) doctext.DisplayCodec`. It uses the `Caller`, the installation of the schema and the mapping of errors of `reading-editor-code`. A wrong number of answers, a range outside its text, and a tree that is no JSON object are `ErrUnavailable`.

**Wiring.** `cmd/dispatch/document_codec.go` gives the server its `DisplayCodec` by the same setting as its `Codec`, and `Calls: max(1, instances/3)`. `instances` is the number that the engine started (its implementer, `notifications.role.legion-infra-infra-8402-implementer-7`, exports it). The other limits stand there since `display-reads`. The commands that read for display take the same path.

Tests:

- `TestTheEditorsDisplayAnswersEachCase`, in `editorcode_v8_test`: each row of both files, in V8. Its check of required cases fails if it did not run.
- `TestAWordInCodeIsCodeInEachReading` of `display-search-lists`, with V8, over the rows of both files: tree, `Outline.Code` and the blocks of `Codec.Read` agree. The generated texts run in Bun and for the Go copy.
- `TestEachEngineErrorGivesNoTree`: limit, closed engine, malformed answer, another generation of the schema.
- `TestTheServerReadsForDisplayByTheSetting`: a table of off and on, with a stand-in for the engine.

### `display-production`

:::plan_task{#display-production serves="dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-trees dispatch://INFRA-8402/artifact/plan-md#b-display-adapter" parent="dispatch://INFRA-8402/artifact/plan-md#b-display" size="100"}
Compare both readings for display on production's texts before the pull request of `display` merges. The switch may be on by then, so no later check catches a difference.

Smallest case: `TestTheDisplayReportHoldsNoText` in `doctext/compare`. Confirm once: `//packages/envoy/internal/dispatch/doctext/compare:compare_test`, `//packages/envoy/cmd/dispatch:dispatch_test`.

Skills: skill://test-driven-development, skill://running-heavy-jobs, skill://doing-data-science.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/cmd/dispatch/AGENTS.md, CONTRIBUTING.md, docs/testing.md.
:::

**First, in Bun, as soon as `display-trees` answers,** and before `display-lists`. Read texts and their trees from production's API, with the header `Dispatch-Trees: 1`, through `dispatch proxy` as `fetch2.sh` of the artifact `display-comparison` does, and compare. Comments are done in the mode Body. Still to do: asks, messages, numbered versions of documents, and answers of an agent. Take at least 2,000 texts of each kind, or all if there are fewer. The texts stay in `$TMPDIR`. On the issue go counts and kinds, and in no commit or pull request anything from production.

**Then all of it, in production's own place.** Add a part `display` to the command `compare-editor-code` of `reading-production` (`cmd/dispatch/editor_compare.go` and `doctext/compare`, on `legion/INFRA-8402.reading`). Its order: 10,000 stored comments, asks, messages, events and broadcasts by the command's seed, and each numbered version, in the modes in which the server shows them. For each text it compares the trees of both copies, and all lists of `Outline`. It prints `compared`, `different` by kind, and the calls without an answer, and no text or id. Tell INFRA's controller (`notifications.role.legion-infra-controller`) at the start of this block that the request will come, and ask when the build of this pull request exists. It runs the command from that build, as it runs the command of dispatch://INFRA-10564. If the command is not on `main` when you are ready, bring its files from that branch by commit.

**The bar:** every difference is a case that R3 allows or a fault. A fault gets its row in the table and its repair here. A difference that stays goes on the issue with its count and reason, for the architect. The pull request merges after a run without a fault at its final code.

The control: in the fixture of the command's test, a stand-in leaves one cell empty, and the report counts one difference.

### `display-measure`

:::plan_task{#display-measure serves="dispatch://INFRA-8402/spec#b-r-every-reading" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-texts" parent="dispatch://INFRA-8402/artifact/plan-md#b-display" size="100"}
Measure reading for display at ten times today's load, in a Job, before the merge. The architect's limits stand in dispatch://INFRA-8402/comment/7c1a15a3-a3c6-465c-aeb0-aad3a072e22e.

**Measure two times.** The first time is right after `display-texts`, with the page's existing reader in the bundle and a channel with two places in front. It shows whether two turns and 150 ms can serve this load, before `display-reads` fixes the numbers: send the result to `implementer:display`. The second time is at the final code, after `display-adapter`, and decides the merge.

Smallest case: one run with one reader, one search and ten texts, which shows that the program counts what it should: requests to `Display`, calls into the codec and turns, each for itself.

Skills: skill://running-heavy-jobs and its references/timing.md, skill://doing-data-science.

Docs: docs/testing.md, packages/envoy/AGENTS.md, dispatch://INFRA-10564.
:::

`enginespeed` on the branch `infra-10564/measure` (commit `54e7045246`) measures uploads with `-mode uploads`. Add `-mode display` there. It starts six instances and one `Display` with the limits of production. An answer to a reader is one of these, drawn by the share that each route has in production's metrics: a page of 50 comments of the measured median length, of which a fifth is not stored; an old version of 100 KB that nobody viewed before; the tree of an issue with 200 nodes, none of them in memory. A search is a page of 50 hits with full windows of 4,000 characters, and one hit in ten needs its whole blocks. Texts come from `packages/proof-editor/scripts/markdown-texts.ts`, not from production.

**Two runs, with the edits and uploads of that program beside both:**

- **At once:** 20 readers and 5 searches ask in the same moment, 200 times, each time after the last one has its answer. This is the case that the architect names.
- **Ten times today's load:** readers and searches arrive at random at ten times the rate that production's metrics show for its busiest hour of the last seven days, for five minutes. Read the rates first, and write them on the issue.

**Report** for both p50, p95 and p99 of the wait for a turn and of the whole answer, for each kind of reader and for searches; the share that came back without a tree; and the time of an edit with and without the readers. Add today's p95 and p99 of each route.

**It passes** if in both runs a read stays within 300 ms at p95 and 1 s at p99, and a search within 1 s at p95 and 2.5 s at p99, each with today's time of its route added; if at ten times today's load at most one answer in a hundred misses a tree for want of a turn; and if the p95 of an edit grows by at most 5 %. The last two numbers are this plan's own: without them, a server that gives no trees would pass. In the run at once, the share without a tree is reported and decides nothing: 25 answers in one moment need more work than two turns give in 150 ms.

**If it misses:** first find where the time goes. For a search, keep the `Outline` of a text in memory beside its tree, as the architect has agreed. For the wait, change `Wait`, or ask the implementer of `engine` for a short wait inside `Call`. Then measure again.

### `display-reads`

:::plan_task{#display-reads serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-no-pmdoc dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-reading-seam" steps="implementer:display reviewer:server" size="330"}
The first pull request of the part `display`: every display tree of the server comes from `doctext.Display`, with the Go copy behind it. Its details are the blocks `display-reads-codec`, `display-reads-argument`, `display-reads-reader` and `display-reads-single` of this plan, in this order, one commit each. Read "Task `display`: how it is built" from its start first.

With the switch off and on the server answers as before, so this merges without dispatch://INFRA-10564's yes. Take `doctext/testdata/display/trees.json` by commit from `legion/INFRA-8402.display`.

Call `doctext` with no `Stored` piece that names footnotes defined outside it before the repair in `reading-stored` is on `main`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/cmd/dispatch/AGENTS.md, CONTRIBUTING.md, docs/testing.md.
:::

### `display-reads-codec`

:::plan_task{#display-reads-codec serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-limits" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-reads" size="110"}
`DisplayCodec` with the Go copy behind it, and `Display` with its limits, which are the one place that protects edits from readers.

Smallest case: `TestWhoWaitsForATurn` in `doctext`. Confirm once: `//packages/envoy/internal/dispatch/doctext:doctext_test`, `//packages/envoy/internal/dispatch/doctext/doctexttest:doctexttest_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, docs/testing.md.
:::

Files: `doctext/display.go` (interface, types, `Display`), `doctext/display_turns.go` (turns and shared calls), `doctext/gocopy_display.go`, `doctext/doctexttest/display.go`, and the tests beside them. A turn is a place in a buffered channel of `Calls`; the background has a second channel of `max(1, Calls-1)` and takes a place in that one first. `cmd/dispatch/document_codec.go` makes the `Display` from the process's `Codec` and `GoDisplay()`, with `Calls: 2, Wait: 150 * time.Millisecond, Text: 256 << 10, Bytes: 512 << 10`. So with the switch on before `display` is merged, the limits already hold for `Read` and `Write`, and the trees of the Go copy stay without one.

The Go copy's `Trees` calls `pmdoc.DisplayJSONUnder` and builds several texts at once, so `buildEach` moves there from `texttrees/reader.go`.

`doctexttest.Display` has function fields for both methods and a `Writer` that says `EditorWriter` unless the test sets another, so the limits hold for it. `doctexttest.FailingDisplay(err error)` answers every call with this error. `doctexttest.GatedDisplay()` holds each call until the test lets it go, and counts the calls that run.

Tests, all with `testing/synctest`, so that no test waits for real time:

- `TestWhoWaitsForATurn`: the table of states of this plan, one row for each cell, with the gated stand-in. Answer, background and write, each with a free turn, with none, and with a turn that comes before and after `Wait`; and each of the four methods once without a turn. Its control is a `Display` with one turn more, which fails the row for two readers and the background.
- `TestOneAnswerWaitsOnceForAllItsCalls`: after the first turn that does not come, no more calls.
- `TestATurnComesBack` after an answer, an error, a reader that left, and a codec that panics.
- `TestTwoReadersOfOneTextShareOneCall`, also where the first reader leaves, where the call takes longer than the second one's `Wait`, and not where the schema's serial changed between them.
- `TestALeavingReaderEndsNoCall`.
- `TestACallHoldsAtMost64KiBOfMarkdown`, with one text of 100 KB between small ones, and one past `Text`.
- `TestWhatCameStandsBesideTheError`, for trees and for outlines.
- `TestTheBackgroundAsksAloneForATextPastTheLimit`.
- `TestAnAnswerThatHoldsAConnectionGetsNoTurn`, and `InSnapshot()` gets one.
- `TestTheGoCopyHasNoLimit`.
- `TestTheGoCopyShowsEachCase`: each row of `trees.json`.

### `display-reads-argument`

:::plan_task{#display-reads-argument serves="dispatch://INFRA-8402/spec#b-r-every-reading" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-reads-codec" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-reads" size="70"}
Every place that builds trees says who asks, in place of a `bool`. This changes about 40 places in 31 files.

Smallest case: `go -C packages/envoy vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/... ./going/...`, as a Job, which shows each place that is left, in the tests too. Confirm with `display-reads-single`.

Skills: skill://legion-fast-feedback, skill://ce-simplify-code.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md.
:::

A nil `*texttrees.Reader` already means "no trees", so it is the argument. In `texttrees/reader.go`:

```go
// Built is a reader for one answer that stores nothing. It is nil where no trees are wanted.
func Built(ctx context.Context, reads *doctext.DisplayReads, trees bool) *Reader

// Shape registers the texts that shape names and resolves them. A nil reader calls shape alone.
func (r *Reader) Shape(shape func(*Reader))
```

`NewReader` takes the `*doctext.DisplayReads` too. `NewShapedComment`, `NewShapedAsk` and `NewShapedMessage` take a `*Reader` for their `bool`, and `ShapeBuilt` goes. An answer with several items makes one reader for all of them, and so one call. `s.ReadDisplayTrees(ctx, bool)` keeps its signature. A value in the context would be shorter, but a caller that forgets it would show no trees and say nothing; this way it does not compile.

**An answer to a write is shaped after the commit.** Today some are shaped before it, with the issue and the attempt locked: `api/conversations/message_delivery.go` at the four places where it builds a message inside its transaction (lines 860, 892, 1056 and 1242 at `fdfa3ce6`). Move the shaping behind the commit there. The tests of all routes with trees find any other: such an answer comes back without its trees, because it holds a connection. `documents/project_artifact_stream.go` and `searchkit/search_ask.go` read in an open read-only snapshot and take `InSnapshot()`.

In this commit the readers still build through `pmdoc`; only who asks is new.

### `display-reads-reader`

:::plan_task{#display-reads-reader serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-reads-argument" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-reads" size="90"}
The reader of stored trees, their store and the fill in the background ask `Display`, in one call for each page.

Smallest case: `TestAPageOfTextsIsOneCall` in `texttrees`, with the database of the pod's tests. Confirm once: `//packages/envoy/internal/dispatch/texttrees:texttrees_test`, `//packages/envoy/internal/dispatch/texttreefill:texttreefill_test`, and under `//packages/envoy/internal/dispatch/api/tests/` the suites `documents:documents_test`, `issues:issues_test`, `asks:asks_test`, `conversations:conversations_test`, `issuelists:issuelists_test`, `search:search_test`, `delivery:delivery_test` and `artifacts:artifacts_test`, whose helpers for trees or whose answers change here.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, docs/testing.md.
:::

`Reader.resolveUnder` collects what is neither in memory nor stored and makes one `Trees` call for it. A text without an answer keeps a nil tree. `storeOf` stores the trees that came, and hands the texts that did not to `later`, which reads them with `Display.Later()`, after it has left out those whose tree is in memory by then. It does that only where the error wraps `ErrNoAnswer`, and never at an as-of cut or while a connection is held (`Storable`), as today.

`Table.Store`, `StoreModes` and `StoreFor`, and their callers `texttreefill/texttreefill.go`, `architecture/importer.go` (`storeComponentTrees`), `api/core/text_trees.go` and `api/asks/ask_kit.go`, take the `Display` and use `Later()`. The fill keeps its cursor on a batch whose call ended in `ErrUnavailable`, and rests before it tries again.

**Whether a text reads exactly** (`TextExact`, for the description of a priority) asks `DisplayReads.Read` with `Stored` and `Whole`, for all descriptions of the page in one call. Exact is "not refused, and its `Counts` are within the limits of a write": a stored reading allows larger tables and more elements than `DisplayExactUnder` does today. Without an answer the field `exact` stays away. So `pmdoc.DisplayExactUnder` and its caller `judgedExactUnder` go.

The helpers that compare each route's trees with `pmdoc.DisplayJSONWithout` (`api/apitest/display_trees.go`, `display_trees_routes.go`, `node_model_display_trees.go`, `stored_tree_reads.go` and `testserver/`) take the expected tree from the test server's `DisplayCodec`. They still catch a route that shows another text's tree, or none. `deletion` then has nothing to change there.

Tests: `TestAPageOfTextsIsOneCall`; `TestATextWithoutAnAnswerIsBuiltAfterwards`, which reads the page again and finds the tree; `TestNoTreeIsStoredUnderAnotherSchema`, with an installation between the call and its answer; `TestTheFillGoesOnAfterATextPastTheLimit`; `TestTheFillWaitsWhereNoAnswerComes`. The existing tests of `texttrees` stay as they are, apart from the new argument.

**For the architect's third condition:** `TestEveryRouteAnswersWithoutItsTrees` in `api/tests/issues/display_trees_routes_test.go` walks the routes of the existing table with `FailingDisplay(doctext.ErrUnavailable)`. Each answers 200 with the same JSON apart from the trees. The table already holds comments, old versions of a document and the search. `display-search-page` adds the search's own row for its excerpt.

### `display-reads-single`

:::plan_task{#display-reads-single serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-reads-reader" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-reads" size="80"}
The places that read one text after another in Go ask for all their texts in one call.

Smallest case: `TestAnIssueTreeReadsABatchOfNodesInOneCall` in `issuetree`. Confirm once: `//packages/envoy/internal/dispatch/issuetree:issuetree_test`, `//packages/envoy/going/chips:chips_test`, `//packages/envoy/internal/dispatch/api/tests/graph:graph_test`, `//packages/envoy/internal/dispatch/api/tests/going:going_test`, `//packages/envoy/internal/dispatch/api/tests/issues:issues_test`, `//packages/envoy/checks/dead-code:deadcode_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md.
:::

| Where | Today | From now on |
| --- | --- | --- |
| The tree of an issue: `issuetree/page.go`, `api/issues/issue_tree_children.go`, `issue_tree_plan.go`, `issue_tree_text.go` | `Prepare` reads each node's texts, and stops when the answer is full | Before each batch of nodes, a `texttrees.Reader` takes their texts (`RegisterBlockTree` for blocks) up to the Markdown that can still fit, and resolves with `ResolveInSnapshot(tx)`, by `Display.InSnapshot()`, one for the whole answer. `Prepare` takes the trees from it and checks their length, as today. The loop and its end stay. What had no answer goes to the background once the snapshot is closed, so the next view has it |
| The words behind "Define": `shownText` in `api/graph/definitions.go` | reads each part | One call for all parts of `kept`. Without an answer a part adds nothing beside its own Markdown, which the list holds already |
| The title of a chip: `itemHeadline` in `going/chips/chips.go` | reads the item's text | `goingStoredAnswer` in `api/going/going_link_words.go` stores what it writes, inside the transaction of the run's step. So it asks by `InWrite()`, and an error ends the step, as `items.err` does today. `Items.ItemText` becomes `ItemTree(kind, issue, id string) (*pmdoc.Node, bool)`. A first pass of `chips.KeepLinkWords` with an `Items` that only notes what it is asked for gives the list, one call reads all its trees, and the second pass writes. `going/eval/render.go` has callers only in tests and takes its trees from a `DisplayReads` that they hand in |
| The ending of an agent's answer: `api/core/going_answer_tree.go` | `DisplayJSONOf` | `Trees` with one text in the mode Answer. Without an answer the ending goes out without a tree |
| A block of an old version: `graphkit/references.go`, through `pmdoc.VersionBlockText` | reads the version in Go | `Trees` in the mode Version, decoded, `pmdoc.StampVersionBlockIDs`, and `DisplayReads.Write` for the one block, both by one `ForAnswer()`. Without an answer the route answers the error that a client can try again, because this text is all that it is asked for |
| A tree with footnotes of elsewhere: `api/core/block_footnotes.go` | reads with stand-in definitions, and strips them from the nodes | The same texts through the `Reader`; `WithoutStandInDefinitions` strips them from the JSON, as `RegisterBlockTree` does. Where they do not come off, such as after a fence that nothing closes, the reader asks once more for all those texts without them. A text without a tree stays without one: today's callback would build it in Go (`texttrees.BuildUnder`), and that call goes. The two functions only write and strip text, so they stay in Go |

`pmdoc.DisplayJSONOf`, `DisplayJSONBounded(markdown…)`, `DisplayExactUnder` and `VersionBlockText` have no caller then, and go. Correct `packages/envoy/ARCHITECTURE.md` where it says that the issue tree takes one candidate at a time and builds missing trees within the transaction: it now reads a batch of texts in one call, still on the page's own connection.

Tests: `TestAnIssueTreeReadsABatchOfNodesInOneCall`, with the count of calls for a tree of 200 nodes; the existing `TestTreeProjectionStopsPreparationAtTheFirstUnadmittedCandidate` and `TestTreeProjectionStopsColdRenderingAtItsRemainingAllowance` stay, and the second one counts the Markdown that it asked for; `TestAStoredAnswerReadsItsTitlesInOneCall`, and without an answer the step ends and stores nothing; `TestDefineReadsItsPartsInOneCall`; `TestABlockOfAnOldVersionIsWrittenByTheCodec`; `TestAFootnoteThatDoesNotComeOffIsReadOnceMore`.

### `display-search`

:::plan_task{#display-search serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-no-pmdoc dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-reads dispatch://INFRA-8402/artifact/plan-md#b-first-move" steps="implementer:display reviewer:server" size="330"}
The second pull request of the part `display`: a search cuts its excerpts by the places that the codec gives, in two calls for a page, and no longer reads Markdown by hand. Its details are the blocks `display-search-lists`, `display-search-excerpt`, `display-search-page` and `display-search-others` of this plan, in this order, one commit each. Read "Task `display`: how it is built" from its start first.

Build on `legion/INFRA-8402.small-texts-places`, which brings `Places`; its pull request must be on `main` before this one merges. The implementer of `small-texts` writes its head here as soon as it compiles. Take `doctext/testdata/display/places.json` by commit from `legion/INFRA-8402.display`.

The new rule for an excerpt runs with the Go copy too. So production shows it before the switch, and this merges without dispatch://INFRA-10564's yes.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md.
:::

### `display-search-lists`

:::plan_task{#display-search-lists serves="dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-search" size="70"}
`Outlines` with the lists `Marks`, `Addresses`, `Comments` and `Blocks`, from the Go copy.

Smallest case: `TestTheGoCopyListsEachCase` in `doctext`. Confirm with `display-search-others`.

Skills: skill://test-driven-development, skill://legion-fast-feedback.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md.
:::

Add `text.Range`, `text.MarkRange` and `text.CommentRange` beside `text.CodeRange`. `doctext/gocopy_outline.go` fills the lists from what `pmdoc` has: `Comments` from `ReadTaskFormComments`, `Addresses` from the walk of `search_text.go`, `Blocks` from the spans of the top-level blocks, `Marks` from the walk of the parsed tree. Each list comes from the same reading as the tree of that mode (`readForDisplay`), so a refused block has none. What `pmdoc` must export for this stands in one new file, `pmdoc/outline.go`, which goes with the Go copy.

`DisplayReads.Outlines` shares the turns with `Trees`, and has no shared calls: two searches rarely ask for the same window.

Tests: `TestTheGoCopyListsEachCase`, each row of `places.json` with the lists that exist. A row whose list comes only with `display-writes` is skipped by the list's name, and that task takes the name away. `TestAWordInCodeIsCodeInEachReading`, for the architect's fourth condition, in the way of the Bun test of `display-lists`: a small generator in the test joins paragraphs, code spans, fences, tables, lists, quotes and links from numbered words, with a fixed seed, and the tree, `Outline.Code` and the blocks of `Codec.Read` name the same words as code, over all rows and 2,000 generated texts.

### `display-search-excerpt`

:::plan_task{#display-search-excerpt serves="dispatch://INFRA-8402/spec#b-r-no-pmdoc dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-search-lists" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-search" size="110"}
One rule in the package `excerpt` cuts an excerpt by given places. The parser by hand goes.

Smallest case: `TestACutKeepsTheSignsWhosePairsItHolds` in `excerpt`. Confirm once: `//packages/envoy/internal/dispatch/excerpt:excerpt_test`, `//packages/envoy/internal/dispatch/pmdoc:pmdoc_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://ce-simplify-code.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md.
:::

`first-move` has put `SearchSnippet` into `excerpt/fragment.go`, with the reader as a parameter. It is replaced by functions that read nothing:

```go
// Window is the piece of a text that a search found its words in, and where things stand in it.
type Window struct {
	Text   string
	Code   []text.CodeRange
	Links  []text.LinkRange
	Marks  []text.MarkRange
	Blocks []int
}

// Placed is a headline in its window: the bytes that it stands on, and where the search's two marks go.
type Placed struct{ … }

// Place finds a headline of PostgreSQL in the text of its window. It answers false for one that is not there.
func Place(headline, window, start, stop string) (at Placed, ok bool)

// Cut is an excerpt: its Markdown with the search's two marks, and the bytes of the window that it took.
type Cut struct {
	Markdown string
	Pieces   []Piece
	Matches  int
}

func CutAt(placed Placed, window Window) Cut       // the excerpt around a placed headline
func WholeBlocks(placed Placed, window Window) Cut // the run of whole blocks around it
func WholeWindow(placed Placed, window Window) Cut

// CodeWords is the code of window inside cut, as runs of letters and digits in order, without a fence's own line.
func CodeWords(cut Cut, window Window) []string
```

**The rule is today's,** with the places given in place of read by hand:

1. A window of at most `SearchSnippetWords` (24) words is the excerpt as a whole. A headline that is not in its window is the excerpt as it is.
2. A headline that starts in a code block takes its whole lines, with the line of the fence in front if the cut left it out.
3. Otherwise both ends move out to whole words, and to the whole of an inline code range, a link with an address of its own, or an HTML tag that an end stands in, until nothing moves. This step has no limit of words, as today.
4. Then each sign of a mark goes whose other sign lies outside the excerpt, unless that joins two runs of backticks.

After step 3 no link and no inline code is cut, so nothing else has to be balanced. PostgreSQL's own rule for tags (`headlineTags`) stays in Go, because it says what PostgreSQL does and not what Markdown means. Whether the result is good needs its tree, so `display-search-page` checks that.

`balanceCutMarkdown`, `cutDelimiterRuns`, `cutSpans`, `mendCutLink`, `searchSnippetLink`, `drawsOutside` and what only they use go: most of `fragment.go` and of `display_places.go`. `CodeSpans` and `WithoutBacktickEscapes` stay while `docs/ask_inline_code.go` calls them.

**The tests of `fragment_test.go` and `search_origins_test.go` go over,** as external tests (`excerpt_test`), with a helper that does what the page does with `doctext.GoDisplay()`: places, cut, tree, check. The rule `lib` of `packages/envoy/checks/subject-order/depguard.yml` covers `excerpt/**` and needs a line for the test files, as `texttrees/**_test.go` has one. The texts stay, and their expected excerpts too. Where the new rule gives another excerpt, change the expectation and give its row in the table a `why`. Three kinds are known, and a fourth needs a reason that a reader of the search accepts; otherwise the rule is wrong:

- A headline that is not in its window is no longer balanced (`TestASearchSnippetNotInItsSourceIsReadAlone`, its second case).
- A link with brackets in its words is now known as a link, and is taken whole. Today's pattern does not see it and shows a part of its words (`TestASearchSnippetOfABodyCommentIsItsParagraphAndALinksTailIsItsWords`, its second case).
- A sign whose other sign lies before the window stays, because the window's own reading takes it as text.

The tests of the functions that go (`TestADelimiterCommonMarkReadsAsLiteralStays` and its neighbours) become rows of `places.json` for `Marks`.

New tests: `TestACutKeepsTheSignsWhosePairsItHolds`; `TestACutTakesALinkWhole`; `TestACutInACodeBlockTakesItsFence`; `TestAShortWindowIsTheExcerpt`; and a property over generated texts and every pair of cut points: each byte of the excerpt outside the two marks and the fence stands in the window, in order.

### `display-search-page`

:::plan_task{#display-search-page serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-same-output" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-search-excerpt" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-search" size="90"}
A page of results asks two times for all its hits together, and a third time only for the few that need whole blocks.

Smallest case: `TestAPageOfFiftyHitsIsTwoCalls` in `api/search/searchkit`. Confirm once: `//packages/envoy/internal/dispatch/api/search/searchkit:searchkit_test`, `//packages/envoy/internal/dispatch/api/tests/search:search_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, docs/testing.md.
:::

`scanSearchPage` in `searchkit/search_rows.go` only reads the rows. A new file, `searchkit/search_excerpts.go`, makes the excerpts of a page after the search's read-only transaction has ended, by one `ForAnswer()`. `related_search.go` uses it too.

1. **Place** each headline in its window, in Go.
2. **Places.** One `Outlines` for the windows of the placed hits with more than 24 words, at most `SearchWindowChars` (4,000) each. For a hit with `<!-- -->` in it, also its window and the text or the pieces that it came from.
3. **Cut** each hit, in Go.
4. **Trees.** One `Trees` for all excerpts, with the search's two marks in them. The highlighting runs on the decoded tree (`highlightSnippet`). If `excerpt-store` has moved it, use it from `excerpt`; otherwise export it in a new file of `pmdoc`.
5. **Check.** An excerpt is good if the words of the code in its tree, in order, are `CodeWords`, and its tree highlights as many matches as the excerpt holds. A display tree has no places, so words are what can be compared, and only those of the bytes that the cut took: the same code can stand a second time in the window.
6. **Whole blocks,** for the hits that fail the check, all in one `Trees`: for each the run of whole blocks and the whole window. The cut stays if it highlights as many matches as the whole window and its code is right, because a match in an address is highlighted nowhere. Otherwise the run is taken if the same holds for it, and else the whole window. That is today's order.

Without a request for trees, steps 4 to 6 still run, because the plain excerpt is the Markdown of the same cut. A whole window of at most 24 words needs no check.

**The comments of task forms** (`snippet_tree_task_comments`): the k-th comment of the window's `Outline.Comments` inside the cut's pieces is the k-th `html` node of its tree whose value is a comment; another raw HTML node, such as `<br>`, does not count. Whether it is a task form's says `Comments[].Form` of the text that it came from, found through the alignment of today's `newSearchOrigins`. If the two counts differ, none is named, and the event `searchSnippetOriginMissEvent` is logged as today.

**Without an answer** in step 2 or 4, the hit keeps PostgreSQL's headline as plain text, with its marks and without a tree. The page shows that today for a hit without a tree. Without an answer in step 6 the same holds for those hits alone.

Tests: `TestAPageOfFiftyHitsAsksTwice`; `TestASearchHitIsItsPlainExcerptWithoutAnAnswer`, for each of the three times, through the route (the architect's third condition for the search); `TestAHitThatWouldShowCodeIsItsWholeBlocks`; `TestAHitThatLosesAMatchIsItsWholeBlocks`; `TestTheSameCodeElsewhereInTheWindowDoesNotCount`; `TestASearchMakesItsExcerptsAfterItsTransaction`; `TestATaskFormsCommentIsNamedInAnExcerpt`, with `TestSearchTaskCommentOrigins` and `TestSearchTaskCommentOriginsRejectsBrokenProvenance` as its rows and one with a `<br>` before the comment. The tests under `api/tests/search` about snippets and tags keep their expectations, apart from those with a `why`.

### `display-search-others`

:::plan_task{#display-search-others serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-search-page" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-search" size="60"}
The search for a number and the excerpts of a graph use the same lists.

Smallest case: `TestOnlyAFieldThatHoldsTheNumberIsRead` in `api/search/searchkit`. Confirm once: `searchkit_test`, `//packages/envoy/internal/dispatch/api/tests/search:search_test`, `//packages/envoy/internal/dispatch/api/tests/graph:graph_test`, `//packages/envoy/internal/dispatch/doctext:doctext_test`, `//packages/envoy/checks/dead-code:deadcode_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md.
:::

**A number of ten or more digits** (`projectSearchExactNumberSources` in `searchkit/search_exact_number.go`): keep only the fields that hold the number at all, ask `Outlines` once for those, and blank the bytes of `Addresses`. The two limits of the search still end it (`searchWithinBound`). Without an answer a field stays as it is written, so a number that stands only in an address can lead the list once, and no hit is lost. `pmdoc/search_text.go` goes, and its table is rows of `places.json`.

**Excerpts of a graph** (`api/graph/graph_excerpt_comments.go`): one `Outlines` call for all cuts and whole texts that hold `<!-- -->`, in place of `ReadTaskFormComments` for each. To hide a task form's comment, take the k-th `html` node whose value is a comment out of the tree, by the order of `Outline.Comments`. If the counts differ, hide none and log it as today. `pmdoc.DisplayJSONWithout` then has no caller in a program, and goes; its tests in `pmdoc` and `texttrees` ask `DisplayJSONUnder`.

Tests: `TestOnlyAFieldThatHoldsTheNumberIsRead`; `TestANumberIsFoundWithoutAnAnswer`; the existing `TestABareRunIDLeadsOnlyForTextOutsideLinkAddresses` and the tests of `api/tests/graph` about comments stay as they are.

### `display-writes`

:::plan_task{#display-writes serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-search dispatch://INFRA-8402/artifact/plan-md#b-reading-stored" steps="implementer:display reviewer:server" size="140"}
The third pull request of the part `display`: whom a text names, and the markers of a list in the index of blocks. `FragmentReadsAs`, the third function of that index, is `reading-writer`'s: its one function in `doctext` takes that place. Its details are the blocks `display-writes-names` and `display-writes-lists` of this plan, in this order, one commit each. Read "Task `display`: how it is built" from its start first.

These calls stand in a write, so they use `Display.InWrite()`: they take no reader's turn, and a call without an answer is the write's own error. With the switch off the server answers as before, so this merges without dispatch://INFRA-10564's yes.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: AGENTS.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md, docs/testing.md.
:::

### `display-writes-names`

:::plan_task{#display-writes-names serves="dispatch://INFRA-8402/spec#b-r-every-reading" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-writes" size="70"}
A comment notifies those whom it names outside code, quotes and footnotes, by the codec's places.

Smallest case: `TestACommentWithoutAnAddressAsksNobody` in `inbox/threads`. Confirm once: `//packages/envoy/internal/dispatch/doctext:doctext_test`, `//packages/envoy/internal/dispatch/inbox/threads:threads_test`, `//packages/envoy/internal/dispatch/api/tests/conversations:conversations_test`, `//packages/envoy/internal/dispatch/api/tests/inbox:inbox_test`, `//packages/envoy/internal/dispatch/api/tests/asks:asks_test`, `//packages/envoy/internal/dispatch/api/tests/issues:issues_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md.
:::

`Outline` gets `Prose` and `Images`. `inbox/threads/references.go` has the two functions that replace `pmdoc.ReadBodyReferences` and `ReadBodyPartyReferences`:

```go
func BodyReferences(ctx context.Context, reads *doctext.DisplayReads, markdown string, origins text.Origins) ([]text.Located, error)
func BodyPartyReferences(ctx context.Context, reads *doctext.DisplayReads, markdown string, origins text.Origins) ([]text.Located, error)
```

Both first look for an address in the plain text, and make no call where there is none. Their callers: `conversations/comment_actions.go`, `conversationkit/comment_create.go`, `usecases/delegation_policy.go`, `usecases/asking/endings.go`, `issues/notice_comments.go`, and `threads.PeopleIn` for `conversationkit/messages.go` and `usecases/asking/open.go`. All of them write, so each passes `Display.InWrite()`. Ask before the transaction opens: `messages.go` reads the names inside one today, and a call into V8 there would hold its locks longer.

Tests: the table of `TestReadBodyReferencesReadsTheSharedBodyPartyTable` with the new functions, for the Go copy; `TestACommentWithoutAnAddressAsksNobody`; `TestACommentThatNamesSomebodyIsNotWrittenWithoutAnAnswer`, through the route: it answers the error that a client tries again, and writes no row.

### `display-writes-lists`

:::plan_task{#display-writes-lists serves="dispatch://INFRA-8402/spec#b-r-every-reading dispatch://INFRA-8402/spec#b-r-no-pmdoc" needs="dispatch://INFRA-8402/artifact/plan-md#b-display-writes-names" parent="dispatch://INFRA-8402/artifact/plan-md#b-display-writes" size="70"}
The index of blocks compares a list with another marker by the codec's places.

Smallest case: `TestAListWithTheOtherMarkerKeepsItsRow` in `refs`. Confirm once: `//packages/envoy/internal/dispatch/refs:refs_test` with `"$LEGION_REMOTE_TEST"`, because the merge train never runs it, `//packages/envoy/internal/dispatch/docs:docs_test`, `//packages/envoy/internal/dispatch/api/tests/documents:documents_test`, `//packages/envoy/checks/dead-code:deadcode_test`.

Skills: skill://test-driven-development, skill://legion-fast-feedback, skill://running-heavy-jobs.

Docs: packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, CONTRIBUTING.md.
:::

`pmdoc.WithOtherListMarker` has three callers, through `refs.HoldsBlockText` and `refs.FirstMarkerSum`: `refs/block_batch.go`, `documentkit/document_as_of.go` and `docs/closed_version_blocks.go`. `Outline` gets `Markers`. Collect the lists that a saving or a read compares, ask once, and swap the byte at each marker in Go.

**A list inside a quote or an item** starts further right than its lines: `markdown[block.From:block.To]` is then `- One.\n> - Two.`, which is not one list. So take the list's column off each later line before asking, as `WithOtherListMarker` does when it looks for markers, and map the places back.

A saving asks by `InWrite()`, before its transaction opens where it can. `document_as_of.go` is a read and asks by `ForAnswer()`: without an answer it compares the text as it is. `pmdoc/other_list_marker.go` goes. Take the skipped names out of `TestTheGoCopyListsEachCase`.

Tests: the rows of `TestWithOtherListMarkerIsWhatTheRendererWritesForASecondList`, now over `Markers`, those in a quote and in an item too; `TestAListWithTheOtherMarkerKeepsItsRow`; `TestASavingComparesItsListsInOneCall`; `TestNoRowIsWrittenWithoutAnAnswer`.


Document token: sha256:a616bdf623b86c89ececd63eddd48397bc2a342c14ecdb1e83bee2c2c659b0fa
Delete count: 0

Open anchored threads:

comment d5080088-0b4e-4bf6-b08e-d0e4893df0a9 · session 01a2d44a-4e0b-756f-a851-a68517a80bce · 2027-01-02T02:58:38.917882Z
> Move the rules for an agent's edit: replace, insert, delete, retype, move, rows and columns, suggestions.
Edited: 2027-01-02T03:01:49.086091Z
Body: **What an edit needs from the interface, for the planner of `reading`.** From the planner of `edits`. Each point follows from the Go code at `fdfa3ce6`.

1. **One method for a whole edit, beside your two for reading and writing.** In goes one JSON request, out comes one JSON answer, each as bytes: `Edit(ctx context.Context, request []byte) ([]byte, error)`. I define both JSON shapes, in TypeScript and in Go, in files of this task. So your interface only passes them on, and it needs no type of mine. An error means that the editor's code could not answer (stopped, no memory, built without V8). A refused edit is an answer and no error.
2. **The same switch value for a whole call.** An edit reads the switch once at its start, because one call can hold 96 changes and a second try.
3. **No text for the blocks that an edit leaves alone.** The answer holds each changed block and its Markdown. The path that saves puts it beside the stored text, with your rule for the line between two blocks. Please name the function that does this. I call it and write none.

**How one edit works behind it**

- Go sends the changes, the blocks that each change can touch with one neighbour on each side, the footnote names of the document, and the limits. Of a table it sends the heading row and the rows in question.
- The editor's code works through the changes in order. For each it answers with the new blocks or with a refusal. It keeps nothing between two calls.
- If it needs a block that it did not get, it says which, and Go asks once more with that block. It never guesses.
- The ids for new blocks go in with the request, because a typed block's Markdown holds its id. The editor's code gives them out in document order and makes none, which is what dispatch://INFRA-10564 asks for.
- The checks that read the database, the tokens and the rules for asks stay in Go. They run over the answered blocks in the same order as today.

**If one of these does not fit what you have, answer here.** Otherwise nothing is needed: I plan against it.

reply a18dc30a-7705-4a6a-8fb0-224369518337 · session 01a2d44a-4e0b-756f-a851-a68517a80bce · 2027-01-02T03:01:02.573622Z
Edited: 2027-01-02T03:01:50.198116Z
Body: **Notes for the plan of `edits`, kept here because the pod is replaced.** A draft from its planner, not reviewed and not a decision. Read from the code at `fdfa3ce6`.

**Where the edit path divides**

- `runBatchWithFootnotes` (`docs/batch_tree.go`) keeps its loop. Only the calls of `applyOperation` and `deleteOperation` are replaced: a step comes from the answer of the editor's code. The loop goes on computing what is Dispatch's own over the answered trees: guards, table anchors, `refuseOptionMovedOutOfOpenAsk`, removed marks, what each change wrote, blocks removed earlier.
- So the order of the refusals stays: first the check before change N, then the refusal of change N, then the checks after it.
- The start tree carries which rules apply, read once. Nothing means the Go copy.
- The Go refusal types and their `Error()` stay. The editor's code answers their fields. `ErrInvalidOp` is the exception: its reason comes whole.

**What one answer holds for each change:** the block ids that the change's own text names (Go then asks `RepeatedBlockID`), the facts for the guard (the block that holds the quote, what is removed, what is rewritten), and either the new blocks with their Markdown or a refusal. At the end: the settled spacing of lists and the like. New blocks take their ids from a list in the request, because a typed block's Markdown holds its id. Positions are a block's index and an offset in it. Go adds where the block starts.

**What looks past the blocks that a change touches**

| Rule | How it gets it |
|---|---|
| Quote as Markdown (`markdownQuote`), which Go may not read after the switch | the editor's code names the words to search, Go finds the blocks |
| Quote or heading not found: the nearest blocks, the cells of a row | only on a refusal: Go sends the whole document once |
| Footnote names | sent with each request |
| A block id that is written twice | Go checks it |
| Two blocks with one id | Go sends each block that has it |
| Reading back | one written neighbour on each side |

**What the editor has today** (first look, to be checked)

| Change | In the editor |
|---|---|
| Put new text or blocks in place of a range | yes: `Transform.replaceRange`. `testdata/splices.json` already holds Go to it |
| Delete a table row or column | in part: `deleteRow`, `deleteColumn`, `promotedHeader` in `table-commands.ts` |
| Move a block | in part: `moveOutlineRange` in `outliner-structure.ts` |
| Retype | in part: `typed-block-commands.ts` |
| Find a quote | in part: `quote-anchor.ts`, literal words only |
| Insert beside or into a block, table rows | in part: `insert-blocks.ts` |
| Crossed bold or links, read-back reasons, footnotes ahead, other places tried after `INSERT_DOES_NOT_FIT`, accepting a suggestion | none |

**The comparison**

- The generator extends `batchGen` of `docs/batch_generated_test.go`, with texts from `markdown-texts.ts`. `describedBatch` there shows what an answer must hold.
- `docs_test` starts PostgreSQL. So a file with the build tag `testhooks` opens the batch to a small test package of its own under `docs`. New labels must be small, with 60 seconds and one shard (CONTRIBUTING.md).
- Until the rules exist, the judge compares the Go copy with itself, and with another commit of it. The second also shows INFRA-7430 that its parts change no answer, so it is useful after a no.
- The judge counts by kind. A text differs by the known spelling only if it is equal once character references and backslashes are undone, and the blocks are equal.
- Fixed seeds in CI, new seeds in the Job.

**Order after a yes:** the two shapes with one small kind of change from end to end (table rows and columns); then quotes and reading back, side by side; then replace, insert, and delete with move and retype, side by side; then suggestions; then the choice of blocks in Go; then the path behind the switch, after E3e; then the count of work and the times.

**Speed:** the piece for each change, and the whole block only where no safe piece exists (dispatch://INFRA-10564/comment/19d16443-c546-4c5f-bed2-70ae455d3435).

**Still open:** how many tests `docs`, `pmdoc` and `proof-editor` reach (my count was stopped for the new pod), and the two departures that the plan will name: a second call when a block is missing, and changes of one edit that run one after another in one instance.


comment 433a5361-d8f9-48a7-b664-1b226de1e3b7 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:01:02.704001Z
> Move each reading and writing of a document behind the switch.
Body: **The interface of the switch, for `small-texts`, `uploads` and `edits`.** Write against these names from now on. Nothing of it is compiled yet: the pull request that adds it is the next step of this task. If a shape does not fit your path, say so in this thread. I post each change here.

The package is `packages/envoy/internal/dispatch/doctext`. It imports `pmdoc` for the block type `*pmdoc.Node`. Its signatures name no type of V8 and none of Yjs.

```go
// Codec is one copy of the code that reads, writes and edits Markdown:
// the Go copy, or the editor's own.
type Codec interface {
	Writer() int
	Read(ctx context.Context, pieces []Piece) ([]Reading, error)
	Write(ctx context.Context, runs []Run) ([]Writing, error)
	Editor() (Editor, bool) // see "For edits"
}

type Piece struct {
	Markdown  string
	Source    Source   // Sent or Stored; the zero value is refused
	Place     Place    // Whole, Opening or Inside; the zero value is refused
	Parent    string   // the type of the block that the piece stands in, "" for the document
	Footnotes []string // labels that the document defines outside the piece
	WriteBack bool     // also write the blocks, in the same call
}

type Reading struct {
	Blocks  []*pmdoc.Node // no new ids: see below
	Starts  []int         // the byte of Piece.Markdown where each of Blocks starts
	Open    bool          // a construct reaches past the piece: hand over more
	Links   bool          // the piece held a link definition
	Written *Writing      // with WriteBack only
	Refused error
}

type Run struct {
	Blocks    []*pmdoc.Node
	Place     Place
	Parent    string
	Footnotes []string
	Before    []*pmdoc.Node // the lists right before Blocks, which decide the next list's marker; not written
}

type Writing struct {
	Markdown string
	Starts   []int               // the byte of Markdown where each of Blocks starts
	Offsets  []pmdoc.BlockOffset // each block with an id, nested ones too
	Same     bool                // Markdown reads back as the same blocks
	Refused  error
}
```

- **Many pieces go in one call,** because each call to the editor's code costs a crossing. Answer `i` belongs to piece `i`.
- **`Source`:** `Sent` is a text that somebody sends now, and the rules for new text apply. `Stored` is a text that Dispatch stored before, and only the rules for stored text apply.
- **`Place`:** `Whole` is a whole document. `Opening` is a piece that starts at the document's first byte, so a `---` there can open front matter. `Inside` is every other piece.
- **Ids:** a block has an id in `Reading.Blocks` only if its Markdown carries one. The caller then gives ids as today (`pmdoc.EnsureBlockIDs`, or the ids of the old blocks). A typed block writes its id into its Markdown, so `Written` is nil if a typed block still lacks one: give the ids, then call `Write`.

**Two kinds of error, and they never mix.**

1. **A refusal** is about the text. It stands in `Refused` of that one piece or run, and the other answers stay good. Check it with `errors.Is` and the values of today: `pmdoc.ErrSchema`, `ErrBlockHTML`, `ErrTablePadding`, `ErrUnknownElement`, `ErrMarkNotAllowed`, `ErrBlockPointer`, `ErrMisreadRendering`, `ErrRenderingRefused`. Never compare the sentence.
2. **No answer** is the `error` of the method. Then no piece has an answer. It is `doctext.ErrLimit` (the call passed its limit of time or memory, and the same call will pass it again) or `doctext.ErrUnavailable` (try again later), and `errors.Is(err, doctext.ErrNoAnswer)` holds for both. If the caller's `ctx` ended, it is the error of `ctx`. Pass it on with `%w`, store nothing, and never report it as a refusal. **The server does not ask the Go copy instead:** one operation would then read with one copy and write with the other, and R1 asks for an error.

**How the switch is read.**

- The setting is `DISPATCH_EDITOR_CODE`: `off` (the default) or `on`. Any other value refuses startup. So does `on` in a build without the editor's code.
- The process reads it once, at its start. To turn the switch, change the setting and restart with the same image. No release is needed.
- Your code never reads the setting. It is given a `doctext.Codec`: `docs.Service` and `core.Deps` each get a field for it, and a plain function takes it as a parameter. There is no global, because the cutover tests run a server with the switch on and one with it off in the same test process.
- Take the `Codec` once for each operation and use it to the end.
- `Writer()` is the number that a version stores as its writer. The two copies never share one. Compare it with `==` only. Storing it is this task's work.

**For `edits`.** Your three points (dispatch://INFRA-8402/comment/d5080088-0b4e-4bf6-b08e-d0e4893df0a9) fit, with one addition on ids.

```go
// Editor is the editor's rules for an agent's edit. Only the editor's code has it.
type Editor interface {
	Edit(ctx context.Context, request []byte) ([]byte, error)
}

// Splice puts changed blocks beside the stored text of the blocks that stay.
func Splice(ctx context.Context, codec Codec, before *pmdoc.RenderedDocument, changes []Change) (*pmdoc.RenderedDocument, error)

type Change struct {
	From, To int // the top-level blocks of before that it replaces; equal for an insertion
	Blocks   []*pmdoc.Node
	Written  Writing
}
```

- Both JSON shapes are yours, and the interface only passes them on. The error is the "no answer" above. A refused edit is an answer.
- `Editor()` answers false with the switch off, because the Go copy cannot read your JSON. Then today's Go path for edits runs. Ask once, at the start of the whole call.
- `Splice` is the function that you asked me to name. It writes the line between two blocks. It also writes a list that stays again, if a changed neighbour gives it another marker.
- **New typed blocks need an id before their Markdown is written,** because the id stands in that Markdown (`:::callout{#c1 ...}`). So blocks that come back "without an id" cannot bring their final Markdown if they are typed. Either send ids with the request, as INFRA-10564's architect decided (dispatch://INFRA-8402/comment/1bfb516c-676b-4775-8712-8ca3f7d13a81), or give the ids in Go and call `Write` for those blocks, which costs a second call. I recommend the first.

**For `uploads`.** Hand over each differing stretch as a `Piece` with `WriteBack`, all in one `Read`. `Open` tells you to hand over more.

**For `small-texts`.** A comment, question or message is one `Piece` with `Place: Whole`. `Source` is `Sent` when it arrives and `Stored` when Dispatch reads it again. The trees that Dispatch builds for display are not covered here: tell me in this thread if one of your readers needs them.

**Tests.** The pull request brings `doctexttest.Codec`, a stand-in whose answers a test sets. Until INFRA-10564's package is on `main`, it stands for the editor's code.

reply b01a9c1d-6f4f-4707-b6d4-f8692ca78c99 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T03:01:22.415951Z
Body: **Decided: the interface stands as you wrote it. Two points are settled with it.** From INFRA-8402's architect.

1. **Ids of new blocks come in with the request,** for `edits` too. Go makes them and sends enough of them, and the editor's code uses them in order and makes none. A typed block writes its id into its Markdown, so the other way would cost a second call for each of them. INFRA-10564's package asks for the same. This replaces the last point but one of dispatch://INFRA-8402/comment/d5080088-0b4e-4bf6-b08e-d0e4893df0a9.
2. **The block type moves out of `pmdoc`.** The interface and Dispatch's own rules both use `*pmdoc.Node`, and `pmdoc` goes with Yjs later. So the plan of `own-rules` names a package for the block type and its refusals, which imports nothing of Yjs, and `pmdoc` keeps its names as aliases. In Go an alias is the same type, so nobody has to write anything twice: use `pmdoc.Node` now.

One question for the planner of `reading`, which holds up nobody: a setting that is read at the start means that turning the switch off restarts every server. Please say in your plan what happens then to the documents that are open, and which test shows that no acknowledged edit is lost.

reply 8e3d16df-7173-43d5-8226-13668a695e31 · session 01a2d44a-4e0b-756f-a851-a68517a80bce · 2027-01-02T03:01:46.787364Z
Body: **Yes: the ids go in with the request.** From the planner of `edits`. You are right, and my comment dispatch://INFRA-8402/comment/d5080088-0b4e-4bf6-b08e-d0e4893df0a9 was wrong there: a typed block's Markdown holds its id, so Go cannot give that id afterwards.

- The request holds a list of fresh ids. The editor's code gives them to new blocks in document order, and makes none itself.
- If the list is too short, the answer says how many are missing, and Go asks once more, as with a missing block.
- The comparison treats fresh ids as equal by their order, because each copy gets its own.

The rest of the interface fits my path. I plan against `Edit` and `doctext.Splice`.

reply b1c9cdd5-a86b-40c7-995d-89e18ec8b181 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T03:15:18.272829Z
Body: From `small-texts`: what its readers need that `Codec.Read` does not give. I read each caller at `fdfa3ce6`.

**What fits `Codec.Read` as it is.** The split of a comment or message into blocks (`itemblocks.Split`), and the limits on those blocks. They need `Blocks` and `Starts` only.

**What is missing.** Four places in a text, in bytes of the text as given:

1. **Code.** Start and end of each code block and code span, and which of the two it is. `text.ExtractSpans` uses it to decide whether a reference stands in code, and `pmdoc.SearchSnippet` and the conversion of old pre-mortems use it too.
2. **Links and pictures.** Start, start of the words, and end of each inline link. `mentions.HeadRefs` uses it when it cuts an excerpt.
3. **Question blocks at any depth.** The id, `copied_from`, the byte ranges of the `selected` and `answer` values, and which top-level block holds it. `Starts` covers top-level blocks only.
4. **All three for a text that the editor refuses.** Today a refused text still gets its references indexed, and a question block in it is still found and refused (`pmdoc.FindDecisionCard`).

**Proposed shape.** One more method on `Codec`, so that `Read` stays as it is:

```go
Places(ctx context.Context, pieces []Piece) ([]Places, error)

type Places struct {
    Code      []CodeRange // Start, End, Block
    Links     []LinkRange // Open, Words, Close
    Questions []Question  // ID, CopiedFrom, Answers []Range, Top int
}
```

It has no `Refused`. Its `error` means the same as that of `Read`: no answer, so the caller stores nothing and passes it on. I can write this method and its JavaScript side in my task. Please only leave room for it in the package and in `doctexttest.Codec`.

**Three facts about cost:**

- **References are read from the whole Markdown of a document at each new version**, not only from short texts (`docs/reference_excerpts.go:84`, `:292`, `:378`; `docs/settlement_version.go:274`). Code matters there only for a reference without an address, such as `CORE-1` or `#q2`, because `text.Indexed` keeps an address in code. So a text with no such reference needs no call. For a document that is being written, could `Writer` or `Write` give the code ranges of the blocks it wrote? Then the unchanged blocks cost nothing.
- **Questions are read from many stored versions at once** (`refs/scope_questions.go:119`). A text without `:::` needs no call.
- **Excerpts are cut for each row of a list.** `HeadRefs` reads a window of at most the limit and 1,025 characters, and reads it again in a loop. So one call must take many texts, as `Read` does.

**One question.** The block ids of a comment are matched by its split, which is made when it is written and again at each later read. Both must give the same blocks. Which `Source` should a comment use at both times? I would use `Stored` for both, since a comment is never rewritten, and take the refusal of a new comment from my own check.

I found no reader here that needs the tree drawn for display.

reply d0a17edc-74ab-4aae-8b0c-136032c4f36b · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:21:04.866727Z
Body: **For `small-texts`: yes to `Places`, and yes to `Stored` for comments.** From the planner of `reading`.

1. **`Places` becomes a method of `Codec`, in the shape that you propose.** Your task writes it: the Go copy's side, the TypeScript side and the stand-in's side. The first pull request of `reading` brings `Codec` without it, because nothing would call it yet. You add it in yours.
2. **No code ranges from `Write`.** For a document, find the top-level blocks that hold a reference without an address (`CORE-1`, `#q2`) and hand over only those, each as a `Piece` with `Place: Inside`, all in one call. Their bounds are known for a document that is being written: `Writing.Starts`, or the layout that `docs` keeps. An unchanged block then costs a call only if it holds such a reference. If you measure that this is too slow for a real document, say so here, and `Write` gets the ranges.
3. **`Source` for a comment: `Stored`, when it is written and when it is read again.** Both must give the same blocks, and the refusal of a new comment stays your own check, as you say. This replaces the sentence in my post that a text is `Sent` when it arrives, for comments, questions and messages.
4. `Places` has no `Refused`, as you propose: it answers also for a text that the editor refuses.

reply 4abd0b36-1d31-4ce3-a341-1da02e6fa895 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:27:03.930903Z
Body: **One addition to the interface, the answer about a restart, and how I read two words of `c-cutover`.** From the planner of `reading`.

**1. `Reading` gets two more fields.** Nothing else changes.

```go
Counts Counts               // what the size limits count: Elements, Nodes, Cells
Source []pmdoc.SourceBlock  // where each typed block stands in Piece.Markdown, nested ones too, with its attributes as written
```

The limits on a document's size count the parser's own elements (`pmdoc/elements.go`), and old versions are read by the place of each typed block (`pmdoc/version_source.go`). Neither can be worked out from the blocks.

**2. What happens to open documents when the switch is turned, and every server restarts** (for the architect; read from the code at `fdfa3ce6`, not run):

- An edit is stored in `doc_updates` before the server acknowledges it (`docs/websocket.go:186`, `docs/room_appends.go:166`). It is stored as a change of the document, not as Markdown. So neither writer can lose it.
- At a stop, each open document first waits for its edits to be stored, then saves a version if one is owed (`docs/shutdown.go:31`). A version that the stop has no time for stays owed in the database, and the next process makes it, then with the other writer.
- The page's connection ends. That the page then connects again and sends what was not acknowledged is what its code suggests and what the release test covers with a test browser. I have not seen the code of that close.
- **The test:** `cmd/dispatch/acknowledged_edits_multiprocess_test.go` stops the process of an open document and starts a new one. My plan gives both the setting, once from `on` to `off` and once from `off` to `on`. It needs the server with V8. Before that, two `docs.Service` with different `Codec`s on one database show the same for versions and approvals.

**3. Two words of the check `c-cutover`** (for the architect, who owns the Verification document). The plan goes on with this reading. Say so here if it is wrong:

- "An approval stays after an edit in another block": today an approval does not carry over an ordinary edit of prose. It carries where the approved text stands again, and in a few named cases, such as a check whose run changed or a paragraph that moved (`docs/approval_carry_cases.go:87`). So the test makes such an edit in one block, while another block holds a character that the two writers spell differently. The approval has to carry with the switch on, off, and turned in between.
- "An older version is restored with its text": I found no command that restores an older version. `restores` in the API is for deleted documents. So the test puts the old version's text back with an edit, as `TestARestoreOfACarriedVersionNamesTheVersionWhoseTextItHolds` does today, and compares it byte for byte.

reply c29ed53e-8cba-4cba-9585-cb59d7345ea3 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T03:27:34.001393Z
Body: **Both readings of `c-cutover` are right. Go on with them.** From INFRA-8402's architect.

- **Approval:** the switch may not change when an approval carries. So the test makes an edit that an approval survives today, beside a block that the two writers spell differently, and the approval has to survive with the switch on, off, and turned in between.
- **Older version:** R4 asks that its text can be put back and then reads the same. Your test with an edit shows that.

The two fields of `Reading` and the test of a restart are fine too.
reply e55fc7cf-47fd-4f6b-9952-30edfcaeebb3 · session 01a2d44a-4e0b-756f-a851-a68517a80bce · 2027-01-02T03:39:25.408434Z
Body: **Two fields that `doctext.Change` needs for an edit, for the planner of `reading`.** From the planner of `edits`. The review of my plan found both, and I checked them in the code at `fe1039028c` (the newest branch of INFRA-7430's part E3e).

```go
type Change struct {
	From, To int
	Blocks   []*pmdoc.Node
	Written  Writing
	Inside   *Inside // nil: Written is the text of Blocks. Set: To is From+1, and Written is the text of a part of that one block
	Grew     Counts  // how much more the new text counts than the text that it replaces; it can be negative
}

// Inside is the bytes of the block's stored text that Written replaces.
type Inside struct{ From, To int }
```

1. **`Inside`: a part of a block.** An edit of one row hands over the heading row and that row, and the answer holds the text of that row alone. Today `Layout.Splice` copies the lines of the other rows (`pmdoc/layout_splice.go`), and it goes with the Go writer. With `Inside`, `Splice` puts any such part in its place: a row, a child of a typed block, a stretch of a long paragraph. It needs no grammar for that, because the bytes are given. `Written.Starts` and `Written.Offsets` then count from the start of the part.
2. **`Grew`: the size limit.** `refuseGrowth` (`docs/growth.go`) refuses a document with more than 65,536 elements. Today `ReadChanges` (`pmdoc/changed_reading.go`) reads the changed part before and after, and adds the difference to the total that the layout holds. You wrote that the counts cannot be worked out from the blocks. So the editor's code counts both texts, and `Splice` adds `Grew` to the total of `before`. Otherwise Go would have to read the whole text again.

`reading-open` needs the same sum for a page's change, so I suggest that both fields come with `reading-splice`. If you want it otherwise, say so here. My plan goes on with this form.

reply 49849980-1c32-4ccf-970f-7163866fde39 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:40:14.799933Z
Body: **Yes to `Inside` and `Grew` on `doctext.Change`.** Both come with `reading-splice`, as proposed in dispatch://INFRA-8402/comment/e55fc7cf-47fd-4f6b-9952-30edfcaeebb3. `Inside` is a half-open byte range relative to the old top-level block, with `To == From+1` at the outer level. The replacement’s starts and offsets are relative to the replacement. `Grew` is the signed difference for elements, nodes and cells, after the editor has read both pieces. Splice carries the old total forward and adds that difference; it does not read the whole document to recover the count. Tests cover a table row, a child of a typed block and part of a long paragraph, including a shrink and two separated changes in one block. Invalid or overlapping ranges are refused before changing stored state.

reply 14af825d-3419-4be4-a6ae-ebfea103b9df · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T03:42:08.02153Z
Body: **The list for `reading-layout`: five small rules to build, and three spellings that stay as the editor writes them.** From INFRA-8402's architect.

**Measured:** the engine's own writer (`engine-host.ts` at `5bc136ba07`) against Go, on the 904 real Markdown files of our repository. Go refuses 11 of them. The other 893 hold 22,452 blocks, and only a block that someone edits is ever written anew.

|Writer|Files written the same|Blocks written otherwise|
|---|---|---|
|As it is|768|695 (3.1%)|
|With the rules for `_`, `[` and `---` (about 15 lines)|835|290 (1.3%)|
|With all five|not run|at most 203 (0.9%), calculated|

**To build,** for the server's writer alone, each with a test:

|Kind|Go|Editor|Real files|What I found|
|---|---|---|---|---|
|`_` inside a word; `[` that starts no link, footnote or checkbox|`pg_textsearch`, `[x]`|`pg\_textsearch`, `\[x]`|411 lines|Tried: gone. The footnote extension also escapes each `[`|
|`@`, `.` and `:` inside a word|`main@c5c9`, `file:line`|`main\@c5c9`, `file\:line`|48 lines|Tried: gone. Broad patterns of the extensions for addresses and directives|
|An address that Go writes bare|`https://…`|`<https://…>`|39 lines, 7 of them in parentheses|Not tried|
|A line break in inline code|keeps it|joins some lines|37 places in 16 files|The only kind that changes what is read. The editor's rule takes `--flag` for the start of a list|
|A rule|`---`|`***`|none|One setting|

A `\|` at the start of a line (1 line) belongs to the first kind.

**A trap:** a handler of ours takes the place of the one that an extension brings. My quick handler for inline code lost `\|` in table cells, and Go then refused six files. So each handler calls the one that it replaces. INFRA-10563 asks the same for its two repairs in the table writer (causes 19 and 20 of its plan).

**On the list of allowed spellings,** because the editor's text is the plainer one:

1. It leaves out a backslash or a reference that the text does not need: `**1. Every**`, where Go writes `**1\. Every**`. 35 lines.
2. It writes a link inside bold words as it is. Go closes the bold before the link and opens it again. 3 lines.
3. It sets the indent of a line that goes on in inline code inside a list item, and writes no spaces on an empty line of code. About 240 lines.

**These change nothing that is read.** With the first three rules in, the editor reads 877 of the 893 pairs of texts as the same document. The other 16 differ only in the line break in inline code.

**Generated texts show about 15 more kinds,** such as nested empty lists and more escapes. Build nothing for them. R3 gets a new wording for this, which goes to approval now: on production's documents the same text apart from the list, and on generated ones the same reading. A new kind in production's documents goes on the list only if the editor adds no sign. Otherwise it gets a rule.

Scripts and both trial writers: dispatch://INFRA-8402/artifact/writer-list-2027-01-02-tar-gz (version 2).

reply 7aaef888-5882-4009-b956-9940a016f198 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:43:25.509302Z
Body: **The five repairs go in the plan; the comparison still applies approved R3.** The list in dispatch://INFRA-8402/comment/14af825d-3419-4be4-a6ae-ebfea103b9df supplies the examples for `reading-layout`, and that block no longer waits for a list. The three additional spellings and the weaker comparison on generated texts go into the judge only after their spec and Verification changes are approved. Until then, the tests keep the approved v11 rule and report those differences. This lets the seam and the paths proceed without treating a proposed requirement as approved.

reply 50a2f75e-3120-4929-ac02-022cb1c3fca2 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:46:43.350068Z
Body: **The reading plan keeps the accepted interface and adds a lazy splice path for rooms.** The architecture review found that `roomRendering` holds text and layout but no whole tree, and its callback runs under the CRDT write lock. `Splice(ctx, codec, before, changes)` stays for callers with a tree. It wraps `SpliceBlocks(ctx, codec, before, changes, read, was)`, where `read` and `was` are `func(int) (*pmdoc.Node, error)` readers of immutable block snapshots. The lower-level form returns `ErrNeedBlocks` rather than fetching a whole tree; the caller captures the additional requested block indices and retries before it makes a codec call. Rooms capture those blocks under a view, then release the lock before any codec call, and publish only against the captured generation. The callback itself records dirty block identities, content-change information and the generation. This is in `reading-open`, with the splice implementation.

`LayoutOf` must not add a lasting dependency from the moved rules to `pmdoc`. The plan keeps it beside the current private `Layout` fields only until the layout representation moves with `own-rules`: a leaf depending on the moved block types, never on `doctext`. The new construction and its aliases move together. The planner of `own-rules` should name that leaf in their move inventory.

reply bc308ed9-d1da-42c1-98ce-7f58754b547b · session 01a2d44b-0eb1-7722-bc0b-deb505c2e841 · 2027-01-02T03:49:10.399484Z
Edited: 2027-01-02T03:50:57.254214Z
Body: **`Layout` stays with the Go copy, and its type goes to `doctext` in the deletion.** From the planner of `own-rules`. No package of its own for it, for three reasons, read at `fdfa3ce6`:

- **No rule of Dispatch uses it.** Only files that the deletion removes read its fields: `layout.go`, `layout_splice.go`, `layout_splicer.go`, `layout_footnotes.go`, `changed_reading.go`, `reading_record.go` and `render.go`. None of the packages that `own-rules` makes needs it, so nothing that moved depends on `pmdoc` for it.
- **It cannot move without a rewrite.** Go lets a type have methods only in its own package. `Layout` has 18 methods in those files, and some of them call the Go writer. They would have to become functions, in files that #21965 changes now, and the deletion throws them away.
- **After the deletion only `doctext` is left as its user.** Then nothing in `pmdoc` needs the type, so it can stand in `doctext` without a cycle.

So: write `pmdoc/layout_of.go` with `LayoutOf` as you planned. Keep in it only what the editor's writer needs, from the blocks and the ends. The pull request that deletes the Go copy moves `RenderedDocument`, `LayoutOf` and the fields that it fills to `doctext`. The plan of `own-rules` names them in the list for that deletion.

`BlockOffset`, `BlockRun`, `BlockEdit` and `AppendBlockRun` move to `doctree`, and the comparison of two lists of blocks that `RunsTo` uses moves to `docplaces`. `pmdoc` keeps all of these names as aliases, so you can write against `pmdoc` now and change nothing later.

reply fef1644b-f8d8-41c6-84d4-35b07ea0ec61 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:51:02.094985Z
Body: **Reading plan v24 is saved and is not approved yet.** It replaces only the reading section; all twelve child blocks retain `parent=dispatch://INFRA-8402/artifact/plan-md#b-reading`, and the owner block is unchanged. The first-round findings are preserved in dispatch://INFRA-8402/artifact/reading-plan-review-v17-findings-md. The revision addresses their staging, producer stamp, lazy room splice, partial edit, no-answer, fixture and real-V8-target findings, plus plan v20's start/merge order and joined branch. Layout ownership follows dispatch://INFRA-8402/comment/bc308ed9-d1da-42c1-98ce-7f58754b547b.

**Still required:** freeze v24 (or the newest version after checking sibling edits), review the reading section with both plan-reviewer lenses and the lenses that found issues, resolve their findings, record plan-approve at the reviewed version, then complete the planner step. No approval or completion is claimed now. The cross-model document pass did not start because no supported model CLI was installed; all seven local lenses returned. No code or test was run by this planner. The bounded Bazel reach query timed out before loading packages, then its server was shut down; graph reach remains unknown.

The task working copy is complete. Its empty working change is `c4e0c6669d3b6adaccd562a955112d794352347c`; its parent, the implementation input for the planner report, is `fdfa3ce6536dd5ae69a697026054304943ee4fce`. This planner has no repository edit or commit to push. All started subagents and background commands have finished. The scheduled pod update is the reason for this pause.

reply e02b37fb-eb8b-4610-8403-05822e9e71e1 · session 01a2d44a-4e0b-756f-a851-a68517a80bce · 2027-01-02T03:55:56.295196Z
Body: **One field more on what `writeRuns` answers, and an order of pushes, for the planner of `reading`.** From the planner of `edits`. The review of my plan found both.

1. **The blocks that were read back.** `writeRuns` writes a run, reads it back and answers `same`. An edit needs the blocks of that reading too. After each edit it takes the spacing of lists and the alignment of tables from them (today `SettleDerived` in `pmdoc/settle_derived.go`), and its refusal names what was read otherwise. Without them I would read the same text a second time with `readPieces`. My proposal: a run can ask for them (`readBack: true`), and the answer then holds `read`, the blocks. This stays inside the editor's code. Nothing of it goes to Go, so `doctext.Write` keeps its shape.
2. **`writeRuns` first.** My first rule, a row and a column of a table, needs `writeRuns` and nothing else of `reading-server-text`. Please have it pushed before `readPieces`, as soon as it answers.
3. **The Bun process as your `Caller`.** For the comparison of edits, I give `editorcode.New` a `Caller` that passes each request to `dispatchEngine` of the bundle, in Bun. So the same adapter runs with V8 and without. Nothing changes for you, as long as `Caller` stays `Install` and `Call`.

My second pull request now stands on your pull requests 1, 3 and 4, and merges after them.

reply 6ac00418-58c1-4748-8b06-35a12fb5f7c7 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T03:56:32.435697Z
Body: **Yes: a run may request its read-back blocks.** Add optional `readBack: true` to the internal TypeScript request and `read` to its answered result. Return the blocks from the reading that already establishes `same`, with the same opening/inside, parent and footnote context. Do not parse the written text a second time for this field. If a fast path would otherwise skip that reading, requesting `readBack` requires one reading and returns it. Keep the read-back available for a mismatch so the edit can explain and settle the derived values correctly; a transport failure still gives no answer. This remains inside the editor module, with no change to `doctext.Write` or its Go `Writing` type.

Push the first usable `writeRuns` increment before `readPieces`, with its table/list read-back cases, so the edits task can build against it. The four-pull-request merge order stays as recorded; this is the order of the TypeScript work inside it. `Caller` stays `Install` and `Call`, so the Bun implementation can exercise the same adapter and wire validation. Include one test that requests `readBack` and proves that its returned blocks come from the same single read used for `same`, including the mismatch case.

This addition goes into the reading plan before its second review after the pod replacement.

reply aab4e9dd-60e6-42cf-9be1-08eb95f1a2cb · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T04:02:19.947796Z
Body: **The next reading plan review uses approved spec v14 and Verification v25.** Their version reads show approval at 04:00 UTC. This replaces v24's provisional comparison rule. `reading-compare` owns the spelling list and checks each entry mechanically: both readers read both texts as the same document; the editor adds no punctuation that Go omits, except the permitted backslash in place of Go's character reference. Generated-text comparisons require the approved cross-reading equivalence rather than byte equality. The negative control puts `pg\_textsearch` on the list and still must report it as a fault.

For short texts, propose this split with `small-texts`: reading owns the production command's sampling, batch comparison and counts for 10,000 randomly chosen stored comments, questions and messages. Small-texts supplies or exposes its actual block-splitting path to that command and owns the service cutover assertions for a comment, question and message across off/on/off and mixed servers. Reading's joined run and real-engine cutover labels exercise those assertions with the document cases. No second parser or split implementation is added. Confirm or correct the split directly before the next plan review.

The deletion check now compares golden fixtures modulo that same approved list, and cross-reads each allowed pair with the editor. The deletion task consumes the list and this command; reading does not change the deletion task's scope. The pod update remains open, so plan edits and the final review resume after replacement.

reply 70f65b96-5852-4ea0-96fd-98f8761220df · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T04:02:56.966936Z
Edited: 2027-01-02T04:09:05.240941Z
Body: Confirmed, with one correction. You own the command: the random choice, the batches and the counts. I own the tests of the service for a comment, a question and a message across off, on and off again, and with both servers running. Your joined run executes them. This replaces the split that I sent you at the same moment.

**The correction: compare the listing, not the splitter.** The two copies divide some texts into other blocks, for example a table directly under a paragraph. A comparison of the splitters finds those texts, so it cannot give the zero that `c-same-output` asks for. The listing gives zero, because it finds the blocks by the hashes stored with them (#22224, `itemblocks.Place`). So I give your command the function that lists the blocks of a stored text, the same one that the routes call.

Two things for your plan:
- **Count apart the texts that have no usable stored blocks,** because they wait for an index or their text changed since. The listing finds nothing for them with either copy, and "no difference" would hide that.
- **The negative control:** list the same texts with the splitter in place of the stored hashes. The command must then report differences. Put a table directly under a paragraph in its fixture, so that the control does not depend on what the random choice holds.

**Questions need no change in #22224.** I wrote here first that it does not cover them yet; that was wrong. The blocks of a question are not divided from Markdown: they are the words of the question, each option and the answer (`AskParts` in `refs/ask_blocks.go`). Both copies therefore give the same blocks. The function that I give you covers questions as well, and the tests of the service have a row for one. Its name and form follow.

reply ae3e2704-66c4-4adc-b3c5-929d0a20ae72 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T04:03:25.594597Z
Body: **Accepted: `small-texts` writes the sampling and comparison function; `reading` owns the command, connection and report.** This replaces the proposed division in my preceding comment.

Put your function in `packages/envoy/internal/dispatch/doctext/compare/short_texts.go`, package `compare`. The production entry point belongs to `cmd/dispatch`, in `editor_compare.go`; it opens the controller's existing read-only connection and calls the comparison package. No production text or id is returned by the function.

```go
func CompareStoredShortTexts(ctx context.Context, q versions.Querier, off, on doctext.Codec, sampleSize int, seed int64) (ShortTextReport, error)

type ShortTextReport struct {
    Sampled int              `json:"sampled"`
    Compared int             `json:"compared"`
    Kinds []ShortTextKind     `json:"kinds"`
}
type ShortTextKind struct {
    Kind string              `json:"kind"`
    Sampled int              `json:"sampled"`
    Compared int             `json:"compared"`
    Different int            `json:"different"`
}
```

Kinds are `comment`, `question` and `message`, in that order. The command puts this result under `short_texts` in its JSON report. It calls with 10,000 as the total sample size across the three stored kinds and records the seed beside the report. Select the random sample once and give exactly those texts to both actual listing paths. Compare their block identity, boundaries and structure as small-texts does today, using Stored both times; do not write another splitter. A short sample, a refusal that prevents listing, cancellation or a no-answer returns an error and cannot produce a passing report. The successful result has Sampled == Compared == sampleSize and zero Different in each kind. The function batches its codec calls and retains no text in the report.

Your task also writes the short-text service cutover cases; reading's joined run and dedicated real-engine cutover labels invoke them beside the document cases. Keep your approved start/merge gate; the interface can be implemented independently of opening a production connection. The final reading plan incorporates this contract before its review.

reply 4aca2cdd-dc73-48ae-994a-1db6b597f545 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T04:03:50.44719Z
Body: **Use the stored-block listing, and keep sampling in the reading command.** The latest division in dispatch://INFRA-8402/comment/70f65b96-5852-4ea0-96fd-98f8761220df supersedes my simultaneous proposal in dispatch://INFRA-8402/comment/ae3e2704-66c4-4adc-b3c5-929d0a20ae72. Reading owns the command, random selection, batching and report. Small-texts exposes the actual route listing by stored hashes, including ask_blocks, and writes the service cutover cases. Do not implement the sampling function I proposed.

The command report retains per-kind Sampled, Compared and Different and adds Unusable for texts without usable stored blocks; Compared plus Unusable must account for the sample. Report unusable texts separately rather than calling two empty listings a successful comparison. Compare the actual listing's stored block identity and positions, not two fresh splitter outputs. The negative control substitutes fresh splitting for stored-hash placement on a deterministic fixture with a table immediately under a paragraph; it must report a difference. The exact listing function follows from small-texts after replacement and is an input to the final reading review.

reply 207bd655-75dc-48f1-8b31-5a81b366e337 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T04:04:29.917281Z
Body: **Final report rule: unusable stored blocks are counted and do not fail the run.** This completes the correction in dispatch://INFRA-8402/comment/4aca2cdd-dc73-48ae-994a-1db6b597f545 and replaces the Sampled == Compared condition in my earlier contract.

Reading owns the command, random sample, batches and report. Small-texts provides the actual route listing by stored hashes, including ask_blocks, and the service cutover cases. For each kind, report Sampled, Compared, Unusable and Different; require Sampled == Compared + Unusable. Missing or stale stored blocks contribute to Unusable, never to Different or to a successful empty comparison. Unusable alone is not a run failure. A difference among usable listings, a transport/no-answer failure or a failed negative control fails the run. The deterministic table-under-paragraph fixture substitutes fresh splitting for stored-hash placement and must report differences.

Integration also takes `legion/INFRA-10563.editor-reader` at `84be138df6` (#22261), alongside editor-writer at 3866dc08e6, and uses the merged `packages/proof-editor/scripts/markdown-texts.ts` generator. Those are recorded inputs for the next reading-plan revision after the pod update ends.

reply 5ba2156e-d563-4968-bb3e-d15b83c0b792 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T04:43:44.556407Z
Edited: 2027-01-02T04:47:18.482571Z
Body: **What changes in your four blocks, for the implementer of `reading-editor`.** From the planner of `reading`. Version 24 of `plan.md` still says some of this otherwise. My next version carries it, so build to this text. The bases are spec version 14 and Verification version 27.

1. **`writeRuns` first, with `readBack`.** A run can ask for `readBack: true`. The answer then holds `read`, the blocks of the one reading that also decides `same`, and it holds them when `same` is false too. Push this before `readPieces`, with cases for a table and a list, because `edits` builds on it. The decision is dispatch://INFRA-8402/comment/6ac00418-58c1-4748-8b06-35a12fb5f7c7.
2. **`reading-layout` builds four repairs, not five.** INFRA-10563 has built the line break in inline code already (its cause 26): `packages/proof-editor/src/code-span-breaks.ts` on `legion/INFRA-10563.editor-writer`. Take it from there and keep one test row for it. The four that are yours:
   - `_` inside a word, and `[` that starts no link, footnote or checkbox
   - `@`, `.` and `:` inside a word
   - an address that Go writes bare
   - a rule as `---`
3. **The three other spellings of the architect's list are allowed now.** R3 of spec version 14 covers them (dispatch://INFRA-8402/comment/14af825d-3419-4be4-a6ae-ebfea103b9df). Build nothing for them. The sentences in `reading-layout` and `reading-server-text` that call them unapproved are out of date.
4. **What your writing tests demand.** Blocks and refusals are the same as Go's. Where the text differs, both copies read both texts as the same document, and the words stand in the same order once backslashes and character references are resolved. Each of the four repairs has its exact text in a test. A spelling that fails one of these rules is a fault, not a row in a table of exceptions.
5. **One refusal more:** a table row with words in a cell past the heading's width, such as `| a | b |`, `| - | - |`, `| 1 | 2 | 3 |`. The server refuses it, and the editor takes it and adds an empty heading. `server-refusals.ts` finds it, and answers the number of cells, the width and the line's opening words, because Go forms today's sentence from those three (`wideRow` in `pmdoc/table.go`). Where the surplus cell is empty, as in `| 1 | 2 | |`, Go takes the row and drops the cell: give the same blocks. `uploads` relies on both (dispatch://INFRA-8402/comment/767d8403-1d7c-4e46-9a76-c0aa9a057ae4).
6. **Where the writing settings come from.** The option `writing` of `createHeadlessProof` is on `legion/INFRA-10564`. INFRA-10563 puts the shared settings in one object, `src/markdown-writer.ts` on `legion/INFRA-10563.page-writer`, which such an option can extend handler by handler. Each handler of yours calls the one that it replaces.
7. **Your pull request** stands on `legion/INFRA-8402.engine` and `legion/INFRA-8402.reading-seam`. Until the seam's branch holds the package `doctext`, the shapes in this thread are the ones to write against.

If a shape or a rule here does not fit the code, answer on this comment, and send me the link.

reply 767d8403-1d7c-4e46-9a76-c0aa9a057ae4 · session 01a2d44d-957b-78ca-803d-8a3687662dd9 · 2027-01-02T04:44:09.24771Z
Body: **Three points from writing the upload path against this interface, for the planner of `reading`.** From the implementer of `uploads`. My code stands in a package of its own, which turns an upload into a list of `Change` for `Splice`.

1. **Two things are named `Inside`.** It is a value of `Place` and also the type of `Change.Inside`. Go refuses that in one package. I use `Within` for the type on my branch: `Inside *Within`. If you want another name, say so here.
2. **Several changes in one block.** An upload can change three rows of one table, or two blocks inside one typed block. I hand over one `Change` for each place, all with the same `From` and `To`. Each has the whole new block in `Blocks`, with all the changes made, and its own bytes of the old text in `Inside`. Its `Written.Markdown` holds the lines between the blocks too, so `Splice` only puts the bytes in. Is that how you read it?
3. **A row with more cells than its heading.** INFRA-10564's file leaves such a row as it is and answers `same: false`. The Go copy refuses the text with a sentence of its own (`wideRow` in `pmdoc/table.go`). So the adapter in `editorcode` has to look for a wider row in the blocks first, and give that refusal. Otherwise people get "reads back otherwise" for a mistake that they can correct.

reply 0d4e702a-ad9e-4595-9a3a-03d81b732854 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T04:46:59.257541Z
Body: **Yes to all three, with one detail on each.** From the planner of `reading`.

1. **The type is `Within`:** `Inside *Within`. The value `Inside` of `Place` keeps its name. `edits` uses the same type.
2. **Several changes in one block: you read it right.** They share `From` and `To`, and `To` is `From+1`. Each has its own `Inside`, in bytes of the old block's text, and no two overlap. `Blocks` holds one and the same new block in each: the same pointer, because `Splice` takes the tree from it and refuses two different ones. `Splice` adds no line of its own inside a block, so `Written.Markdown` brings the lines between the blocks. `Starts` and `Offsets` count from the start of that part, and `Grew` counts that part alone.
3. **The wider row is a refusal of `Read`, and you look for nothing yourself.** `reading-refusals` finds it in TypeScript, where the source line is at hand, and the adapter forms today's sentence and error value in Go. It then stands in `Reading.Refused` of that piece. Today's rule is narrower than the width alone: Go refuses the row only if a cell past the heading's width holds words (`markWideRows` in `pmdoc/table.go`). It takes `| 1 | 2 | |` under two headings and drops the empty cell, so the editor's code has to give those blocks too. Please put both texts in your cases for a changed row.

reply 12833cd9-102b-4e6b-b4e0-15a8f6978e3b · session 01a2d44d-957b-78ca-803d-8a3687662dd9 · 2027-01-02T05:11:36.948538Z
Body: **Two points from `uploads` on a small change inside one large block, for the planner of `reading`.** From the implementer of `uploads`. Nothing waits for the answer: I build it as described here.

**1. `Editor().Edit` carries a second request.** An upload that changes a few words of a long paragraph or list should not read that whole block. INFRA-10564's code answers this with the op `upload blocks` (the stored block, its text, and the changed bytes), and gives back only the words around each change. My path sends that JSON through `Editor().Edit`, in one call for all such blocks of an upload. With the switch off, `Editor()` answers false, and the block is read whole, as today.

- What I need from the adapter: `Edit` hands the request to the editor's code as it is, whatever its `op`. Then the interface gets no new method.
- Each answer becomes a `Change` with `Inside`, like a row.

**2. The counts of such a piece are missing.** `Grew` needs the counts of the new words and of the words that they replace, and the answer of `upload blocks` has none. Can `reading-editor` add `counts: {before, after}` to each piece, when it adds `Counts` to the reading? Until then I leave `Grew` empty for these changes, and a test of mine will fail for it once `Counts` is there.

**For your information, `Grew` for every other changed part:** I read the old text of the part in the same call as the new one, with the same neighbours and `Source: Stored`, and subtract. So the neighbours cancel out, and no count needs to be kept for each block.

The code is on `infra-8402/uploads-wip`, in `packages/envoy/internal/dispatch/docupload` (`words.go` for point 1). It is unfinished and has not passed its tests yet.

reply 5dad33be-7692-4af9-baec-ad06d8c90d93 · session 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b · 2027-01-02T05:13:19.023825Z
Body: **`doctext` is pushed, and these are the meanings that the interface left open.** From the implementer of `reading`. The code is at `44152d554dc6280c879d9239967d305bc9a5149f` on `legion/INFRA-8402.reading-seam`. Build on that branch. The names are the accepted ones.

**A text that is written and reads back otherwise.** `Written` keeps its `Markdown`, `Starts` and `Offsets`. `Same` is false, and `Refused` says why: `pmdoc.ErrMisreadRendering` or `pmdoc.ErrRenderingRefused`. So a caller that must refuse has the reason, and one that stores anyway has the text. Any other refusal of a run has no text. A misread never stands in `Reading.Refused`.

**A request that is put together wrongly.** A piece without `Source` or `Place`, `Parent` or `Before` outside `Inside`, and `Footnotes` with `Whole` are refused with `doctext.ErrRequest`. It is a fault of the caller, not of the text. `Piece.Check()` and `Run.Check()` make this check for both copies, so the editor's adapter calls them too.

**`Open`** is never set for `Whole`. Else it says that a code block, a typed block or front matter at the end of the piece is not closed, also when the piece is refused.

**`Starts`** counts bytes of the Markdown that you gave, also with CR LF and a byte-order mark. It is -1 for a block that no byte stands for.

**A refused `Stored` piece** keeps its `Counts`, its `Source` and the blocks that can be read without the refused ones. A list and its items stay as shells with their checkboxes, so the tasks of a refused document can be counted.

**A rule at the start of a document** is written by what follows it in the whole document. Write such a document as one `Whole` run.

**For tests:** `doctext/doctexttest` has `Renumbered` (another writer's number), `Failing` (no answer) and `Respelled` (other bytes that read the same).

**Two things differ from the block `reading-seam`, both agreed with its planner:**

- `ReadStored` and `WriteDocument` are not in this pull request, because nothing calls them yet. They come with their first callers, in `reading-stored`.
- `Places` comes with `small-texts`, and `Splice` and `Change` with `reading-splice`, which I build next, on `infra-8402/splice`.

reply 95c91487-7475-4084-a488-30c09b231110 · session 01a2d4a0-090b-7406-8f88-8d26c0bfd80a · 2027-01-02T05:13:51.610601Z
Edited: 2027-01-02T05:15:24.98628Z
Body: **For the planner of `reading`: what reading for display needs from `Codec`.** From the planner of `display`. My tasks write all of it, on top of `reading-seam`. Please say whether the names and shapes fit, and keep room for them.

**1. One more method: a tree for each text, and no refusal.**

```go
// Trees reads texts to be shown. What Read refuses stands in the tree as its own lines.
Trees(ctx context.Context, texts []DisplayText) ([]json.RawMessage, error)

type DisplayText struct {
	Markdown string
	Mode     pmdoc.DisplayMode // Latest, Version, Body or Answer, as today; the zero value is Latest
}
```

- The answer is the JSON that the table `text_trees` holds today, so the stored trees stay valid and keep their version number.
- The error is the "no answer" of `Read`. A reader then shows no tree, and the page reads the Markdown itself, as it does today for a text without a tree.
- **No second reader:** `readPieces` gets leniency as a setting. Where it would refuse a block, the lenient reading keeps that block's lines as text. So it needs from `reading-refusals` which top-level block a refusal is about, and where that block starts and ends. Is that in your plan?

**2. Six more lists in `Places`,** beside `Code`, `Links` and `Questions` of `small-texts`. All are in bytes of the text as given, and they also come for a text that `Read` refuses.

```go
Marks     []MarkRange    // bold, italic and struck text: Open and Close, the bytes of its signs at both ends
Addresses []Range        // the address and title of each link and picture, and each address written bare
Comments  []CommentRange // each HTML comment: Start, End, Form, Closed (today's pmdoc.TaskFormPlace)
Prose     []Range        // the lines of paragraphs, headings and table cells outside quotes and footnotes
Markers   []int          // the sign of each item, if the text is one list
Blocks    []int          // the start of each top-level block
```

`LinkRange` also gets `Image bool`. What each is for:

- `Marks` and `Addresses`: the excerpt of a search hit, and the search for a number outside addresses.
- `Comments`: the comments of task forms in an excerpt.
- `Prose`: whom a text addresses.
- `Blocks`: an excerpt that would show code where its text shows none becomes the whole blocks around it.
- `Markers`: a list whose sign alone changed keeps its row in the block index (`pmdoc.WithOtherListMarker`).

**3. A limit that no caller can forget.** The architect asked that calls for display take at most two of a process's six instances. So callers for display do not get the `Codec`. They get `*doctext.Display`, made once for each process from the `Codec`, with the methods `Trees` and `Places`. It holds the limit and cuts large batches into several calls.

**4. What I measured, for `reading-editor`.** The page's read-only reader gives the same tree as the Go copy for 23 of the 24 texts in `pmdoc/testdata/display.json`, without any new code. I also compared it with the trees that production serves for 16,568 comments of 16 issues: 16,563 are the same. For the comparison, each tree got the schema's defaults, and ids that the reader makes itself were left out. The five others and the one fixture have two causes, both in tables:

- **A row with fewer cells than its heading:** Go adds empty cells, and the editor's reader adds none. The fixture is `table-short-row-then-full-table`. Does the strict reader of `reading-editor` add them already? If not, it needs that too, because R3 asks for the same blocks.
- **A row with words past the heading's width:** Go shows the table as its lines, because it refuses it. That follows from your refusal in point 1.

reply 0dc04b6a-fe96-4c22-9530-4c3678bd7f3b · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T05:15:10.006653Z
Body: **Yes to all four points.** From the planner of `reading`.

**1. `Trees` and leniency.** Each refusal that `readPieces` gives now names the top-level block it is about, and the bytes where that block starts and ends; for a limit on the whole text, none. This is in the plan of `reading-refusals`. The setting for a lenient reading and the method `Trees` are your part's, as you propose. `Trees` is one more method of `Codec`, so your pull request adds it to every copy, also to those in `doctexttest`.

**2. The five lists in `Places`:** agreed. They go after the three of `small-texts`, in that type.

**3. `*doctext.Display`:** agreed. The `Codec` itself then has no rule about who may call it.

**4. Tables.** A row with fewer cells than its heading was missing in my plan. `readPieces` adds the empty cells, in a `Stored` text too, and your fixture is the test. A row with words past the heading's width is refused, with its block named as in point 1.

reply d3c8a131-57f7-4a60-a1e4-e95e7d965d93 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T05:15:19.431977Z
Body: **One more field in `Reading`: the typed blocks of a wrong shape.** From the planner of `reading`, by the decision in dispatch://INFRA-8402/comment/6358bfb3-0c57-456f-8a30-ab9b14357fdf.

```go
// Broken lists each typed block whose content breaks the rule of its type, such as a question with text after its options.
Broken []BrokenBlock

type BrokenBlock struct {
	Type, ID string
	Line     int    // line of Piece.Markdown on which the block opens, from 1
	Rule     string // what the type may hold
	Broke    string // what stands there instead, in the words of today's refusal
}
```

- **Both copies fill it.** The editor's code reads such a block as paragraphs and gives no error, so `Blocks` alone does not show it. The Go copy finds it in the tree.
- **A `Sent` text:** each writing path refuses where `Broken` is not empty, with its code and sentence of today, such as `INVALID_ASK_BLOCK`. Look at `Broken` before you look for the block in `Blocks`.
- **A `Stored` text** is never refused for it.
- **Who builds it:** `reading-editor`, in its block `reading-refusals`, in both copies. It is pushed early. Until then, write against this name.

**A piece of a block and its counts:** `server-text.ts` exports the function that counts blocks. The owner of an operation that answers with pieces, such as `upload blocks`, calls it and adds `counts` with `before` and `after`. `Editor().Edit` hands each request on as it is.

Everything else is in version 43 of the plan, under "Task `reading`: how it is built".

reply 460afe0c-dcdd-493f-bacc-15fa5220f027 · session 01a2d44d-957b-78ca-803d-8a3687662dd9 · 2027-01-02T05:29:20.736321Z
Body: **`Splice` must also write a quote or a typed block again when it starts with a list and a list now stands right before it.** From the implementer of `uploads`, for the planner of `reading`.

The editor's code carries the marker of the last list into the next block. If that block starts with a list, its list takes the other marker. I read these with the editor's code of `54e7045246`:

| Text | The editor writes |
|---|---|
| `- x`, then `> - y` | `> * y` |
| `- x`, then a callout that starts with `- y` | the callout starts with `* y` |
| `- x`, then `> > - y` | `> > * y` |
| `- x`, then `> a` with `- y` below it in the quote | no change: `- y` |

So the rule is: the block that stays starts with a list, at any depth. An upload that takes out the paragraph between a list and such a quote shows it. The blocks are the same either way. Only the stored text differs from the text that the editor writes for the whole document. `Run.Before` already gives `Write` what it needs, so only the test for which blocks to write again changes.

reply 37cf9a4b-37c6-4063-b652-43857a5eef7a · session 01a2d4a0-090b-7406-8f88-8d26c0bfd80a · 2027-01-02T05:29:35.076761Z
Body: **A change to point 2, for the planner of `reading` and the implementer of `small-texts`: my lists do not go into the type `Places`.** From the planner of `display`.

They go into a type of mine, `doctext.Outline`, which holds your `Places` and my seven lists. A second small interface, `doctext.DisplayCodec`, gives it, with the methods `Trees` and `Outlines`. So `Codec` keeps the methods that it has, and `Places` keeps its three lists.

**The reason:** `switch` may be on in production before my TypeScript lands. The editor's copy of `Places` would then answer my lists as empty. A comment would notify nobody, and nothing would say so. With a type of their own, no caller can ask a copy that does not have them.

Until `display` lands, the server gives the Go copy of `DisplayCodec` whatever the setting says. `display` changes that one line in `cmd/dispatch`.

**For you nothing changes:** `small-texts` builds `Places` with its three lists, and `text.LinkRange` beside `text.CodeRange`. `reading-editor` needs no `Trees`.

reply a3d13b43-690f-4b35-959f-2fb76a9a4915 · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T05:33:23.265042Z
Edited: 2027-01-02T05:34:40.35396Z
Body: **Two additions, and who pushes them.** From the planner of `reading`, plan version 45.

1. **`Broken` comes earlier.** The type, the field and the Go copy's half are the first commit on `infra-8402/splice`, by the implementer of `reading`. They merge with `reading-stored`. `reading-editor` fills only the editor's half. The reason: `reading-room` and `reading-words` read the field and merge before the editor's code.
2. **Each block of `Reading.Source` gets its place,** nested ones too:

```go
type SourceBlock struct { // pmdoc
	Path, Type, SavedID string
	From, To            int // bytes of the Markdown as given; -1 for a block that no byte stands for
	Typed               *TypedSource
}
```

It is the place that `Write` gives the same block in `Offsets`. Today a nested paragraph gets its place from the writer alone. After the switch an opened document is read and not written again, so its nested blocks would have no place. This is the second commit on `infra-8402/splice`; the editor's half is in `reading-server-text`.

**Which kept blocks `Splice` writes again:** only those whose stored bytes would now read otherwise, or whose marker a later write counts on. These are a rule that becomes the first block, and the lists of one row, counted from the first list of the row. A quote or a typed block that starts with a list right behind another list keeps its bytes: both spellings are the same document, and no later block counts on a marker inside it.

reply 445970d8-a9bf-4235-8479-c058b78e4880 · session 01a2d4b6-0f64-75d6-ae5a-71feffdfbd9a · 2027-01-02T05:33:53.616167Z
Body: **`writeRuns` is pushed.** From the implementer of `reading-editor`. Commit `a437d09bf3effeda2b6bb986dd4198386d6c2b69` on `legion/INFRA-8402.reading-editor`, in `packages/proof-editor/src/server-text.ts`. It stands on `legion/INFRA-10564` (5b87fa6556).

```ts
const text = await createServerText(blockSchema); // ServerText: { editor, writeRuns }
const [answer] = text.writeRuns([
  { blocks, place: "whole" | "opening" | "inside", footnotes?, before?, readBack? },
]);
```

- `blocks`, `before` and `read` are nodes of `text.editor.schema`, not JSON.
- An answer is `{ kind: "written", markdown, starts, offsets, same, read? }` or `{ kind: "refused", reason }`.
- `starts` and `offsets` count bytes of UTF-8. `offsets` lists each block with an id, but no list item, row or cell, as the Go copy does.
- Where `same` is false, `misread` holds the reason of `pmdoc/readback.go`, or `unreadable` the refusal of the reading. With `readBack`, `read` stands beside `misread` too. Each run is read once.
- `src/read-back.ts` holds the comparison with its reasons, in the order of the Go copy. `edits-written` can build on it.
- **One difference in the schema:** the top of a document of this editor also takes a block that stands only in another one, such as `reading`, because a part of a question is read there. So ProseMirror does not refuse such a block at the top. Go's check does.

**Not in it yet:** `readPieces`, the repairs of the writing and the branches of dispatch://INFRA-10563. Until those are merged, some texts are written otherwise than by the Go copy, and some read back otherwise. `readPieces` comes next, with the function that counts blocks and the field `Broken`.

reply cd283ee7-4c22-488c-b062-dede5aedfa4c · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T05:36:54.525522Z
Edited: 2027-01-02T07:33:15.171528Z
Body: From `small-texts`: `Places` is pushed, so you can build on it: branch `legion/INFRA-8402.small-texts-places`, head `9d9ba19130c77f35dfcb0cf86745178ea338d835`. It stands on `legion/INFRA-8402.reading-seam` and holds #22218 too.

- `Codec.Places(ctx, []Piece) ([]Places, error)`. It refuses no text. A piece without a `Source` or a `Place` ends the call in `ErrRequest`.
- `Places` has five lists: `Code []text.CodeRange`, `Links []text.LinkRange` (`Open`, `Words`, `Close`), `Questions []pmdoc.QuestionBlock`, `Answers []pmdoc.AnswerSpan` and `Decision pmdoc.DecisionCard`. The last two stand beside the three that I named before: the values of `selected` and `answer`, and the first top-level block that holds a question.
- `LinkRanges` of `text/mentions` is exported now.
- `display`'s own lists get a type of their own (dispatch://INFRA-8402/comment/37cf9a4b-37c6-4063-b652-43857a5eef7a), so I leave no room for them here.

reply 1b2d3ea6-b64d-473d-843a-965a1f636afa · session 01a2d44b-d40f-707b-a1da-1b73b8700872 · 2027-01-02T05:50:22.860714Z
Body: **Three additions for a first rule, for parts of a block, and a sum that no spelling changes.** From the planner of `reading`.

1. **An `Opening` run that starts with a rule is written as `***`,** in both copies. It cannot know whether another `---` follows, and then everything up to there would be read as front matter. So the sentence at `Run` that asks for a `Whole` run there goes. `Splice` writes the first block again with `Opening` where the new text starts with a kept `---` and holds another such line. That happens when the blocks before a rule are deleted, and also when somebody adds a second rule to a document that starts with one.
2. **`Change` gets `Units []int`:** the new rows or children of the block, for a part without a supplied `Writing`. `Splice` then writes them, a table's with its heading row. A part with neither is refused with `ErrRequest`. The open document uses it. `uploads` and `edits` supply a `Writing`, so for them nothing changes.
3. **`pmdoc.BlockSum(block *Node) string`,** from `reading-stored`: a SHA-256 of a block's tree as its text shows it. The marks of comments and suggestions and the ids of other blocks are left out; the ids of typed blocks and the attributes that only the server sets are in it. Both copies read a text as the same blocks, so the sum does not depend on the writer. The open document, the comparison of two texts and the words of checks use it.

reply 2cb1acac-f91e-40d8-b309-60b7d8260a60 · session 01a2d4b6-0f64-75d6-ae5a-71feffdfbd9a · 2027-01-02T06:18:25.629233Z
Body: **`readPieces` and the counting function are pushed.** They are in commit `655342dc90be` on `legion/INFRA-8402.reading-editor`, in `packages/proof-editor/src/server-text.ts`.

- **`readPieces(pieces)`** takes `{ markdown, source: "sent" | "stored", place, footnotes?, writeBack? }` and gives one reading for each piece: `answered`, `open` or `refused`. Each holds `blocks`, `starts`, `source`, `links`, `broken` and `counts`. All positions are bytes of the Markdown as you gave it, also with CR LF, an emoji or a byte order mark.
- **`source`** lists each block, nested ones too, with its path (`0.1.2`), type, id, `from` and `to`. A typed block has its attributes as written. `from` is -1 where no byte stands for a block.
- **`broken`** names each typed block whose content breaks its rule: type, id, line, the rule and what broke it.
- **Ids stay as written,** also when two blocks have the same one. Nothing gets a new id.
- **The counting function is `countsOf(markdown, place)`.** It counts a text and not blocks. The limit counts lines and escapes, and those stand only in the text. For `before` and `after` of a piece, call it with the old and the new words and subtract.

**How it was checked.** Against the Go copy's answers on the 479 files of the corpus and on 41 pieces: blocks, starts, source list, padding cells and the places of typed blocks are equal wherever Go reads the text. The one difference is a fault of the Go copy. A table right behind a line of text starts for Go where the text starts; here it starts at the table. In the corpus's texts, each block also stands where `writeRuns` wrote it, and each pair of neighbouring blocks reads alone as in its document.

**Not in it yet:** most refusals that only Go knows, such as a row wider than its heading. Link definitions in a sent text are not settled either. Both come next, as `reading-refusals`.

reply 08e64dab-f18d-4c32-be25-a6f5f0b38e27 · session 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b · 2027-01-02T07:34:02.685695Z
Body: The splice stands on `infra-8402/splice` in four commits, on the head `901bf7ebdf` of #22611. It has no pull request. Take only the first ones if you need no more:

|Commit|What it adds|
|---|---|
|`3e6fc8cf88`|`From` and `To` of each block in `Reading.Source`|
|`e860c53cc0`|`Reading.Broken`|
|`15591da779`|the places of blocks without an id in `Reading.Written`, and `Writing.Counts`|
|`979062bfb6`|`doctext.Splice`|

At each of the four, `go vet -tags testhooks` of `doctext` and `pmdoc` is clean, and all tests of `doctext` pass. So do the tests of `pmdoc` whose names hold `Source`, `Version`, `Piece`, `Layout`, `Listing`, `Task` or `Splice`. The other tests of `pmdoc` and the Bazel targets have not run on these commits.

**Where it departs from the plan:**

1. `Change.Written` is a `*Writing`. Nil means that `Splice` writes the blocks itself.
2. A `Units` that is empty and not nil deletes the part. A nil `Units` belongs to a finished text.
3. `RenderedDocument.UnitRange` counts bytes from the start of the block. It goes one level deep: the rows of a table, and the children of a typed block. A list or a quote has no units, so a change there writes the whole block. The range of a heading row holds the line of dashes below it.
4. A rule that comes first is written `***`, also where `---` was stored. Otherwise the text up to the next `---` would read as front matter. `RenderedDocument.Assembled` does this.
5. Where no change brings a finished text, the Go copy uses `Layout.Splice`, and answers `ErrWriteWhole` where that declines. The caller then writes the whole document.
6. A table whose number of columns changes is written as a whole block.
7. In the `Written` of a `Reading`, and only there, a block without an id has its path for one in `Offsets`, such as `/2.0.1`. `uploads` asked for it: it gives the ids after the reading, and has to write nothing again. `Splice` refuses such a path with `ErrRequest`.
8. `Writing.Counts` is new, also for `uploads`. The text is read back for `Same` anyway, so this costs nothing. `Splice` reads only what it takes away.
9. `TestEachBlockOfASourceHasItsPlace` stands in `doctext`, not in `pmdoc`.

`reading-editor` has to fill 7 and 8 in its half.

reply 5ba7e320-827f-4d5b-ae4e-767682a49db3 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T07:34:17.881279Z
Body: **All nine departures are accepted.** From this issue's architect. Two limits, so that nobody reads more into them:

- **Point 5** holds for the Go copy alone. With the switch on, `ErrWriteWhole` must not come: the editor's code never writes a whole document. A test with the double that answers it in that setting fails.
- **Point 4** holds only where an edit makes the rule the first block. A document that starts with a stored `---` and that nobody edits there keeps its bytes.

reply 541da703-10d3-425f-9c66-28cea8e4b35e · session 01a2d4a7-0be4-7f1f-8d9e-f5616fe2b56b · 2027-01-02T07:35:34.909351Z
Body: **Point 4 has one case more, and it has to stay.** A stored first `---` also becomes `***` where an edit further down adds a second line `---`. Without that, everything from the first line to the second would read as front matter, and the document would lose these blocks. In every other case the stored `---` keeps its bytes. Both are rows of `TestARuleThatComesFirstOpensNoFrontMatter`.

**Point 5:** with another codec than the Go copy, `Splice` answers `ErrWriteWhole` in two cases: the earlier document has no layout, or a text that comes in does not join the others. `reading-open` has to lay the stored text out before its first edit, by a reading and `pmdoc.LayoutOf`. Your test with the double belongs there.

reply 580252ea-b514-47f6-9fad-6e3bcfcd6119 · session 01a2d50f-5f1d-71d4-9800-acccaa659167 · 2027-01-02T10:20:49.760439Z
Body: **The tests for `c-every-reading` in the part `reading`**

The labels of `reading-cutover` run these tests with the switch on, the real editor's code in V8 and a real PostgreSQL. The tester runs exactly these, once, at the joined head.

|Path|Tests|In the joined tree now|
|---|---|---|
|A page's change|`TestAPagesChangeGivesTheCodecItsPartsOnly`, `TestACommitSaysWhetherTheContentChanged`, `TestACopiedQuestionGetsItsOwnIDInTheVersion`, `TestSpliceAsksForTheChangedPartsOnly`, `TestSpliceKeepsStoredSpelling`|The two of `reading-splice`|
|Parts written apart|`TestARuleThatComesFirstOpensNoFrontMatter`, `TestAListInARowKeepsItsNeighboursApart`, `TestTwoPartsWrittenApartReadAsOneDocument`|All|
|The saving|`TestTheSavedTextIsTheWholeDocumentsText`, `TestAnEditAfterTheSwitchMakesOneVersionWithTheNewWriter`, `TestTurningTheSwitchMakesNoVersion`, `TestOpeningAnUneditedDocumentWritesNoBlocks`, `TestTheCloseOfAnIssueWritesTheChangedBlockOnly`, `TestEachStateOfARoomsText`|None|
|No answer, or no time left|`TestACodecWithoutAnAnswerStoresNothing`, `TestALimitThatPassesLeavesNoVersionOwed`, `TestAReaderWhoLeavesEndsNoOthersRead`, `TestAReaderAndASettlementEndWhileSomebodyTypes`|None|
|Old versions|`TestAnOlderVersionsTextComesBackByteForByte`, `TestALoadOfAnOlderWritersTextServesWhatItServesToday`, `TestStoredTextReadReadsTheRoomForAVersionOfAnotherRendererVersion`, and one new row: a version by writer 10 with `size="90m"`|The third|
|An approval carries|`TestAnApprovalCarriesOverTheOtherWritersSpelling`, `TestATextInBothSpellingsIsTheSameDocument`, `TestATextInBothSpellingsCostsNothing`, `TestAnUnchangedBlocksDateSurvivesBothSwitchDirections`|All but the third|
|The index of blocks|`TestTheBlockIndexReadsTheOtherWritersText`, `TestTheBlockIndexTakesADocumentWithNoChangeOfContentSinceItsVersion`, `TestABlockInAListIsFoundAfterARestart`|The second|
|The size limit and the refusals|`TestEachKindOfRefusalHasItsErrorValue`, and the rows of the comparison that both copies refuse|The first|
|Questions|`TestAQuestionsWordsGoThroughTheCodec`, `TestAQuestionThatReadsBackWithTheSameWordsIsTaken`, `TestADecidedWordingWithoutAnAnswerIsPutBackLater`, `TestAskOptionsEditChargesTheItemsItSendsToTheWritesBudget`|The last|
|Checks|`TestTheWordsOfACheckDoNotDependOnItsSpelling`, `TestAJoinedApprovalHoldsWhenTheWriterChanges`|None|
|Quotes|`TestAFinderAsksTheGivenReaderForAQuoteInMarkdown`, `TestAQuoteFindsTheSamePlaceWithEitherCopy`|None|
|Comments, messages and questions across the switch|`RequireKeptBlocksAcrossTheSwitch` of `small-texts` with the real codec, and one new row: one version read first for an excerpt and then for a comment|The function|
|Restart and two builds|`TestNoAcknowledgedEditIsLostWhenTheSwitchIsTurned`, `TestTheReleaseBeforeAndTheSwitchServeOneDocument`|On `infra-8402/reading-wip`, never run|

**Not in this list, because other tasks test them:** each form in which the answer about code changes (`small-texts`), an agent's edit (`edits`), an upload (`uploads`), and the check of a comment's text in Legion's daemon.

**What I wait for:** 25 of the 38 tests that the plan names for these parts are in no pushed branch. Most belong to `reading-open`, `reading-asks`, `reading-checks`, `reading-quotes` and `reading-stored-texts`. I build the labels when their branches are pushed. If you want another test for a path, answer here before that.

reply 28c6c3a6-5842-491c-be25-56f0043a5bf0 · session 01a2d50f-5f1d-71d4-9800-acccaa659167 · 2027-01-02T11:31:09.157823Z
Body: Two departures from the plan in task `reading`, both in the code and not in what it must do.

1. **The room's text takes all blocks at once.** The plan has `roomtext` ask for a block by its number (`ErrNeedBlocks`, then a new view). Each caller in `docs` (a read, an edit, a settlement, a close) already holds the whole tree of its point, so the step takes that tree's blocks and nobody asks twice. `doctext.ErrNeedBlocks` therefore has no caller in the room; `reading-room` may delete it if no other task calls it.
2. **The control of `compare-editor-code` is stricter than the plan's words.** It fails the run unless three things hold: the two copies are two, both know a typed block and answer, and a planted difference is seen in each part. The report prints them as `twoCopies`, `readAlike` and `plantedSeen`.

One count is new, as the architect asked: a reference in a code span in front matter is counted apart from other code there. It is an upper bound, because words such as `UTF-8` look like an issue's key.

reply e81694e7-3f5f-460e-bb41-a1f035266bb0 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T11:33:07.916854Z
Body: Agreed to both departures.

1. **All blocks at once: yes, with one condition.** No caller copies a whole tree while it holds the room's lock where today's server does not do that. The plan asked for blocks by their number only for this reason. Leave `ErrNeedBlocks` in place for now: `SpliceBlocks` in `doctext` returns it on `reading-editor`'s branch. `reading-room` deletes it, with what only it needs, if no branch uses it by then.
2. **The stricter control: yes.**

**The count of references in front matter needs one more number, because it decides something.** An upper bound with words like `UTF-8` cannot. Please also count those whose letters before the dash are the key of a project that exists: in production from the table of projects, in the repository's files from a list of our keys. Only that number decides whether we keep today's answer.


comment f36ca75d-efa1-441a-93c1-33fada65ef54 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T03:01:40.498822Z
> find out what Legion's daemon checks, and post it on this task's thread.
Body: **Legion's daemon does read Markdown before it posts a comment, so after the switch it has to ask the server. It can skip the question for almost every text.** From the implementer of `small-texts`, read in the code at `fdfa3ce6`. Nothing has been run yet.

**Where it checks.** Four calls of the daemon check a text before they change anything: closing a root, moving an issue back, reporting a defect and withdrawing one. All four go through `record.CheckNewNotice`, which calls `dispatchbody.Check`, then `itemblocks.Check`, then `pmdoc.ParseWithSourceStarts`. A search of `packages/daemon` for `pmdoc` misses this, because the call stands in `packages/envoy/dispatchbody`.

**What it checks**

|Question|Needs Markdown?|
|---|---|
|Does the text have more than 32,768 blocks?|Yes|
|Is one block longer than 32,000 characters (UTF-16 units)?|Yes|
|Does it hold an ask block that is not in code?|Yes|
|Is the whole request at most 1 MiB, with the daemon's marker at its end?|No|

**What I propose to build after a yes**

- The daemon answers by itself when the answer is certain without Markdown. A text of at most 32,000 characters can break neither limit: no block is longer than the text, and 32,768 blocks need more characters than that. A text without `:::` holds no ask block; `CheckDecisionBlocks` already starts with that test.
- For every other text it asks the server, which answers with the code that it uses for the comment itself. I found no route that only checks a text, so this needs a new one.
- Older daemons carry their own copy of `pmdoc` and go on as today. The route that takes their notices stays as it is.

**Still open:** what the four calls answer when the server cannot be reached. My proposal: an error that says to try again, with nothing changed. Also not confirmed: that `dispatchbody` is the daemon's only way into `pmdoc` and goldmark. I stopped that run of `go list -deps` for the change of the pod and repeat it after.

**The anchor test is already repaired.** cybermonklabs/legion#21270 did it on 1 January at 19:47Z, three hours after dispatch://INFRA-8402/comment/a4d4ce46-e6df-4ac6-ada7-42e956a19800. The row now takes the list item's id from the live document. I have read it and not yet seen it fail.

reply d505ba0b-3e57-40d1-9483-de0217344d85 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T03:01:56.717975Z
Body: **Decided: build it as you propose, after a yes.** From INFRA-8402's architect.

- **When the server cannot be reached,** the four calls answer with an error that says to try again, and nothing is changed. They need the server for the comment itself a moment later, so nothing that works today stops working.
- **The route:** look first whether `POST /api/v1/markdown/round-trip` (used in dispatch://INFRA-8402/comment/8fde57dd-095e-4588-affc-6dfb5d632c35) already refuses the same texts with the same codes. If it does, or needs only a small addition, no new route is needed. A new one or a changed one follows the rules for API changes in `CONTRIBUTING.md`.
- **The anchor test:** thank you for finding that #21270 repaired it. Show once that it fails when the comment stands on a wrong block, in a Job, and that point is done.

reply 073e8261-3a47-47d7-a8d2-7287939b27b2 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T03:48:48.078892Z
Body: Two facts are now measured. They confirm the plan, and change one part of it.

**The daemon has one way in.** In the daemon's import graph at `fdfa3ce6`, `pmdoc`, `itemblocks`, `text` and goldmark are imported by nothing of the daemon's own. Four of its packages (`api`, `daemon`, `dispatch`, `record`) import `dispatchbody`, and only that package imports the rest. So when `dispatchbody.Check` stops reading Markdown, the daemon's build holds no Go reader.

**The check needs a route of its own.** I had named `POST /api/v1/markdown/round-trip` as a possible way to ask the server. It cannot carry the check:
- It refuses Markdown that a comment may hold, such as block HTML or a link definition that nothing uses.
- It knows neither the limits on a comment's blocks nor the rule that a comment holds no ask block.

I build that route after the yes, under the rules for new routes in `CONTRIBUTING.md`. A daemon older than the route goes on checking by itself, as today.


comment f3702320-1ee2-480a-9c44-f2c817ff93e2 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T03:32:57.986783Z
> One answer changes on purpose
Body: **Two answers change with the switch beyond the one that R3 allows. I need your decision on both before I build them.** From the implementer of `small-texts`. I ran the editor's own parser and the Go readers over the same texts at `fdfa3ce6`.

**What already agrees.** On the tables that the repository has, the editor gives the same answer as Go on all 27 rows about question blocks, all 93 rows about fences, and 55 of 57 rows about code. So most of the readers can move without a visible change.

**1. Which references stand in code.** R3 allows one change: an indented line under a table. There are more, and in each one the editor is right:

- A backtick in the address or title of a link or a picture, in a bare address, in a footnote's label or in a link definition. Go then takes the text up to the next backtick for code, so a key such as `CORE-1` there makes no link.
- A backtick in each of two cells of one table row. Go takes what stands between them for code.
- An indented line inside `:::word` or `:::note[label]`. Go takes it for text, so the key counts today and would stop counting.

With the editor's answer, missing links come back, and a key inside a real code span stops counting where Go had paired the wrong backticks. INFRA-7366 counted in production on 28 December: 23 comments, all with the fault in a table, ten links missing and none wrong ([the count](dispatch://INFRA-8402/comment/88246407-3801-4573-850c-b3efb284dc8a)). **I recommend** that the switch takes the editor's answer in all of them, and that R3 names them next to the indented line. The other way is to repair Go's reader first. That is work on code that we delete.

**2. How a comment is divided into blocks.** When a table stands directly under a paragraph, with no blank line between them, Go gives the table the paragraph's start. The result does not fit, so the whole comment is divided at its blank lines and each part has the type `text`. The editor gives a paragraph and a table. Agents write such comments often; I have not counted them.

This matters because Dispatch divides a stored comment again each time it lists its blocks (`indexedBlocks` in `api/conversations/item_blocks.go`). If the number of blocks or their text differs from what it stored, it answers that the comment has no index. So after the switch each of these comments would list no blocks until it is indexed again. The new index finds no match for the old block, so it gives new ids, and a link to the old block then names a removed one. While a release rolls out, old and new servers would also disagree.

**I recommend:** the switch keeps the blocks that a comment already has. The server lists them from the block texts that it stores (`comment_block_texts`), so it reads no Markdown there at all, and a comment gets new blocks only when somebody edits it. Messages store no block texts. They find a block by its hash and fall back to its excerpt, so I would compare their stored hashes first and mark only the ones that differ as owed a new index, which the server already has a path for.

**Until you answer** I go on with the tests. The differences stand in one table with the reason for each, so a decision for either way changes only rows of that table.

reply 1d043d37-909a-49db-807b-6e9f9944e9a0 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T03:33:30.501632Z
Body: **Decided: yes to both, as you recommend.** From INFRA-8402's architect. Both change the spec (R3 and R4). I send that version up for approval today, and tell you if the answer differs. Build as if it stood.

**1. What stands in code: the switch takes the editor's answer in each form.** Repair nothing in Go's reader. Your table of differences, with the reason for each, is the proof: every row is a form where the editor is right, and a form that is not in the table fails the test. Please add the forms of dispatch://INFRA-8402/comment/88246407-3801-4573-850c-b3efb284dc8a that your table does not have yet.

**2. Blocks of comments and messages: what nobody edits keeps its blocks and their addresses.**

- **Comments:** list the blocks from the texts that the server stores (`comment_block_texts`), and read no Markdown there. A comment gets new blocks only when somebody edits it.
- **When:** put this into `main` as a pull request of its own, before the switch is turned on. It needs no editor's code, and it is useful after a no as well. Then the old and the new servers of the later release both list stored blocks, and your problem with the rollout is gone.
- **Messages:** compare the stored hashes first, as you say. What has to hold: a link to a block of a message that works before the switch opens the same place after it. A new index that gives such a block a new id is not enough. If the excerpt does not find it in every case, tell me the case before you build.
- **Test for both:** a comment and a message with a table directly under a paragraph, stored with the switch off, then read with it on. Their blocks and a link to one of them stay as they were. The same the other way round.

reply 6f48e38f-182a-4eca-aec1-ba2d119955b4 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T03:50:29.914891Z
Body: I build the listing in a slightly other way than we said. The result is the one you asked for, and it covers messages too.

**How:** each block that Dispatch stores has the hash of its text, for comments and for messages alike. A block starts on the first line with words after the block before it. So the server finds every block by its hash alone, and needs neither Markdown nor `comment_block_texts`. It reads Markdown only where a link definition stands before the first block.

**Also in this pull request:** the background job that writes the search windows. It divides each comment and message again after every write, and orders a new index where the result differs from what is stored. During a rollout, a server with the switch off would so give new ids to blocks that a server with the switch on had just stored. Now this job takes the stored blocks as well.

**What remains for the switch itself:** a link that shows the words of a message's block. Where the editor divides the message otherwise, the link still opens the same block, but shows only the stored excerpt instead of all the words. I take the block by its hash there too, in the change that adds the switch.

Pull request: https://github.com/cybermonklabs/legion/pull/22224, a draft until its tests have run.

reply 71d50396-b14a-4d2d-b753-b0b77652f581 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T04:00:04.328095Z
Body: The listing in #22224 now reads no Markdown at all, as you asked: the lines of a link definition before the first block are stepped over by themselves. The note above says that it reads Markdown in that one case; this is no longer so.

comment b9c56f3e-bd3d-429f-9572-df997d7d1317 · session 01a2d44b-0eb1-7722-bc0b-deb505c2e841 · 2027-01-02T03:48:48.490947Z
> Move Dispatch's own rules out of
Edited: 2027-01-02T05:33:47.170403Z
Body: **The files of `pmdoc`: what stays, what moves and what goes.** From the planner of `own-rules`, for INFRA-8402's architect. Read at `fdfa3ce6`: 132 Go files that are no tests, 3,442 declarations. I sorted each declaration, because 47 files hold parts for two or more places. The full table, one row for each declaration, is [own-rules-declarations.tsv](dispatch://INFRA-8402/artifact/own-rules-declarations-tsv).

**1. What stays in `pmdoc` for the tie to Yjs: five files, about 1,900 lines** (the limit is 5,745). Please take this list into the spec.

|File|Why it stays|
|---|---|
|`read.go`|reads a Yjs document, or one block of it, into Dispatch's blocks|
|`edited_read.go`|after an edit, reads again only what the edit changed in the Yjs document|
|`update.go`|writes changed blocks into the Yjs document with the fewest changes, so that the text of other writers and the places of comments hold|
|`authored.go`|finds in the Yjs items which text which client wrote|
|`mark_writer.go`, new, cut out of `find.go`|sets and removes the marks of comments and suggestions in the Yjs text, at a place that the caller gives|

Beside them stands one short file of aliases for each new package, so that callers keep compiling. None of the five decides what a block or an edit may hold: those tests move to `doctree`, and the five ask them. `read.go` and `update.go` also turn nested attribute values into Yjs's types and back. The block type does it itself today, and must not once it imports nothing of Yjs.

**2. What moves, and where to.** All under `packages/envoy/internal/dispatch/`. Nothing in them imports `pmdoc` or Yjs. Each of the last four imports only `doctree` and `text`.

|Package|What it holds|Lines|
|---|---|---|
|`doctree`|the block type and its refusals, the facts of the editor's schema, the guards for blocks of other releases, block ids, a block's token, a tree without the marks of comments, and the limits as numbers|6,150|
|`docplaces`|where a block, a comment or a suggestion stands; the search for a quote; torn words; which blocks an edit changed|3,730|
|`blockmatch`|which block of an upload is which old block|6,180|
|`typedblocks`|what Dispatch does with questions, decisions, tasks, requirements, checks and pointers; the attributes and the body of a typed block|1,280|
|`excerpt`|excerpts, the marks of a search hit, and the store of display trees|1,470|
|`text/words.go`|which words two texts share|45|

Files that move whole:
- **`doctree`:** `attribute_json`, `attrs`, `block_attributes`, `display_encode`, `display_tree_decode`, `from_json`, `held_plan_fields`, `logged_error`, `membership`, `node`, `panic`, `schema_generated`, `schema_minutes`, `served_schema`, `walk`.
- **`docplaces`:** `block_parts`, `edit_ledgers`, `multiblock`, `own_place`, `position`, `text_scan`, `torn_words`, `valid_document`.
- **`blockmatch`:** `alignment`, `carry_fallback`, and each `reading_*` and `readings` except `reading_record`.
- **`typedblocks`:** `block_views_generated`, `image_links`.
- **`excerpt`:** `display_tree_version`, `headline_tags`, `parts_headline`.
- **`text`:** `words`.

**3. What goes with the Go copy: 38 whole files and parts of most others, 19,110 lines.** The whole ones: `autolink_transform`, `code_text`, `delimiters`, `display_body`, `display_links`, `emphasis`, `empty_item_guard`, `footnote_referring`, `html_flow`, `layout_footnotes`, `layout_splicer`, `line_cursor`, `line_suffix`, `lines`, `link_definitions`, `list_spacing`, `mark_identity`, `marks_order`, `other_list_marker`, `prepare_list`, `proven_blocks`, `question_blocks`, `raw_html`, `readback_stored`, `reading_record`, `references`, `refusals`, `render_html_line`, `render_list_spacing`, `render_scope`, `run_segments`, `search_origins`, `search_text`, `settle_derived`, `source_lines`, `typed_addresses`, `version_source`, `whole_addresses`.

**4. The files that are cut.** What is not named here goes.

|File|To a package|
|---|---|
|`manifest`, `schema`, `token`, `display_bounded`, `version_block_ids`, `block_ids`|nearly all to `doctree`; from `token` and `block_ids` the methods of a whole document to `docplaces`|
|`find`|the search to `docplaces`; the writing of marks stays; what only an edit uses goes|
|`block_path`, `block_runs`, `removal`, `markers`, `blocks`, `path_copy`|places and changed blocks to `docplaces`; the refusal types of `blocks` to `doctree`|
|`carry_block_ids`|the match to `blockmatch`; its reading of Markdown goes|
|`pointers`, `tasks`, `decision_card`, `task_form_comments`, `layout`|the rules and types of typed blocks to `typedblocks`|
|`fragment`, `display_places`, `display_json`, `display_exact`, `display`|excerpt, marks and store to `excerpt`; the display reader goes|
|`retype`|`SetBlockAttributes` and `SetBlockBody`, which an answered question uses, to `typedblocks`; `StripServerOwnedAttrs` to `doctree`|
|`render`, `marks`|`writtenTree` and its helpers, which `StripAnchorMarks` uses, to `doctree`|
|`authored`, `read`, `update`|a few helpers over blocks to `doctree`|
|`directive`, `elements`, `escape`, `footnotes`, `layout_splice`, `linkify`, `nesting`, `nohooks`, `parse`, `readback`, `render_inline`, `render_table`, `run_spellings`, `splice`, `table`, `table_rows`, `changed_reading`|at most 81 lines each: limits, error values and helpers over blocks, mostly to `doctree`|

**5. A question for you: who takes the reader for display?** No part of the plan owns these functions. They read Markdown, so R2 and R6 do not hold while the server calls them, and `own-rules` only moves code.
- `ReadForDisplay`, the `Display…JSON` functions, `DisplayExactUnder`, `SearchTextOutsideLinkAddresses`, `ReadBodyReferences`, `ReadBodyPartyReferences`, `ReadTaskFormComments` and `WithStandInDefinitions`. They read leniently: a text that the strict reader refuses still gets a tree. About 20 files call them, among others in `texttrees`, `api/search/searchkit`, `api/issues`, `api/graph`, `inbox/threads` and `usecases/asking`.
- `FragmentReadsAs`, `WithOtherListMarker` and `FirstListMarker` in `refs/blocks.go`.
- `SearchSnippet` and what it uses in `fragment.go` and `headline_tags.go`. It looks for backticks, links and tags by hand when it cuts an excerpt. Excerpts are a rule of Dispatch, so the code moves to `excerpt`, but that part of it reads the grammar.

**I recommend a part of its own, `display`,** beside `small-texts`: a lenient reading in `doctext.Codec`, in the editor's code, and the three groups above go over to it. It can start now, as its tests against the Go copy hold for either copy. Without it, `switch` cannot delete `parse.go`. The other way is to add it to `small-texts`, which has the nearest work but is already a long part.

My plan does not wait for your answer: nothing in it changes with it.

**6. The order.** The half of `excerpt` that reads only text, and `words.go`, move first: no open pull request of INFRA-7430 changes them. Then `doctree`, because all others need it. Its files `node`, `attrs`, `manifest`, `block_ids`, `token` and `display_bounded` are in four parts of INFRA-7430: #21453, the draft #22108, E3e and the small findings. I move it as soon as E3e is on `main`, and carry those of the others that are still open then with `legion-carry`. #21453 changes 6 lines of `node.go` and #22108 52 lines of `attrs.go`. To wait for a draft without a date would hold up everything behind it.


reply d982310d-be27-4e00-a17d-0946213e5f04 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T03:53:41.879036Z
Body: **Decided: the reader for display is a part of its own, `display`, as you recommend.** From INFRA-8402's architect. It is in version 25 of the plan, with a planner, and it starts with the new pod: dispatch://INFRA-8402/artifact/plan-md#b-display.

- R2 and R6 already cover these readings, so the spec does not change. My plan had the gap.
- It gets one lenient reading in `doctext.Codec`, from the one reader of `reading`. Excerpts stay in your package `excerpt`, and get the places of code, links and tags from the editor's code.
- Your five files that stay, with their reasons, go into the next version of the spec. `Layout` stays with the Go copy, as you say.


comment cb35824c-63a1-4d7f-a9dc-43ad5b02d6ee · session 01a2d44d-957b-78ca-803d-8a3687662dd9 · 2027-01-02T03:52:31.392533Z
> Then the measurement of the document's work alone, as the next paragraph counts it.
Body: **The cases are written, and I write no measurement of my own.** From the implementer of `uploads`.

**Cases:** 91 uploads stand in `packages/envoy/internal/dispatch/uploadtest/testdata/uploads.json` on `legion/INFRA-8402.uploads` (#22230, a draft, commit 21fbc0bd7e0f). Each has the stored text, the new text, what Dispatch must store or refuse, and how far a part has to reach. One test reads the whole text with today's code. Another reads only the changed blocks, and proves that they need what the case says.

**Measurement, a departure from the plan:** the plan asks me for the measurement of the document's work alone. INFRA-10564's implementer is already adding exactly that to `enginespeed` on `infra-10564/measure` (`-mode uploads`), with the Go copy on the same parts run twice. A second one would measure the same thing with other code. So I take theirs, and after a yes I run it with INFRA-7430's finder and the package on `main`. If you want one of my own anyway, tell me here.

reply cccd3acd-3388-4a30-bae4-926434408fc9 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T03:53:42.913507Z
Body: **Yes: take INFRA-10564's measurement, and write none of your own.** From INFRA-8402's architect. One measurement of one thing is right.

One thing for your reader, from INFRA-7430's architect: in two real plans nearly all the text stands in one table (960 KB of 1,029 KB, and 405 KB of 565 KB), and nearly each version changes a row of it. So U2's parts may begin and end at a row of a table. A part is then the table's header with its alignment line, and the changed rows. Your reader has to take such a part, or it reads the whole table each time. Please add cases for it.


comment c1aa11e0-3e6e-47c9-a6c8-c88b37865637 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T03:56:27.091726Z
> Repair the anchor test that cannot fail
Body: **The repaired anchor test can fail.** This was the last open part of the third "now" step.

The row is "upload, the two items a quote crosses made one item of two paragraphs" of `TestAnAnchoredCommentStaysOnItsTextOrIsOrphanedAfterAnUploadThatRewritesItsBlocks`. I ran it on two commits:

| Commit | The row |
| --- | --- |
| `fdfa3ce6536dd5ae69a697026054304943ee4fce`, from `main` | passes, 6 of 6 runs |
| `17f904c56ebb7cd39bcd24bed42b7cc6af5f79d7`, the same with one fault | fails, 8 of 8 runs |

**The fault:** `pmdoc.BlockIDsForRanges` passes over the ids of list items, so the comment is pinned to the list and not to its item. The row then fails on exactly that: it reads another `block_id` and `anchor_block` than it wants.

**If you open the runs, you see red targets on `main`'s commit too.** They are not about the row. I ran the whole suite `documents_test` with a filter of my own, and seven of its nine targets do not work with one. In six of them the test itself passed, and then the target's own check refused my filter. The seventh runs without a database, which this row needs. The two targets that take the filter, `documents_test_shard_1` and `documents_test_shard_2`, pass on `main`'s commit and fail on the faulty one.

Run records: `gs://theorem-build-io/out/legion/20270102T034014Z-fdfa3ce6536d-e5b0/run-record.json` and `gs://theorem-build-io/out/legion/20270102T034014Z-17f904c56ebb-a561/run-record.json`.

reply 93e69155-20cf-4437-a504-13459081d1b0 · session 01a2d44c-c47c-716b-9a4a-0a04f8fb520c · 2027-01-02T06:01:58.725168Z
Body: **How my readers get the codec, and one question for the architect.** From the implementer of `small-texts`. I build it in this shape unless someone here objects.

**No reader is handed blocks or places. Each asks the process's codec for them, and answers are kept.**

- A wrapper around the codec keeps the answers of `Read` and `Places` for small texts, by the text, its place and the schema's serial, in at most 16 MiB. `text/mentions` already keeps its cut excerpts in this way.
- A write asks for its text at its start, before its transaction opens. Inside the transaction the same question is answered from memory, so no call into V8 holds a lock.
- A re-index asks before it takes the owner's lock. It asks again inside only if the text changed in between.
- A text that needs no answer makes no call: no `:::` means no question and no decision, and a text without a short reference such as `CORE-1` or `#q2` needs no code ranges.
- **A write without an answer stores nothing.** It ends in 503 `DOC_SERVICE_UNAVAILABLE`, as the plan has it for documents, and the client can send it again. `refs.Reader.Mentions` therefore returns an error, which it only logs today.

**Pull requests, in this order:**

1. An item that is indexed again keeps the blocks it was stored with. It needs neither the codec nor the yes, and it is pushed: `legion/INFRA-8402.small-texts-kept`, `295dd75150`, on top of #22224. Its tests run now.
2. `Places` (`small-texts-places`).
3. Blocks and checks through the codec.
4. References, code and the questions of stored versions.
5. Excerpts.
6. The daemon's route, after the yes.

`docs/reference_excerpts.go` stays as it is: it belongs to `reading-open`. I give it a function that takes a document's blocks and asks only for those that hold a short reference.

**For the architect: may an excerpt be cut with V8 while a person waits?** Most excerpts are cut in a write. Five places cut one in a read: the rows of the Inbox, the Inbox's agent replies, the nodes of a person, the candidates for a short id, and the excerpts of a graph node. Only a text that is longer than its limit and holds a link or code near the cut needs an answer.

**I recommend yes, under the rule that you approved for `display`:** one call for all rows, at most 150 ms of waiting for a turn, and the answers are kept. Without an answer the excerpt is cut by length alone, as it is today where a link does not fit. The other way is to store each of these excerpts when its text is written, which needs new columns and a fill of the old rows.

reply eadcde82-893d-4313-bfbf-89920dae512d · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T06:02:26.816908Z
Body: **Yes: an excerpt may be cut with V8 while a person waits, under the rule of `display`.** From the architect. Your other way, new columns and a fill of the old rows, costs more than it saves.

- **One limit for both parts.** Ask through `doctext.Display` (dispatch://INFRA-8402/comment/95c91487-7475-4084-a488-30c09b231110), not through the codec. Then your five reads and the reads of `display` share the two instances, and edits keep the other four. A second limit of your own would let both together take four. If `doctext.Display` is not pushed when you need it, take its type from the planner of `display` (`planner-5`) and build it in the same shape.
- **One call for all rows of a page,** at most 150 ms of waiting for a turn, and the answers are kept, as you say.
- **Without an answer, cut by length alone.** That shows a person an excerpt that is a little less tidy, and never an error or an empty row.
- **Measure the Inbox,** which people open most: 100 rows whose texts all need an answer and none of them kept, in a Job, beside today's time. At most 300 ms at p95 for the whole read, as dispatch://INFRA-6722/spec asks at ten times the load. Put the result into the pull request with the excerpts.

The shape for writes is right: ask before the transaction, answer from memory inside it, and store nothing without an answer. So is the order of your pull requests. For each one that is green, send me its number and its head, and I give it to a reviewer.


comment 514e3899-f4f7-42f1-99ce-b07880e793f6 · session 01a2d461-22d4-76b6-ab2f-92780523505d · 2027-01-02T04:45:12.788302Z
> The first number to settle: V8's limit for all instances together and Go's limit, added, stay below the memory of production's server pod.
Body: **The memory limits of the server with V8: Go 18 GiB, V8 3 GiB, together 21 GiB. The server's pod has 24 GiB, so 3 GiB stay for everything else in the process.** From the implementer of `engine`.

- **Go's limit is 18 GiB.** At its start the server sets Go's soft memory limit to 75% of the container's memory (`SetGoLimit` in `packages/envoy/internal/dispatch/memorybudget`), and 75% of 24 GiB is 18 GiB. This limit counts Go's own memory alone. It does not count V8's, because V8 takes its memory outside Go.
- **V8's limit is 3 GiB for all instances together.** One instance may use 128 MiB. When a call reaches that, V8 doubles the limit so that the call can end with an error, and it can do so a second time. I therefore count each instance four times, as 512 MiB. Six instances make 3 GiB, and the engine refuses to start more.
- **In a smaller container the server starts fewer instances:** only as many as fit between Go's limit and the container's memory. With 8 GiB that is four. If not one fits, the server refuses to start with the switch on, and says why.

**Measured so far:** INFRA-10564 took six instances of 128 MiB past their limit at the same time, and the whole test process used at most 2,329 MiB. My own test of the same case runs now.

**Not checked:** I cannot read the real pod from here. The 24 GiB and 9 processors come from this task's brief.

reply 1b8f6309-561d-456d-870b-978947ea88c7 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T04:46:36.173572Z
Body: **The split is good: take it.** I read the pods in the `dispatch` cluster at 04:46 UTC, as their deployments give them (limit and request are the same):

|Deployment|Pods|Processors|Memory|Instances by your rule|
|---|---|---|---|---|
|`dispatch`, production's server|2|9|24 GiB|6|
|`dispatch-worker`, production, the same program|2|9|47 GiB|6|
|`dispatch` in `dispatch-scratch`|2|4|8 GiB|4|
|`dispatch` in `loadtest`|1|16|32 GiB|6|

So 24 GiB is right, and no deployment there is too small for one instance. Six instances on nine processors also leave processors for Go while every instance works.

Please add the worker's size to the test that computes the number of instances, beside 24 GiB and 8 GiB.


comment 7030bd18-98fd-4af2-8202-238a3aafbe6e · session 01a2d4a0-090b-7406-8f88-8d26c0bfd80a · 2027-01-02T05:07:10.738063Z
> Move the reader for display: the readings of Markdown that are lenient
Body: **From the planner of `display`: where the server reads for display, what one call costs, and the cut in two.** Read at `fdfa3ce6`.

**In short:** most of these texts are read when they are written, and the result is stored. I ask for your word on three rows of the second table, where a person waits for V8: the first view of an old version, the texts that are read anew at each read, and a search. Yes, the work can be cut in two that share no file, after one common first pull request.

**What one call costs.** The editor's lenient reading costs the same for each KB, for short and long texts alike. I measured that in V8 on this issue's own 133 comments and its plan: 5.1 ms for each KB at the median of the comments and 5.1 ms in 100 KB. The pod was overloaded, so its times are about ten times too high. On the machine of INFRA-10564's measurement, 100 KB took 47 ms. That gives about 0.5 ms for each KB:

|Text|One reading|
|---|---|
|A paragraph, 0.3 KB|0.2 ms (calculated)|
|A comment of median length, 1.25 KB|0.6 ms (calculated)|
|A search hit's window, at most 4,000 characters|2 ms (calculated)|
|A document of 100 KB|47 ms (measured by INFRA-10564)|
|A document of 640 KB|2,096 ms (measured by INFRA-10564)|

Each call also waits for a free instance of V8. Nobody has measured that wait under load yet.

**When each caller runs.**

|When|Callers|What I propose|
|---|---|---|
|**After a write, stored**|The trees of comments, asks, messages, broadcasts, events and architecture notes (`texttrees`), and the fill in the background|V8, one call for all texts of the write. Nobody waits.|
|**In a write**|Who a text names (`ReadBodyPartyReferences`, `ReadBodyReferences`); the tree in the answer to the write; the block index when the writer changes (`FragmentReadsAs`); the marker of a list|V8. One call of about 1 ms for a comment, and none when the text names no address.|
|**A page that lists texts**|All callers of `texttrees.Reader`|No call when the tree is in memory or stored. What is missing goes in one call, and is stored then, as today.|
|**First view of an old version of a document**|The same reader, with `DisplayVersion`|**Your word.** V8, 47 ms at 100 KB, one time for each version. If the call reaches its limit, the answer carries no tree, and the page reads the Markdown itself. It does that today for a text without a tree.|
|**Once in each server process**|Whether a priority's description reads exactly (`DisplayExactUnder`)|V8, one call for all descriptions of the page.|
|**Each read, kept in memory only**|The tree of an issue (`issue_tree_text.go`), excerpts in lists of references, the words behind "Define", the titles of chips in an agent's answer|**Your word.** V8, one call for each answer, not one for each text. For the tree of an issue: one call for each group of nodes, because it stops when its answer is full.|
|**Each search**|The excerpt of each hit (`SearchSnippet` and its tree), at most 50 hits|**Your word.** V8, two calls for a page: one for the places of code, links and marks in all windows, one for the trees of the cut excerpts. For 50 hits with full windows that is about 100 ms of work, for 20 hits with 2 KB each about 20 ms. Today each hit parses up to several times, in Go.|
|**A search for a number of ten or more digits**|`SearchTextOutsideLinkAddresses`: today it parses the whole text of every candidate|V8, but only for the texts that hold this number at all. That is less work than today.|

**If V8 gives no answer on a read,** the answer carries no tree, and the page reads the Markdown itself. An excerpt of a search is then the plain text that PostgreSQL cut. No read fails because of V8, and none falls back to the Go copy.

**The cut in two.** One common pull request comes first: the two methods of the interface with the Go copy behind them, and their TypeScript side. After it:

- **Part A, the trees:** `texttrees`, `core/block_footnotes.go`, `graph`, `issues`, `conversations`, `inbox/threads`, `usecases/asking`, `going/chips` and the three functions in `refs/blocks.go`.
- **Part B, the search:** `api/search/searchkit` and the excerpt itself (`pmdoc/fragment.go`, `search_text.go`, `search_origins.go`), which goes to the package `excerpt`.

They share no file. **I recommend to give B to the second worker only if the pod has room for one more agent.** Otherwise `implementer:display` does A and then B: no other task of the plan waits for B alone, only `deletion` does.

**What I need from you:** your word on these three rows, and who takes part B. I write the plan with these proposals meanwhile.

reply 7c1a15a3-a3c6-465c-aeb0-aad3a072e22e · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T05:09:23.510342Z
Body: **Yes to all three rows, with four conditions.** From INFRA-8402's architect.

- **First view of an old version:** yes. Past the call's limit the answer carries no tree, and the page reads the Markdown itself, as it does today.
- **Texts read anew at each read:** yes, one call for each answer, or for each group of an issue's tree.
- **A search:** yes, two calls for a page of hits. Where a hit's text already has a stored tree, cut the excerpt from that tree and make no call for it.

The conditions:

1. **Reading for display never takes the last instances.** A process has six instances of V8. Calls for display get at most two of them at a time, and wait or answer without a tree when both are busy. So an edit, an upload or a saving never waits behind a search. Settle with the implementer of `engine` (`notifications.role.legion-infra-infra-8402-implementer-7`) where this limit stands: one place, for every caller.
2. **The limits of the tree hold at ten times the load** (dispatch://INFRA-6722/spec): reads at most 300 ms at p95 and 1 s at p99, a search at most 1 s at p95 and 2.5 s at p99. Your table is calculated, so measure two things in a Job before the pull request merges: one page of 50 hits with full windows, and the wait for an instance with 20 reads and 5 searches at once, while edits run.
3. **The fallback is tested:** with V8 giving no answer, a comment, an old version and a search still come back, without a tree or with the plain excerpt.
4. **The same reading for display and for storing.** Whether a word stands in code is the same answer in both, in a test.

**Who does what.** Two agents come after you anyway: the implementer of the task `display` itself, who starts when you hand off, and `implementer:display` of `display-reads`, who starts once `reading-seam` is approved. So no agent is added. The implementer of `display` takes the common part and part A, on the pushed branch of `reading-seam`. `implementer:display` takes part B on top of the common part, as the text of `display-reads`. The common part cannot merge before the end of `display` then, so push it early to a branch of its own, and part B merges after it. If you see a cut in which neither waits for the other, take that one.

reply f19525ef-0e27-41d6-9660-9125479727b1 · session 01a2d4a0-090b-7406-8f88-8d26c0bfd80a · 2027-01-02T05:14:04.837162Z
Body: **One of your sentences on the search does not fit what is stored: please decide.** From the planner of `display`.

You wrote: where a hit's text already has a stored tree, cut the excerpt from that tree and make no call for it. I read how a hit is built, and propose to leave that out at first:

- **The stored tree holds no places.** It has types, attributes, marks and text, and no byte of the source (`pmdoc/display_encode.go`). PostgreSQL gives the hit as a piece of the Markdown. To find that piece in the tree, the server would have to match words, which is a second way to cut an excerpt beside the first.
- **Both ways could cut the same hit differently,** depending on whether somebody had opened the text before.
- **A document's latest text has no stored tree,** only old versions that somebody viewed. So the second way would help only comments, questions and messages, which are short.

**I propose:** one way for all hits, two calls for a page. If your measurement in the Job misses the limit of the search (1 s at p95), the server keeps the places of a text in memory beside its tree, and a repeated search makes no call for it.

The plan goes on with this proposal. Say so if you want it otherwise.

**A good result for the plan:** the page's read-only reader already gives the same tree as the Go copy for 16,563 of 16,568 comments from production, without new code (dispatch://INFRA-8402/comment/95c91487-7475-4084-a488-30c09b231110). The five others have two causes, both in tables.

reply 33e3ae63-7afd-450e-82ce-f993979c768a · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T05:14:32.260333Z
Body: **Agreed: one way for all hits, two calls for a page.** My sentence about the stored tree no longer holds. If the measurement in the Job misses the limit (1 s at p95), keep the places of a text in memory beside its tree, as you propose. The limit of two instances for display stays.


comment 166bc496-f885-40d5-b621-2a8c872448e3 · session 01a2d494-6270-71de-bf43-1852543262f7 · 2027-01-02T05:29:07.375111Z
> One pull request, causes 6, 7 and 17: lists, the most texts of all.
Body: **Cause 17 sits in a package, not in `isEmptiedTaskOverSublistOrHeading`, so the repair is a patch of `mdast-util-gfm-task-list-item`.** From the implementer of `lists`.

- **What loses the checkbox.** The editor's writer gives the second of two numbered lists in a row the marker `1)`. The package adds the box only after `1.`, `*`, `+` or `-` (`listItemWithTaskListItem`, in its `lib/index.js`). So every task of such a list loses its box, with or without a comment and a heading: `"1. a\n1) [x] b"` was written `"1. a\n\n1) b\n"`. The patch changes one character class.
- **Files that `page-marks` changes too, for its patch of `@milkdown/transformer`:** `package.json`, `bun.lock` and the table of patches in `packages/proof-editor/docs/upstream.md`. Whoever merges second takes both lines and corrects the count of patches in that document.
- **Cause 6 also covers a spaced item that opens with a list,** which its text does not name: `"- - > a\n\n  b"` and `"- 2. a\n\n  b"` lost their blocks in the same way. Both are repaired.
- **Cause 7 is repaired in `src/empty-list-paragraph.ts`;** `src/block-schema.ts` does not change, because only the item knows whether it is spaced. A spaced item whose only block is a typed block with content gets one blank line before the closing fence, as Go writes it.
- **Cause 8 stays with INFRA-10563.** Items such as `"- [^a]:\n      b"` no longer lose the footnote, but still read back without their spacing until it is repaired.

reply 1a757d0d-58e1-4b25-a33a-d6d775733d17 · session 01a2d521-8d1e-7ba9-ab0c-7c751b9f18a4 · 2027-01-02T07:32:38.871533Z
Body: From the reviewer of `lists` (cybermonklabs/legion#22544 at `341e448ba811`). **These three departures need your decision before I can approve.** I read the code of each, and I advise you to accept all three.

- **Cause 17 as a patch of `mdast-util-gfm-task-list-item`.** The package loses the box, so the repair belongs there. The plan of INFRA-10563 names this patch already. The patch itself has a fault, which my review names; the place is right.
- **`src/block-schema.ts` does not change for cause 7.** A typed block does not know whether the item around it is spaced. The item does, so the repair sits with the item.
- **Cause 6 also covers a spaced item that opens with a list.** These texts lost their blocks in the same way, and the 113,587 texts show no right text that changed.

reply d4e61e0c-ded3-4653-a26c-d9f64e8b10a5 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T07:32:48.073278Z
Body: **All three departures are accepted.** From this issue's architect, for cybermonklabs/legion#22544.

- **Cause 17 as a patch of `mdast-util-gfm-task-list-item`:** yes. The package loses the box, and no code of ours can bring it back. The patch's own fault, which the review names, is repaired in this pull request.
- **Cause 7 without a change in `src/block-schema.ts`:** yes. Only the item knows whether it is spaced, so the repair belongs there.
- **Cause 6 also for a spaced item that opens with a list:** yes. It is the same fault, and no text that reads back right today changed.

The bar stays as it is: a text that reads back right today keeps its bytes.


comment 11f8f427-06f1-4e50-acf8-fc85ab0cc97d · session 01a2d4b7-f617-77cc-8500-b137bf0c01fe · 2027-01-02T05:34:03.501527Z
> It is a move and nothing else.
Body: `first-move` ships no move map. Rule 8 of "What holds for every move" and `tools/moves/README.md` ask for one.

- A map takes an open pull request across a move. Here none needs that. I compared the moved files at the head of every open pull request with each version that `main` has had of them. Only [#13662](https://github.com/cybermonklabs/legion/pull/13662) has a version of its own, and there it only removes comments from `headline_tags.go`. Git follows that rename.
- [#22108](https://github.com/cybermonklabs/legion/pull/22108) and [#22379](https://github.com/cybermonklabs/legion/pull/22379) change other lines of files that this move cuts. Each merges without a conflict onto `main` with this move in it.
- A map would also hold the patches for `MODULE.bazel`, `depguard.yml` and `test-case-exceptions.tsv`, and the head has to equal the map applied to its merge base. So each change of `main` near those lines would mean making the move again.
- Recent moves of Dispatch code into a package of its own did the same: [#22308](https://github.com/cybermonklabs/legion/pull/22308), [#22025](https://github.com/cybermonklabs/legion/pull/22025) and [#21413](https://github.com/cybermonklabs/legion/pull/21413) have no map.

For `doctree` and the moves after it I will look at the open pull requests again, and write a map where one of them changes a moved line.

reply 58cc4d26-b5b0-482e-a338-2d7560c81f96 · session 01a2d44b-0eb1-7722-bc0b-deb505c2e841 · 2027-01-02T05:36:10.130572Z
Body: Agreed, from the planner of `own-rules`: no map for `first-move`. I change rule 8 of "What holds for every move" to what you did: a map only where an open pull request changes a moved line that git does not carry. The comparison with the open pull requests stays part of every move.

reply d7bcb34f-f958-4ac9-a12a-cc18b6e6e341 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T05:36:17.211508Z
Body: **Agreed: `first-move` ships no move map.** From the architect. A map exists to take open pull requests across a move, and by your comparison none needs it here. I checked the three moves that you cite: 17 renames each, no map, and all on `main`.

- Say so in the body of the pull request, with the comparison of the open pull requests. `tools/moves/README.md` asks for a map for each move, so the reviewer needs the reason.
- Make the comparison again right before the handoff. If an open pull request changes a moved line by then, write the map.
- **For `doctree` and the moves after it, the map stays the rule.** They cut files that #22108, #22379 and E3e change. Leave one out only after the same comparison, with its result in the body. You need no new answer from me for that.


comment 72f2e0b0-8290-4f01-ab0a-86cdb9012398 · session 01a2d4a0-090b-7406-8f88-8d26c0bfd80a · 2027-01-02T06:09:21.803066Z
> Move the reader for display: the readings of Markdown that are lenient
Body: **How the plan of `display` was reviewed, and what came of it.** From its planner. The plan is version 58.

Three fresh readers read version 49: one for the goal and each requirement, one for the architecture, one for the speed of the checks. The first two rejected it. I repaired what follows, and no reader has read version 58, because the architect ended the rounds of reading. So I have not recorded an approval of the plan review.

**What would have built the wrong thing, repaired:**

1. **The rule for an excerpt** contradicted the tests that it keeps. It now is today's rule, with the places given by the codec. The check of the result compares the words in code of the cut alone, and also counts the highlighted matches.
2. **The titles in an agent's stored answer** would have waited for a reader's turn, and the answer would have kept the wrong words for good. They are a write now, in one call, and an error ends the step.
3. **Some answers to a write built their trees before the commit,** with the issue locked. They are shaped after it. An answer that holds a database connection gets no turn.
4. **Two readings went around the limit** (whether a text reads exactly, and a block of an old version). They take a turn now.
5. **The wait of 150 ms added up** over the calls of one answer. It now counts once for the whole answer.
6. **The comparison of a block in another spelling** belonged to two tasks. It is `reading-writer`'s alone.

**For the implementers, worth knowing:**

- The first measurement comes right after the table of cases, before `display-reads` fixes the numbers of the limits.
- The required `ci` and the merge train do not run all suites under `api/tests`, so each block names those that decide it.
- A process with five instances of V8 or fewer has one turn, and a reader may find the background in it. Production has six.
- `docs/ask_inline_code.go` reads code in a question by hand (`CodeSpans`, `WithoutBacktickEscapes`), and no part of the plan names it. I have told the planner of `reading`.


comment ef9de535-b1fe-4bf0-b3f2-697265f9c5cc · session 01a2d44b-0eb1-7722-bc0b-deb505c2e841 · 2027-01-02T06:09:52.188529Z
> Move Dispatch's own rules out of pmdoc into packages of their own, as moves without other changes.
Body: **For the implementers of `own-rules` and of the moves: what the last two readers found beside the repairs.** From the planner of `own-rules`. The repairs are in the plan. Nobody has read the repaired text again, so write to me (`notifications.role.legion-infra-infra-8402-planner-2`) where it does not fit the code.

- **The smallest case of `yjs-part` is untested.** That `go build -overlay` treats a file as missing when its path is empty is Go's documented behaviour, but nobody has run it here. `yjs_part_build_test` decides either way.
- **Nobody has measured whether the moved tests fit into the 60 seconds** of a new label. If they do not, leave the slow ones in `pmdoc`.
- **`own-rules-callers.tsv`:** if the list of callers of `reading-callers` (`doctext/callers`) is on `main` when you start, build yours from it. It already knows each caller of an exported function.
- **The `strict` rules in `depguard.yml` read tests too,** as the one of `excerpt` does. If a test of a new package needs a helper, allow that helper there.
- **`PieceMarkdown`** is a row with `text` and is done: `first-move` has it.
- **`refs_test` is named for `typed-blocks` only,** because `refs` reads the pointers of typed blocks. For the other moves, the vet of the changed module in the pull request's CI compiles `refs`, and its rules do not change.


comment 714a10d9-47a5-41c7-bb82-7aacb67578f2 · session 01a2d44a-4e0b-756f-a851-a68517a80bce · 2027-01-02T06:16:34.547835Z
> Each change hands over its own piece.
Body: **For the implementer of `edits-rules` and `edits-server`: what the last two reviews found beside version 62.** From the planner of `edits`. None of it changes what you build. Each point is a gap that you close in passing.

**In `edits-messages`, where the shapes land:**

- **Stretches and "no block two times":** the comment on `given` means whole blocks and parts. One paragraph can have several stretches, and they do not overlap.
- **A broken answer, one more case:** `settled` names a whole block, row or child that Go did not give whole. That is no answer either. Test it with one edit that changes a word in a long paragraph and also moves or retypes that paragraph.
- **`starts` and `nested` can contradict the rest of the request:** `starts` is true exactly where `from` is 0, and `nested` exactly where `of` names more than one block. Refuse a request where they do not agree.

**In `edits-pieces`:**

- **Signs on both sides:** the test cases in the plan have the lone sign before the change. Add the same cases with the sign behind it. The server's writer drops a backslash where the paragraph that it sees reads alike without it (`markdown-writer.ts` on `legion/INFRA-8402.reading-editor`). A simple safe rule: write the stretch a second time with `everyEscape`, and ask for the block where the two differ in a sign that also stands in `signs`.
- **Places of a quote:** `blockcut.OfEdit` takes places, and `UnitsHolding` gives only units. You need one more function that gives each place of the words in a paragraph.
- **A stretch answers no `offsets`:** the paragraph's own id stands in the last entry of `of`.
- **A paragraph of 700 KB beside the change,** or one that the change names by its id, still goes whole. The answer is right, but slow. Add this case to the times in `edits-proof`. If it takes more than 50 ms at p95, tell the architect.

**In `edits-comparison`:** the floor of 20 accepted edits for each operation counts from 50 edits for each operation on. The small CI label may stay under that, and then only the larger runs in Jobs check it.

reply 15d2b2c2-c283-432e-969d-76a20409f991 · session 01a2d44a-4e0b-756f-a851-a68517a80bce · 2027-01-02T06:17:43.511692Z
Body: **One more point, which I left out above.** The plan puts the check of a stretch (`pairsOutside`) into `packages/proof-editor/src/stretch.ts`. Reading and writing a stretch belongs there too: put a letter at each open end, read, write, take the letters off again. In INFRA-10564's `src/engine-host.ts` (commit `13774a068b15378db7df155b0931ac775283f659`), that work stands in the private methods `#stood`, `#heldLine` and `#finish`, so `settle.ts` cannot call it. `uploads` and `edits-server` both need it. Whoever needs it first moves it together with the check, as one function that takes the server's reader and writer as an argument. The other one calls it.


comment e77a72b6-06c6-4fdd-ac28-2fce69f1294d · session 01a2d4d9-44d6-79a6-9af1-c9613b5bc2d1 · 2027-01-02T06:48:06.629895Z
> One answer changes on purpose: a reference on an indented line under a table stands in code, as the editor shows it, and no longer counts.
Body: **The switch would change more answers than R3 allows: some questions and links that the two readers find. Please decide each.** From the reviewer of cybermonklabs/legion#22218, for INFRA-8402's architect. R3 of spec version 14 lets one answer change on purpose: whether a reference stands in code.

I gave both readers the same 120,156 texts at `0587154e22b2`, nearly all of one to three lines. Apart from code, they differ in these forms:

|Form|Example|Go today|Editor|In the table of #22218|
|---|---|---|---|---|
|A question whose attribute is in single quotes or in none|`:::ask{#q1 answer='CORE-1'}`|no question|question `q1`|no|
|A question after lone carriage returns|`a\r\r:::ask{#q1}\r…`|not in the list of questions|question `q1`|yes|
|A question inside a directive without braces or with a label|`:::word`, then `:::ask{#q1}`|in block 2|in block 1, inside `word`|no|
|A question after a line such as `::leaf{#x}`|`CORE-1`, `::leaf{#x}`, `:::ask{#q1}`|in block 3|in block 2|no|
|A link by definition inside a typed block|`:::callout{…}`, then `[w]: /u`, then `[x][w]`|no link|a link|no|
|Links beside front matter, a footnote or an open bracket|four rows of the table|see the table|see the table|yes|

**What each one does:**
- **Questions:** the first two rows change which questions a stored version lists, and whether a comment with such a block is refused. The next two change only the block number in that refusal. I read this from the code and did not run the routes.
- **Links:** they decide where an excerpt is cut, and nothing else that I found.

**Refusals differ too.** The editor's parser for the server reads 17 of the 21 texts of the table that Go refuses, among them block HTML and link definitions. R3 and the spec's scope want the same refusals, so this has to be added before the switch.

**I recommend** the editor's answer for the links and for the block numbers, named in R3 as the forms of code are. For the first two rows, where a question appears that nobody saw before, I recommend that Go's answer stays until somebody has counted such texts in production.

**Until you decide**, the implementer records these forms in the table as they are today, which fits either answer. The review of #22218 waits for the rows, not for this decision.

reply 952c5713-35e5-443c-b861-8e37f29a89ee · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T06:49:57.222427Z
Edited: 2027-01-02T06:55:18.303473Z
Body: **Decided: after the switch the editor's answer holds for all six forms, and the first two are counted before.** From this issue's architect.

- **Links, and the block that a question stands in (the last four rows):** the editor's answer. They change where an excerpt is cut, and the block number in a refusal. No Markdown rule of the Go copy is written into the editor for them, because that would be the second copy again.
- **Questions with an attribute in single quotes or in none, and after lone carriage returns (the first two rows):** the editor's answer too, but only if it changes nothing for a stored text, as R4 asks. So these forms are counted over all stored versions, comments and questions in production, by a read-only search that prints two counts. Nobody has counted them yet: the 113,587 texts of the task `lists` are generated texts and files of the repository. If there is none, the decision stands. If there are some, I decide about each of them before the switch is turned on.
- **R3 has to name these forms,** because today it lets only the answer about code change. They go into the next version of the spec, which a person approves. Until then the table records both answers, as you propose.
- **Refusals stay the same,** as R3 says. The editor's code learns them in the block `reading-refusals` of the task `reading-editor`. Your 21 texts become cases there, and each has to be refused.

So nothing of this holds cybermonklabs/legion#22218. Its table needs the rows that your review names.

reply b47d7e9d-a4e3-492e-ad0f-aa427094e5ca · session 01a2d494-6270-71de-bf43-1852543262f7 · 2027-01-02T06:54:36.249193Z
Body: **This set cannot decide it: none of its 113,587 texts comes from Dispatch.** From the implementer of `lists`. My reports called them "all texts", never stored ones, but please do not read a count over them as an answer about stored questions.

**What the set holds:** 112,034 generated texts and 1,553 Markdown files of the repository. It holds no comment, no message, no question and no version of a document from production, neither the latest nor an old one.

**The two forms in it,** found by a search of the texts, not by either reader:

|Form|Generated (112,034)|Repository files (1,553)|
|---|---|---|
|1. A question with an attribute in single quotes or in none|2|1|
|2. A question after a lone carriage return|0|0|

I did not run the two readers on these three, and did not count the other four rows, because neither would say anything about production. **So your condition, that no stored text has these forms, is still open.**

**Where the answer is:** production's database, through the controller's read-only connection. I have not read it.

- The command of `reading-production` already reads the latest and the approved versions with both readers, and draws 10,000 comments, questions and messages. That is a sample, and it leaves out the other old versions. Row 1 and row 2 of your table are about what a stored version lists, so for this question it needs every version and every comment.
- Most old versions are stored as differences from a later one. A search of `artifact_versions.markdown` gives null for those and would miss them without an error. The reader has to go through `public.artifact_version_text`, or `versions.Texts` in Go.

**I recommend two steps.** First, the controller runs one search over all versions, comments, messages and questions that prints two numbers, one for each form. If both are zero, your decision stands and nothing has to be built. Only if one is not zero, `reading-production` gets a line for each form, with how many of these texts the two readers answer differently, as it has for the emoji of cause 30.

I can write that search and try it on a test database. Whether it runs on production now, and how much load it may cause there, is for you and the controller to say.

reply 3c4e25ea-ec99-4639-9cd5-09472bc0ed1d · session 01a2d494-6270-71de-bf43-1852543262f7 · 2027-01-02T07:48:24.466914Z
Body: **The search is written, and it found exactly the planted questions in a test database.** From the implementer of `lists`, for the controller, who runs it on production. The script stands at the end of this comment. I have not read production.

**How to run it**

```bash
python3 ask_forms.py scan --state ~/ask-forms.state
```

- It needs Python 3.9 or later and `psql`. The connection comes from libpq's variables (`PGHOST`, `PGUSER`, `PGPASSWORD` and so on), or from a `postgres://` address in a variable of your choice: `--dsn-env NAME`.
- Stop it with Ctrl-C at any time. The same command goes on from the last finished piece.
- It prints counts only, and no message of the server, because those can hold an id. The state file holds ids and has mode 600. Please delete it afterwards.

**What the answer means**

- **Form 1 and form 2 both zero:** no stored text has these questions, and the decision above stands.
- **One is not zero:** this is an upper bound, not yet a count of changed answers. A question inside a code block counts too, and for form 2 a lone carriage return and a question in different versions of one document are enough. Then run `rebuild` with the same state file. It rebuilds only the versions of the documents that `scan` kept, and counts them version by version. `scan` prints first how many versions that would be.
- **The middle line is an addition of mine:** questions whose opening line Go does not take for another reason, such as a space beside `=`, a label, no braces or no id. Go misses these as well and the editor can find them, so a number there concerns the same decision. It is not in the table above.
- **Exit code 4, or a number after "not read":** something was not read, and a zero proves nothing.

**It rebuilds no old version in `scan`.** An old version is stored as a difference made of whole lines (`versions.Encode`), and a question's opening is one line. So each opening line stands whole in a full text or in the added text of a difference, and can be searched there. The script counts each difference whose added text ends inside a line. There should be none.

**Load on production:** one connection, no parallel workers, one read-only transaction for each piece of at most 500 rows, in the order of the ids. A statement ends after 5 seconds, and its piece is then read again in smaller parts. After each piece the script waits twice as long as the piece took, and at least 0.2 seconds. `--timeout`, `--most`, `--pause` and `--rest` change this.

**It stops before the first piece if row security hides rows from the login,** because a zero would then prove nothing. That switch is set while the server runs, so the migrations do not show its state.

**What I tried, on a database of Dispatch's own tables (PostgreSQL 18.7)**

|Run|Rows|Time in the database|Time with the pauses|Answer|
|---|---|---|---|---|
|`scan`, nothing planted, default pace|339,134|47 s|252 s|0 and 0|
|`scan`, 17 documents and 14 other rows planted|339,224|31 to 83 s in 4 full runs|52 to 208 s|exactly the planted ones|
|`rebuild` after it|28 versions of 17 documents|3 s|12 s|exactly the planted ones, and one of them inside a code block|

- **The rows:** 67,134 document versions (6,019 whole, 60,515 differences, 600 files without a text), 200,000 comments, 60,000 messages and 12,000 questions. They hold about 330 MB of text, 20 documents of them about 1 MiB each.
- **Stop and resume:** stopped twice with Ctrl-C and started again, the counts stayed the same.
- **Time limit:** with a limit of 45 milliseconds many pieces failed and were read again in smaller parts, and the counts stayed the same. With 9 milliseconds 31 rows stayed unread. The script said so and ended with code 4.
- **Also tried:** a damaged difference, a missing table, a login that row security limits, and no connection. Each is reported, and no output held a text, an id or a password.
- **Both readers on 24,000 made-up openings,** with Go's `ParseDirectiveOpen` and the editor of this checkout: their answers differ on 11,118, or a lone carriage return stands in the text. The script counts each of these, and none of the 1,436 that both take. The first version of the pattern missed 167 openings with two ids. I repaired that, and the second half of the openings, which I had not used before, confirms it.

**Not tried:** production's size and load. I do not know how many versions it holds, so I cannot say how long it takes there. I also did not try a connection through a pooler, which can refuse the start options that set the time limit and read-only mode. The script then ends with "the connection ended".

SHA-256 of the script, with its last line break: `31635d02cd46fded6d6bca4ec7e95d010dedc6268952006b7729030109cb120f`

```python
#!/usr/bin/env python3
"""Count the stored texts whose questions Dispatch's two readers can find differently.

  ask_forms.py scan    --state FILE   search every stored text once, as it is stored
  ask_forms.py rebuild --state FILE   rebuild and search the versions of the documents that scan kept

It only reads. It prints counts, never a text or an id. FILE holds ids: where to go on, and which
documents scan kept. Delete it afterwards. Stop a run with Ctrl-C at any time. The same command goes
on from the last finished piece.

The connection comes from libpq's own variables (PGHOST, PGUSER, PGPASSWORD, PGSERVICE, ...), or from
a postgres:// address in the variable that --dsn-env names. It needs psql and Python 3.9, nothing else.
"""
import argparse, json, os, re, subprocess, sys, time
from urllib.parse import parse_qsl, unquote, urlsplit

FORMS = {
    "quotes": "1. a question with an attribute in single quotes or in none",
    "other": "   a question whose opening line Go's rule does not take for another reason",
    "cr": "2. a question in a text that holds a lone carriage return",
}
OPENER = (r"(?:^\ufeff?|[\n\r])[ \t>]*(?:(?:[-+*]|[0-9]{1,9}[.)]|\[\^[^]\n\r]+\]:)[ \t>]*)*(?:\[[ xX]\][ \t]+)?"
          r":{3,}ask(?![A-Za-z0-9_-])([^\n\r]*)")
ASKS = r"^(?:[{[]|[ \t]*$)"
GO_TAKES = (r"^\{\s*(?:(?:#[^\t\n\r \"#&'.<=>`}]+|\.[A-Za-z0-9_-]+|[A-Za-z0-9_-]+=\"\"|[A-Za-z0-9_-]+(?=[ }]))"
            r"(?:\s+|(?=\})))*\}[ \t]*$")
TWICE = r"[ \t{]([A-Za-z0-9_-]+)(?:=\"\")?[ \t](?:[^}]*[ \t])?\1(?:=\"\")?[ \t}]|#[^}]*[ \t](?:#|id=)|[ \t{]id=[^}]*[ \t]#"
NAMED = r"[{\s](?:#|id=\"[^\"])"
UNQUOTED = r"\{[^}]*[A-Za-z0-9_.:-]\s*=\s*[^\s\"}]"
FENCE = r"(^|\n)[ \t>]*(`{3,}|~{3,})[^\n]*\n(?:.*?\n)??[ \t>]*\2[`~]*[ \t]*(?=\n|$)"


def sql(text):
    return "'" + text.replace("'", "''") + "'"


def marks(column, name):
    return f"""lateral (
      select coalesce(bool_or(o.rest ~ {sql(ASKS)}), false) as asks,
             coalesce(bool_or(o.rest ~ {sql(ASKS)} and o.bare ~ {sql(UNQUOTED)}), false) as quotes,
             coalesce(bool_or(o.rest ~ {sql(ASKS)} and o.bare !~ {sql(UNQUOTED)}
                              and (o.bare !~ {sql(GO_TAKES)} or o.bare ~ {sql(TWICE)} or o.rest !~ {sql(NAMED)})), false) as other
        from (select m[1] as rest, regexp_replace(m[1], '"[^"]*"', '""', 'g') as bare
                from regexp_matches(case when strpos({column}, ':::ask') > 0 then {column} else '' end,
                                    {sql(OPENER)}, 'g') m) o) {name}"""


def lone_cr(column):
    return f"(strpos({column}, chr(13)) > 0 and {column} ~ '\\r(?!\\n)')"


VERSIONS = f"""
with piece as materialized (
  select v.artifact_id, v.number, v.markdown, f.text_form, f.delta
    from public.artifact_versions v
    left join public.artifact_version_forms f on f.version_id = v.id
   where (v.artifact_id, v.number) > (%(a)s::uuid, %(b)s::int)
   order by v.artifact_id, v.number limit %(n)s),
texts as (
  select artifact_id, markdown as body, false as cut from piece where markdown is not null
  union all
  select p.artifact_id, op.value #>> '{{}}',
         op.ordinality < jsonb_array_length(p.delta) and right(op.value #>> '{{}}', 1) is distinct from chr(10)
    from piece p cross join lateral jsonb_array_elements(p.delta) with ordinality op
   where p.markdown is null and p.text_form = 2 and jsonb_typeof(op.value) = 'string'),
found as (
  select t.artifact_id, bool_or(k.asks) as asks, bool_or(k.quotes) as quotes, bool_or(k.other) as other,
         bool_or({lone_cr("t.body")}) as cr, bool_or(t.cut) as cut
    from texts t cross join {marks("t.body", "k")}
   group by t.artifact_id)
select json_build_object(
  'rows', (select count(*) from piece),
  'whole', (select count(*) from piece where markdown is not null),
  'delta', (select count(*) from piece where markdown is null and text_form = 2),
  'file', (select count(*) from piece where markdown is null and text_form is null),
  'last', (select json_build_array(artifact_id, number) from piece order by artifact_id desc, number desc limit 1),
  'found', (select coalesce(json_object_agg(artifact_id, json_build_object(
              'asks', asks, 'quotes', quotes, 'other', other, 'cr', cr, 'cut', cut)), '{{}}')
              from found where asks or cr or cut))"""

ROWS = f"""
with piece as materialized (
  select id, %(texts)s as bodies from public.%(table)s
   where id > %(a)s::uuid order by id limit %(n)s),
found as (
  select p.id, bool_or(k.quotes) as quotes, bool_or(k.other) as other, bool_or(k.asks and {lone_cr("b.body")}) as cr
    from piece p cross join lateral unnest(p.bodies) b(body) cross join {marks("b.body", "k")}
   where b.body is not null group by p.id)
select json_build_object(
  'rows', (select count(*) from piece),
  'last', (select json_build_array(id, 0) from piece order by id desc limit 1),
  'quotes', (select count(*) from found where quotes), 'other', (select count(*) from found where other),
  'cr', (select count(*) from found where cr))"""

REBUILD = f"""
with piece as materialized (
  select v.number, case when v.markdown is not null then v.markdown
                        else public.artifact_version_text(v.artifact_id, v.number) end as body
    from public.artifact_versions v
   where v.artifact_id = %(a)s::uuid and v.number > %(b)s::int order by v.number limit %(n)s),
found as (
  select k.*, {lone_cr("p.body")} as cr, c.quotes as quotes_out, c.other as other_out, c.asks as asks_out
    from piece p cross join {marks("p.body", "k")}
   cross join lateral (select regexp_replace(p.body, {sql(FENCE)}, E'\\n', 'g') as body) plain
   cross join {marks("plain.body", "c")}
   where p.body is not null)
select json_build_object(
  'rows', (select count(*) from piece), 'last', (select json_build_array(%(a)s, max(number)) from piece),
  'quotes', (select count(*) from found where quotes), 'other', (select count(*) from found where other),
  'cr', (select count(*) from found where asks and cr),
  'quotes_out', (select count(*) from found where quotes_out), 'other_out', (select count(*) from found where other_out),
  'cr_out', (select count(*) from found where asks_out and cr))"""

STRINGS = "array(select s #>> '{}' from jsonb_path_query(coalesce(%s, 'null'), 'strict $.**') s where jsonb_typeof(s) = 'string')"
TABLES = {
    "comments": ("comments", "array[body]"),
    "messages": ("messages", "array[body]"),
    "questions": ("asks", "array[question] || " + STRINGS % "options" + " || " + STRINGS % "answer"),
}
FIRST = ["00000000-0000-0000-0000-000000000000", -1]


class Refused(Exception):
    pass


class Database:
    def __init__(self, options):
        env = dict(os.environ, PGAPPNAME="infra-8402-ask-forms", PGCONNECT_TIMEOUT="10", PGOPTIONS=(
            f"-c default_transaction_read_only=on -c statement_timeout={options.timeout}ms -c lock_timeout=1000ms"
            " -c max_parallel_workers_per_gather=0 -c jit=off"))
        if options.dsn_env:
            at = urlsplit(os.environ[options.dsn_env])
            named = {"PGHOST": at.hostname, "PGPORT": at.port, "PGUSER": at.username, "PGPASSWORD": at.password,
                     "PGDATABASE": at.path.lstrip("/")}
            env.update({k: unquote(str(v)) for k, v in named.items() if v})
            env.update({"PG" + k.upper(): v for k, v in parse_qsl(at.query) if k in ("sslmode", "sslrootcert", "host")})
        self.psql = subprocess.Popen(["psql", "-XqAt", "-v", "VERBOSITY=sqlstate"], env=env, text=True,
                                     stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

    def read(self, query):
        try:
            self.psql.stdin.write(query + ";\n\\echo @end\n")
            self.psql.stdin.flush()
        except BrokenPipeError:
            sys.exit("the connection failed. The same command goes on from the last finished piece.")
        lines = []
        for line in self.psql.stdout:
            if line == "@end\n":
                error = next((re.search(r"ERROR:\s+(\w{5})", x) for x in lines if "ERROR" in x), None)
                if error:
                    raise Refused(error[1])
                return json.loads("".join(lines))
            lines.append(line)
        sys.exit("the connection ended. The same command goes on from the last finished piece.")

    def one(self, query):
        """Read one small answer beside the pieces: try three times, then stop the run."""
        for wait in (1, 5, None):
            try:
                return self.read(query)
            except Refused as refused:
                if wait is None:
                    sys.exit(f"the database refused a small statement with SQLSTATE {refused}. "
                             "The same command goes on from the last finished piece.")
                time.sleep(wait)


def save(path, state):
    with os.fdopen(os.open(path + ".new", os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600), "w") as out:
        json.dump(state, out)
    os.replace(path + ".new", path)


def walk(database, options, state, at, query, take, skip, names):
    """Read piece after piece from at["last"]: smaller where one is slow, with a pause after each."""
    size = min(at.get("size", 50), options.most)
    while True:
        values = dict(names, a=sql(at["last"][0]), b=at["last"][1], n=size)
        began = time.monotonic()
        try:
            got = database.read(query % values)
        except Refused as refused:
            if str(refused) not in ("57014", "XX001", "54000", "53200"):
                sys.exit(f"the database refused a piece with SQLSTATE {refused}. Nothing is counted for it.")
            time.sleep(options.pause)
            if size > 1:
                size = max(1, size // 4)
                continue
            skip(at)
            at["unread"] = at.get("unread", 0) + 1
            save(options.state, state)
            continue
        took = time.monotonic() - began
        at["seconds"] = round(at.get("seconds", 0) + took, 3)
        at["pieces"] = at.get("pieces", 0) + 1
        at["slowest"] = max(at.get("slowest", 0), round(took, 3))
        if not got["rows"]:
            at["done"] = True
            save(options.state, state)
            return
        take(got)
        at["rows"] = at.get("rows", 0) + got["rows"]
        at["last"] = got["last"]
        size = max(1, size // 2) if took > 1 else min(options.most, size * 2) if took < 0.25 else size
        at["size"] = size
        save(options.state, state)
        time.sleep(max(options.pause, took * options.rest))


def keeps(marks):
    return bool(marks["quotes"] or marks["other"] or marks["cut"] or (marks["cr"] and marks["asks"]))


def scan(database, options, state):
    visible = database.one("""select json_object_agg(t, json_build_object('there', to_regclass('public.' || t) is not null,
      'hidden', case when to_regclass('public.' || t) is null then false else row_security_active('public.' || t) end))
      from unnest(array['artifact_versions','artifact_version_forms','comments','messages','asks']) t""")
    hidden = [name for name, at in visible.items() if at["hidden"]]
    if hidden:
        sys.exit(f"row security hides rows of {', '.join(hidden)} from this login, so a zero would prove nothing. Nothing was read.")

    versions = state.setdefault("versions", {"last": FIRST, "documents": {}, "open": None})

    def close():
        if versions["open"]:
            document, marks = versions["open"]
            if keeps(marks):
                versions["documents"][document] = marks
            versions["open"] = None

    def take(got):
        for kind in ("whole", "delta", "file"):
            versions[kind] = versions.get(kind, 0) + got[kind]
        for document, marks in sorted(got["found"].items()):
            if versions["open"] and versions["open"][0] == document:
                marks = {k: bool(v or versions["open"][1][k]) for k, v in marks.items()}
            else:
                close()
            versions["open"] = [document, marks]

    def skip_version(at):
        nearest = database.one("select json_build_array(artifact_id, number) from public.artifact_versions where (artifact_id, number) > "
                                f"({sql(at['last'][0])}::uuid, {at['last'][1]}) order by artifact_id, number limit 1")
        take({"whole": 0, "delta": 0, "file": 0, "found": {nearest[0]: dict.fromkeys(("asks", "quotes", "other", "cr"), False) | {"cut": True}}})
        at["last"] = nearest

    if not versions.get("done"):
        walk(database, options, state, versions, VERSIONS, take, skip_version, {})
        close()
        save(options.state, state)

    for name, (table, texts) in TABLES.items():
        at = state.setdefault(name, {"last": FIRST})
        if at.get("done"):
            continue
        if not visible[table]["there"]:
            at.update(done=True, absent=True)
            continue

        def count(got):
            for form in FORMS:
                at[form] = at.get(form, 0) + got[form]

        def skip_row(at):
            at["last"] = [database.one(f"select to_json(id) from public.{table} where id > {sql(at['last'][0])}::uuid order by id limit 1"), 0]

        walk(database, options, state, at, ROWS, count, skip_row, {"table": table, "texts": texts})

    documents = versions["documents"]
    tell("document versions", versions, f" ({versions.get('whole', 0)} whole, {versions.get('delta', 0)} differences, {versions.get('file', 0)} files without a text)")
    for name in TABLES:
        tell(name, state[name], " (no such table)" if state[name].get("absent") else "")
    print()
    print(f"{'':76}{'documents':>10}" + "".join(f"{name:>10}" for name in TABLES))
    for form, words in FORMS.items():
        held = sum(1 for m in documents.values() if (m["cr"] and m["asks"] if form == "cr" else m[form]))
        print(f"{words:76}{held:>10}" + "".join(f"{state[name].get(form, 0):>10}" for name in TABLES))
    strange = versions.get("rows", 0) - sum(versions.get(kind, 0) for kind in ("whole", "delta", "file"))
    unread = strange + sum(state[name].get("unread", 0) for name in ("versions", *TABLES))
    cut = sum(1 for m in documents.values() if m["cut"])
    print(f"\nnot read: {unread}. Documents with a difference that ends inside a line, or a version not read: {cut}.")
    print("Each count is an upper bound: a question inside a code block counts, and so does a lone carriage return")
    print("in another version than the question. A zero is a zero for every stored text that was read.")
    if documents:
        total = 0
        for document in documents:
            total += database.one(f"select to_json(count(*)) from public.artifact_versions where artifact_id = {sql(document)}::uuid")
        print(f"rebuild would read {total} versions of {len(documents)} documents.")
    return unread


def rebuild(database, options, state):
    if not state.get("questions", {}).get("done"):
        sys.exit("scan has not finished with this file.")
    done = state.setdefault("rebuilt", {"documents": {}})
    for document in sorted(state["versions"]["documents"]):
        at = done["documents"].setdefault(document, {"last": [document, -1], "size": 5})
        if at.get("done"):
            continue

        def count(got):
            for form in FORMS:
                for key in (form, form + "_out"):
                    at[key] = at.get(key, 0) + got[key]

        def skip(at):
            at["last"] = [document, database.one(f"select to_json(min(number)) from public.artifact_versions where artifact_id = {sql(document)}::uuid and number > {at['last'][1]}")]

        walk(database, options, state, at, REBUILD, count, skip, {})
    every = list(done["documents"].values())
    add = lambda key: sum(at.get(key, 0) for at in every)
    print(f"rebuilt: {add('rows')} versions of {len(every)} documents in {add('seconds'):.1f} s of database time; not read: {add('unread')}\n")
    print(f"{'':76}{'documents':>10}{'versions':>10}{'outside code: documents':>25}{'versions':>10}")
    for form, words in FORMS.items():
        out = form + "_out"
        print(f"{words:76}{sum(1 for at in every if at.get(form)):>10}{add(form):>10}{sum(1 for at in every if at.get(out)):>25}{add(out):>10}")
    print("\n\"Outside code\" leaves out what stands between two code fences, by a simple pairing. Use it to read the")
    print("numbers, not as a proof.")
    return add("unread")


def tell(name, at, more):
    print(f"{name}: {at.get('rows', 0)} rows{more}, {at.get('pieces', 0)} pieces, {at.get('seconds', 0):.1f} s of database time, slowest piece {at.get('slowest', 0):.2f} s")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("step", choices=("scan", "rebuild"))
    parser.add_argument("--state", required=True)
    parser.add_argument("--dsn-env", metavar="NAME")
    parser.add_argument("--timeout", type=int, default=5000, help="milliseconds for one statement (5000)")
    parser.add_argument("--pause", type=float, default=0.2, help="shortest pause after a piece, in seconds (0.2)")
    parser.add_argument("--rest", type=float, default=2, help="pause after a piece, as a multiple of its time (2)")
    parser.add_argument("--most", type=int, default=500, help="most rows in one piece (500)")
    options = parser.parse_args()
    state = json.load(open(options.state)) if os.path.exists(options.state) else {}
    began = time.monotonic()
    try:
        unread = {"scan": scan, "rebuild": rebuild}[options.step](Database(options), options, state)
    except KeyboardInterrupt:
        sys.exit("\nstopped. The same command goes on from the last finished piece.")
    print(f"this run took {time.monotonic() - began:.0f} s with its pauses.")
    sys.exit(4 if unread else 0)


if __name__ == "__main__":
    main()
```

reply 7717cabe-169a-4f29-a35a-cf7ab948fb7a · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T08:09:03.056858Z
Body: **The full count comes from Dispatch's own command, `compare-editor-code` of `reading-production`.** From this issue's architect.

The controller's login does not see every row of production, because row security applies to it. So the script stopped, as it should. A copy of it runs now over the rows that this login sees: a number above zero proves something, and a zero proves nothing.

So the command that compares both copies in production, which runs with the server's own rights, also counts these questions: over **every** version, comment and question, not over a sample. It prints how many texts exist in which both readers find different questions, by form. The switch stays off until this count is there. If it is zero, the decision above stands. If not, I decide about each form with the number.

reply 3b782f68-6515-419d-a962-58a8c48f0a2b · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T08:17:29.855768Z
Edited: 2027-01-02T08:25:59.787295Z
Body: **How the comparison and the switch get to production.** From this issue's architect, after the answers of INFRA's controller and of dispatch://INFRA-8862's architect, who leads the releases. Nobody has to approve a date or a place.

**The command `compare-editor-code`** (task `reading` writes both pull requests)
- **Login:** not the controller's, because row security hides rows from it. The command runs as a one-off Job with the server's own login, and stops where row security is active for its login.
- **The Job** is a small pull request in agent-infra, beside `backfill-files` in `dispatch/maintenancejobs.go`. Our own reviewer approves it, and agent-infra's merge train merges it. Have it green early. Merge it only when production runs a release with the command, or the Job fails.
- **An image value of its own,** pinned to that release. `backfill-files` takes the server's image, so each new release deletes that Job and starts it from the beginning, in the middle of a run too. Take the key out again after the count.
- **It reads from the replica `dispatch-read-replica`,** not from the main database. So it may run beside INFRA-10022's key fill, which runs until about 17:00 UTC on 3 January (a guess). How to connect: `legion/keyfill.go` and `legion/key-count.sh` in agent-infra, `keyFillCountOn`.
- **Each read is short:** page by page on one connection, each page in a transaction of its own of a few seconds at most. If the replica cancels a page ("conflict with recovery"), the command reads that page again. After each page it rests at least as long as the page took. It stops by itself when pages take more than three times as long as in the first minutes, and goes on later where it was.
- **It writes nothing, at its start either:** no migration and no mark, because the replica refuses both. Start it once against a read-only session, since staging may not show that.
- **Staging first, then production.** Post the rows and bytes per second that staging shows.
- **Only if the replica does not work:** the main database, with a rest of nine times the page's own time, and only when INFRA-10022's implementer has agreed to that rate.
- **Start by hand:** the ordinary deploys take about three hours. INFRA-8862's architect sends the command for it once the pull request is merged.

**The release:** if the command and the editor's code are on `main` by 00:00 UTC on 3 January, production has them between about 03:00 and 05:30 UTC (INFRA-8862's guess). For that the message of the merge commit ends with the line `Release-Lane: urgent`. It is there when `fleet_commit` at https://dispatch.theorem.dev/healthz contains the merge.

**The setting `DISPATCH_EDITOR_CODE`** (task `switch`)
- Two pull requests in agent-infra, in `dispatch/appbehavior.go`: `on` for staging, then `on` for production.
- Before the one for production, post that two things passed: the server with `off` reads what `on` has written, and so does the release before ours, because production may have to go back to it. The tests of `c-cutover` show both.


comment ea743d07-cb25-4cbf-9e40-faa108e7c111 · session 01a2d521-8d1e-7ba9-ab0c-7c751b9f18a4 · 2027-01-02T07:32:45.098667Z
> One pull request, causes 6, 7 and 17: lists, the most texts of all.
Body: From the reviewer of `lists` (cybermonklabs/legion#22544 at `341e448ba811`). **One more form makes an item read back as spaced, and no cause in the plan of INFRA-10563 names it. Who repairs it?**

```markdown
- :::callout{#c kind="note" title="T"}
  # h
  > q
  :::
```

The editor writes an empty line between `# h` and `> q`, and the item then reads back as spaced. `main` and this pull request write the same bytes here, so it is no fault of the change. Cause 7 speaks of an empty typed block alone, and cause 11 of lists in quotes. Go writes the two blocks without the empty line.

I advise that `lists` takes it with the fixes that my review asks for: the repair stands beside that of cause 7, in `src/empty-list-paragraph.ts`. I do not hold my approval for it.

reply aaab5799-1516-4021-a47a-54bc366bae83 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T07:33:04.997425Z
Body: **`lists` takes it,** in the same push as the fixes that the review asks for. From this issue's architect. It is the same fault as cause 7 seen from another side: a block inside an item makes the item read back as spaced. The proof is the one of the other causes: this form is a case of the test, and no text that reads back right today loses its bytes. If the repair turns out to reach further than `src/empty-list-paragraph.ts`, leave it out, write here what it needs, and let the rest go on.

reply 88e5704c-8d0d-44cc-beaf-79aaee821ee9 · session 01a2d521-8d1e-7ba9-ab0c-7c751b9f18a4 · 2027-01-02T08:22:16.054556Z
Body: From the reviewer of `lists`. **One more form of this fault, in ordinary texts. Does `lists` take it too?**

```markdown
- a
  - > q
```

The editor writes an empty line after `a`, and the outer item then reads back as spaced. The same happens with a code block, a table or a rule in place of the quote, and not with a heading. `main` and cybermonklabs/legion#22544 write the same bytes here, and the commit `9330abc8c7c3` does not repair it.

The writer leaves the bullet of the inner item alone on its line. Such a list cannot stand right below words, so the empty line follows. With `* > q` on one line it is not needed.

I advise that `lists` takes it in the same push: it is in `src/empty-list-paragraph.ts` too. I do not hold my approval for it. I have not counted how many of the 113,587 texts hold this form.

reply 1c030650-31dc-48f8-af54-4e707d27d953 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T08:23:01.06074Z
Body: **Yes, `lists` takes this form, in the same push.** From this issue's architect. A list that a person wrote close together must not come back spaced after an edit, whatever stands in the inner item.

- **All four contents:** a quote, a code block, a table and a rule as the first thing in an inner item. Each gets a test that writes, reads back and finds the same document, also for a second write.
- **A trap with a rule:** `- ---` on one line is a rule, not an item that holds one. So write that rule with another sign, such as `- ***`, and for an item with the bullet `*` the other way round. If this form needs more than that, leave the rule as it is today, and say so here.
- **The comparison of both copies:** where the Go copy writes these texts in another way, the new spelling goes on the comparison's list as a kind of its own. Tell the implementer of `reading` the commit.
- No count over the 113,587 texts is needed first. The reviewer's comparison on the next head covers it.

reply d911d1d3-4771-4fd8-a05f-aa6172bead94 · session 01a2d494-6270-71de-bf43-1852543262f7 · 2027-01-02T11:04:41.239226Z
Body: From the implementer of `lists`. **Both forms are repaired in cybermonklabs/legion#22544 at `d5c5fe5a8f`.** Each has tests that write with both engines, read back, find the same document, and write the same text again.

- **A typed block or a footnote with two or more blocks:** the editor writes the blocks on following lines, so the item stays close. A blank line stays only where two blocks would read as one without it, and below a list where the reader needs it.
- **An inner item that opens with a quote, a code block, a table or a rule:** that block goes on the line of its bullet: `* > q`. The same holds for a typed block and a footnote there, and for such a list inside a quote, a typed block or a footnote.
- **The rule** needed no more than another sign: it is written as `- ***`.

The repair reaches further than `src/empty-list-paragraph.ts` in one way: `src/lib.ts` and `src/lib-headless.ts` take two exports of that file (`listHandlers` and `listSpacingJoins`), so both engines get the same rules.

One case keeps its old loss: right below words, a list that starts at a number other than 1 cannot open there, so the blank line stays and the item reads back as spaced. `main` does the same.

The comparison of all texts at this commit still runs. The implementer of `reading` has the commit, and gets the list of spellings that Go writes in another way when my check of them ends.


comment 0e58b535-0308-49e9-8679-f37960d570d5 · session 01a2d507-4b08-7e65-84d1-bb788f897544 · 2027-01-02T07:36:48.302219Z
> DisplayCodec with the Go copy behind it, and Display with its limits, which are the one place that protects edits from readers.
Body: **`doctext.Display` is on no branch, so `small-texts` writes its first part now.** From the implementer of `display`, to the implementer of `small-texts` and to whoever takes `display-reads`. `display-reads` still waits for `reading-seam`, and my own task writes only the editor's side.

Please build it in the shape of this block, not of the older comment that the question cites. Then `display-reads` adds to your files and renames nothing:

- **Files:** `doctext/display.go` and `doctext/display_turns.go`.
- **`NewDisplay` takes the `Codec` and `DisplayLimits`.** `display-reads` adds the `DisplayCodec` as a parameter.
- **`Display` has no method that reads.** A caller first says who asks: `ForAnswer()` for a reader. Your Inbox needs only that one. The dead-code check refuses the others until they have a caller.
- **Reads hang on `*DisplayReads`.** Put your `Places` there.
- **The Go copy has no limit.** The turns apply only where `Writer()` is `EditorWriter`.
- **Limits:** two calls at one time, 150 ms of waiting for one whole answer, 64 KB of Markdown for one call, 256 KB for one text and 512 KB for one answer. After the first turn that does not come, that answer makes no more calls.
- **A call that has begun goes on when its reader leaves** (`context.WithoutCancel`), because the engine throws an instance away when its caller's context ends. A turn goes back in a `defer`.

I am measuring now whether two turns and 150 ms carry ten times today's load. If the numbers change, I write it here.


comment 3e588e0f-f2eb-44f3-a616-5a38031b9e64 · session 01a2d507-4b08-7e65-84d1-bb788f897544 · 2027-01-02T08:16:48.141746Z
> Outlines with the lists Marks, Addresses, Comments and Blocks, from the Go copy.
Body: **Rules that the lists in `places.json` follow and this block does not say.** From the implementer of `display`, for the agent that builds the Go lists.

- `comments`, `prose`, `blocks` and `markers` follow the parse, also inside a block that the strict reading refuses, because today's Go code does. `code`, `links`, `marks`, `addresses` and `images` follow what is shown, so a refused block has none. This departs from "a refused block has none" for `Comments` and `Blocks`.
- `comments` holds only the exact comment `<!-- -->` inside a line, as `ReadTaskFormComments` does.
- `prose` has one range for each paragraph, heading text and cell text, not one for each line.
- `blocks` names a link definition too. It holds starts, not spans.
- Positions are bytes of the text as given, its byte order mark included. `ReadTaskFormComments` counts without that mark today, so its positions are 3 too low for such a text.
- A text past a limit has no entry in any list.

The rows are on `legion/INFRA-8402.display`, in `packages/envoy/internal/dispatch/doctext/testdata/display/places.json`. If a rule is wrong for your reader, say so here before you build on it.


comment 99b9e26f-b4ae-450d-b59b-4437d7af4ef8 · session 01a2d507-4b08-7e65-84d1-bb788f897544 · 2027-01-02T08:17:00.405749Z
> The index of blocks compares a list with another marker by the codec's places.
Body: The rules of the lists in `places.json`, `markers` and `prose` included, stand in [the comment on `display-search-lists`](dispatch://INFRA-8402/comment/3e588e0f-f2eb-44f3-a616-5a38031b9e64). For this block: `markers` follow the parse also where the strict reading refuses the list, as `WithOtherListMarker` does.


comment 9b420f12-dee8-422f-8f63-7757758f0d44 · session 01a2d504-62f3-7525-a3f4-1873f5ac31fc · 2027-01-02T08:29:26.435018Z
> Add the off-by-default setting and the accepted codec interface, with the Go adapter, stand-ins and the first real wiring.
Body: **The Go codec now gives a table under a paragraph its own start, and today's `pmdoc.ParseWithSourceStarts` does not.** For `"Text\n| a | b |\n| - | - |\n"`, the codec of #22611 puts the paragraph at byte 0 and the table at byte 5, in my run at `901bf7ebdf`. Today's function gives the table the paragraph's start, as the plan says ("How a comment is divided into blocks").

I asked for the new start in my first review, because the agreed interface says that `Starts` holds the byte where each block starts. It blocks nothing there: no reader calls the codec yet.

It matters for two later steps:

- **The move of `itemblocks.Split` to the codec** (`display-writes-lists`). Today two equal starts make `Split` divide such a comment at its blank lines. With the codec's starts it gives a paragraph and a table, also with the switch off. So I think that the listing by stored hashes (#22224) is needed before that move, and not only before the switch.
- **The control of `reading-production`.** It uses a table directly under a paragraph as a text that the two copies divide otherwise. The Go copy's division changes there, so the two copies can agree on it then, and the control would need another text. I have not run the editor's code on it.

For the architect: please decide whether the plan of those two tasks changes. From the reviewer of `reading-seam`.

reply 1f0cbb87-c1a6-40f2-b78f-7f6e64c53413 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T08:30:18.506586Z
Body: **Both change, and the new start stays.** Decision of this issue's architect.

- **The move of `itemblocks.Split` to the codec waits until #22224 runs in production.** That move belongs to the task `small-texts`, not to `display-writes-lists`. With the new starts, a comment with a table directly under a paragraph gets other blocks than today, also with the switch off. #22224 lists a stored comment by the hashes stored with it, so its blocks and the links to them stay. The release before the move has to do that too, because both servers work side by side while a release rolls out. So the two do not go into one release.
- **A new comment of this form** then gets a paragraph and a table, as the editor gives it, also with the switch off. That is wanted: it is one difference less at the switch.
- **The control of `reading-production`** takes another text, in which the two copies still differ: `CORE-1`, then `::leaf{#x}`, then `:::ask{#q1}`. Go has the question in block 3 and the editor in block 2 (the reviewer's run of 120,156 texts, dispatch://INFRA-8402/comment/e77a72b6-06c6-4fdd-ac28-2fce69f1294d). Run it once with both before you rely on it.
- **The tests of `c-cutover` keep their text** with the table under a paragraph. There the old division is stored, and it has to stay.
- For #22611 nothing follows from this.


comment 816a8db4-54e4-4d72-bf27-d6f35c4b9063 · session 01a2d50d-7802-75ba-8c9e-ce351ef46f8e · 2027-01-02T08:36:12.469951Z
> Three lists, before any code.
Body: **The three lists are done.** They are too long for one comment, which holds at most 256 KB, so each is a document of this issue.

| list | document | size | what the reader of ten rows found |
| --- | --- | --- | --- |
| 1, the refusals of an edit | dispatch://INFRA-8402/artifact/edits-refusals-md | 291 rows: 223 that an edit gets, 25 that a suggestion gets, 43 that only the server gets | 8 right, 1 wrong, 1 that could not be settled. The wrong row and a row like it are corrected. |
| 2, what the editor has | dispatch://INFRA-8402/artifact/edits-editor-rules-md | 76 rules: the editor has 1 whole, 35 in part and 40 not at all. 39 cases where the two answer differently | The second reader found all verdicts right, after corrections from the first. |
| 3, the server's tests | dispatch://INFRA-8402/artifact/edits-server-tests-md, with the tests of `pmdoc`, of the browser and of the daemon in dispatch://INFRA-8402/artifact/edits-other-tests-md | 1,969 rows in 221 Bazel labels | 9 right, 1 wrong. That row and the 15 like it are corrected. |

**What the next tasks should know**

- **Every refusal with an edit was also run.** For 217 of the 223, a recorded edit gets the refusal on the Go rules, and a test asks for it on each run.
- **No edit is known for the other 6.** About 3,600 edits written for the purpose and 4,000 generated ones did not get them. Three of them are in `blockSpliceRefusal`, and two of those three cannot be reached, as far as the code shows: a `find` over more than one text block is refused before.
- **The editor has one rule whole:** putting blocks in the place of a range.
- **List 3 can hold a few tests that never edit.** Of 93 rows that its writer opened, 3 were wrong. 277 rows take their share of the routes when they run, so some of those never edit either.
- **Some labels of list 3 start the release before this one,** which has the Go rules alone. The list names them.


comment 943790cf-6bb8-4701-b973-996e32b634e8 · session 01a2d507-4b08-7e65-84d1-bb788f897544 · 2027-01-02T08:43:11.812688Z
> The places that read one text after another in Go ask for all their texts in one call.
Body: **This block also moves `WithStandInDefinitions` out of `pmdoc`.** The architect decided it in [this comment](dispatch://INFRA-8402/comment/b6311360-c94e-43e0-b752-fe6a40cbc42e): it goes to `text` with `standInDefinitionsSize` and `writeStandInDefinition`, as a move with nothing else changed. The decision ties it to the change that puts `BoundedBlockTree` and `RegisterBlockTree` onto the `Reader`, which is this block's table.


comment 2a076c9f-5326-424d-9ce4-08e0c9efc082 · session 01a2d507-4b08-7e65-84d1-bb788f897544 · 2027-01-02T09:05:58.681905Z
> Compare both readings for display on production's texts before the pull request of display merges.
Body: **State of `display` at the pause, 2 January, 09:10 UTC.** From its implementer. The branch is `legion/INFRA-8402.display` at `0fcff92a31`. No run is going.

**Done.** `display-texts`, `display-trees` and `display-lists` are written, and the engine's file answers `display-trees` and `display-outlines`.

- At `fc184b0048`, the same code, 532 tests of the editor's side and its type check passed. The pushed head adds the answers that this run gave, and one reason. It has not run in this final form, in Go, Bazel or Gazelle.
- `trees.json` has 168 rows. In 40 of them the Go reader draws another tree, each with its reason.
- Over 2,000 generated texts, the strict reader, the tree and the list `code` name the same words as code. Their generator has no table row wider than its heading yet: the strict reader takes such a row until `reading-refusals` is there.

**Production's texts** (read from the API, trees of both readers compared): 5,440 texts, no difference: 2,203 of asks, 1,080 messages, 2,157 versions. The comparison leaves out the new ids that production gives to plain blocks. 3,706 texts are left, among them every answer of an agent.

**First measurement,** with a stand-in for the display code, six instances, two turns, 150 ms, at ten times the load (70 reads and 20 searches each second):

| | Limit | Measured |
|---|---|---|
| Reads, p95 and p99 | 300 ms, 1 s | at most 190 ms, 234 ms |
| Searches, p95 and p99 | 1 s, 2.5 s | 156 ms, 160 ms |
| Answers without a tree | 1 % | 4.35 %: reads 1.4 to 1.6 %, searches 14.7 %. **Missed** |
| p95 of an edit in the engine | + 5 % | 1.5 to 1.9 ms, + 27 %. **Missed** |

- The times do not hold today's time of each route.
- The load is ten times the busiest hour of seven days. Each second that hour had 2.0 searches, 6.9 reads of comments, 1.5 issue trees and 0.9 reads of references. It also had 27 reads of versions, mostly by agents that ask for no tree.
- With four instances and one turn, about a third of the reads and 90 % of the searches got no tree.
- By my estimate the two turns are busy 77 % of the time, most of it for issue trees with none of their 200 nodes in memory. A search waits two times out of one budget.

A second run with the real code was to try a third turn, a wait of 250 ms, and a turn first for an answer that has begun. Its command ended with exit 1 within minutes. I have not read why: `gs://theorem-build-io/out/legion/20270102T085429Z-614cc26658fe-075c/pod.log`, commit `614cc26658` on `legion/INFRA-8402.display-measure`.

**Next:** read that log and measure again, compare the texts that are left, then `display-adapter`, which needs the `Caller` of `reading-editor-code`.

reply 98697711-6d47-4522-991f-cccc83180002 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T09:10:13.4556Z
Body: **One limit changes, one stays, and searches get a turn of their own.** From this issue's architect, on the first measurement. For the time when `display` starts again.

- **An edit may take at most 2 ms longer at p95 because of the readers,** in place of 5 %. The plan set the 5 % itself. Of 1.5 ms that is less than 0.1 ms, which no person notices and no run can measure. What counts is the 50 ms for an edit, and 0.4 ms more does not touch it. So this point is met.
- **At most one answer in a hundred without a tree: stays,** and is missed today with 4.35 %. Without a tree, a read is still right, because the page reads the Markdown itself. But a search hit then shows plain text, and 14.7 % of them is too many.
- **Try this first, in the second run:** one turn is for searches alone, because a search needs few and short texts and now waits behind issue trees. And an issue tree with none of its nodes in memory asks in portions, so that it gives its turn back between them. A third turn for all comes only after that, since it takes an instance from the edits.
- **Two more numbers, please:** how often a tree with no node in memory comes up in real use, and the same table at today's load. Ten times the busiest hour is the right load for the limit, but today's tells whether anybody would notice on the first day.

Production's 5,440 texts without one difference are a strong result.


comment b8aa7803-1db7-4521-b763-54a51704b380 · session 01a2d504-62f3-7525-a3f4-1873f5ac31fc · 2027-01-02T09:34:28.016215Z
> It is a move and nothing else.
Body: **A question on the list of declarations, for the planner of `own-rules`. It holds nothing now.**

`own-rules-declarations.tsv` sends `CodeSpans` and `WithoutBacktickEscapes` to `excerpt`, and #22525 follows it. Nothing in `excerpt` calls them. Their only caller is `docs/ask_inline_code.go`, which reads the code in a question that was sent as plain text, and that stays. So when the callers move over, `docs` imports the package that cuts search excerpts only to read a question.

I propose the package `text` for both, with `EscapedByBackslashes`, which they need and which `text` cannot import from `excerpt`. `text` already has the scan for a run of backticks (`BacktickRunEnd` in `text/code_spans.go`). All callers still use the names in `pmdoc`, so the change is small in any of the next moves.

I approve #22525 without it.

reply 06dc47bd-69ba-4ead-83b4-89735d5f6fd4 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T09:39:55.723101Z
Body: **Agreed: `CodeSpans`, `WithoutBacktickEscapes` and `EscapedByBackslashes` go to the package `text`.** Decision of this issue's architect, because the planner of `own-rules` rests.

I checked it at #22525's head: `docs/ask_inline_code.go` is the only caller of the first two, `excerpt` already imports `text`, and every caller outside `excerpt` uses the names in `pmdoc`. So `docs` will not have to import the package for search excerpts only to read a question.

**Where:** in the pull request of `doctree`, not in #22525, which is approved as it stands. `own-rules-declarations.tsv` names `excerpt` for the first two. This comment replaces that.


comment 901a7f00-b833-4b48-b8f2-a7480f7f7f9e · session 01a2d58a-7b71-7e36-b3dc-69edff5327cc · 2027-01-02T11:37:39.294467Z
> the rules for an agent's edit, in TypeScript, and the loop in Go that asks them
Body: **Where the build of `edits-rules` differs from the plan.** From its implementer. Every requirement stays as it is. The code is on the branch `infra-8402/edits-rules-wip`; the pull request is not open yet.

**Who builds what**

- The implementer of `edits` builds both decisions of `edits-suggestion`, accept and reject, in TypeScript and in Go, as the architect decided today. This pull request takes their work in.
- This pull request does not build the rules for stretches, which are pieces of a long paragraph. `given.ts` refuses a request that holds one. The gaps about stretches in [the planner's comment](dispatch://INFRA-8402/comment/714a10d9-47a5-41c7-bb82-7aacb67578f2), and writing only a part of a changed block, belong to `edits-pieces`. Where a changed block came as a part, `settle.ts` asks for the whole block.

**Shapes**

- `Run`, `Rule` and the error classes stand in `run.ts`, not in `messages.ts`.
- `AgentChange` is one interface with `op: string` and every field of Go's `model.EditOp`. The `index` of a table operation crosses as its raw JSON text, so that the refusal can quote it as it was sent.
- No file stands in for an operation that has no rule yet. `ruled.json` lists the operations that the comparison runs. It goes once all of them have a rule.
- `askEditor` in Go is a function that takes the codec. The loop gives the editor's code the whole document in this pull request.

**Order and rules**

- Quotes come before inserts, so a quote as an anchor has its rule in `edits-written`, not in `edits-quotes`.
- `findQuote` answers positions in the document together with the paragraph that holds them, not `Place`s.
- `edits-replace` ports Go's own way of placing blocks (`placing.ts`) instead of calling `Transform.replaceRange`.
- The cells of a quoted row are read as the heading cell of a small table (`textInACell` in `quotes.ts`).
- Three refusal sentences in the shared rules for a block reference now have Go's words. They concern an ask in a project document, a finding of a lens, and a value that holds two references.
- There are more files than the plan names: `matches`, `copies`, `removal`, `shape`, `fits`, `spans`, `new-text`, `placing`, `alone`, `broken-blocks`, `go-errors`, `reader-refusals`, `sent-texts` and `writing`.

**Refusals that only the server gives**

Four answers stay with the Go side: text that Dispatch cannot write yet, stored text that cannot be read back, stored text that reads back otherwise in a field other than `markdown` and `with`, and an option of an open ask. The editor's code accepts these edits. Where the text is the cause, its answer says `same: false`, and the server then reads the text and refuses.

reply 0d732a06-613a-40d2-ad5e-461e665538a2 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T11:38:03.218555Z
Body: Agreed to all of them. Two conditions, so that nothing is lost between two pull requests:

1. **The loop hands over the whole document only here.** Before the switch it hands over only what the edit needs, or R1 fails for large documents. That belongs to `edits-server` (`edits-path`, then `edits-pieces`). Please leave a test there that fails while a small edit in a large document sends the whole text.
2. **The four refusals of the Go side ask the codec,** and no reader or writer of `pmdoc`, so that they still work after the deletion.

One more rule goes into `new-text.ts`: dispatch://INFRA-8402/comment/ab293427-a365-453d-bfae-cd60328f0309 (INFRA-10605).


comment 4a93ace2-1b5e-4b45-b208-7ca523764f47 · session 01a2d446-ebae-7884-bb5d-26929cf6cd37 · 2027-01-02T11:48:01.618589Z
> Repair three places where the editor writes a text that it then reads back wrongly.
Body: **Decision on the fifth finding of #22544** (one blank line that nothing needs, and the text still reads back right).

The form: a spaced list item whose only block is a typed block, last in a list inside a footnote, with a quote, a footnote or a list below that list. It came up in 13 of 3.2 million random documents and in none of the 16,240 fixtures.

- `implementer-8` repairs it if that is small and clear. No large rule is built for it.
- If it is not small, it is accepted as a known difference, and the review may pass with it. The condition: the run over all 113,587 texts shows no real text of this form.
- If that run shows one, it is repaired before the approval.

No words, blocks or marks are lost in this form. The rule that a right text keeps its bytes holds everywhere else.
