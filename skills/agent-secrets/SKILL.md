---
name: agent-secrets
description: Use when a command needs a token, a key or a password, when you store a secret for agents, before you say that a service or an API is out of reach, and when an instruction names `agent-secrets`.
---

# agent-secrets

`agent-secrets` is the secrets broker's client. It asks the broker for a secret and gives it to one command, in that command's environment, so your shell and your transcript never hold the value.
`agent-secrets --help` lists every form, flag, environment variable and exit code.
Every message the client prints is explained at https://cybermonklabs.github.io/legion/broker/guides/troubleshooting/.

## The one form

- Each granted secret reaches `<command>`'s environment under its own name. Nothing runs unless every name is granted.
- `--reason` is necessary wherever a person or the model judge decides: such a request that carries none is denied whole. A request every name of which is granted at once needs none. Write one sentence the approver can decide on, and name in it the issue you work on.
- Each key says who decides a request for it, beside the guidance a model judge decides by: `secret show` prints both. Meet that guidance in `--reason`. The judge grants a request or refuses it for good (77); one it cannot decide goes to the key's person.
- A session that must not block passes `--wait 0s` and reads the decision later: `agent-secrets --help` names the form that reads it.
  The same command run again (the same names, `--ttl` and `--target`) uses the live grant or joins the waiting request, and asks nobody again.
- A request that waits for a person is already in that person's Dispatch Inbox, with a link to the broker's page that decides it (https://cybermonklabs.github.io/legion/broker/concepts/#approvals).
  Open no Dispatch ask, comment or message that asks them to approve it: each one is a duplicate of that Inbox row. Continue your work, and read the decision later.
- A GitHub App credential is a profile. `--target ACCOUNT`, or `--target ACCOUNT/REPOSITORY` for each repository of one account, narrows it in a run of that name alone.
  A profile of value `token` puts one token in the name; any other holds the JSON object of installations, which GitHub answers `401`: `agent-secrets --help` shows how to read one account's token out of it inside the command.
  A line `the profile NAME left out …` names permissions the token lacks (calls needing them get `403`).

## The command reads the value, your shell does not

Your own shell expands `"$NAME"` inside double quotes before `agent-secrets` runs, and there the name is empty, so the API answers as if you sent no credential.
Put the command in single quotes inside `sh -c`, and give `curl` the header on standard input (`-H @-`), so the value is in no command's arguments:

```sh
sh -c 'printf "Authorization: Bearer %s" "$LEGION_SLACK_BOT_TOKEN" | curl -sS -H @- https://slack.com/api/auth.test'
```

In a pod, `gh` refuses `GH_TOKEN`, so call GitHub with `curl` that way, under a GitHub profile such as `GITHUB_READ`.

Read the body, not the exit status alone: Slack and many HTTP APIs answer `200` with `"ok": false`.
Send the body to `jq` straight from `curl` or through `printf '%s'`, never through `echo`, which can turn a `\n` inside a JSON string into a control character.
Slack's read methods go through `curl` under this client.
Every post to Slack is a `slack_post` call, limited to one channel or one thread of it.
Each call permits at most 4,000 characters and one send.

## The value never reaches your transcript

Your transcript keeps everything a command prints. Never print a secret or run `curl -v`, `curl --trace` or `set -x` around it.
When checking a value's shape, extracting a credential from JSON or comparing values, read `references/check-a-value.md`.

## A secret behind the airlock

A deployment can keep a secret's value back. The name then holds `agent-secrets-placeholder-` and 32 letters and digits, and the broker's proxy, which the run's `HTTPS_PROXY` names, puts the real value into the call to the secret's service. A shape check reads only the placeholder.

- Make every call inside the run's `<command>`. A tool that caches a token across runs, or calls outside the run, stops working.
- `429 GITHUB_GRANT_BUDGET` means the grant used its GitHub REST calls for the UTC hour. Wait until the renewal in the message, or use its alternative.
- `407` means the grant ended: ask again. `503` means the broker could not read the grant: try again.
- For another proxy refusal, change what the message names, or report it with the command and its output.

## What the exit status means

After a grant the client writes `agent-secrets: <names> from <source>` to stderr, and the status is then the command's own, unless a line `agent-secrets: exec <command>: …` follows it: then the status is 1. Without the grant line the status is the client's:

- **1**: a refusal or a failure that the message names.
  `UNKNOWN_SECRET` is final: do not ask again, and do not try a name of your own.
  `PENDING_VALUE` means its owner is storing the value now: ask again in a few minutes.
  `REQUEST_PENDING` names a waiting request of this session for the same name, whatever its target: ask again once it is decided.
- **2**: a usage error: no `AGENT_SECRETS_URL`, no `--`, a `--target` refused, or a removed GitHub flag (it names its replacement); or a broker too old to confirm `--target`. Nothing ran.
- **75**: the request is still undecided when `--wait` runs out, and nothing ran. The message gives the command that reads it.
- **77**: the request was denied; the message gives the broker's reason when it recorded one. Final: ask for none of it again, and try no name of your own. The exceptions: on a message that says `ask again with --reason`, ask again with `--reason`; on `requester-group-unread`, ask again later.

## Where a name comes from

The broker tells a session no names, but where your cloud credential can read the store, the client's `secret list` lists its secrets (`agent-secrets --help`).
Other names, such as a GitHub profile with a `source`, come from your instructions, your role prompt, a skill or the issue you work on.
Request a secret only to use it for the work in front of you: every request is recorded against your session with its reason, and can reach a person.

## Before you say that a service is out of reach

Read `references/service-access.md` before you report that a service is out of reach.

## Store a secret

Read `skill://agent-secrets/references/store-a-secret.md` before you create a secret or replace its value.
