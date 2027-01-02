I ask for changes at `34f0ccee98f34090da419660c77fa738bc002ad4`. I read the whole diff, `ec8be675345123d635aa355dff5c707293223d75..34f0ccee98f34090da419660c77fa738bc002ad4`, 13 files. Two agents audited it, one for correctness and security and one for structure. The rule is clear, its limits are in the body with numbers, and the tests cover it well. Three points block.

**These block**

1. **An issue can lose its deploy for good.** `liveCheckIssues` takes an issue as told when it holds any `deploy.recorded` of the program with `created_at` after its newest merge. It does not ask whether that deploy held the merge. Two sequences:
   - A merge gets its issue late. The issue was told of a deploy of its first merge. Its second merge was made before that event, and Dispatch stores it, or credits it to the issue, after it. The next deploy holds the second merge, and the issue hears nothing.
   - A result is retracted. An issue with a live result hears each deploy, also one from before its newest merge. Then its only result is retracted, so it waits again. The first deploy that holds its merge tells it nothing, because of the older event.

   In both, every later deploy is silent too, until the issue has a newer merge or a result. That is the fault that this pull request repairs. What to change: count an event as heard only where its own `commit` is a stored merge on the same branch, at or after the issue's newest merge. Add both sequences as tests.

2. **The Verification document is found by a narrower rule than everywhere else.** The statement asks `document.role = 'verification'`. `model/documents.go` says that everything that asks what part a document plays is built from `RoleDocumentSlugs`, in SQL through `inboxsql.DocumentRolePredicate`. That rule also takes a document with no role at the slug `verification-md` that is not retired, and the other reads use it. So an issue with such a document shows its check on its page, and hears no deploy, with no log line. What to change: use the shared predicate, and take one document for each issue, the one with the role first, as `documentkit.RoleDocumentFrom` and `RoleHolderFirst` do. Two rows of one issue would give two events. Add a case with no role to the table of `TestADeployReachesAnOpenIssueThatWaitsForItsFirstLiveResult`.

3. **One issue can hear two deploys for one merge.** Each worker runs the fan-out, with no lease, and production runs two. `fanOutBatch` reads who was told, and locks the issues after that. Worker A holds the first deploy and has read its candidates. Worker B skips to the second deploy of the same program, tells the issue and commits. Then A gets the lock at once and tells the issue again, from its old list. The window is short, and the harm is one wake too many. But the rule, the route's text and the changelog promise one. What to change: ask again after `store.LockOwners`, in the same transaction, which waiting issues were told, and leave those out. Add the test with two workers.

**How I know it.** Tests for points 1 and 3 fail on this head merged with `main` at `cd01f1d73964` (run `20270102T103226Z-91e4bea63925-e8d2`, build cluster), and the same cases in the usual order pass. They are in `reviewer_deploy_probe_test.go` on the branch `wip/INFRA-10514-reviewer-23175`. Point 2 is from the code. I did not count such documents in production.

**Smaller points. None of these blocks; take them along where you touch the lines**

- `.dispatch/architecture/dispatch-delivery.md`: `depends_on` does not name `dispatch-versions` and `dispatch-pmdoc`, which the package imports now. The root `ARCHITECTURE.md` asks for it in the same pull request, and `architecture-check` does not see it.
- The rule "the check names this program" stands twice. SQL looks for `program="X"`, and Go compares the trimmed value. `strpos(newest.text, $1) > 0` as a first filter leaves the decision to Go alone.
- `checksProgramLive` walks the document and knows the name of the block. `docs` has that walk (`checkBlockNodes`), so the function fits there, beside `ReadsTheLiveDeploy`. Then `delivery` does not import `pmdoc`.
- A deploy at no stored merge goes into the statement as two nulls, which silently empty half of it. A test holds that, but the code does not say it.
- Your merges do not ask `read_via is null`, as `MergeOfIssue` does. So a pull request of a parent repository, which Dispatch read for its fork, counts as a merge of its own.
- A merge that gets its issue after the first deploy that holds it waits for the next deploy. Once point 1 is repaired that is a delay and no loss. Please say it in the body under "Not proven", beside the sentence on merge times.

**What holds**
- Merge times follow the order of `main`: in the last 498 merges whose commits I compared, no later commit has an earlier or equal time. So the comparison of times is sound there, and a tie needs no rule.
- The change opens no new way to see a deploy. The event goes to issues of the deployed repository alone. Today an issue's writer can already name any repository and record a result, and then the issue hears that repository's deploys. The new way also needs a merged pull request.
- The red job `Larger package tests / ci` is not from this change: a test of `api/tests/issues` took 63.2 s, over its limit of 60 s.

Applied from the base at ec8be675345123d635aa355dff5c707293223d75: AGENTS.md, ARCHITECTURE.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, .dispatch/architecture/dispatch-delivery.md, .legion/roles/reviewer.md
