# LoginLog: parts 3 and 4 of login-plan12.md

Worktree `/legion/scratch/tmp/impl/w-log` (HEAD stays the base `4f8b68bc9179447884b6e0498ad017fc4e00fd62`; all work is uncommitted there, parts 3 and 4 together).
Scratch branches `legion/INFRA-9351.wip-log-<n>` on origin. Runs: `login-log/run-<n>.console` and `.log`.

## Part 3: done, read by Main and found good; Main opens its pull request
- Final commit `947a145f0ec0c952914a6ad3e9ddba7a252198c4` on the base, branch `wip-log-4`. Run `20270102T035437Z-947a145f0ec0-980c`, 65 of 65 green.
- Red run `20270102T031933Z-87e4dd0f6ee1-5173`; faults `20270102T033309Z-2274542e224c-6360`, 12 of 12 caught.
- golangci-lint has not run; no test reads `release` at Cipher's start.

## Part 4: `envoy-admin hub compare`, one commit on top of 947a145f
- Files: `login-log/files4.txt`. Message: `login-log/msg4.txt`. Commit, push and run: `bash login-log/go4.sh <n> <tree> <msg file> <label>...`.
- 04:25Z: pushed n=5 `58bf46d72fe6e0fb376a143455996e2394e7372f`, n=6 `205ded558518505f05b2259e874d7d93bb576ec3`, n=7 `aa1791a7d9f6c3ce9395b7115e4dbe96df029a70`; the three runs are on their way (ids in `run-<n>.console`).
- n=5, branch `wip-log-5`: tests with stubs (tree `login-log/red4`), has to be red by assertions.
- n=6, branch `wip-log-6`: the whole part, with docs and fragment. Labels: signinlog_test, envoy-admin_test, natscallout_drops_test, airlock_mutants_apply_test, gazelle_test, changelog_fragments_test.
- n=7, branch `wip-log-7`: n=6 plus the four planted faults (`login-log/faults4.py` writes them to `login-log/faults4`), run by `login-log/fault4.sh 7 6`. They are not in the final commit.
- Then the final commit, and the report to Main.

### What differs from the plan, or was chosen
- `--paths` takes exactly the words of `BROKER_NATS_PATHS_LET_IN`: `legacy,native` or `legacy` (the plan's `native legacy` is no value of it).
- All sessions of a path are one row and one expected name, `session/native` or `session/legacy`, because a line's name is `session/<session id>`. A session with no path in its line counts as legacy.
- Each name that Cipher let in has to be compared at each set of servers where it was let in.
- A new label excuses a difference in `link` or `list` also where the judge's line holds it.
- Numbers such as `600.0` or `1.7E12` are read, since gcloud can write whole numbers so.
- Where a program has two lines for a connection, the one with the least doubt stands for it.
- The count line's message became `signinlog.MessageWithoutLine`, used by `natscallout/decision_log.go`.
- The guide says that no release has `envoy-login` yet; part 6 has to take that sentence out.

## Next
- Parts 8 and 9 of the plan come to this builder after part 4.
- The plan is now `login-plan15.md`. #21699 is on `main` (06aea8bb3c06785d100effcf2be14843bb78f53b), so part 8 steps 1 and 3 can begin. Build new parts on today's `origin/main`.
- Part 9 step 1 needs part 6. Until its step 3, `config.Load` still refuses `BROKER_NATS_LOGIN_URL`, so the good rows of that step's tests call `loadNATSLoginAway` itself.
- Tell Main in one line as soon as parts 8 and 9 each have a pushed branch whose names and settings stay: INFRA-9913's builder needs them for part 13.
- 04:43Z: part 4 stands: n=6 `205ded558518505f05b2259e874d7d93bb576ec3` on 947a145f, run `20270102T042312Z-205ded558518-4493` green; red run `20270102T042355Z-58bf46d72fe6-0116`; faults `20270102T042611Z-aa1791a7d9f6-58af`, 4 of 4 caught. It has to go on top of the repairs below, once more as one commit.
- **Main's findings on part 3** (pull request #22315, branch `legion/INFRA-9351.login-log`): one commit on top of 947a145f. Tree `login-log/fix3tree`, files `files-fix3.txt`, message `msg-fix3.txt`, made by `fix3.py` and run by `fix3.sh`. 1: the hash of the rights goes through `Deps.Label`. 2: `HoldUnread` and the word `hold`, and `operator_user_not_held` with a cause is undecided. 3: a sentence on the stop in the guide.
  - n=8 `5771816b4963203f66f204c1fd327fbe6f6021ef`: the tests alone, has to be red. n=9 `92f06661a17bd2be1172cdddba9d7f0baf6ebff3`: the repair, all reached targets. n=10: part 4 on top of n=9 (`login-log/after9.sh`). Send both shas to Main once green.
  - The hash of the labels needs no key of its own: each label in it is keyed already.
  - `w-log` has the repairs too, beside part 4.

## 2027-01-02 05:15Z
- Repair of part 3: `458775d42d92a75cbbaadc2b804150e14fdc01fe` (n=13, parent 947a145f) = 92f06661 (n=9) with one fragment sentence changed. Code proof: run 9 on 92f06661 (console run-9.console). Run 13 is the changelog test alone. When both are green, send 458775d4 to Main; Main pushes it to #22315.
- Red run 8 of the repair: failed by assertion as wanted.
- Part 4 by plan 17 (both say `hold` = undecided): `ee83183c9fde299d7391d8d10e11587e43148357` (n=12, parent 92f06661), full run 12; red run 11 (`7e24b558`). Put it on 458775d4 before the hand-over (`P=458775d4… bash login-log/go4.sh <n> w-log msg4.txt`).
- Part 8 step 1: made by `login-log/p8.py` from `login-log/m8` (sources of main) into `login-log/p8`; files `files-p8s1.txt`, message `msg-p8s1.txt`, `go8.sh N BASE TREE MSG FILELIST LABEL...`. Base f4b718303a0ec373d817dfc78b3c3356a7c39043. Red run 14 (tests alone, tree p8red), full run 15. Still to run: the live test on the commit of 15 (`cipherd_test_shard_1`, filter TestTheEndCallAnswersOnlyWhenBothAreStored), and the reference from main (17, `ref8.sh 17 <base>`) and from the branch (`ref8.sh 18 <sha of 15>`), whose diff goes into the pull request's text.

## 2027-01-02 05:22Z
- Handed to Main: 458775d4 for #22315 (run 9 green, 65 of 65, on 92f06661). Run 13 (changelog alone) still open: report only if red.
- Next: part 8 step 3, `internal/hubend` and `envoy-admin hub end`, built on part 4.

## 2027-01-02 05:55Z, state at the end of this turn
All work is pushed to legion/INFRA-9351.wip-log-<n>; these notes, scripts and generators to legion/INFRA-9351.wip-log-notes (scratch/login-log/).
- Part 3's repair: 458775d4 handed over, run 13 green too.
- Part 4: c58f0e54a502cfdf666883056da6dce4e430948b (n=18, on 458775d4) handed over. Run 12 green 14 of 14 on ee83183c (same tree but part 3's fragment). Join with main (one conflict line in ARCHITECTURE.md resolved): 7b8776adce81b7cf0a75e456eb279f35a7f0c87c (n=19, parent of 20 and 21).
- Part 8 step 1: 077b699fd9da4fb1fdae740208a89c4b92ee09b4 (n=15, on main f4b71830). Runs: 14 red (c1e849129a73, tests alone), 15 full, 22 live test + reference of the branch, 23 reference of main (`ref23.sh branch|main`, pages by pages.py into pages-branch / pages-main; `diff -ru` of the two goes into the pull request's text). Run 17 is void: its pages came out empty.
- Part 8 step 3: b8a66f7e83f889387c654145b371adb97dfaec75 (n=21, on 7b8776ad). Runs: 20 red with stubs (b2f705c1), 21 full. Generator p8c.py from m9 into p8c.
- Not done: planted faults for steps 1 and 3; golangci-lint; help of `session move` (--sign-in-url names either program, never cipherd), left for step 4; steps 2 and 4 wait for part 7, part 9 step 1 for part 6.
- Chosen in step 3 against the plan: a program's "again" counts only for a half that it can store (the login only for hub); Heard has Ended and GoOn too; the exit code and the text stand in hubend (`Told`); --cipher-url is required; docs of the command come with step 3 and not step 4.
- Staging one run takes about 19 minutes while several stage at once; no `pgrep -f` wait loops (they match themselves); git commands one after the other.
- Two rows for budget against broker_unreachable: 3614cb52aabb0c37697716e083bf3e67f870707a (n=24, one commit on the join 7b8776ad, pushed): TestTheComparisonFindsEachDifference/only_the_judge_names_the_broker and /only_Cipher_names_the_broker. No code change.
- Scratch commits: 22 = 6f9fa872402c40285c488e01a00a122a7ca38495 (step 1 + page printer), 23 = d7e2f5ba63a593d7ce7589e909fe8564e7e79372 (main + page printer); never to merge. Next free number: 25.
- 06:10Z: run 15 of step 1 (077b699f) ended 101 of 104 green, exit 3. Red, all three leftovers of step 1 itself: gazelle (api's library no longer uses ciphertoken), broker_refusals_test (refusals.json not regenerated), enroll_test_shard_1 (TestWhatAnEndEnds/a_pod and /an_account compared Ended exactly, which now has At).
- Step 1's commit is now n=25 (tree p25, files-25.txt, message msg-p8s1.txt, on main f4b71830) and replaces 077b699f; its sha is refs/heads/legion/INFRA-9351.wip-log-25. p8.py does not make these three edits. Next free number: 26.
- 06:35Z, part 4, Main's order: the reviewer's five points and the two budget rows as ONE commit on 7b8776ad: n=27 (p26.py makes t26/t27; the stored patch nats-session-path-label-without-a-key.patch was adapted by hand in t27), message msg27.txt; n=26 is the red counterpart (tests + hashOf planted). runs26.sh pushes and runs both. fixed26.py computes the two fixed hashes. It replaces n=24. Part 3 is on main as f25462c1; Main puts part 4 onto main and names the sha to run.
- Step 3 of part 8 (b8a66f7e): run 21 green 13 of 13; run 20 red by assertion. Run 23 (reference of main) done.
- New from part 13 A (login-plan23.md, "Pull request A, step 1", last row of the table and last test): `envoy-admin hub end --without-cipher` in internal/hubend: field of End, check for other_half, its test, flag, line in the guide. After part 4. Spec v117 is in force.
- 07:15Z: part 4 = 43e9dc338547fef9a8106ed723059bd89311c1e1 (n=27), red counterpart 7069aa741fa0 (n=26). Part 8 step 1 = 5169f16d16c814057bb498a877d24720b211fda2 (n=25); its first run was cut off by the job's 3600 s while staging, started again with timeout 0. Part 8 step 3 with --without-cipher = 979d04e494e0db96b2d72c2664d24c41663b1917 (n=29, p29.py, on n=27), red counterpart bb50d307d1eab13586569febcb92a0c120e1ed6c (n=28). Run 24 green 5 of 5, run 22 live test green. Always start runs with timeout 0. Next free number: 30.
