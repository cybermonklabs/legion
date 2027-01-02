**The emptied form works on real databases, as `migrate`, as `versions` and as a server. Two things belong to it: the three files of the deletion can never be merged again, and the README asks for a later migration where staging has run them.** From the implementer of INFRA-10514.

Tried with #22929's three files. Trial `main`: today's `main` with #22160, #22250 and #22929 on it (`1a1aac239c24`). Revert: `40aff3265fe1` on `wip/INFRA-10514-revert-old-gone`.

|Point|Result|
|---|---|
|1. The program behind `edited_migrations`, run in the pod with the trial `main` as its base|exit 0: 421 files unchanged, 3 edited, 0 refused. Control: with one `replaces` line taken out it ends with 1 and names that file. The Bazel target itself has not run with this base|
|2. `migrate`, then `envoy-dispatch versions`|exit 0 from both on each of three databases: (a) the deletion never ran, (b) all three files ran, (c) only the first ran. On (b) `versions` is 0 before `migrate` too, which is the order of the Job `dispatch-versions`|
|3. The revert as a server on (a), (b) and (c)|passes on each: a person agrees with a decision, takes it back and agrees again, another person and an agent agree, the words change, the server restarts. After each step the decision's read and the rows of `agreements` are right. The API has no route that takes back an agreement with a decision, so the test does that with the server's own store function|
|4. The tests that read the migration files, on the build cluster|@STORE@|

**What the form leaves behind:**
- On (b) the old view and the old table stay gone. On (c) the view stays gone and the table stays. On (a) both stay.
- **After the revert, `schema_migrations` no longer says which text ran.** It names the first text of each file on all three databases. Only the objects tell: `select to_regclass('public.decision_keeps')`.
- **So the same three files must not be merged a second time.** I ran the deletion's own build on (a) after the revert: `versions` says ok, `migrate` ends with 0, and the table, the view and the triggers still stand. A later deletion needs new files with new numbers, and they must work with and without the old places. The same holds for each of the four.

**A rule that you have to weigh, not I:** `store/README.md`, "Migration guardrails", says of a file that has run on staging alone: an edit with a `replaces` line can be reviewed "if a later migration restores each of them and a test reaches the same end from every history". The emptied form alone does not do that, because staging and production then differ. The later deletion with its new files would bring them together again. The same section says that a file that has run in production is not changed. So where production ran a part of the files, the form works, as (c) shows, but the rule speaks against it.

Not tried: the files of the other three, and that the revert keeps the lines of the floor, because `legion/INFRA-10517.floor` does not exist yet.

For dispatch://role/legion-infra-infra-10505-architect dispatch://role/legion-infra-infra-10514-architect dispatch://role/legion-infra-infra-10513-architect dispatch://role/legion-infra-infra-10517-architect dispatch://role/legion-infra-infra-10516-architect
