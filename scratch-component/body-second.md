## Outcome

Whoever runs a NATS hub of their own can read how to run its login as the program `envoy-login`, with the component `gcp:EnvoyLogin` or without it, and how to change from the login inside Cipher to the program.

## Why

INFRA-9351. The hub's login leaves Cipher in a later release. Everybody who runs a hub has to change before that, and needs the order of the steps.

## Change

- **`infra/README.md`, "Deploy the login":** the inputs of the component, the Secret and the ConfigMap with the program records that the operator makes, the order of a first deploy with Cipher and without it, and how an operator reaches the program's port, which has no TLS.
- **`infra/docs/nats-hub.md`, "Two ways to run the auth service":** inside Cipher or as a program, and the steps from one to the other and back.
- **`deploy/README.md`, "A hub with an auth service":** the whole file of a hub, and the settings of both ways for Cipher and for the program.

## Before the merge

The guides describe what the program does once it answers, with its routes, with Cipher's questions to it and without Cipher. They also name the program records and the command that writes the first ones, which #22819 brings. So this merges after the pull requests that bring these. Each name of a setting in the three guides is then checked against the code once more.

## Contract change census

None: only guides and a changelog entry change.

## Not proven

- Nobody has started a hub from the blocks of settings yet.

## Verification

@VERIFICATION@

Chain: after the component's pull request and the program's (`@MAIN@`).
Checks: `dispatch results --issue INFRA-9351`, at `@HEAD@`.
