# Deploys and acts on Huma: state on 2 January, 09:35Z

- tests-mount-modules: handed to INFRA-10590 (branch stays at 7c13dc21231c; control-main-mount holds main 4245588037548). Not ours any more.
- Base of both now: #22047's OLD head a084ec06899e (never dc2fc2b429cd). Join main ONCE, after #22047 has merged (about 13:00Z; its head is 8d37ad641a01).
- At that join POST /deploys must state in its policy what its kept answer names (platform/resource/resource.go, dispatchops/priorities/priorities.go), no longer in api/usecases/request_key_sight.go.
- INFRA-10469/schemas-and-304: its two commits are carried unchanged only if ours is ready before it is on main.
- Panic "the composition leaves out a route" or "a row the going catalogue cannot hold" in tests that register package api alone: stand on legion/INFRA-10590.register-modules. At 09:17Z that branch (f2d84956c3cb) was a plain main commit and did not hold the cure yet.

## Deploys: INFRA-10462/deploys-on-huma = 6ef3f37b0253249ceff387c05872f566d8d85148
Made by onpriorities.py <base>. Runs: step.sh, tag p1 (gen-p1.log, p1-0.log, sbs-p1.log). The head on the old shared base: wip-deploys-old-shared (b7b4b9dd4148).
## Acts: INFRA-10462/acts-on-huma = see acts.head
One more operation of dispatchops/priorities (acts2/commit.py <base>), no set or module of its own. The older form is acts/. Runs: step2.sh, tag q1. break_acts.py does not fit this form yet: break listActs in api/issues/priority_operations.go.

## Side by side so far: sbs5 (20270102T054000Z-d5398063fc64-0782), see sbs5-huma-own.txt and sbs-own.py
- Our decoder: only the sentence of a deploys-only token's refusal names its routes in another order.
- Huma reads: NUL_CHARACTER, INVALID_UTF8, INVALID_LIMIT, INVALID_OFFSET, INVALID_QUERY become INVALID_INPUT; 201 becomes 400 for a member sent twice and a member in capitals; an undeclared query key of a caller of another project is 403 before 400. Not explained: request_keys rows at requests 38407 and 38411.
- Reds of r1 at b7b4b9dd4148 not explained by the panic: second_addresses_1 and _3, caller_reads_5, sight_walk_3, limited_walk_1 and _11, access_cases, rest, writes.

## 09:55Z
- Deploys 6ef3f37b0253: run 20270102T092742Z-6ef3f37b0253-3007, gazelle 0, openapi 0, openapi check 0, vet 0, vet hooks 0. Its artifacts (gazelle.patch, schemas.patch) not read yet: both must be empty.
- Acts head f7393382577d06141a860de7d48b909f2c04e5e0, generator run 20270102T093713Z-f7393382577d-d628 was running.
- Running behind them: own tests (p1-0, q1-0, q1-1), comparisons (sbs-p1, sbs-q1) against a084ec06899e, acts' red control (ctl-0, branch acts-on-huma-control). If the pod went, find them by head in gs://theorem-build-io/out/legion/<run id>/pod.log and results/legion/<run id>/artifacts.tar.gz, or start again with step.sh and step2.sh.
- request_keys rows of sbs5 explained: where Huma reads, it refuses the input after the key is claimed, so the row is written and released. Not at the served address.
- deploys body says "which no caller reads" of the changed sentence: check it (grep "may call only the routes Dispatch").

## 10:20Z
- Deploys now 4d6d3838acc0249a96a49cf549d1b72ab0f38b4e: order.py keeps the order of the routes in the refusal of a deploys token (tests pin the sentence: refusal-bytes.json, caller_introspection_test.go, deploys_token_test.go). Its runs: gen-p2, p2-0. The comparison sbs-p1 is of 6ef3f37b0253, before this.
- gen-p1: gazelle.patch and schemas.patch are empty.
- Acts: the test returned a value for a pointer; new head in acts.head, runs q2 and ctl.

## 11:15Z
- Deploys 4d6d3838acc0: gen-p2 all 0; own tests 20270102T104528Z-4d6d3838acc0-9651, 13 of 14, the one red is the catalogue panic in delivery_test_shard_1 (needs INFRA-10590).
- Comparison sbs-p1 of 6ef3f37b0253 gave no report: the tool could not replay event_recipients_written on the base side.
- Acts 0b39b493ae8d5d47a2445e1a1172c46423cd8583: gen-q2 all 0; 20270102T103820Z-0b39b493ae8d-179f 10 of 10; 20270102T103819Z-0b39b493ae8d-67ec 7 of 8, red: declared_test.go wanted 4 operations of the priorities. Now 5, head e7b9e79fa776f975a1e713cd2bb8b841bc69971a, runs q3-0 and q3-1. Only that test differs, so the comparison sbs-q2 of 0b39b493ae8d5d47a2445e1a1172c46423cd8583 holds for the production code.
- Red control of the acts: 20270102T101514Z-44c27c3e5fc3-39a6.

## 11:50Z
- Acts e7b9e79fa776: own tests green, 20270102T112328Z-e7b9e79fa776-c05f (10 of 10) and 20270102T112328Z-e7b9e79fa776-e859 (8 of 8).
- The acts comparison (sbs-q2, head 0b39b493ae8d) failed too, both variants, as the deploys one: world "writes, test hooks off, projects public, part 2 of 4", replay of event_recipients_written on the base side.
- Main, 11:45Z: narrow the comparison to our own routes, as HumaReads does (20270102T094855Z-acd357afe908-e6b9, 20270102T100637Z-be3f3e00666b-e201; branch INFRA-10462/wip-humareads) or Search (f/search/sbs/, scratch4.sh, 20270102T102922Z-61f020824784-5c9b). If the replay still stops the base side, leave that one world out and say so in the text.
- #22047 is at 84328b6b992b, on main about 13:00Z or later. If INFRA-10590's cure is not on main then, carry it as HumaReads does for index: seven test files of 7c13dc21231c.
- If TestEveryRowThatDoesNotAnswerAsOfRefusesIt is red for a new read: carry INFRA-10471/wip-as-of-huma-1 (ede66cb836), one file, unchanged.
- Due on main by 5 January 24:00Z.

## 12:40Z
- Narrowed comparisons on the base a084ec06899e (sbs/pod.sh passes --route for each of our routes): every world ended, none left out.
  - deploys 4d6d3838acc0: 20270102T115831Z-4d6d3838acc0-5c14, 362 requests, 6 worlds. served: 2 differences, both in request 73, Setup 1 (store writes that the tool replays, not a request to our routes): delivery_rank_order_wakes is keyed by the writer's transaction number, one apart. In the huma variant the other side is ahead, so it is chance. huma: 340 in 88 requests, kinds in n1-classes.txt, all of them known.
  - acts e7b9e79fa776: 20270102T115843Z-e7b9e79fa776-7f2b, 219 requests, 4 worlds. served: no difference. huma: 100 in 27 requests, all a 400 with Huma's code INVALID_INPUT in place of NUL_CHARACTER, INVALID_UTF8, INVALID_LIMIT, INVALID_OFFSET, INVALID_QUERY.
- Main, 12:00Z: the base is now the closed group's tree eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882 (refs/train/check/g0102-5b; the ref has moved on to 22525e23fb32, four commits of tests). #22047 is in it. On main between 12:30Z and 13:00Z. We push after the other lanes, when Main gives the word.
- join.py <deploys|acts> <old base> <old head> <new base> carries either commit to a newer base. On that tree POST /deploys gained OwnerBusyRefusal (kept in our policy) and the kept answer moved into our policy, out of api/usecases/request_key_sight.go.
- Heads on the old base: deploys.head.a084, acts.head.a084.
- HumaReads' index branch 7f00c243d7f1; INFRA-10471/wip-as-of-huma-1 is now at 5af5e8e94c04 (two commits after ede66cb836, the same file).

## 12:50Z
- Main: ACTS FIRST, on eb50b83d0658, then its text, so that it opens when the group is on main. Deploys wait for INFRA-10590 (carry nothing of it); test them on the joined tree.
- Scratch branches: wip-acts-on-train 002a234e67d2 (acts.head.train), wip-deploys-on-train 5373ff032b27 (deploys.head.train, without the cure), wip-cure-on-train (cure.head: eb50b83d0658 and INFRA-10590's 47d576002cee, conflicts solved by cure.py; routes/access_log_test.go:189 converted too, which 10590's branch misses on this tree). Deploys on the cure: join.py deploys a084ec06899e 4d6d3838acc0 <cure head>.
- Labels from the real targets of the tree (tg1.targets, made by targets.sh): o0, o1 the acts' own; w0.. the walks (routes, sight, access, rest, requests, census, app); q0 the issues shards for Main's question (red on the group's tree in three tests with "create priority: 404"; does the cure make them green?).
- Runs: t1-o.out (own), cure-q.out, n2a.out (comparison of the acts on the new base), gen-t1a.out and gen-t1d.out (generator).

## 13:50Z
- Acts 002a234e67d2 on eb50b83d0658: generator 20270102T123122Z-002a234e67d2-0745 all 0; comparison 20270102T125404Z-002a234e67d2-432f (served: no difference; huma: 180, known kinds); own tests 20270102T124817Z-002a234e67d2-5b81 (10 of 12) and -b210 (10 of 12), red: issues shards 1, 2, 3 and projects_test_shard_1; control 20270102T131342Z-806f6734f04c-3e04 red for the intended reason (and projects_test_shard_1, as without the break); walks t1-0..t1-7 (lists w0..w7) 110 of 110 green: -af0d -d4f6 -e1e9 -b6a6 -5822 -5e31 -1b4f -8635. w8..w13 running (t1-w.out). The logs of the own tests are o-t1-0.log and o-t1-1.log (runall names a log by tag and number alone: give each list its own tag).
- Biome reads no file of either change.
- Why the issues shards are red on the group's tree: api.RegisterForTest handed as a VALUE to testserver.BesideRequests (limited_member_creates_issue_test.go:58), so no modules, and create priority is 404. Six files do so: tests/access/request_pool_own_writes_test.go, tests/checks/architecture_tree_request_pool_test.go, tests/issues/duplicates_request_role_test.go, tests/issues/limited_member_creates_issue_test.go, tests/projects/project_list_request_pool_test.go, tests/rest/push_subscriptions_request_pool_test.go. INFRA-10590's 47d576002cee has none of them converted, nor routes/access_log_test.go:189. cure.head (wip-cure-on-train) has all of them; run cure2-s.out.
- projects_test_shard_1: storetest "lost index: comments is read whole" at ReadIssueParts issue_read.go:290, no failed test. On the bare base: base-r.out.
