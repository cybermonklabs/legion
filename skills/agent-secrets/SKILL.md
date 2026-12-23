---
name: agent-secrets
description: Use when a command needs a token, key or password, when storing a secret for agents, before reporting a service or API unreachable, or when instructions name `agent-secrets`.
---

# agent-secrets

Use the secrets broker's client to pass granted secrets to one command through its environment.
Keep the values out of your own shell and transcript.

**Done when:** you have read the result and taken the action it calls for, including reading a pending decision later when required.
For a secret write, start at [Store a secret](#store-a-secret).

`agent-secrets --help` lists every form, flag, environment variable and exit code.
The [troubleshooting guide](https://cybermonklabs.github.io/legion/broker/guides/troubleshooting/) explains each message the client prints.

## 1. Find the secret name

Get the name from your instructions, role prompt, skill or issue; these sources can name profiles, such as a GitHub profile with a `source`.
If your cloud credential can read the secret store, you can also use `secret list` to find a name in that store (`agent-secrets --help`).
The broker tells a session no names.

## 2. Request a grant

Read `skill://agent-secrets/references/github.md` before requesting a GitHub profile so you can scope the grant.
Read `skill://agent-secrets/references/pending-requests.md` before a nonblocking request, a rerun in the same session, or a request that may overlap one already pending in that session.

- **Request only what the current work needs.** The broker records every request and its reason against your session.
  A request can reach a person.

- **Give the approver a reason.** Write one sentence in `--reason` that the approver can decide on, and name your issue in it.
  If a person or the model judge decides and `--reason` is missing, the broker denies the whole request.
  If the broker grants every name at once, the reason is optional.

- **Use the key's approval guidance.** `secret show` prints who decides for that key and the guidance the model judge uses.
  Meet that guidance in `--reason`.
  The judge grants the request or refuses it for good (77).
  If the judge cannot decide, it sends the request to the key's person.

- **Use the approval already in Dispatch.** A request awaiting a person is already in their Dispatch Inbox, with a link to the [broker's approval page](https://cybermonklabs.github.io/legion/broker/concepts/#approvals).
  Continue your work and read the decision later.
  An ask, comment or message asking for that approval would duplicate the Inbox row, so open none.

## 3. Run the command with the grant

The client puts each granted secret in `<command>`'s environment under its own name.
The command runs only if the broker grants every name.

- **Expand the value in the command.** Put the command in single quotes after `sh -c`.
  In double quotes, your own shell expands `"$NAME"` before `agent-secrets` runs.
  The name is empty there, so the API answers as if you sent no credential.

- **Send headers on standard input.** Give `curl` the header with `-H @-` so the value is not in any command's arguments.
  Use this as the run's `<command>`:

  ```sh
  sh -c 'printf "Authorization: Bearer %s" "$LEGION_SLACK_BOT_TOKEN" | curl -sS -H @- https://slack.com/api/auth.test'
  ```

- **Keep output free of secrets.** The transcript keeps everything a command prints.
  Never print a value or use `curl -v`, `curl --trace` or `set -x` around it.
  Those options write the header.

- **Choose the service route.** Run Slack read methods through `curl` under this client.
  Use `slack_post` for every Slack post.
  Each call permits one send, at most 4,000 characters, to one channel or one thread in that channel.
  For GitHub calls from a pod or for GitHub Actions stores, read `skill://agent-secrets/references/github.md`.

To check a value's shape, compare values, or extract a credential from JSON, read `skill://agent-secrets/references/inspect-a-secret.md` for commands that keep the values out of the output.

Read `skill://agent-secrets/references/airlock.md` when a value fails its shape check, starts with `agent-secrets-placeholder-`, or the proxy in the run's `HTTPS_PROXY` refuses a call.
Read it also before keeping a credential for use after the run.

## 4. Read the result

Read `skill://agent-secrets/references/exit-status.md` when the run exits with a status other than 0, before you ask again or report it.

Read the response body as well as the exit status.
Slack and many HTTP APIs answer `200` with `"ok": false`.
Send the body to `jq` straight from `curl` or through `printf '%s'`.
Do not send the body through `echo`, which can turn a `\n` inside a JSON string into a control character.

## 5. Before you say that a service is out of reach

1. **Run the call through `agent-secrets`.** Use the secret your instructions name.
   If no instruction names a secret for that service, request no guessed name.
   In that case, report the lack of a named secret, the instructions you read and the source of this process's broker identity as the client prints it.
   `agent-secrets --help` names the form and option for that identity.

2. **Read the identity error.** If the client exits 1 with `no broker identity for this process: …`, report that line.
   It says why each source had no identity.
   On a person's own machine, the person signs in or logs the machine in with the corresponding forms in `agent-secrets --help`.

3. **Follow the GitHub access branch.** If GitHub returns `404` under your session's own token, follow the `404` instructions in `skill://agent-secrets/references/github.md` before reporting.

4. **Show the evidence.** Report the service unreachable only with the command you ran and the output you saw.

## Store a secret

Read `skill://agent-secrets/references/store-a-secret.md` before creating a secret or replacing its value.
