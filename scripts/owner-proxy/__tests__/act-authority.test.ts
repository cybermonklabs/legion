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
import { datedDays, insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { createLedger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";
import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";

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
      report_to: `file:${join(dir, "reports.jsonl")}`,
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
  let markdown = "";
  const seed = createLedger({
    dated: true,
    async days() {
      return datedDays(markdown);
    },
    async read() {
      return { token: markdown, markdown };
    },
    async insert(snapshot, day, section, rendered) {
      if (snapshot.token !== markdown) return { status: "stale" };
      markdown = insertInDay(markdown, day, section, rendered);
      return { status: "sent" };
    },
  });
  await appendDecideMeasurements(seed, config, kind, "judge", [project]);
  const start = await seed.append(row({ type: "start", state: "active" }));
  const name = "FIXTURE_WRITER";
  const grant = { name, id: "released-grant" };
  const grantRow = (id: string) =>
    row({
      type: "grant_status",
      start_id: start.id,
      config_at: config.changed_at,
      write_grants: { [name]: id },
      write_grant_expiries: { [name]: null },
    });
  const saveGrant = (id: string) => writer.append(grantRow(id));
  await seed.append(grantRow(grant.id));
  const item = "dispatch://DEMO-1/ask/806174c9-c818-4daf-a574-f833d3b7499d";
  await seed.append(
    row({
      type: "sample_draw",
      kind,
      project,
      item,
      revision: null,
      mode: "decide",
      rate: 0,
      sampled: false,
    })
  );
  const { revision } = await readJudgeInstructions(config, project, await seed.readDays());
  const intent = await seed.append(
    row({
      type: "intent",
      state: "intent",
      mode: "decide",
      kind,
      project,
      item,
      revision: null,
      instructions_revision: revision,
    })
  );
  await Bun.write(path, markdown);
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
