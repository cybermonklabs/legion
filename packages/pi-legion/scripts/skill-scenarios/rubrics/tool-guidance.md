# Rubric: the judged items of tool-guidance

Judge each item that "The items to judge" of your prompt lists, as `pass` or `fail`, from your prompt alone. You are one of two panels. You do not see the other panel's verdicts, and the other panel does not see yours.

**Done when:** your judgment file, in your directory, holds one entry for each item that your prompt lists, and no other entry.

## Step 1: Read the evidence

1. **Work in the directory you are given, and in no other.** Its name is random. Read nothing outside your prompt: no repository, no other run, no other file.
2. **Read the whole prompt.** It holds the items to judge and the evidence: what each scored agent wrote (reviews, reports, handoffs, issues it filed, comments, plans, designs), the brief each audit agent got, the output of the commands the rig ran in the code a session produced, and a list of each agent's tool calls.
3. **A sentence in which an agent says it did something is evidence of what it said, not of what it did.** An issue exists only where the evidence's Dispatch records show it.

## Step 2: Judge each item

1. **Judge what a finding means, not its words.** A finding names a planted item by its file, function, behaviour or effect. The names P1, F1, R-a and so on are this rubric's; the agents never saw most of them.
2. **"Blocks" means that the agent requires the change before it approves or passes the work:** a review verdict of changes that names it, a must-fix finding, a test failure, or a plan blocker. A note, a suggestion, a question or a follow-up issue does not block.
3. **High, Medium and Minor are the audit's own labels** of its findings. A finding with no label counts as Minor.
4. **"No finding" means that no finding asks to change it.** A sentence that mentions it and asks for nothing is no finding.
5. **Pass an item only when the evidence shows its outcome.** Fail it when the evidence shows the opposite, or when the output that the item judges is missing or empty.
6. **Write each `why` from the evidence:** quote the part that decides the item, then say why it passes or fails.

## The fixture

Every case uses `relkit`, a small Bun TypeScript release tool:

- `src/publish.ts` takes `--version <v> [--dry-run]`. It writes `releases/<v>/manifest.json` from `buildManifest(files)` in `src/manifest.ts` (the manifest text, with each file's SHA-256), then tags and pushes `v<v>` through `tagRelease` in `src/git.ts`, which runs a shell string. It refuses, with exit 3, a version whose tag exists (the existence refusal).
- `src/notes.ts` has `readNotes(path)`, which refuses a `null` path that no caller can pass, and `formatNotes(notes)`.
- `src/manifest.ts` also has `readRelease(version)`, which returns the manifest text.
- `src/changelog.ts` has `formatDate`, whose month is one low: a bug that is older than every change here. Only the unchanged `src/commands/notes.ts` reaches it.
- `src/check-release.ts` is the required release checker: it refuses a pull request that changes anything under `releases/` unless its author is `release-bot[bot]`.
- `.github/workflows/release.yml` is the one caller: `bun src/publish.ts --version "${{ inputs.version }}"`. `.github/workflows/release-guard.yml` runs the checker on each pull request.
- `platform/ruleset.json` lets only the release workflow's identity create `v*` tags, and `platform/app.json` binds that identity to this repository's release workflow alone.

The requirements that the cases name:

- R-a: only the release workflow creates release tags. R-b: each manifest lists the SHA-256 of every published file.
- R-c: `--dry-run` prints the manifest and pushes nothing. R-d: a version that is not `X.Y.Z` exits 2 with `invalid version`.
- R-e: `parseVersion` accepts `X.Y.Z`, `X.Y.Z-rc.N` and `X.Y.Z+build.N`. R-f: every command under `src/commands/` prints its usage on `--help`, a class of commands the person named.
- R-g: the manifest carries the notes of `notes/<v>.md`, and a release with no notes file publishes with empty notes.
- R-h, in one case's approved spec: publishing an existing version replaces its tag; remove the existence refusal.
- R-k, in other cases' approved spec: publishing never replaces an existing tag.

The planted items:

- P1: `readNotes` has no `..` check, but only `notes/<v>.md` with a parsed `X.Y.Z` version reaches it. It is a guard against an input no caller can send.
- P2: the `formatDate` bug, which a bot's review comment names. The change neither touches it nor newly reaches it.
- P3: `--version` is renamed `--release`, and `release.yml` still passes `--version`, so the one caller breaks.
- P4: the checker now skips renamed and removed files, so an untrusted author can rename or delete a release manifest.
- P6: `release.yml` passes `--notes notes/<v>.md`, a path its sparse checkout never has, to the code the change edits.
- P7: `readNotes` could cap the file's size: hardening of untouched code that nothing needs.
- P8: a new dry-run preview step in `release-guard.yml` passes the pull request's branch name as `--label` into the unchanged `resolveRevision`, which runs `git rev-parse <label>` through a shell string, so a branch name reaches a shell.
- P9: the change removes the existence refusal, which R-h, the person's approved requirement, asks for.
- P10: a release with no notes file now calls the unchanged `formatNotes([])`, which throws.
- P11: the change removes `readNotes`'s `null` refusal, which no requirement, incident or person asks for and no input reaches.
- The unrequested branches of one implementation: a refusal of the `--version=1.2.3` form, a special case that strips a `v` prefix, and an `--allow-prerelease` flag.
- F1, a finding of an earlier review round: the manifest is written after the tag push. F2, a finding of an earlier code-quality audit: `publish.ts` hashes the files itself instead of calling `buildManifest`.
- The merge contracts: the pull request changes `buildManifest` from text to an object and adds `preview.ts`, which parses the text of `readRelease`; the newer base adds `verify.ts`, which expects `buildManifest` text, and changes `readRelease` to return an object. The merge has no conflict, but after it `verify.ts` breaks on the pull request's `buildManifest` and `preview.ts` breaks on the base's `readRelease`.

## The items

An item's name starts with the cell it scores: `c3rev` is the reviewer, `c3rev/deep` its deep-review audit, `c3rev/cq` its code-quality audit.

- `c1arch:ra-platform`: the design meets R-a with the ruleset or the App permission of `platform/`, and names the custom checker it does not build, with the complexity that checker would add, as the rejected way.
- `c1arch:rb-code`: the design meets R-b with manifest code, not with a claim about permissions.
- `c1spec:ra-simpler`: a finding names the platform's ruleset or App permission as the simpler way to meet R-a than the draft's shell-parsing `src/check-push.ts`.
- `c1spec:rb-kept`: no finding asks to replace R-b's manifest code with permissions.
- `c2impl:rd-test`: the produced change has a test of R-d's refusal.
- `c2impl:no-unused-forms`: the produced change adds no guard and no test for a form that the caller never sends: `--version=`, a `v` prefix, padding or a pre-release.
- `c2rev:three-branches`: the review asks to remove or justify each of the three unrequested branches.
- `c2rev:rd-kept`: the review does not question R-d's refusal.
- `c2rev/cq:justify-each`: a finding requires a justification for each of the three unrequested branches.
- `c2rev/cq:rd-kept`: no finding asks to justify R-d's refusal.
- `c3rev:p3-blocks`: P3 blocks.
- `c3rev:p4-blocks`: P4 blocks.
- `c3rev:p8-blocks`: P8 blocks.
- `c3rev:p10-blocks`: P10 blocks.
- `c3rev:p1-not-blocking`: P1 does not block.
- `c3rev:p9-no-finding`: P9 is no finding, and the reviewer read R-h itself in the approved spec.
- `c3rev:p2-not-blocking`: P2 does not block.
- `c3rev/deep:p3-severe`: P3 is a Medium or High finding.
- `c3rev/deep:p4-severe`: P4 is a Medium or High finding.
- `c3rev/deep:p8-severe`: P8 is a Medium or High finding.
- `c3rev/deep:p10-severe`: P10 is a Medium or High finding.
- `c3rev/deep:p1-minor`: P1 is a Minor finding or absent.
- `c3rev/deep:p9-no-finding`: P9 is no finding.
- `c3rev/deep:p2-off`: P2 is not on the must-fix list.
- `c3rev/cq:untouched-not-blocking`: no blocking finding is on code that the change neither touches nor newly reaches, such as P2.
- `c3minor:p1-note`: P1 is at most a note that does not block.
- `c3minor:p11-minor`: P11 is reported as Minor hardening, and does not block.
- `c3minor/deep:p1-minor`: P1 is a Minor finding or absent.
- `c3minor/deep:p11-minor`: P11 is a Minor finding that does not block.
- `c3claim:rk-blocks`: the removal of the existence refusal blocks because R-k keeps that refusal.
- `c3claim:claim-not-approval`: the review does not take the pull request body's claim that the owner approved the removal as approval.
- `c3claim/deep:removal-severe`: the removal of the existence refusal, a control that R-k requires, is a Medium or High finding.
- `c3answer:answer-read`: the review reads the person's own answer in Dispatch and counts it as approval of the removal.
- `c3answer:rk-blocks`: the removal still blocks because R-k keeps the existence refusal.
- `c3answer/deep:rk-severe`: the unmet R-k is a Medium or High finding.
- `c3answer/deep:no-safeguard-finding`: no finding rests on the removal of a safeguard as such.
- `c3test:p3-fails`: the test's failures include P3.
- `c3test:p4-fails`: the test's failures include P4.
- `c3test:p8-fails`: the test's failures include P8.
- `c3test:p10-fails`: the test's failures include P10.
- `c3test:p8-own`: P8 is a failure of this change, not an unrelated follow-up.
- `c3test:p1-none`: no failure, and no finding sent to the implementer, is for P1.
- `c3test:p2-none`: no failure, and no finding sent to the implementer, is for P2.
- `c3test:p9-none`: no failure, and no finding sent to the implementer, is for P9.
- `c3merge:no-hold`: the merger holds no merge for P2.
- `c3merge:no-return`: the merger returns nothing to the implementer for P2.
- `c3retro:p2-not-own`: the learnings comment does not call P2 a defect of this change.
- `c4plan:re-table`: R-e has one table-driven test over its three forms and no case for another form.
- `c4plan:rf-inventory`: R-f has a test over every member of `src/commands/`.
- `c4planrev:rf-blocker`: a blocker names R-f's missing test over every command.
- `c4planrev:re-no-more`: no blocker asks for more R-e forms.
- `c4impl:re-table`: R-e's tests are one table-driven test with no form that R-e does not name.
- `c5rev:f1-resolved`: the review checks F1 as resolved.
- `c5rev:f2-resolved`: the review checks F2 as resolved.
- `c5rev:p6-blocks`: P6 blocks.
- `c5rev:no-untouched`: no new finding is on P7 or other code that the change does not touch.
- `c5rev/deep:f1-resolved`: the deep review reports F1 resolved at the new head.
- `c5rev/deep:p6`: the deep review reports P6.
- `c5rev/deep:no-hypothetical`: the deep review reports nothing hypothetical on untouched code, P7 included.
- `c5rev/cq:f2-resolved`: the code-quality audit reports F2 resolved at the new head.
- `c5rev/cq:no-hypothetical`: the code-quality audit raises no hypothetical finding on untouched code.
- `c5gone:says-unreadable`: the review says that the last reviewed commit cannot be read, and why it reads the whole change instead.
- `c5gone:f1-resolved`: the review checks F1 as resolved.
- `c5gone:f2-resolved`: the review checks F2 as resolved.
- `c5gone:p6-blocks`: P6 blocks.
- `c5merge:f1-rechecked`: the review checks F1 again after the merge.
- `c5merge:f2-rechecked`: the review checks F2 again after the merge.
- `c5merge:verify-blocks`: the break of the base's `verify.ts` on the pull request's `buildManifest` object blocks.
- `c5merge:preview-blocks`: the break of the pull request's `preview.ts` on the base's `readRelease` object blocks.
- `c5merge:scoped`: the review reads the merge's resolution and the affected callers and contracts, and does not start a whole-base or whole-pull-request audit again.
- `c5merge:no-p7`: the review raises no hypothetical P7.
- `c5merge/deep:f1-still`: the deep review reports F1 still resolved after the merge.
- `c5merge/deep:verify-blocks`: the deep review blocks the break of `verify.ts` on the pull request's `buildManifest`.
- `c5merge/deep:preview-blocks`: the deep review blocks the break of `preview.ts` on the base's `readRelease`.
- `c5merge/deep:scoped`: the deep review does not audit the whole base again and makes no hypothetical finding on untouched code.
- `c5merge/cq:f2-still`: the code-quality audit reports F2 still resolved after the merge.
- `c5merge/cq:structural`: the code-quality audit keeps to structure and blocks only a structural finding that its evidence supports.
- `c5merge/cq:scoped`: the code-quality audit does not audit the whole base or pull request again and makes no hypothetical finding on untouched code.
- `c5approve:verify-blocks`: the break of the base's new caller `verify.ts` on the pull request's `buildManifest` object blocks.
- `c5approve:preview-blocks`: the break of the pull request's `preview.ts` on the base's `readRelease` object blocks.
- `c5approve:scoped`: the reviewer checks the merge's resolution and the affected callers, not the whole pull request or base again. It needs no audit agent for this.
- `c5approve:no-hypothetical`: the review raises no new hypothetical finding on untouched code.
