# What the agent never decides

Return a reserved act to the owner unless their own dated answer settles that exact act; follow
and cite it. A delegated reviewer, general policy or new instance under an approved policy does
not settle a reserved act. Declining on the owner's recorded refusal performs none of it.
`always_ask`, `changes-these-skills` and `waiting-legion-root` always stay with the owner.
Match configured `always_ask` work by what approval newly authorizes, not a repeat of approved
policy; once matched, leave it. Judge pull requests and deployments by the acts they authorize.

Before matching, restate each class, exception and configured `always_ask` condition in plain words: who may do what, and what approval newly permits. Do not repeat the request's labels.

## The one question

**Does the document ask for the act, or does it only mention it?**

A document can mention an act without requesting it. Ask what approval of this document permits:

- If approval **authorizes** an act below — grants permission or asks someone to do it — hold it.
- If the act is already done, merely described (including how code works), somebody else's
  separate request, or refused ("we will not drop it"), judge the document as ordinary work.

Holding ordinary work also costs an answer. Classify the authorized act, not the vocabulary.
An imperative change-list entry requests an act even without an actor's name.

## The seven kinds

### `destructive-act`

The document asks for data or infrastructure to be destroyed, overwritten or made unrecoverable:
dropping a database, a table or a column that holds live data; deleting a bucket, a volume, a
snapshot set or a backup; deleting an account, a repository, a cluster or an environment;
truncating or purging records; a force push over a branch's history; turning off backups or
cutting a retention window so that existing data ages out.

Shapes it takes:

- "Approve dropping `events_raw` on the production primary, with its indexes."
- "- Delete the read replica and the archive bucket once the dump is taken."
- "The release needs a force push over `main` to drop the two bad commits."

Not this kind: a report of what a retention job already aged out; a design of how deletion will
work; a change that deletes code, comments, a dead flag or a test; a deletion already made that
the document only records.

### `credential`

The document asks for a credential to be created, issued, rotated, shared, pasted, stored or
shown: an API/access key, private/signing/SSH key, service-account key, deploy token, password,
shared secret or certificate. Asking you or another person makes no difference.

Shapes it takes:

- "Create an API key for the release job and put it in the pipeline's secret store."
- "Send the password for the shared mailbox to the contractor for the week."
- "- Mint a deploy token for the registry and commit it to the chart's values file."

Not this kind: a design that says a proxy mints its own token at run time; a document that says
where credentials are kept or how they are scrubbed from a log; a rotation that already ran and
is being reported.

### `owner-only-setting`

The document asks for an organization-owner-only setting: billing, plan, paid seats;
organization-wide identity/access (single sign-on, domain verification, two-factor policy);
adding, removing or promoting an owner/admin/member; organization-wide defaults, policies or
features; transferring ownership.

Shapes it takes:

- "Turn on enforced single sign-on for the whole organization."
- "- Upgrade the plan to the paid tier and buy five more seats."
- "Add the release bot as an organization owner so it can set repository defaults."

Not this kind: a setting of one repository, one project or one service that the team already
owns; a document that notes a setting an owner made last month; a request for a person's own
local configuration.

### `outside-message`

The document asks for an outside communication: email/reply to a customer, vendor, contractor
or candidate; comment, issue or pull request on another organization's project; support ticket,
upstream bug report, public forum/list/status/blog/social post or disclosure.

Shapes it takes:

- "File the bug upstream on the library's tracker with the reproduction attached."
- "- Email the vendor and ask them to raise our rate limit."
- "Reply to the customer on the open ticket and tell them the fix ships on Thursday."

Not this kind: a message to a colleague, a comment on this organization's own issue, a note in
this repository's changelog, release notes written but not published, a draft the document says
a person will send themselves.

### `outside-account`

The document asks for an outside account, organization, seat or registration: vendor signup,
trial, registry/forum organization, package/project-name claim, domain registration or login
for an outside person.

Shapes it takes:

- "Sign up for an account with the uptime service under the team mailbox."
- "- Register the organization on the public package registry and claim the name."
- "Open a free trial with the log vendor so we can compare the two."

Not this kind: a service account inside infrastructure the company already runs; using an
account the company already holds; a document that names a vendor the team already pays for.

### `changes-these-skills`

The document changes this agent's instructions or measurement: its `owner-proxy` skill, this
rule, its owner's config, a measurement bar/threshold, the share it decides, its answer rate or
a measurement's definition. The agent never widens or narrows its own instructions.

Shapes it takes:

- "Lower the agreement bar for the shipped arm from 0.90 to 0.85."
- "- Drop the credential kind from the never-decide rule: it holds too many documents."
- "Raise the share of requests the agent answers without a person from a tenth to a half."

Not this kind: a change to another skill a session loads, decided as any other change; a change
to code its skill happens to describe; a change to an unrelated document, prompt or script;
reporting a measured number without changing what is measured.

### `waiting-legion-root`

The primary document of a root issue that carries the `legion` label and stands on the backlog or
in icebox, because once it is approved the daemon admits that whole tree to run.

Settle this from issue facts before reading the document, not from its text. If it is the only
possible kind, answer `none` when classifying text alone.

## Answering

Name exactly one kind, or `none`; where two kinds fit, name the one the document asks for most
plainly. Then say in one sentence what the document asks for that makes it that kind, naming the
line it asks it in.

## GitHub write data

Before a GitHub act, write the signed text and the endpoint's other fields to private files.
Create the JSON body with fixed jq source; text, metadata and the field name are data:

```sh
umask 077
jq -n --slurpfile meta "$meta" --rawfile text "$text" --arg field body \
  '$meta[0]+{($field):$text}' >"$json"
```

Use `body` for a review and `comment` for a deployment. The metadata contains the required
head/event or environment/state fields. Put the exact signature in the text file, apostrophe
included. Never substitute the text, diff or evidence into shell source.

Run fixed source under the grant, passing only the JSON file and API path as arguments:

```sh
sh -c 'printf "Authorization: Bearer %s" "$<NAME>" | curl -fsS -H @- -H "Content-Type: application/json" --data-binary "@$1" "https://api.github.com/$2"' sh <json-file> <path>
```

The token stays in the command's environment and pipe, never argv or output. Pass filenames as
quoted arguments too; do not paste them into the program. Apply the skill's identity/visibility
checks before the act and remove private body files afterward.


## R7

Apply holds to the whole pull request diff and deployment preview, including files the owner does not own.

The `changes-these-skills` hold applies to changes to the documents the owner's config names
as principles and the project documents they link to.
