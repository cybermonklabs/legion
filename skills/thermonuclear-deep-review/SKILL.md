---
name: thermonuclear-deep-review
description: Use when asked for a thermonuclear or deep review of a branch or PR diff, or for a security and correctness audit of that diff.
disable-model-invocation: true
---

# Thermonuclear Deep Review

Audit a diff for correctness and security across callers, contracts and consumers.

**Done when:** you have completed each applicable check, including the discussion check when it applies, traced and rated every finding, answered each touched security row, and reported the verdict for the head you reviewed.

If you wrote the diff, send it to another session for review instead of reviewing it yourself.
Use `skill://thermonuclear-code-quality` to create and remove your private scratch directory.

## Scope

Audit the supplied range, or the checked-out branch against its base if none is supplied.
Report defects the PR causes in changed code, in consumers it breaks or in claims in its body.
Report defects still present at the reviewed head from earlier commits of this PR if you see them, even outside the required range.

## Checks

1. **Breakage.** Follow each change through its callers and their contracts, including across packages and modules.

2. **Consumers.** For each changed behavior, name what relies on it. Show which consumers still work and which break.
   Check changes to log levels, status codes, exception types, metric or field names, payload shapes, identity or uniqueness keys, timing, retries and defaults.
   Look beyond callers. Consumers may live outside the diff, package or repository:

   - Alert and monitor predicates: a monitor on `status:error` stops matching a line when it goes down to WARNING.

   - Log-level contracts, structured-log field names and log-derived metric filters.

   - Status codes and error-type strings in request logs, webhooks and audit records.

   - Identity or uniqueness keys that a persistence layer arbitrates on.

   - Dashboards, SLOs, saved queries and downstream parsers.

   If you cannot locate an expected consumer, say so even if you found others.
   Rate a change High if it removes the alarm signal that would catch the failure it causes.

3. **Developer experience.** Look for changes to local run and build steps that tests miss.
   Check where or how the code reads secrets, new or renamed environment variables, remapped ports or networking, and new scripts a feature needs to keep working.
   A new run or build option or package-manager dependency is a setup defect only if a required step is missing from all applicable README and AGENTS.md files.

4. **Feature leaks.** Trace each feature flag or internal-only check through its callers. Report any path that exposes a feature to users its gate excludes.

5. **Intended breakage.** Check what the change breaks even when the PR body describes it. Do not block on a documented intended effect unless it violates a requirement or breaks an existing safeguard or feature gate.

6. **PR body claims.** Verify each safety or correctness claim against what the head actually does. Start with these cases:

   - **Order, not coverage.** Check whether a later step recreates input an earlier step made safe.

   - **Escaping by another program.** Trace the actual call and check whether its guarantee holds where the input needs it.

## Security Guidelines

Answer each row the change affects, even if it leaves the affected control unchanged. Cite the code that supports each answer as `file:line`.

| Tag | If the change affects… | Answer, with file:line |
| --- | --- | --- |
| `authz` | an authorization or refusal check, or a new route, command, or tool | who may call it, who may not, where the code enforces that, and what the unauthorized caller gets |
| `secret` | a token, grant, secret file, credential helper, or its lifetime | whether access widened: who can read it, for how long, in which process |
| `untrusted-input` | a subprocess, argv, path, template, or query built from text an outside party controls (an issue body, a PR comment, a webhook payload, model output) | the boundary that neutralizes it, and whether any later pass can re-create what it neutralized (order, not coverage) |
| `prompt` | a prompt that embeds untrusted text into an agent's instructions | what delimits the untrusted region, and what the agent can do with its tools and permissions if it obeys that text (OWASP LLM01 prompt injection, LLM06 excessive agency) |
| `supply-chain` | a dependency, lockfile, base image, or GitHub Action | the version, the pin (a digest or a SHA checked against its tag), and the permissions the workflow runs with |
| `sandbox` | a sandbox or pod manifest, a capability, or a network policy | which isolation property changed and which actors it protects against |
| `agent-def` | an agent definition, skill, role prompt, `.omp/` config, or `AGENTS.md` | whether this diff can steer its own reviewers, and, if so, what a reviewer must check by hand |
| `transport` | TLS or certificate verification, a signature, an HMAC, a randomness source, or a read or write that untrusted input sizes with no bound | what changed, the check or bound it relies on, and the applicable ASVS identifier, if any |

- Cite an OWASP ASVS v5.0.0 identifier where one applies (`v5.0.0-1.2.5` style).

- For a blocking security finding, show the reachable path at this head. A proposed defense without a demonstrated defect or missed requirement is a hardening note.

- Rank at most two hardening notes. Summarize the rest in one paragraph.

- Start each security finding with its row's tag, `Security[<tag>]:`.

- If the change affects a row, end the report with one `Security:` line giving each affected row's tag and answer with `file:line`.

## PR discussion

Read the discussion for the PR under review only after your own audit and only if you have a Medium or High finding.

1. **Read the discussion.** Use `gh` or `glab` to read both PR comments and review comments, including bots' comments.

2. **Check discussion findings in code.** A comment is not evidence. Include valid findings you missed.
   If you found the same defect independently, add any evidence from the discussion that your finding lacks.

3. **Mark the source.** Mark each finding you learned about from the discussion.

## Findings

- Before reporting a finding, resolve any question you can answer by reading code. For each unresolved question, say what you searched and where.

- For a defect the change causes, give a failing test or command with its inputs, or trace a reachable path from a concrete trigger to the wrong result at this head. Name the consumer it breaks and what the failure depends on.
- For a missed requirement, quote it and show what the head lacks.
- Rate blockers Medium or High by demonstrated impact. Rate other findings Minor. The review lead decides what to do with each finding (act on, consider, noted or dismissed).
- Separate fixes for blockers from notes. A guard, switch, check or version record that would prevent only an unseen failure is a note for the requester, not work for the implementer.

## Verdict

Start the report with exactly one verdict line below, using the reviewed commit's short SHA or the brief's SHA if you have no shell.
The PR gate reads only the first line.

- `Verdict: CHANGES at <sha>` when the change causes a reproducible defect or misses a requirement due in this change.

- `Verdict: APPROVE at <sha>` when no such finding stands.
