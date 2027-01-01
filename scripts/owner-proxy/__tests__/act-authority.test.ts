import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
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
import {
  type CitedDecisionRevision,
  sealInstructions,
} from "../../../skills/owner-proxy/scripts/lib/instruction-seal.ts";
import { rereadInstructionDecisions } from "../../../skills/owner-proxy/scripts/lib/judge-instruction-decisions.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { createLedger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { fileBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-file.ts";
import { appendDecideMeasurements } from "./fixtures/decide-measurements.ts";

async function prepareAuthority(dir: string, citations: readonly CitedDecisionRevision[] = []) {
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
      credentials: { dispatch: { read: "FIXTURE_READER", write: "FIXTURE_WRITER" } },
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
  const start = await seed.append(
    row({
      type: "start",
      state: "active",
      at: new Date(Date.parse(config.changed_at) - 100).toISOString(),
    })
  );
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
      ...sealInstructions(revision, citations),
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

test("send authority rereads the owner's cited Dispatch decision", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-act-citation-"));
  const id = "4a7715a7-f9bd-4e56-b779-ad0ebfab1f14";
  const source = `dispatch://DEMO-2/ask/${id}`;
  const answerPath = join(dir, "answer.json");
  const env = {
    PATH: `${dir}:${process.env.PATH}`,
    DISPATCH_URL: "http://127.0.0.1:1",
    ACT_FIXTURE_DECISION: answerPath,
  };
  const previous = Object.keys(env).map((key) => [key, process.env[key]] as const);
  try {
    const ownerEmail = "owner@example.test";
    const answer = { user: ownerEmail, at: new Date().toISOString(), text: "Keep the backup." };
    const response = { ask: { id, issue_key: "DEMO-2", question: "Keep it?", answer } };
    const citations = await rereadInstructionDecisions([source], {
      ownerEmail,
      readDispatch: async () => response,
    });
    const { writer, config, grant, intent } = await prepareAuthority(dir, citations);
    const check = sendingAuthority(config, intent, grant, "project");
    const records = await writer.readDays();
    await Promise.all([
      writeFile(
        join(dir, "agent-secrets"),
        `#!/bin/sh
[ "$1" = FIXTURE_READER=DISPATCH_TOKEN ] || exit 3
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
exec "$@"
`,
        { mode: 0o700 }
      ),
      writeFile(
        join(dir, "dispatch"),
        `#!/bin/sh
[ "$*" = 'api --expect-owner ${ownerEmail} --path /api/v1/asks/${id}' ] || exit 4
exec cat "$ACT_FIXTURE_DECISION"
`,
        { mode: 0o700 }
      ),
      Bun.write(answerPath, JSON.stringify(response)),
    ]);
    Object.assign(process.env, env);
    await expect(check(records)).resolves.toBeUndefined();
    await Bun.write(
      answerPath,
      JSON.stringify({
        ask: { ...response.ask, answer: { ...answer, text: "Remove the backup." } },
      })
    );
    await expect(check(records)).rejects.toMatchObject({ cause: "instructions_changed" });
    await rm(answerPath);
    await expect(check(records)).rejects.toMatchObject({ cause: "instructions_unreadable" });
  } finally {
    for (const [key, value] of previous) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    await rm(dir, { recursive: true, force: true });
  }
});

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
