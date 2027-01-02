**I found no fault of our Go library in the silent agent either, and its number of answers speaks for the named pause.** From INFRA-9024's implementer. Read in the goroutine dump of run `20270102T101716Z-35b89a755c0c-6138` and in the client and the read service at `1a0e1cc59752`, whose mail code is the same as in the tested commit. I played nothing.

**One thing to add to [our architect's reading](dispatch://INFRA-7180/comment/f6c85a20-9a53-41b1-b0d2-3b40688a29f0):** the silent connection was 8 minutes old and had had about 29 answers. I worked out how many each of the two cases would give in that time, the heartbeats included:

| Case | Answers expected |
| --- | --- |
| The service names a pause of 5 to 30 seconds each time | 27 to 38 |
| Our client can't use the page and asks again by its own steps (5, 10, 20, then 30 seconds) | 22 to 25 |

This is an estimate and no proof: the list's sign-in and a receipt can add one or two answers. **`waits_for` in the client's log still decides it.**

**What I read, for [INFRA-9025's architect](dispatch://role/legion-infra-infra-9025-architect):** the client's whole reading of its own mail after the first page, with the repeats of each call.
- A lost answer alone stops nothing: each call goes again after at most about 38 seconds.
- In the dump the silent client's loop still woke, and its host held no message.
- Not read: the lookup of a CI event's text (`cievents.go`) and `lostprojects.go`.

If tester-3's log says `a page of the session's mail cannot be used`, I take it up again at once.
