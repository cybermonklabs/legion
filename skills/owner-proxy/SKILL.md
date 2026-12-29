---
name: owner-proxy
description: "Use when judging an item for a Dispatch project owner: a document approval, a question, a GitHub code-owner review or a deployment approval."
metadata:
  plugins: pi-envoy claude-envoy
---

# Owner proxy

Judge one item using the owner's instructions, principles and recorded decisions.

**Done when:** The ledger holds the first and final verdicts and their evidence. If you write an act in the owner's name, record its read-back.

| Kind | Item |
| --- | --- |
| `approvals` | A Dispatch approval request for one or more documents at their listed versions |
| `questions` | A Dispatch ask assigned to the owner |
| `code_owner_reviews` | A GitHub pull request that requests review from the owner or a configured team |
| `deployments` | A GitHub Actions run with a deployment gate that requires the owner's review |
| `graph_items` | An open record in the owner's context graph, keyed by the GitHub URL of its file |

For a parent wake or an owner start, stop or status message, use `skill://owner-proxy/references/wake.md`.

Read `references/graph-items.md` when the item's kind is `graph_items`. The graph kind's own judge follows that reference, not the steps below.

1. **Read the config and records.** Use `skill://owner-proxy/references/config.md` for scope and mode. An item in `off` gets no source read. In `shadow`, record the verdict. In `decide`, an eligible `act` verdict can proceed to a write. The parent records a pull request it opened as `owner_wait`, without a judge or verdict, even if `always_ask` names it. It records a final `hold` for an exact `always_ask` key without a judge. Leave other judgments to the item judge. On resuming, reread this skill, the config, principles and open records before your next act.

2. **Read the facts and the hold list.** Read the facts packet and `skill://owner-proxy/references/never-decide.md`. Check which pieces the packet withholds. Read every requested document at its listed version and inspect the named code. For a pull request, read the whole diff for holds, then assess the owner's files and the linked Dispatch decision. For a deployment, examine the run, its preview and the reviewed change it deploys. Use tool reads that exclude the pieces listed in `skill://owner-proxy/references/acts.md`.

3. **Find principles and earlier answers.** Invoke `skill://dispatch-decision-support` with the neutral question and issue key. Read the returned repository principle lines and the owner's nearest answered decisions before judging. If it returns no evidence, read the root and applicable component `ARCHITECTURE.md` files and use `dispatch search --project <PROJECT> --query '<terms>'` to find and open pertinent answers by the owner. A missing architecture file leaves the other sources available. Read the applicable config `instructions`, `principles` and the active principle lines in the ledger.

4. **Record the first verdict.** Apply the mandatory hold categories and any matching `always_ask` prose after the evidence read. A new authorization in a mandatory hold category goes to the owner even if a prior answer covers it. Apply the deployment rule in `skill://owner-proxy/references/acts.md` after checking holds. For the other kinds, use the facts and principles you have read to decide. Record `verdict_before` with the judged revision, evidence links and its SHA-256 hash. Confirm its read-back before opening the asker's argument or recommended option.

5. **Record the final verdict.** Open the argument packet after confirming the first entry and hash. For a change, propose a fact and quote the exact passage that establishes it. The fact must be absent from the first reading and account for the change. Carry forward the first verdict, its hash and time, and the evidence for each verdict. Use one of these forms.

   | Verdict | Record |
   | --- | --- |
   | `act` | The proposed act and its text. Quote and link the evidence that supports approval, changes or an answer. Include `The owner's proxy wrote this.` in each act text. |
   | `hold` | The matching mandatory hold category or the exact `always_ask` entry, with the evidence for it. |
   | `cannot_judge` | The required fact you could not read or the reason no deployment rule applies. Leave the item to the owner and report the verdict. |

6. **Apply the mode and sample.** Record the verdict for a shadow or sampled item without writing at its source in the owner's name. For a write, use `skill://owner-proxy/references/acts.md` to check the mode and revision, bind the request to the judged item and read the act back.
