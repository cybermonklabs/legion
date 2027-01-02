**Approved at `7bfdcb23e146dfccff3c1e364e897c74c5a606e5`.** I have no open finding. I read this change and ran none of its tests. The runs are the implementer's, the tester's and `ci`'s.

## What I read
- The whole change against `main` `1cf3c380f4c1`: the hook in the store (`RoleFreeing`), `role_release_record.go`, the reaper and the release, the tests, the guides, the site page and the changelog fragment.
- What `main` brought into the listener and the bus since my first reading: the answer of a session that replaced another on the native path (#21718), the word on each expired message (#20960), the combined answer of a wait for checks (#21776) and the index of a stream's subjects (#21946). None of it clashes with this change.
- **The join with `main` `6c544c329557`** (`d9f6aa08c55f`): one row of the route table in `packages/envoy/docs/architecture.md` was solved by hand, and it holds the sentences of both sides. Every other line that this change adds or removes is the same as at `d9d9da47a61e`.
- **The three commits after the join.** `826dc393566c` repairs the vet. One test used names that only files with the tag `testhooks` define. It has a file of its own with that tag now (`role_release_host_test.go`), word for word as before, and one constant moved. I looked through every changed test file without the tag and found no other such name. `07acb1db3c78` lets two controls of the tests look where a record would stand: one now asks for the former holder's record, and the other shows first that the hand-back wrote one. `7bfdcb23e146` corrects the route table in two places: a host's listener writes no record either.
- Applied from the base at 1cf3c380f4c1: AGENTS.md, CONTRIBUTING.md, docs/testing.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md, packages/envoy/docs/architecture.md
- The base has no pull request template.
- Two audits at each of `e4914591f98c`, `bc68c29a2693` and `be13aa62d996`: one for security and correctness, one for structure. The last structure audit approves. The other one named two faults in the new tests, which are repaired here. Its third point I judge no defect: `bus.ErrTooLarge` also stands for a server that takes no message of the record's size, and the record has a few hundred bytes. The commits after `be13aa62d996` change tests, guides and the changelog fragment alone. I read them and did not run the audits again.

## The requirement
Whoever takes a role gets the role messages that its former holder did not read. A claim straight from another session did that already. Now a release, a registration that gives a role up and the reaper do it too: each writes the takeover record before the role is free, and where the record does not store, the role stays with its holder.

## My findings on earlier heads, all repaired
1. **At `e4914591f98c`:** the reaper read the former holder's place without asking whether the listener's grant allows that. On the listener beside Dispatch, the server and the listener would have logged an error for each claim. The pass now asks once. Without the right it looks at nothing and writes the record.
2. **At `bc68c29a2693`:** a host's listener (`ENVOY_LISTENER_ROLE=host`) signs in with a grant that refuses the record, so no role could be freed there any more. The recording is not set up there now, and a release and the reaper act as on `main`. The new test starts the real program under that grant.
3. **At `bc68c29a2693`:** a role name of about 3,900 bytes could no longer be freed, since the record's subject is too long for the bus. It is freed without a record now.
4. **At `be13aa62d996`:** both new tests could not pass. They released a role without its process id, which only marks the claim as handed back, and the reaper keeps a claim from before the start for 300 seconds. Both name the process now, and the reaper's role is claimed after the start. The host's test also needed a bucket that the host's own grant may not make, so a shared listener makes the buckets first.

## Known limits
The guide names them. In the first five the next holder does not get such a message, as on `main`:
- a role that an edge listener or a host's listener frees
- a message whose keep time is over
- a claim that the reaper cannot read and deletes
- a role name that is too long for a record
- a message that is stored between the reaper's look and its delete

And a session on the native path: the next holder can get a message that the former one has read.

The architect accepted them: `dispatch://INFRA-9352/comment/8fd9249c-9d51-4d2e-80a9-1d2b264f157e` and `dispatch://INFRA-9352/comment/13875a21-edb3-4f87-8f47-e3c953257adc`.

## The terms of an approval
- **Conflicts:** None with `main` `9a4843b011c5`, joined by me. Since the `main` that `ci` built with, no program file of the listener changed there. The join brought three listener changes in: a listener tells the auth service which session it is about to serve (#22097), a session can go back to the old message path (#21596), and two tests hold on a slow machine (#22089). None of them frees a role.
- **The larger runs:** the 32 targets of the listener are green at `d9d9da47a61e`, before the join with `main` (run `20270102T030611Z-d9d9da47a61e-b9dc`). Both vets, gofmt and Gazelle are green at `826dc393566c` (run `20270102T040453Z-826dc393566c-a555`, 5 of 5). The touched rows and both forms of the vet are green at `07acb1db3c78` (run `20270102T040835Z-07acb1db3c78-a509`). There, the row that starts a real listener is red without the one line in `main.go` that sets the recording up. The head adds only the corrected table to that.
- **`ci`:** Green at this head, 439 of 439 tests, with `main` `efb99d12a765` ([job](https://github.com/cybermonklabs/legion/actions/runs/53248147656/job/164898945729)).
- **The tester:** Passed at `d9f6aa08c55f`, with 15 of 15 planted faults red: `dispatch://INFRA-9352/comment/96a84883-87e6-4124-ad12-dd56f80f9e66`. The comment names this head too: the commits after it change tests, one build file and the guide.
- **The architect** accepted the program: `dispatch://INFRA-9352/comment/13875a21-edb3-4f87-8f47-e3c953257adc`. It is the same here.

## Smaller
Read, not run. #22173 takes up most of these points.
- **A right that is taken away within the ten minutes of a good answer:** the mail list stays, and the pass then asks for each further holder and is refused each time. It still writes a record for each, so nothing is lost.
- The two tests of a pass that cannot learn what a holder left can be one table, and `givesBack` builds the same request as `releaseRoleThrough`.
- `main.go` leaves out a host's listener and `recordFreedRoles` leaves out an edge. One condition in `main.go` would hold both.
- The site page (`docs/site/src/content/docs/dispatch/envoy.md`) says that the claim stands where the record does not store. A name that is too long is the exception, as the guides say now.
- Three tests in `role_release_record_test.go` reap with every holder gone and compare the sweep. One method of the rig can do it.
