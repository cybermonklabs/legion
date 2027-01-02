# agent-architect.sh

The script shows that the architect of an issue acts in Dispatch with its own login, on [a copy of the whole system](agent-system.md) with a real agent program and a real model.
The acts are the commands `dispatch plan register`, `dispatch task take` and `dispatch issue close`.

Start the copy with the settings of the architect's program, and the case on it:

```
bun scripts/e2e/agent-system.ts --program omp --binaries DIR \
  --settings scripts/e2e/agent-architect-texts/omp.yaml -- \
  "$PWD/scripts/e2e/agent-architect.sh" --program omp --case acts --run-dir DIR
```

`--program` of the script is the program of the architect: `omp`, `claude-code` or `codex`.
The case exits 2 when the architect on the copy runs another program.
The issue texts and the settings are in `scripts/e2e/agent-architect-texts/`.

|Case|What happens|What must hold|
|---|---|---|
|`acts`|The architect registers the plan of its own issue and the plan of an issue below it, closes another issue below it, and takes the task of the second plan|Dispatch has each act with the session of the architect as its actor; the daemon starts a task of the first plan; the daemon launches the taken task once, and its report is on the issue that has the task|
|`refused`|The implementer, the architect of another tree and an architect that was replaced each run the three commands|Each command exits 1 and says why, Dispatch answered 403, and the plan, the task and the issue are as before|

Dispatch may also answer the architect of another tree 409 for the take, because another team has the task.

The architect that was replaced no longer runs.
So the script keeps the login of one of its programs in the pod, has the daemon start another architect, and then runs the commands with the kept login.

## The name of the task

The architect first takes the task by the name that the plan gives it.
When Dispatch does not know the task by that name, the case fails, and the architect then takes it by its key, so that the run still shows the rest of the take.

## The daemon did not do the act

The daemon does not log the requests that it gets, so its log cannot show that the architect did not ask it.
The script reads Dispatch's log of its own requests in its place.
The request of each act must come from the session of the architect, and the daemon must have sent no such request before it.
When that log has no request of the daemon at all, the act is UNKNOWN.

## The issue that is closed

Nobody merges on the copy.
The issue for the close has a document, no pull request and one check.
As the person of the copy, the script records the pass of that check and approves its document, because Dispatch counts the checks of an approved document alone.
It asks Dispatch whether something holds the close before it writes to the architect, and exits 2 when something does.

## Results

Each act and each refused caller has one line, with its requests and its events under it.
The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case.
`scripts/e2e/agent-architect.sh --self-test` gives each judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
