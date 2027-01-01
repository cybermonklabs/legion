import { expect, test } from "bun:test";
import { copyFile, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { prepareFollowWork } from "../../../skills/owner-proxy/scripts/kinds/follow/wake.ts";
import { followWorker } from "../../../skills/owner-proxy/scripts/kinds/follow/worker.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { LedgerConflictError, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { type WakeFields, WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;

test("follow waits for the saved ledger selection before settling a copied sending claim", async () => {
  const directory = await mkdtemp(join(tmpdir(), "proxy-follow-switch-"));
  try {
    const from = join(directory, "original.md");
    const to = join(directory, "staged.md");
    const config = join(directory, "config.yaml");
    const location = `${config}.ledger-location`;
    const at = new Date().toISOString();
    const session = "00000000-0000-0000-0000-000000000003";
    const item = "dispatch://EXAMPLE-1/ask/00000000-0000-0000-0000-000000000004";
    const subject = { kind: "questions", item, project: "EXAMPLE", revision: null };
    const decision = { ...subject, outcome: "answered", at, receipt: `${item}#answer` };
    const envelope = { ...subject, session, actor: `agent:${session}`, mode: "shadow" };
    const oldLedger = openLedger(from);
    await oldLedger.append(newEntry({ ...envelope, type: "decision_observed", decision }));
    const claim = await oldLedger.append(
      newEntry({
        ...envelope,
        type: "follow_claim",
        state: "sending",
        action_type: "notify",
        action_target: "session:asker",
        follow: { decision, step: "asker_action", since: at, due: at, stalls: 0 },
      })
    );
    await copyFile(from, to);
    await writeFile(location, JSON.stringify(from));
    await writeFile(
      config,
      JSON.stringify({
        owner: { email: "owner@example.com", github: "example-owner" },
        model: "fixture",
        ledger: to,
        report_to: `file:${join(directory, "notices.jsonl")}`,
        kinds: {
          approvals: "off",
          questions: "off",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const follow = () =>
      Bun.spawnSync([process.execPath, cli, "follow", "--config", config, "--entry", claim.id], {
        env: { ...process.env, OMP_SESSION_ID: session },
      });
    const refused = follow();
    expect(refused.exitCode).toBe(1);
    expect(refused.stdout.toString()).toContain("switch-ledger");
    expect((await openLedger(to).readDays()).map(({ id }) => id)).toEqual(
      (await oldLedger.readDays()).map(({ id }) => id)
    );

    await writeFile(location, JSON.stringify(to));
    const accepted = follow();
    expect(accepted.exitCode).toBe(0);
    const settled = (await openLedger(to).readDays()).filter((row) => row.type === "followed");
    expect(settled).toHaveLength(1);
    expect(settled[0]).toMatchObject({ claim_id: claim.id, state: "unknown" });
    expect((await oldLedger.readDays()).some((row) => row.type === "followed")).toBe(false);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each([false, true])(
  "wake and recovery settle a copied sending claim exactly once (overlap: %s)",
  async (overlap) => {
    const directory = await mkdtemp(join(tmpdir(), "proxy-follow-settle-"));
    try {
      const from = join(directory, "original.md");
      const to = join(directory, "selected.md");
      const now = new Date("2026-03-03T00:15:00Z");
      const at = "2026-03-02T20:00:00.000Z";
      const session = "00000000-0000-0000-0000-000000000003";
      const item = "dispatch://EXAMPLE-1/ask/00000000-0000-0000-0000-000000000004";
      const subject = { kind: "questions", item, project: "EXAMPLE", revision: null };
      const decision = { ...subject, outcome: "answered", at, receipt: `${item}#answer` };
      const envelope = { ...subject, session, actor: `agent:${session}`, mode: "shadow", at };
      const oldLedger = openLedger(from);
      await oldLedger.append(newEntry({ ...envelope, type: "decision_observed", decision }));
      const claim = await oldLedger.append(
        newEntry({
          ...envelope,
          at: "2026-03-02T23:50:00.000Z",
          type: "follow_claim",
          state: "sending",
          follow: { decision, step: "asker_action", since: at, due: at, stalls: 0 },
        })
      );
      await copyFile(from, to);
      const ledger = openLedger(to);
      const config = { due: { answer: 14400000 } } as ProxyConfig;
      const witness = { at: "2026-03-03T00:10:00Z", ref: "dispatch://EXAMPLE-1/comment/step" };
      const append = (fields: WakeFields, ifLatest?: string) =>
        ledger.append(newEntry({ ...envelope, ...fields, at: now.toISOString() }), { ifLatest });
      const recover = () =>
        followWorker(
          {
            read: async () => ({
              records: await ledger.readDays(),
              due: config.due,
              now,
              mode: () => "shadow",
            }),
            inspect: async () => ({ progress: witness }),
            async append(fields, ifLatest) {
              try {
                return await append(fields, ifLatest);
              } catch (error) {
                if (error instanceof LedgerConflictError) return;
                throw error;
              }
            },
          },
          claim.id
        );
      if (!overlap) await recover();
      const state = new WakeState({
        now,
        records: await ledger.readDays(),
        sources: [
          {
            kind: "questions",
            mode: () => "shadow",
            waiting: async () => ({ ok: true, count: 0, items: [] }),
            full: async () => ({ ok: true, count: 0, items: [] }),
          },
        ],
        append,
        report: async () => {
          throw new Error("Unexpected follow-through report");
        },
        alwaysAsk: [],
      });
      const work = await prepareFollowWork(state, config, {
        async inspect() {
          expect(overlap).toBe(true);
          expect((await recover()).state).toBe("final");
          return { progress: witness };
        },
        async discoverGitHub() {
          throw new Error("Unexpected GitHub read");
        },
        async probeDeployment() {
          throw new Error("Unexpected deployment read");
        },
      });
      expect(work.size).toBe(0);
      const completions = (await ledger.readDays()).filter((row) => row.type === "followed");
      expect(completions).toHaveLength(1);
      expect(completions[0]).toMatchObject({ claim_id: claim.id, evidence: witness.ref });
      expect(await oldLedger.readDays()).toHaveLength(2);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);
