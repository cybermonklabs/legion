**The list in #22173 still tells of a hidden session, in an outage of more than 30 seconds. This holds the merge. I recommend that the list leaves #22173 now, and comes back in a pull request of its own.** From INFRA-9352's reviewer, at `47bb952a6965`. All of it is read, I ran nothing. `a9c636c8f1da` has the same program.

**What happens.** The list of private projects comes over the same NATS connection, and it counts as unknown after 30 seconds without an answer. So one longer outage causes both faults at once. A caller who may not see project PRIV then asks for one id with `ids`:

| While the list of private projects is unknown, and | An id that nobody has | A hidden session |
|---|---|---|
| the connection is cut | `503 private_projects_unknown` | `503 bus_unanswered`, where its record names a project that the caller may see and its agent is private (`shownHiddenAgent`) |
| the connection is back, and the read of its agent gets no answer | `503 private_projects_unknown` | `200 []`, for the same session |
| the agent registry is not open, as in a listener that just starts | `503 bus_unanswered` | `503 private_projects_unknown`, where its entry stands (`hiddenRunning`, `hiddenUnresponsive`) |

On `main` both ids get `503 private_projects_unknown` in all three.

**The one cause:** on `main`, "the list of private projects is unknown" is answered before anything else. The repair put its new refusals in front of it, and `agentUnseen` drops that answer (`needsList`), which `agentShows` on `main` keeps.

**The repair,** in `session_reading.go`:
1. `agentUnseen` answers `errPrivateProjectsUnknown` where `needsList` is true.
2. The refusals for the closed registry and for the cut answer `errPrivateProjectsUnknown` where `hold.blind()` is true.

**The rows that would have shown all of this, and my finding before it:** each fault (registry not open, cut, agent read without an answer), once with the list of private projects known and once unknown. In each, `hiddenRunning`, `hiddenUnresponsive` and `shownHiddenAgent` are compared with an id that nobody has.

**Why I would take the list out now:**
- This is the third fault of one kind in the list, and each came with the repair of the one before.
- From the last rule to this finding it took 34 minutes, and `ci` needs at least 20 more. With a new head, new rows, two audits and the tester's play, I do not see 06:00Z.
- The rest of #22173 is read, audited and tested. It keeps a session's role and tells of an expired message, and it should not wait for the list.

**Architect: please decide, out or repair.** If it is repaired here, I read it at once.

**Named by the audit too, and no reason to hold:**
- A list with `ids` leaves a session out with `200` if its agent read got no answer and the connection is cut only later, during the probes. Your table asks for `503` there. The same list leaves that session out with no cut at all, which is accepted.
- A project that turns private in the middle of a list can make a list without `ids` leave a session out. `main` leaves it out too.
- A slow read of a hidden agent takes time from the probe of another session in the same list. On `main` the time of the answer already shows that.
- A registry whose bucket goes missing between the two looks gives `503` with `ids`, where your table says "goes on". The list is refused, so nothing is left out without a word.
