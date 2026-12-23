---
name: thermonuclear-deep-review
description: Use when asked for a thermonuclear or deep review of a branch or PR diff, or for a security and correctness audit of that diff.
disable-model-invocation: true
---

# Thermonuclear Deep Review

Audit a diff for correctness and security across callers, contracts and consumers.

**Done when:** you have completed each applicable check, including the discussion check when it applies, traced and rated every finding, answered each touched security row, and reported the verdict for the head you reviewed.

Review only a diff you did not write. If you wrote it, hand it to a session that did not.
Make your own scratch as `skill://thermonuclear-code-quality` says.

## Scope

Audit the supplied range, or the checked-out branch against its base if none is supplied.
Report defects the PR causes in changed code, in consumers it breaks or in claims in its body.
Include defects you see in earlier commits of the PR even when the supplied range starts later.

## Checks

1. **Breakage.** Trace each change through its callers and contracts, across packages and modules.

2. **Consumers.** For each behavior the diff changes, name its consumers and show that each still works. Check changes to log levels, status codes, exception types, metric or field names, payload shapes, identity or uniqueness keys, timing, retries and defaults. Look beyond callers; consumers may live outside the diff, package or repository:

   - Alert and monitor predicates: a monitor on `status:error` stops when a line goes down to WARNING.

   - Log-level contracts, structured-log field names and log-derived metric filters.

   - Status codes and error-type strings in request logs, webhooks and audit records.

   - Identity or uniqueness keys that a persistence layer arbitrates on.

   - Dashboards, SLOs, saved queries and downstream parsers.

   Say when you cannot find a consumer. Rate a change that removes its own alarm High: that alarm is the signal that would catch it.

3. **Developer experience.** Check local run and build steps that tests miss: where or how the code reads secrets, new or renamed environment variables, remapped ports or networking, and new scripts a feature needs to keep working.
   Accept a new alternative way to run or build, or a new package-manager dependency, unless it requires a step missing from the README or AGENTS.md.

4. **Feature leaks.** Trace each feature flag or internal-only check and its callers. Flag a change that ships a feature to users its gate excludes.

5. **Intended breakage.** A high-risk effect is not itself a defect when the PR body names it, says who it affects and explains how to undo it.
   Report one the PR body leaves unbounded or that removes a safeguard or feature gate.

6. **PR body claims.** Test each safety or correctness claim in the PR body; the diff alone does not show whether it is true. Start with these cases:

   - **Order, not coverage.** After a sanitizer runs, can a later step in the pipeline create or recreate what it neutralized?

   - **Escaping by another program.** If an input is called safe because another program escapes it, rate the finding as if that program did not escape it.

## Security Guidelines

Answer each row the diff touches, with a `file:line` citation.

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

- Rate a security finding with no stated exploit path as Minor hardening. Rate a finding with a stated exploit path at its real priority.

- Report at most two ranked hardening items; put the rest in one paragraph.

- Start each security finding with its row's tag, `Security[<tag>]:`.

- If the diff touches a row, end the report with one `Security:` line giving each touched row's tag and answer with `file:line`.

## PR discussion

Read PR discussion only after your own audit, and only when you have a Medium or High finding on a branch with a PR.

1. **Read the discussion.** Use `gh` or `glab` to read both PR comments and review comments, including bots' comments.

2. **Check discussion findings in code.** A comment is not evidence. Include valid findings you missed. For findings you share, add evidence the discussion supplies that yours lacks.

3. **Mark the source.** Mark each finding that came from the discussion.

## Findings

- Resolve any open question you can settle by reading code before you report the finding. If you cannot settle it, say what you searched and where.

- Trace each finding before rating it. Give the trace, the consumer it breaks and what it depends on.

- Rate unrelated improvements Minor. For a defect the change causes, use Minor only if it changes no behavior, hides no error and breaks no gate.
  Rate other defects Medium, or High when the evidence establishes their impact.

- Put only fixes required before the change ships on the must-fix list. The lead decides the disposition (act on, consider, noted or dismissed).

## Verdict

Start the report with exactly one of these lines; the PR gate reads only the first line. Use the short SHA of the head you reviewed, or the SHA your brief names if you have no shell:

- `Verdict: CHANGES at <sha>` when the report has a Medium or High finding.

- `Verdict: APPROVE at <sha>` when it has none. Minor findings do not block.
