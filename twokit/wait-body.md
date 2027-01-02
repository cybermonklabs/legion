**Outcome:** the live test of `envoy-follow` no longer runs out of CI's 60 seconds by chance, and the guide says what a program can miss while two versions of it run.

**Why:** `TestFollow_AStopLongerThanEnvoyKeepsMailIsAGap` failed once on a loaded node, and a red test like that can hold up a whole merge group. INFRA-9590.

**Change:**

- **The test starts the program only once the new read service reads old mail.** It stops the read service and starts another one with a later clock. The new one reads old mail 10 seconds later, when the lease of the stopped one is over.
- **Before, the program asked at once.** Nobody read old mail yet, so the read service told it to wait for a random 5 to 30 seconds. That wait is by design, so that not every session comes back at once.
- **The guide names a limit of a rollout.** If a new version adds or leaves out a topic, messages of that topic can be missing while both run, or go to the other version alone. The same holds after a rollback to the old version. So the old copy should stop first.
- **The changelog entry of #22449 names it too.** It said without a condition that a new version can start before the old one stops.
- **Nothing that runs in production changes.** The code change is in a test's helper, `mailservices.Read`, and the test's time limit stays as it is.

**Proven by:** the three live tests, 12 times each with and without the wait, on the build cluster at `952437a7dbf9` (run `20270102T081413Z-952437a7dbf9-4ace`). All of them passed. This is the time of `TestFollow_AStopLongerThanEnvoyKeepsMailIsAGap`:

| | idle | with 32 busy loops beside it |
| --- | --- | --- |
| without the wait | 21.7 to 40.8 s | 31.7 to 52.7 s |
| with the wait | 18.3 to 23.6 s | 23.9 to 26.8 s |

At the same commit `follow_live_test`, `//packages/envoy:go_vet_linux`, `//packages/envoy:go_vet_linux_tag_sets` and `//:gazelle_test` pass (run `20270102T081437Z-952437a7dbf9-7825`). After that commit only the guide and the changelog entry changed.

**Not proven:** the failure itself did not come back in these 24 runs without the wait. The longest took 52.7 seconds, and CI stops this target after 60.

Checks: `dispatch results --issue INFRA-9590`, head `@@HEAD@@`.
