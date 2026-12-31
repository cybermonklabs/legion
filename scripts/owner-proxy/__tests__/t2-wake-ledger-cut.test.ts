import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runWake, type WakeRuntime } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const at = "2026-12-30T09:00:00.000Z";

test("a wake at its deadline cannot start a file-ledger flock or append", async () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-ledger-cut-"));
  try {
    const path = join(dir, "ledger.md");
    const file = openLedger(path);
    let elapsed = 0;
    const runtime: WakeRuntime = {
      ...{ deadlineMs: 240_000, monotonicNow: () => elapsed },
      now: new Date(at),
      records: [{ kind: "proxy", type: "start", id: "start", at }],
      sources: [
        {
          kind: "questions",
          mode: () => "shadow",
          waiting: async () => ({ ok: true, count: 0, items: [] }),
          full: async () => ({ ok: true, count: 0, items: [] }),
        },
      ],
      append: async (fields) => ({ ...fields, id: "wake", at }),
      alwaysAsk: [],
      report: async () => ({ ownerDelivered: true, pending: [], errors: [] }),
      beforeWork: async () => {
        elapsed = 240_000;
        await file.append(
          newEntry({ kind: "proxy", type: "wake", actor: "proxy", session: "proxy", at })
        );
      },
    };
    const wake = await runWake(runtime);
    expect(existsSync(`${path}.lock`)).toBe(false);
    expect(existsSync(path)).toBe(false);
    expect(wake).toMatchObject({ deadline_exceeded: true, work: [] });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
