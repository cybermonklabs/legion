import { expect, test } from "bun:test";
import { copyFile, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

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
