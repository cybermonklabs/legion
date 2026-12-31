import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { finishAct } from "../../../skills/owner-proxy/scripts/lib/act-finish.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const session = "fixture-recovery";
const ask = "3adeca22-e1b7-4de6-aab5-55d3e1a47111";
const item = `dispatch://FIX-1/ask/${ask}`;
const hour = 60 * 60 * 1000;

test.each([
  [25, "in_flight", "unknown"],
  [1, "in_flight", "pending"],
  [25, "committed_no_receipt", "unknown"],
] as const)(
  "Dispatch recovery after %d hours with %s is %s",
  async (age, outcome, status) => {
    const directory = await mkdtemp(join(tmpdir(), "act-recovery-window-"));
    const priorSession = process.env.OMP_SESSION_ID;
    process.env.OMP_SESSION_ID = session;
    try {
      const path = join(directory, "proxy.json");
      await Bun.write(
        path,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "fixture-owner" },
          ledger: join(directory, "ledger.md"),
          model: "fixture",
          kinds: {
            approvals: "off",
            questions: "off",
            code_owner_reviews: "off",
            deployments: "off",
          },
        })
      );
      const config = loadConfig(path);
      const ledger = openLedger(config.ledger);
      const fields = {
        item,
        kind: "questions",
        mode: "decide",
        project: "FIX",
        revision: "edit",
        session,
        actor: session,
      };
      const intent = await ledger.append(
        newEntry({ ...fields, type: "intent", at: new Date(Date.now() - age * hour).toISOString() })
      );
      const entry = await ledger.append(
        newEntry({
          ...fields,
          type: "sent",
          intent_id: intent.id,
          judge_session: session,
          token_id: "fixture-personal-token",
          dispatch_write: {
            key: `fixture:${intent.id}`,
            path: `/api/v1/asks/${ask}/answer`,
            body: "{}",
          },
          dispatch_key_outcome: outcome,
        })
      );
      const result = await finishAct({
        config,
        ledger,
        entry,
        session,
        verification: { status: "unknown", reason: "The isolated source has no matching receipt" },
      });
      const rows = await ledger.readDays();
      expect(result.status).toBe(status);
      expect(rows.filter(({ type }) => type === "unknown")).toHaveLength(
        status === "unknown" ? 1 : 0
      );
      expect(rows.filter(({ failure_type }) => failure_type === "unknown_write")).toHaveLength(
        status === "unknown" ? 1 : 0
      );
      expect(
        rows.filter(({ failure_type }) => failure_type === "dispatch_committed_unattributed")
      ).toHaveLength(outcome === "committed_no_receipt" ? 1 : 0);
    } finally {
      if (priorSession === undefined) delete process.env.OMP_SESSION_ID;
      else process.env.OMP_SESSION_ID = priorSession;
      await rm(directory, { recursive: true, force: true });
    }
  },
  20_000
);
