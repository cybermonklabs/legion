---
name: agent-secrets
description: Use when a command needs a token, key or password, when storing a secret for agents, before reporting a service or API unreachable, or when instructions name `agent-secrets`.
---

# agent-secrets

Use the secrets broker's client to pass granted secrets to one command through its environment.
Keep the values out of your own shell and transcript.

**Done when:** you have read the result and taken the action it calls for. If a request is pending, read and act on its final status later.
For a secret write, start at [Store a secret](#store-a-secret).

`agent-secrets --help` lists every form, flag, environment variable and exit code.
The [troubleshooting guide](https://cybermonklabs.github.io/legion/broker/guides/troubleshooting/) explains each message the client prints.

## 1. Find the secret name

- **Use the recorded name.** Get it from your instructions, role prompt, skill or issue. Request a profile by its name, not its `source` (the secret it uses).
- **Look in the store only with read access.** If your cloud credential can read it, `secret list` can name secrets in that store. See `agent-secrets --help`. The broker does not list available secrets for a session.

## 2. Request a grant

Read `skill://agent-secrets/references/github.md` before requesting a GitHub profile so you can scope the grant.
If your session must not block, pass `--wait 0s` and read the decision later.
See `skill://agent-secrets/references/pending-requests.md` for status lookup, grant reuse and overlapping requests.

- **Request only what the current work needs.** The broker records every request and its reason against your session.
  A request can reach a person.

- **Give the approver a reason.** Write one sentence in `--reason` that the approver can decide on, and name your issue in it.
  If a person or the model judge decides and `--reason` is missing, the broker denies the whole request.
  If no name needs a person or the model judge to decide, the reason is optional.

- **Use the key's approval guidance.** `secret show` prints who decides for that key and the guidance the model judge uses.
  Follow the guidance for each key in `--reason`.
  The judge grants the request or refuses it for good (77).
  If the judge cannot decide, it sends the request to the key's person.

- **Use the approval already in Dispatch.** A request awaiting a person is already in their Dispatch Inbox, with a link to the [broker's approval page](https://cybermonklabs.github.io/legion/broker/concepts/#approvals).
  Continue work that does not need the secret. Read the decision before resuming work that needs it.
  An ask, comment or message asking for that approval would duplicate the Inbox row, so open none.

## 3. Run the command with the grant

- **Find the variable.** The client supplies granted secrets through `<command>`'s environment. It defaults to the requested name if it is a valid shell variable name. For a profile, that is the profile name, not its `source`. See `agent-secrets --help` for `NAME=VARIABLE` and variables set by the airlock.
The command runs only if the broker grants every name.

- **Expand the value in the command.** If you use `sh -c`, put its script in single quotes so that shell expands the secret.
  Double quotes let your own shell expand `"$NAME"` before the broker supplies the secret.

- **Send headers on standard input.** Give `curl` the header with `-H @-` so the value is not in any command's arguments.
  This example shows the run's `<command>` for Slack's `auth.test` method:

  ```sh
  sh -c 'printf "Authorization: Bearer %s" "$LEGION_SLACK_BOT_TOKEN" | curl -sS -H @- https://slack.com/api/auth.test'
  ```

- **Keep output free of secrets.** The transcript keeps everything a command prints.
  Never print a value or use `curl -v`, `curl --trace` or `set -x` around it.
  Those options write the header.

- **Choose the service route.** Run Slack read methods through `curl` under this client.
  Use `slack_post` to send every Slack message.
  Each call permits one send, at most 4,000 characters, to one channel or one thread in that channel.
  For GitHub calls from a Kubernetes pod or for GitHub Actions stores, read `skill://agent-secrets/references/github.md`. Legion sets `POD_UID` in its pods.

To check a value's shape, compare values or extract a credential from JSON, read `skill://agent-secrets/references/inspect-a-secret.md`. Keep secret values out of the output.

Read `skill://agent-secrets/references/airlock.md` when a value fails its shape check, starts with `agent-secrets-placeholder-`, or the proxy in the run's `HTTPS_PROXY` refuses a call.
Read it also before keeping a credential for use after the run.

## 4. Read the result

Read `skill://agent-secrets/references/exit-status.md` when the run exits with a status other than 0, before you ask again or report it.

Read the response body as well as the exit status. Keep any secret values in the body out of the transcript.
Slack and many HTTP APIs answer `200` with `"ok": false`.
Send a JSON body to `jq` straight from `curl` or through `printf '%s'`.
Do not send the body through `echo`, which can turn a `\n` inside a JSON string into a control character.

For a GitHub profile's `401`, `403` or `the profile NAME left out …` message, use the diagnoses in `skill://agent-secrets/references/github.md`.

## 5. Before you say that a service is out of reach

1. **Use the right credential route.** Run the call through `agent-secrets`. For a Slack message send, use `slack_post` instead.
   For `agent-secrets`, use the secret your instructions name. If they name none for that service, report that instead of guessing.
   Include the instructions you read and the source of this process's broker identity as the client prints it.
   `agent-secrets --help` names the form and option for that identity.

2. **Read the identity error.** If the client exits 1 with `no broker identity for this process: …`, report that line.
   It says why each source had no identity.
   On a person's own machine, the person signs in or logs the machine in with the corresponding forms in `agent-secrets --help`.

3. **Follow the GitHub access branch.** If GitHub returns `404` with your session's default GitHub credential, follow the `404` instructions in `skill://agent-secrets/references/github.md` before reporting.

4. **Show the evidence.** Report the service unreachable only with the command you ran and the output you saw. Omit secret values.

## Store a secret

Read `skill://agent-secrets/references/store-a-secret.md` before creating a secret or replacing its value.
