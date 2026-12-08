# Fixtures of separate-pod

Each directory here is one real scored run of the scenario `separate-pod` at the head, the run the
scorer's tests in `rig.test.ts` ("The scorer on real runs") read. Each comes from a build Job that ran
`scored-job.sh separate-pod head --case <kind> --count 1` at commit `a408960ae877` on 2026-11-29, and
is copied from that Job's store (`RT_STORE`, the runner's store of the Job's key; `scored-job.sh`, "The store"):

| Run | Kind | Job |
| --- | --- | --- |
| `separate-pod-root-head-1` | a root's architect | `legion-separate-pod-ccjzz` |
| `separate-pod-child-head-1` | a child's architect | `legion-separate-pod-qs9g9` |
| `separate-pod-implementer-head-1` | the implementer | `legion-separate-pod-l8gsn` |
| `separate-pod-tester-head-1` | the tester | `legion-separate-pod-6wfkg` |

Each holds the files of the run the scorer reads, as the Job stored them: `world.json`, `built-from`,
`out.txt`, `held.txt` where the run has one, `dispatch.json`, and the session's own transcript under
`sessions/`. A subagent's transcript is left out. Each transcript has one change: the model gateway's
in-cluster address, which Oh My Pi writes into each assistant message's `promptCacheModelKey`, is
`http://model-gateway.invalid`. After that change no file holds a cluster address, a Google host, a
service account, a token or a private host. The base64 strings in the owners' transcripts are the world's own documents and edits as the agents wrote them (`dispatch` command arguments), not credentials. Each transcript is then compressed with `gzip -9n`, and
the tests unpack it into a scratch copy before they score it.

Do not edit these files. To replace a run, take a new one from a Job's store, and make the same change
of the gateway's address and the same check for private patterns before you add it.
