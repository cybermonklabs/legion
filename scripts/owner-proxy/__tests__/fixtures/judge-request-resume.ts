import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { DispatchRead } from "../../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { WorkItem } from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { hashVerdict, newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  judgeDirectory,
  resumeJudge,
} from "../../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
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
const priorArgument = "The previous request's withheld argument.";

export async function runResumeProbe(
  kind: "questions" | "approvals",
  scenario: string,
  workingDirectory: string
) {
  const approval = kind === "approvals";
  const session = crypto.randomUUID();
  const directory = judgeDirectory(session);
  const transcript = join(directory, `2026-01-02T00-00-00-000Z_${session}.jsonl`);
  const transcriptBytes = `${JSON.stringify({ type: "session", id: session })}\n${JSON.stringify({
    type: "message",
    message: { role: "user", content: priorArgument },
  })}\n`;
  const observedModel = join(workingDirectory, "model-session.json");
  const ledger = openLedger(join(workingDirectory, "ledger.md"));
  const configPath = join(workingDirectory, "config.json");
  await writeFile(
    configPath,
    JSON.stringify({
      owner: { email: owner, github: "example-owner" },
      model: "fixture/model",
      ledger: join(workingDirectory, "ledger.md"),
      report_to: `dispatch://${issue}`,
      kinds: {
        approvals: "shadow",
        questions: "shadow",
        code_owner_reviews: "off",
        deployments: "off",
      },
    })
  );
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
  let readFails = false;
  const transport: DispatchRead = async (readConfig, path, cut) => {
    const url = new URL(path, "http://fixture.invalid");
    if (
      readConfig.owner.email !== owner ||
      (cut !== undefined && url.searchParams.get("as_of") !== cut)
    )
      throw new Error(`Request lost its owner or evidence cutoff: ${path}`);
    const initial = { type: "ask.opened", seq: 41, created_at: created, payload: row };
    switch (url.pathname) {
      case `/api/v1/asks/${askId}`:
        if (readFails) throw new Error("Dispatch answered 503 for the ask");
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
  const oldPacketDir = await prepareDispatchPackets({ ...work, ...oldRequest }, config, transport);
  const oldPacket = await Bun.file(join(oldPacketDir, "facts.json")).json();
  const initialReads = JSON.stringify({
    name: "owner_proxy_facts",
    value: { ...oldPacket.facts, as_of: oldPacket.item.evidence_at, ...oldRequest },
  });
  const sealedVerdict =
    scenario === "same-act"
      ? {
          verdict: "act",
          action: "answer",
          act_text: "Keep the existing plan.",
          evidence: [{ link: `dispatch://${issue}`, quote: "An existing plan" }],
        }
      : oldVerdict;
  const started = new Date(Date.now() - (scenario === "expired" ? 60 * 60_000 : 0)).toISOString();
  const first = await ledger.append(
    newEntry({
      ...work,
      ...oldRequest,
      type: "verdict_before",
      state: "judging",
      actor: session,
      session,
      judge_session: session,
      started,
      verdict_before: sealedVerdict,
      verdict_before_hash: hashVerdict(sealedVerdict),
      verdict_before_at: started,
      initial_reads: initialReads,
    })
  );
  const launcher = join(workingDirectory, "omp");
  await mkdir(directory, { recursive: true });
  await Promise.all([
    writeFile(transcript, transcriptBytes),
    writeFile(
      join(directory, "job.json"),
      JSON.stringify({
        work: { ...work, ...oldRequest, entry_id: first.id },
        configPath,
        session,
        ledger: config.ledger,
        checkout: workingDirectory,
        standalone: false,
        started,
      })
    ),
    writeFile(
      launcher,
      `#!${process.execPath}
import { appendFileSync, existsSync } from "node:fs";
import { join } from "node:path";
const session = Bun.argv[Bun.argv.indexOf("--session-id") + 1];
const directory = Bun.argv[Bun.argv.indexOf("--session-dir") + 1];
const oldTranscript = join(directory, ${JSON.stringify(`2026-01-02T00-00-00-000Z_${session}.jsonl`)});
await Bun.write(${JSON.stringify(observedModel)}, JSON.stringify({
  session,
  directory,
  restoresPriorArgument: session === ${JSON.stringify(session)} && existsSync(oldTranscript),
}));
for await (const line of console) {
  const request = JSON.parse(line);
  const fresh = session !== ${JSON.stringify(session)};
  if (fresh) {
    if (!request.message.startsWith("Judge this item")) throw new Error("Expected a fresh first judgement");
    const { default: activate } = await import(Bun.argv[Bun.argv.indexOf("--extension") + 1]);
    const tools = new Map();
    activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
    await tools.get("owner_proxy_facts").execute();
    await tools.get("owner_proxy_instructions").execute();
  } else if (!request.message.includes("Keep the existing plan?")) {
    throw new Error("Expected the late argument in the saved judge session");
  }
  const { as_of } = await Bun.file("decision-request.json").json();
  appendFileSync("reads.jsonl", JSON.stringify({
    name: "dispatch_decision_support",
    value: { records: [], as_of, session: crypto.randomUUID() }
  }) + "\\n");
  if (fresh) appendFileSync("reads.jsonl", JSON.stringify({ name: "owner_proxy_thread", value: [] }) + "\\n");
  const reply = fresh ? { verdict: "hold", hold_reason: "credential", evidence: [] } : ${JSON.stringify(sealedVerdict)};
  console.log(JSON.stringify({ type: "message_end", message: { role: "assistant", content: [{ type: "text", text: JSON.stringify(reply) }] } }));
  console.log(JSON.stringify({ type: "prompt_result", id: request.id, status: "completed" }));
}
`,
      { mode: 0o700 }
    ),
  ]);

  newRequest = scenario !== "same" && scenario !== "same-act";
  readFails = scenario === "read-failed";
  const active = setTimeout(() => {
    throw new Error("Fixture judge did not exit");
  }, 12_000);
  try {
    const refreshed = async () => {
      if (scenario === "expired")
        throw new Error("Fixture source is unreadable during renewal check");
      const request = newRequest
        ? { revision_arrived: approval ? created : renewed, ...(approval && { request_seq: 42 }) }
        : oldRequest;
      const packet = await prepareDispatchPackets({ ...work, ...request }, config, transport);
      if (scenario === "published") {
        await ledger.append(
          newEntry({
            ...work,
            ...request,
            type: "found",
            state: "waiting",
            actor: "fixture-parent",
            session: "fixture-parent",
            at: new Date().toISOString(),
          })
        );
      }
      return packet;
    };
    const resumed = await resumeJudge(session, config, refreshed).catch((error) => {
      if (!(error instanceof Error)) throw error;
      if (scenario === "published" && error.name === "LedgerConflictError") return undefined;
      if (scenario === "read-failed" && error.message.includes("Dispatch answered 503"))
        return undefined;
      throw error;
    });
    const completion = await resumed?.completion;
    return {
      entries: await ledger.readDays(),
      completion,
      oldSession: session,
      oldTranscript: transcript,
      transcriptIntact: (await Bun.file(transcript).text()) === transcriptBytes,
      launchedSession: resumed?.session,
    };
  } finally {
    clearTimeout(active);
  }
}

if (import.meta.main) {
  const [, , kind, scenario] = Bun.argv;
  if (kind !== "questions" && kind !== "approvals") throw new Error("Expected a fixture kind");
  console.log(JSON.stringify(await runResumeProbe(kind, scenario ?? "same", process.cwd())));
}
