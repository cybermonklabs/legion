import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  ActAuthorityChanged,
  sendingAuthority,
} from "../../../skills/owner-proxy/scripts/lib/act-authority.ts";
import { transitionAct } from "../../../skills/owner-proxy/scripts/lib/act-state.ts";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { createLedger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";

async function prepareAuthority(dir: string) {
  const configPath = join(dir, "proxy.json");
  const path = join(dir, "ledger.md");
  const principles = join(dir, "principles.md");
  const writer = openLedger(path);
  const row = (fields: Record<string, unknown>) =>
    newEntry({ session: "judge", actor: "judge", kind: "proxy", ...fields });
  const project = "DEMO";
  const kind = "questions";
  await Bun.write(principles, "Make a recovery copy before applying the fixture change.");
  await Bun.write(
    configPath,
    JSON.stringify({
      owner: { email: "owner@example.test", github: "owner" },
      ledger: path,
      model: "fixture",
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: "off",
        deployments: "off",
      },
      projects: { [project]: { kinds: { questions: "decide" } } },
      credentials: { dispatch: { write: "FIXTURE_WRITER" } },
      principles: { path: principles },
    })
  );
  const config = loadConfig(configPath);
  const measuredAt = new Date(Date.parse(config.changed_at) - 1000).toISOString();
  const round = await writer.append(
    row({ type: "round", at: measuredAt, project, kind, state: "met", owner_answers: 20 })
  );
  await writer.append(
    row({
      type: "shadow_report",
      at: measuredAt,
      project,
      kind,
      round_id: round.id,
      answered_at: measuredAt,
    })
  );
  const start = await writer.append(row({ type: "start", state: "active" }));
  const name = "FIXTURE_WRITER";
  const grant = { name, id: "released-grant" };
  const saveGrant = (id: string) =>
    writer.append(
      row({
        type: "grant_status",
        start_id: start.id,
        config_at: config.changed_at,
        write_grants: { [name]: id },
        write_grant_expiries: { [name]: null },
      })
    );
  await saveGrant(grant.id);
  const { revision } = await readJudgeInstructions(config, project, await writer.readDays());
  const intent = await writer.append(
    row({
      type: "intent",
      state: "intent",
      mode: "decide",
      kind,
      project,
      item: "dispatch://DEMO-1/ask/806174c9-c818-4daf-a574-f833d3b7499d",
      revision: null,
      instructions_revision: revision,
    })
  );
  return { path, principles, writer, config, grant, saveGrant, intent };
}

test.each(["changed", "unreadable"] as const)(
  "refuses to send with a distinct cause when instructions are %s",
  async (state) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-act-authority-"));
    try {
      const { principles, writer, config, grant, intent } = await prepareAuthority(dir);
      const records = await writer.readDays();
      const check = sendingAuthority(config, intent, grant, "project");
      await expect(check(records)).resolves.toBeUndefined();
      if (state === "changed") await Bun.write(principles, "Wait for the synthetic review.");
      else await rm(principles);
      const refusal = await check(records).catch((error: unknown) => error);
      expect(refusal).toBeInstanceOf(ActAuthorityChanged);
      expect((refusal as ActAuthorityChanged).cause).toBe(`instructions_${state}`);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
);

for (const guard of [false, true]) {
  test(`the sending append retries after the released grant is replaced (guard ${guard})`, async () => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-act-authority-"));
    try {
      const { path, writer, config, grant, saveGrant, intent } = await prepareAuthority(dir);
      const backend = fileBackend(path);
      const insert = backend.insert;
      const results: string[] = [];
      backend.insert = async (...args) => {
        if (!results.length) await saveGrant("replacement-grant");
        const result = await insert(...args);
        results.push(result.status);
        return result;
      };
      const attempt = transitionAct(
        createLedger(backend),
        intent,
        "judge",
        "sending",
        {},
        {
          ifRunning: true,
          ifLatestItem: true,
          ...(guard && { validateSnapshot: sendingAuthority(config, intent, grant, "project") }),
        }
      );
      if (guard) await expect(attempt).rejects.toBeInstanceOf(ActAuthorityChanged);
      else expect((await attempt).type).toBe("sending");
      expect(results).toEqual(guard ? ["stale"] : ["stale", "sent"]);
      expect((await writer.readDays()).filter(({ type }) => type === "sending")).toHaveLength(
        guard ? 0 : 1
      );
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
}
