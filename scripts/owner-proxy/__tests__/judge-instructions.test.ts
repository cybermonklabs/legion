import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { approvedSpecFixture } from "./fixtures/approved-spec.ts";

const basis = { kind: "proxy", session: "fixture", actor: "fixture" };

test("legacy principle records do not change current guidance", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-instructions-"));
  try {
    const configPath = join(directory, "config.yaml");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "fixture@example.test", github: "fixture" },
        ledger: join(directory, "ledger.md"),
        report_to: `file:${join(directory, "reports.jsonl")}`,
        model: "fixture-model",
        instructions: "Keep the review small.",
        principles: { text: "Keep approval guidance in the approved Spec." },
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const config = loadConfig(configPath);
    const line = newEntry({
      ...basis,
      type: "principle_line",
      at: new Date().toISOString(),
      line: "Check the checksum before accepting a backup.",
      project: "LAB",
      answer_links: ["dispatch://LAB-1/ask/fixture"],
    });
    const retired = newEntry({
      ...basis,
      type: "principle_retired",
      at: new Date().toISOString(),
      principle_id: line.id,
      reason: "owner_rejected",
    });
    const baseline = await readJudgeInstructions(config, "LAB", []);
    expect(baseline.revision).toMatch(/^[0-9a-f]{64}$/);
    expect(baseline.instructions.principles).toMatchObject({
      text: "Keep approval guidance in the approved Spec.",
    });
    for (const records of [[line], [line, retired]]) {
      const current = await readJudgeInstructions(config, "LAB", records);
      expect(current).toEqual(baseline);
      expect(JSON.stringify(current.instructions)).not.toContain(line.line);
    }
  } finally {
    await rm(directory, { recursive: true });
  }
});

test.each(["approved Spec", "cited decision"] as const)(
  "a new %s revision invalidates deciding guidance even when the wording is identical",
  async (source) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-approved-revision-"));
    const at = "2026-04-01T00:00:00Z";
    const owner = { email: "fixture@example.test", github: "fixture" };
    try {
      const configPath = join(directory, "config.json");
      await writeFile(
        configPath,
        JSON.stringify({
          owner,
          ledger: "./ledger.md",
          report_to: "file:./notices.jsonl",
          model: "fixture-model",
          kinds: {
            approvals: "off",
            questions: "off",
            code_owner_reviews: "decide",
            deployments: "off",
          },
          github: { orgs: ["fixture"] },
          credentials: { github: "FIXTURE_GITHUB" },
          specs: { LAB: ["dispatch://LAB/artifact/spec-md"] },
        })
      );
      const { artifact, version, reads } = approvedSpecFixture(directory, "LAB", owner.email, at);
      const lib = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url).href;
      const child = Bun.spawn(
        [
          process.execPath,
          "--eval",
          `
import { createHash } from "node:crypto";
import { loadConfig } from ${JSON.stringify(`${lib}config.ts`)};
import { newEntry } from ${JSON.stringify(`${lib}entry.ts`)};
import { finalJudgeMode, JudgeInstructionsChanged, readJudgeInstructions } from ${JSON.stringify(`${lib}judge-instructions.ts`)};
const config = loadConfig(${JSON.stringify(configPath)});
const at = ${JSON.stringify(at)};
const work = {
  kind: "code_owner_reviews", item: "https://github.com/fixture/queue/pull/7",
  project: "LAB", revision: "1111111111111111111111111111111111111111", mode: "decide",
};
const start = newEntry({ actor: "fixture", session: "fixture", at, kind: "proxy", type: "start" });
const grant = newEntry({
  actor: "fixture", session: "fixture", at, kind: "proxy", type: "grant_status",
  start_id: start.id, config_at: config.changed_at, write_holds: {},
  read_grants: { FIXTURE_GITHUB: "fixture-grant" }, read_grant_expiries: { FIXTURE_GITHUB: null },
  write_grants: { FIXTURE_GITHUB: "fixture-grant" }, write_grant_expiries: { FIXTURE_GITHUB: null },
});
const round = newEntry({
  actor: "fixture", session: "fixture", at, kind: work.kind, type: "round",
  state: "met", measurement: "shadow", owner_answers: 20, report: "dispatch://LAB-2",
});
const records = [start, grant, round, newEntry({
  actor: "fixture", session: "fixture", at, kind: work.kind, type: "shadow_report",
  answered_at: at, round_id: round.id, report: round.report,
})];
const version = ${JSON.stringify(version)};
const { revision } = await readJudgeInstructions(config, work.project, records);
const link = "dispatch://LAB-2/comment/01222222-1111-4222-8333-444444444444";
const source = ${JSON.stringify(source)};
const cited = [{ source: link, revision: "1" }];
const digest = createHash("sha256").update(JSON.stringify([revision, [[link, "1"]]])).digest("hex");
let decisionRevision = "1";
const seal = source === "cited decision"
  ? { instructions_revision: digest, guidance_revision: revision, cited_decisions: cited }
  : { instructions_revision: revision };
const readCurrent = async (links) => {
  if (links.length !== 1 || links[0] !== link) throw new Error("Unexpected cited source");
  return [{ source: link, revision: decisionRevision }];
};
const check = () => finalJudgeMode(config, work, records, seal.instructions_revision, revision,
  undefined, { seal, readCurrent });
const before = await check();
if (source === "cited decision") decisionRevision = "2";
else await Bun.write(version, "2\\n");
try {
  const after = await check();
  throw new Error("Changing sealed instructions returned mode " + after);
} catch (error) {
  if (!(error instanceof JudgeInstructionsChanged)) throw error;
  console.log(JSON.stringify({ before, release: error.message }));
}
`,
        ],
        {
          env: { ...process.env, PATH: `${directory}:${process.env.PATH}` },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      expect(code, stderr).toBe(0);
      expect(JSON.parse(stdout)).toEqual({
        before: "decide",
        release: "The instructions changed after the first judgement",
      });
      const paths = await Bun.file(reads).text();
      expect(paths).toContain(`/artifacts/${artifact}/versions/1?`);
      if (source === "approved Spec") expect(paths).toContain(`/artifacts/${artifact}/versions/2?`);
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);
