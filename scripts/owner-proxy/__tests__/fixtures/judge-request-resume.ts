import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { DispatchRead } from "../../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { WorkItem } from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { hashVerdict, newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { judgeDirectory, resumeJudge } from "../../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { prepareDispatchPackets } from "../../../../skills/owner-proxy/scripts/lib/prepare-dispatch-packets.ts";

const askId = "01222222-1111-4222-8333-444444444444";
const issue = "LAB-42";
const document = {
  artifact_id: "01222222-1111-4222-8333-555555555555",
  name: "Plan",
  version: 2,
  requested_version: 2,
};
const owner = "owner@example.test";
const created = "2026-01-02T00:00:00.000Z";
const renewed = "2026-01-02T00:00:00.000001Z";
const oldVerdict = { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] };

async function main(kind: "questions" | "approvals", changed: boolean) {
  const approval = kind === "approvals";
  const session = crypto.randomUUID();
  const directory = judgeDirectory(session);
  const ledger = openLedger(join(process.cwd(), "ledger.md"));
  const configPath = join(process.cwd(), "config.json");
  await writeFile(configPath, JSON.stringify({
    owner: { email: owner, github: "example-owner" },
    model: "fixture/model",
    ledger: join(process.cwd(), "ledger.md"),
    report_to: `dispatch://${issue}`,
    kinds: { approvals: "shadow", questions: "shadow", code_owner_reviews: "off", deployments: "off" },
  }));
  const config = loadConfig(configPath);
  const work: WorkItem = {
    kind,
    item: `dispatch://${issue}/ask/${askId}`,
    project: "LAB",
    revision: approval ? { documents: [{ artifact_id: document.artifact_id, version: 2 }] } : null,
    arrived: created,
    entry_id: "fixture",
    free_at: null,
    mode: "shadow",
    reason: "resume",
  };
  const oldRequest = { revision_arrived: created, ...(approval && { request_seq: 41 }) };
  const row = {
    id: askId,
    issue_key: issue,
    kind: approval ? "approval" : "question",
    state: "open",
    created_at: created,
    edited_at: null,
    question: "Keep the existing plan?",
    ...(approval && { approval: { documents: [document] } }),
  };
  let newRequest = false;
  const transport: DispatchRead = async (readConfig, path, cut) => {
    const url = new URL(path, "http://fixture.invalid");
    if (readConfig.owner.email !== owner || (cut !== undefined && url.searchParams.get("as_of") !== cut))
      throw new Error(`Request lost its owner or evidence cutoff: ${path}`);
    const initial = { type: "ask.opened", seq: 41, created_at: created, payload: row };
    switch (url.pathname) {
      case `/api/v1/asks/${askId}`:
        return { ask: { ...row, asked_of_at: !approval && newRequest ? renewed : null } };
      case `/api/v2/issues/${issue}/events`:
        if (url.searchParams.get("sort") !== "-seq") throw new Error("Events must be newest first");
        return newRequest
          ? { total: 2, items: [{ ...initial, type: "ask.handed_back", seq: 42 }, initial] }
          : { total: 1, items: [initial] };
      case `/api/v1/issues/${issue}`:
        return { title: "An existing plan", resolved_repo: null };
      case `/api/v1/issues/${issue}/comments`:
        return [];
      case `/api/v1/artifacts/${document.artifact_id}/versions/2`:
        return { number: 2, markdown: "The unchanged plan." };
      default:
        throw new Error(`Unexpected Dispatch fixture route ${path}`);
    }
  };
  const oldPacketDir = await prepareDispatchPackets(work, config, transport);
  const oldPacket = await Bun.file(join(oldPacketDir, "facts.json")).json();
  const initialReads = JSON.stringify({
    name: "owner_proxy_facts",
    value: { ...oldPacket.facts, as_of: oldPacket.item.evidence_at, ...oldRequest },
  });
  const started = new Date().toISOString();
  const first = await ledger.append(newEntry({
    ...work,
    ...oldRequest,
    type: "verdict_before",
    state: "judging",
    actor: session,
    session,
    judge_session: session,
    started,
    verdict_before: oldVerdict,
    verdict_before_hash: hashVerdict(oldVerdict),
    verdict_before_at: started,
    initial_reads: initialReads,
  }));
  const launcher = join(process.cwd(), "omp");
  await mkdir(directory, { recursive: true });
  await Promise.all([
    writeFile(join(directory, "job.json"), JSON.stringify({
      work: { ...work, ...oldRequest, entry_id: first.id },
      configPath,
      session,
      ledger: config.ledger,
      checkout: process.cwd(),
      standalone: false,
      started,
    })),
    writeFile(launcher, `#!${process.execPath}
import { appendFileSync } from "node:fs";
for await (const line of console) {
  const request = JSON.parse(line);
  if (!request.message.startsWith("Judge this item")) throw new Error("Expected a fresh first judgement");
  const { default: activate } = await import(Bun.argv[Bun.argv.indexOf("--extension") + 1]);
  const tools = new Map();
  activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
  await tools.get("owner_proxy_facts").execute();
  appendFileSync("reads.jsonl", JSON.stringify({ name: "dispatch_decision_support", value: [] }) + "\\n");
  appendFileSync("reads.jsonl", JSON.stringify({ name: "owner_proxy_instructions", value: await Bun.file("instructions.json").json() }) + "\\n");
  const reply = { verdict: "hold", hold_reason: "credential", evidence: [] };
  console.log(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(reply) }] } }));
  console.log(JSON.stringify({ type: "prompt_result", id: request.id, status: "completed" }));
}
`, { mode: 0o700 }),
  ]);

  newRequest = changed;
  const active = setTimeout(() => { throw new Error("Fixture judge did not exit"); }, 12_000);
  try {
    const resumed = await resumeJudge(session, config, () => prepareDispatchPackets(work, config, transport));
    const completion = await resumed.completion;
    console.log(JSON.stringify({ entries: await ledger.readDays(), completion, oldSession: session }));
  } finally {
    clearTimeout(active);
  }
}

const [, , kind, changed] = Bun.argv;
if (kind !== "questions" && kind !== "approvals") throw new Error("Expected a fixture kind");
await main(kind, changed === "changed");
