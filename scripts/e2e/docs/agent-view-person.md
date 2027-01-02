# agent-view-person.ts

[`agent-view-person.ts`](../agent-view-person.ts) is a person in Dispatch's live view of one agent, without a browser (INFRA-8609).
It opens the same live socket as the page and makes the same calls.
The live proofs of a staging deployment use it. It is the program that `AGENT_ROLES_VIEW` of [`agent-roles.sh`](agent-roles.md) asks for.

`scripts/e2e/agent-view-person.ts` with no argument lists the words and what each one prints.

It needs two settings:

- `AGENT_VIEW_DISPATCH_URL`, the address of Dispatch.
- `AGENT_VIEW_TOKEN_FILE`, a file with a personal token.
  A read-only token does not work: Dispatch refuses it on the live socket.

Three things differ from the page:

- It subscribes again when Dispatch ends the view, but it does not open a closed socket again.
- It puts the rows in the order of their times.
- `crowd` opens its views on one connection each, in one process.
  Dispatch shares one connection to an agent between all views of it in one server, so `crowd` on one agent does not fill the limit of connections.

`scripts/e2e/agent-view-person.ts --self-test` runs each word against a stand-in of Dispatch, and needs no deployment.
