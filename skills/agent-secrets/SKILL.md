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
  The same command run again (the same names, `--ttl` and `--target`) uses the live grant or joins the waiting request, and asks nobody again. While a request for one of its names waits for a decision, the command waits on that request whatever its `--ttl`, and asks nothing more.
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

Your deployment's instructions can name stores that hold GitHub Actions runs and jobs, and for each the program that reads it, what the store lacks and how many calls a read spends of the GitHub budget of an App's installation, which every session using that installation shares; a read of such a store covers only the days the store holds.

Read the body, not the exit status alone: Slack and many HTTP APIs answer `200` with `"ok": false`.
Send the body to `jq` straight from `curl` or through `printf '%s'`, never through `echo`, which can turn a `\n` inside a JSON string into a control character.
Slack's read methods go through `curl` under this client.
Every post to Slack is a `slack_post` call, limited to one channel or one thread of it.
Each call permits at most 4,000 characters and one send.

## GitHub

Where `gh` runs `agent-secrets gh` (boxes and hosts from INFRA-3663's dotfiles release, Legion implement-App pods from its daemon release; `agent-secrets gh -h` answers there), call GitHub with plain `gh` and no `GH_TOKEN` or `GITHUB_TOKEN`: cipher picks each repository's secret, and refuses by name a call whose repository it cannot see.
A GitHub token you set is kept; any other value there is refused.
Elsewhere, `gh` in a pod refuses `GH_TOKEN`: use `curl` as above, under a profile such as `GITHUB_READ`.

## The value never reaches your transcript

Your transcript keeps everything a command prints. Each command below is the `<command>` of a run, which `agent-secrets --help` gives.

- Never print the value, and never run `curl -v`, `curl --trace` or `set -x` around it: each of them writes the header.
- Check a plain value's shape by its length and its prefix alone:

  ```sh
  sh -c 'echo "${#NAME}"; case "$NAME" in ghp_*) echo prefix-ok;; *) echo prefix-no;; esac'
  ```

- Check a JSON value by its key paths and the length of each leaf, never by printing a leaf, masked or not. `try … catch` keeps jq's own parse error, which quotes the value, out of the output:

  ```sh
  jq -n 'env.NAME | try fromjson catch error("the value is not JSON") | [paths(type != "object" and type != "array") as $p | {path: ($p | join(".")), length: (getpath($p) | tostring | length)}]'
  ```

- Take a credential out of a JSON value inside the command that uses it. `jq -e` stops the command rather than send an empty credential:

  ```sh
  sh -c '
    token=$(printf %s "$NAME" | jq -er ".path.to.token" 2>/dev/null) || { echo "no token at .path.to.token" >&2; exit 1; }
    printf "Authorization: Bearer %s" "$token" | curl -sS -H @- https://api.example.com/'
  ```

- Compare two values only as equal or not equal.

## A secret behind the airlock

A deployment can hold a secret's value back from the command and give it a placeholder, which the broker's proxy replaces in each call to the secret's service: read `skill://agent-secrets/references/airlock.md` when a value fails its shape check or starts with `agent-secrets-placeholder-`, when the proxy that the run's `HTTPS_PROXY` names refuses a call, and before you keep a credential for use after the run.

## What the exit status means

Read `skill://agent-secrets/references/exit-status.md` when a run exits with a status other than 0, before you ask again or report it.

## Where a name comes from

The broker tells a session no names, but where your cloud credential can read the secret store, the client's `secret list` lists its secrets (`agent-secrets --help`).
Other names, such as a GitHub profile with a `source`, come from your instructions, your role prompt, a skill or the issue you work on.
Request a secret only to use it for the work in front of you: every request is recorded against your session with its reason, and can reach a person.

## Before you say that a service is out of reach

1. Run the call through `agent-secrets`, with the secret your instructions name.
2. A GitHub `404` under your session's own token is that token's reach, not your access: GitHub answers `404` for a repository a token cannot see.
   Ask for the GitHub profile your instructions name, with `--target` for the call's account or repositories, and call again.
3. Report a service unreachable only with the command you ran and the output you saw.
4. When no instruction names a secret for that service, report that, with the source of this process's broker identity as the client prints it (`agent-secrets --help` names the form and the option that print it) and the instructions you read. Request no name you guessed.

When the client exits 1 with `no broker identity for this process: …`, report that line: each source in it says why it had nothing.
On a person's own machine, the person signs in, or logs the machine in, with the forms `agent-secrets --help` names for each.

## Store a secret

Read `skill://agent-secrets/references/store-a-secret.md` before you create a secret or replace its value.
