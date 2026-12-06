---
name: legion-oracle
description: Use when you are about to ask a human a question about a pattern, convention, solved problem or technical approach that the repository or its docs/solutions/ might already answer.
---

# Legion Oracle

Which questions to research, which to put to a person, and what your answer says about what you
searched: `skill://using-dispatch` and `skill://asking-well`. These are the research steps in a
Legion repository.

## Research steps

If your deployment instructions name a role that answers research questions, send it the question
first with `envoy_publish(topic="notifications.role.<name>", expects_reply="required")` and end
your turn: the reply starts your next one. When the publish says Envoy only kept the question
because no session holds the role, put the publish's answer in your output and research at once.

Run steps 1 and 2, in parallel if you like. Run step 3 when the question names a library, and
step 4 when it asks for general practice, each only where steps 1 and 2 give no `file:line` source
for some part of the question. Use only `read`, `grep`, `web_search`, `envoy_publish`, and `task`
with `scout` or `oracle`: the daemon's boot gate checks that the agents Legion's prompts name
exist. Each `task` runs as a job of its own: `wait` for each result and answer from what came back.

| Step | Tool | Query |
|------|------|-------|
| 1. Institutional learnings | `grep`, then `read`, over `docs/solutions/` (front-matter `tags` first, then the body) | each name the question gives (module, file, function, error text), then two or three words for the problem |
| 2. Codebase patterns | `task(agent="scout")` for a read-only search; `task(agent="oracle")` when scout's answer spans two or more modules or shows patterns that disagree | how [module] handles [topic] |
| 3. Framework docs | `web_search`, then `read` the library's official docs page | [library] docs [topic] |
| 4. External practices | `web_search`, then `read` what the tool's or standard's maintainer publishes; give its URL | current practice for [topic] |

Before you rely on a step 1 hit, `grep` `docs/solutions/` for its path. If another file lists that
path under its front-matter `supersedes:` key, use that file instead; if one has a line
`Extends docs/solutions/<hit path>`, read both.

A `docs/solutions/` page that sends the controller a defect, a flake, a notice, a pull request to
queue or a READY is older than the skills: `skill://legion-worker/references/findings.md` replaces
its routing of a finding, and `skill://legion-architect/references/operations.md` its merge-queue
steps. A finder fixes a defect, and the controller queues no pull
request: the architect of its tree enqueues one that no merger merges.

A `docs/solutions/` page that watches or polls CI (`gh run watch`, `gh pr checks --watch`, a loop
around a `gh` read), or reads pull requests or files one `gh` call each, is older than the skills
too: `skill://legion-worker/references/github-reads.md` replaces each such read.

## Output

Report as `skill://using-dispatch` and `skill://asking-well` say, naming `docs/solutions/` and the codebase queries you ran.
