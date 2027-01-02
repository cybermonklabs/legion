# A person watches an agent in its real pod

[`agent-view-pods.ts`](../agent-view-pods.ts) runs a case of [`agent-view-cases.ts`](agent-view-cases.md) on an agent in the pod that the daemon made for it, and does to the daemon or to the pod what the part names.
It starts a [copy of the whole system](agent-system.md) for each case, with Envoy's servers as they are in production, so that the view goes through the `envoy-agent` beside the agent.

```
bun scripts/e2e/agent-view-pods.ts run --binaries DIR --out DIR --program omp --part daemon-down --case stop
```

The agent is the architect of an issue whose [text](../agent-view-texts/waits.md) tells it to plan nothing and to do what a person writes to it.
An agent with a task would get a reminder after each turn, and that reminder would start a turn that no case expects.

## The parts

- `daemon-down` stops the daemon, sees that no process of it is left, and runs the case.
  It looks for a daemon every two seconds while the case runs.
  Its control ends the agent's pod after the case: no agent may start until the daemon runs again, and then one must.

- `new-pod` gives the case an order that ends the agent's pod, and compares the pod before and after the case.
  Its control is a run with `--control`, where the order does nothing: the case must give UNKNOWN.

## What a run leaves

`--out` has the tape of the case (`tape.json`), the looks for a daemon (`daemon.jsonl`), and the requests to the model (`model.jsonl` and `bodies/`).

A proxy before the model counts those requests for the case `stop`.
It counts the requests of every agent of the copy, so it can count too many and never too few.
It also answers the 250 short messages of the case `long` itself, because those ask for one word each.
