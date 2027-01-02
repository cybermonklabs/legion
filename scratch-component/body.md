## Outcome

Somebody who runs Envoy on a GKE cluster of their own starts the login of their NATS hub, the program `envoy-login`, with one component: `gcp:EnvoyLogin`. It works with Cipher, or with a sign-in service of their own.

## Why

INFRA-9351. The hub's login leaves Cipher and becomes a program of its own. Before the login's code leaves Cipher, everybody who runs a hub needs a way to start that program. INFRA-10180 writes a component for AWS and a compose file from the same core.

## Change

- **The component `gcp:EnvoyLogin`** makes a Deployment of three copies with its account, a Service for the program's routes, a NetworkPolicy, a PodDisruptionBudget and a PodMonitoring. It gives the program its settings, its three tokens and the three seeds from a Secret that the operator makes.
- **What no platform changes stands in `infra/core/envoy_login.go`:** the copies, ports and times, the settings, the tokens, and `envoy-login migrate` in an init container where there is no Cipher.
- **A wrong input is refused by its name** before anything starts. `settings` takes only names that the program knows and that the component does not write itself. It refuses `BROKER_NATS_PROGRAM_RECORDS_FILE` with its own sentence, since the component has no input yet that mounts that file.
- **The names of the program's settings** stand in `internal/envoylogin/settingnames`, which imports nothing. So the plugin does not link Cipher's packages.
- **Guides:** the inputs and the order of a first deploy, the two ways to run the login and the change between them, and whole blocks of settings for a setup without the component.

## Before the merge

`main` has no `envoy-login` that answers yet, and the guides and the changelog describe one. So this merges after the pull requests that bring the program: its answer, its routes, Cipher's questions to it and the setup without Cipher. No test here needs them.

## Contract change census

| Contract | Written by | Read by | What the reader needs |
| --- | --- | --- | --- |
| The inputs of `envoy-infra:gcp:EnvoyLogin` and its output `serviceAccount` | an operator's stack | this component | nothing, it is new |
| The entries `callout.nk`, `account.nk`, `xkey.nk` and `database-url` of the Secret | the operator | the program's pods | the Secret stands before the component |
| The program's settings, by the names in `settingnames` | `core.EnvoyLoginWorkload.Env` | `envoy-login` | a release of the program that answers |
| `authCallout` and an entry of `users` | the operator, with the hub's values | the hub and this component | nothing, both forms are the hub's own |

## Not proven

- No run starts the component on a real cluster. INFRA-10180 does that on its own setup.
- No test here reads the settings with the program's own reader, since that is not on `main`. Three setups through that reader come with the program or right behind it.

## Verification

Every test ran on the build machines.

@VERIFICATION@

Chain: after the program's pull requests, see "Before the merge" (`@MAIN@`).
Checks: `dispatch results --issue INFRA-9351`, at `@HEAD@`.
