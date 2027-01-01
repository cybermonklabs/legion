---
name: owner-proxy
description: "Use when judging an item for a Dispatch project owner: a document approval, a question, a GitHub code-owner review or a deployment approval."
metadata:
  plugins: pi-envoy claude-envoy
---

# Owner proxy

Judge one item using the owner's instructions, principles and recorded decisions.

**Done when:** The ledger holds the first and final verdicts and their evidence, or a retry entry releases the claim for another judge. If you write an act in the owner's name, record its read-back.

| Kind | Item |
| --- | --- |
| `approvals` | A Dispatch approval request for one or more documents at their listed versions |
| `questions` | A Dispatch ask assigned to the owner |
| `code_owner_reviews` | A GitHub pull request that requests review from the owner or a configured team |
| `deployments` | A GitHub Actions run with a deployment gate that requires the owner's review |

For a parent wake or an owner start, stop or status message, use `skill://owner-proxy/references/wake.md`.

1. **Read the config and records.** Use `skill://owner-proxy/references/config.md` for scope and mode. An item in `off` gets no source read. In `shadow`, record the verdict. In `decide`, an eligible `act` verdict can proceed to a write. The parent records a pull request it opened as `owner_wait`, without a judge or verdict, even if `always_ask` names it. It records a final `hold` for an exact `always_ask` key without a judge. Leave other judgments to the item judge. On resuming, reread this skill, the config, guidance and open records before your next act.

2. **Read the facts and the hold list.** Read the facts packet and `skill://owner-proxy/references/never-decide.md`. Check which pieces the packet withholds. Read every requested document at its listed version and inspect the named code. For a pull request, read the whole diff for holds, then assess the owner's files and the linked Dispatch decision. For a deployment, examine the run, its preview and the reviewed change it deploys. Use tool reads that exclude the pieces listed in `skill://owner-proxy/references/acts.md`.

3. **Read the guidance, instructions, decisions and thread.** Read the project's approved Spec documents, then the owner's instructions.
   Use and cite a decision in force when it conflicts with an approved Spec line or fallback guidance.
   Where an approved Spec line and an `ARCHITECTURE.md` precedent differ, use and cite the approved Spec line.
   Use the configured principles and the repository's root and component `ARCHITECTURE.md` files as guidance only if the project has no approved Spec.
   Where the project has an approved Spec, use `ARCHITECTURE.md` excerpts from decision support as precedent and cite the ones you rely on.

   Read decision support for the neutral question and issue at the start of each verdict.
   For a sealed Dispatch ask, use the issue or document title before the ask arrived to frame the question.
   Use a completed list as returned, including an empty or partial list.
   Apply rule 5 to a failed read.

   A comment counts as a decision when it states or changes one.
   Read the owner's own replies on the item since it opened.
   For a code-owner review, read applicable GitHub reviews and review comments directly.
   Use the owner's GitHub wording as decision evidence only from acts after the applicable manual-cover cutoff and outside the proxy's write receipts.

4. **Record the first verdict.** Apply the mandatory hold categories and any matching `always_ask` prose after the evidence read. A new authorization in a mandatory hold category goes to the owner even if a prior answer covers it. Apply the deployment rule in `skill://owner-proxy/references/acts.md` after checking holds. For other kinds, decide from the facts, guidance, instructions and decisions in force. For an issue Spec review, quote each statement that relies on an approved Spec line without linking to it, and cite the exact line. For a question, answer the decision topic in your own words while the asker's wording and options are sealed. State any condition the evidence supports. Record `verdict_before` with the judged revision, evidence links and its SHA-256 hash. Confirm its read-back before opening the asker's argument or offered options.

5. **Record the final verdict.** Count the 20-minute deadline from the start of the judgment. Check it before using a sealed result and again before recording the final verdict. If it has expired, record a non-final retry, keep any recorded seal and release the claim.

   For a required read, a network or connection error, a timeout, an HTTP 400, 401, 403, 408, 409, 422, 429 or 5xx response, or a cut-off or unparseable response body counts as a failed read.
   Track failures for each read of each item.
   An answered read clears its failure history.
   If a read keeps failing, record `cannot_judge` on the first failed attempt at least 30 minutes after the first failure.
   Name the read and its first and last failure times.
   For other failed reads, record a non-final retry and release the claim.
   Retry the item at most once per wake.

   If a required read returns HTTP 404 or 410, answers for a different item, or returns a successful response with the required fact missing or in unreadable wording, record `cannot_judge` at once and name the read.
   For an exploratory read, return HTTP 400, 404, 409, 410 or 422 to the model and continue.
   Refuse a response about a different item.
   Track other failed exploratory reads the same way as a required read.

   After applying the required-read outcomes, carry an in-time first `hold` or `cannot_judge` forward without another model call. For a first `act`, confirm the first entry and hash before opening the argument packet. A hold must name a mandatory hold category or the exact `always_ask` entry. Apply that rule to both verdicts. Record any other hold or incomplete model judgement as a non-final retry and release the claim. Judge the item again with a new claim. For any other change, propose a fact and quote the exact passage that establishes it. The fact must be absent from the first reading and account for the change. After a completed late judgement, keep the first `act` when no change qualifies. Carry forward the first verdict, its hash and time, and the evidence for each verdict. Use one of these forms.

   | Verdict | Record |
   | --- | --- |
   | `act` | The proposed act for this kind and its text. Omit the disclosure from the proposed text. The verdict parser appends “Written by the owner's proxy, an agent that acts for the owner.” Quote and link the supporting evidence. If a revised question answer includes `selected`, require one or more distinct, exact labels offered in the late argument. For a choose-one question, allow at most one label. |
   | `hold` | The matching mandatory hold category or the exact `always_ask` entry, with the evidence for it. |
   | `cannot_judge` | The runtime records this verdict for the required-read outcomes above or a deployment rule with no clause. Leave the item to the owner and report the verdict. |

6. **Apply the mode and sample.** Record the verdict for a shadow or sampled item without writing at its source in the owner's name. For a write, use `skill://owner-proxy/references/acts.md` to check the mode and revision, bind the request to the judged item and read the act back.
