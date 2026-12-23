---
name: thermonuclear-deep-review
description: Use when asked for a thermonuclear or deep review, or for a security and correctness audit, of a branch or PR diff.
disable-model-invocation: true
---

# Thermonuclear Deep Review

Make your own scratch as `skill://thermonuclear-code-quality` says.

## Verdict

The first line of the report is the verdict, in exactly this form, because a PR gate reads only that line. `<sha>` is the short sha of the head you reviewed, or the sha your brief names when you have no shell:

- `Verdict: CHANGES at <sha>` when the report has a blocking finding.
- `Verdict: APPROVE at <sha>` when it has none.

Block only on a reproducible defect caused by the change or a requirement due in this change that it misses.
For a defect, give a failing test or command with its inputs, or trace a reachable code path from a concrete trigger to the wrong result at this head.
For a missed requirement, quote it and show what the head lacks.
Rate blockers Medium or High by demonstrated impact; rate other findings Minor.

## Scope

Audit the supplied range, or the checked-out branch against its base when no range is supplied.
Report defects the pull request causes in changed code, consumers it breaks, or claims in its body.
Include such defects in earlier commits of the pull request even when the supplied range starts later.

## Checks

1. **Breakage.** Trace each change through its callers and contracts, across packages and modules.
2. **Consumers.** For each behavior the diff changes (log level, status code, exception type, metric or field name, payload shape, identity or uniqueness key, timing, retry, default), name its consumers and show that each still works. Tracing callers misses these, many outside the diff, the package or the repository:
   - alert and monitor predicates (a monitor on `status:error` stops when a line goes down to WARNING)
   - log-level contracts, structured-log field names, log-derived metric filters
   - status codes and error-type strings in request logs, webhooks and audit records
   - identity or uniqueness keys that a persistence layer arbitrates on
   - dashboards, SLOs, saved queries, downstream parsers

   If you cannot find a consumer, say so. A change that removes its own alarm is High, because it also removes the signal that would catch it.
3. **Developer experience.** Find changes to how developers run or build the code locally, which no test catches: where or how the code reads secrets, new or renamed environment variables, remapped ports or networking, a new script that must run for a feature to keep working. A new alternative way to run or build, or a new package-manager dependency, is no break unless it needs a step the README or AGENTS.md does not list.
4. **Feature leaks.** Trace each feature flag or internal-only check and its callers: a leak ships a feature to users a gate excludes.
5. **Intended breakage.** Check what the change breaks even when the PR body describes it. Do not block on a documented intended effect unless it violates a requirement or breaks an existing safeguard or feature gate.
6. **PR body claims.** Verify each safety or correctness claim against what the head actually does.
   - Order, not coverage: check whether a later step recreates input that an earlier step made safe.
   - If another program makes the input safe, trace the actual call and check whether its guarantee holds there.

## Security Guidelines

For each row whose surface the diff touches, answer with a file:line citation.

| Tag | If the diff touches… | Answer, with file:line |
| --- | --- | --- |
| `authz` | an authorization or refusal check, or a new route, command, or tool | who may call it, who may not, where the diff enforces that, and what the unauthorized caller gets |
| `secret` | a token, grant, secret file, credential helper, or its lifetime | what widened: who can read it, for how long, in which process |
| `untrusted-input` | a subprocess, argv, path, template, or query built from text an outside party controls (an issue body, a PR comment, a webhook payload, model output) | the boundary that neutralizes it, and whether any later pass can re-create what it neutralized (order, not coverage) |
| `prompt` | a prompt that embeds untrusted text into an agent's instructions | what delimits the untrusted region, and what the agent may do if it obeys that text (OWASP LLM01 prompt injection, LLM06 excessive agency) |
| `supply-chain` | a dependency, lockfile, base image, or GitHub Action | the version, the pin (a digest or a SHA checked against its tag), and the permissions the workflow runs with |
| `sandbox` | a sandbox or pod manifest, a capability, or a network policy | which isolation property changed, and against whom |
| `agent-def` | an agent definition, skill, role prompt, `.omp/` config, or `AGENTS.md` | whether this diff can steer its own reviewers, and, if so, what a reviewer must check by hand |
| `transport` | TLS or certificate verification, a signature, an HMAC, a randomness source, or a read or write that untrusted input sizes with no bound | what changed, the check or bound it relies on, and the ASVS identifier it maps to |

- Cite an OWASP ASVS v5.0.0 identifier where one applies (`v5.0.0-1.2.5` style).
- For a blocking security finding, show the reachable path at this head. A proposed defense without a demonstrated defect or missed requirement is a hardening note.
- Report at most two hardening notes, ranked, then summarize the rest in one paragraph.
- Start each security finding with its row's tag, `Security[<tag>]:`.
- When the diff touches a row, end the report with one `Security:` line: each touched row's tag and its answer with file:line.

## Findings

- Never report a finding whose open question you can settle by reading code. When you cannot settle it, say what you searched and where.
- Separate fixes for blockers from notes. A guard, switch, check or version record that would only prevent an unseen failure (for example, a mismatch introduced by a future hand edit) is a note for the requester, not work for the implementer.
- Do not review a diff you wrote: hand it to a session that did not write it.

## PR discussion

Only after your own audit, and only with a Medium or High finding on a branch that has a PR:

1. Read the PR's comments and review comments, bots' included, with `gh` or `glab`.
2. Check their findings in the code: a comment is not evidence. Include the valid ones you missed; for one you share, add their evidence if yours lacks it.
3. Mark each finding that came from that discussion.
