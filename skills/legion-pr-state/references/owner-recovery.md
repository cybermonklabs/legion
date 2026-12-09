# Owner failure recovery

Read this before acting on a persistent failure of an architect at its own step or retro.
General owner steps and owner retro remain staged until their execution support is enabled.

1. Read the issue's current assignment, generation, phase and newest `worker-died` notice.
2. Distinguish a repeated failure from a cause that persists at every start.
   Repeated failures alone require no controller action while Legion restarts the owner.
3. For a child with a persistent cause, stop its task only where stops are permitted.
   If `PLAN_NOT_TAKEN` prevents that stop, ask the person whether to park the issue.
4. For a root with a persistent cause, ask whether to park it.
   Do not use the ordinary backlog/todo restart as a substitute for this decision.
5. Use a stable park-ask key: `owner of <KEY>'s step fails: <cause word>, generation <n>`.
   Identify the cause and generation, not the changing failure timestamp.
6. Before acting on a `Park it` answer, read the record again.
   Act only while the root remains at that step and its newest architect failure still names that cause.
7. Take no failure-driven stop or park action for a done issue's owner retro.
   Its after-close run ends at its configured bound.

An owner-step notice belongs only to that issue's architect and waits for that architect.
Recover the correct claim. Do not complete the step in another architect's session.
