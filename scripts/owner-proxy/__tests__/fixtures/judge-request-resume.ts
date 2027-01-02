import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  type DispatchRead,
  readAsDispatchOwner,
} from "../../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { WorkItem } from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { dispatchReadBody } from "../../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import {
  hashVerdict,
  newEntry,
  type ProxyEntry,
} from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  judgeDirectory,
  type RunningJudge,
  resumeJudge,
} from "../../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { prepareDispatchPackets } from "../../../../skills/owner-proxy/scripts/lib/prepare-dispatch-packets.ts";

const askId = "01222222-1111-4222-8333-444444444444";
const otherAskId = "01222222-1111-4222-8333-999999999999";
const askPath = `/api/v2/asks/${askId}`;
const issue = "LAB-42";
const issuePath = `/api/v2/issues/${issue}`;
const commentsPath = `/api/v2/comments?issue=${issue}`;
const approvalEventsPath = `/api/v2/events?issue=${issue}&sort=-id&types=ask.opened%2Cask.handed_back%2Cask.edited%2Cask.asked_of`;
const document = {
  artifact_id: "01222222-1111-4222-8333-555555555555",
  name: "Plan",
  version: 2,
  requested_version: 2,
};
const owner = "owner@example.test";
const created = "2026-01-02T00:00:00.000Z";
const renewed = "2026-01-02T00:00:00.000001Z";
const cutoff = "2026-01-01T23:59:59.999999Z";
const oldVerdict = { verdict: "hold", hold_reason: "owner-only-setting", evidence: [] };
const priorArgument = "The previous request's withheld argument.";

export interface ResumeProbeResult {
  entries: ProxyEntry[];
  unrelatedVerdict?: ProxyEntry;
  modelStarted: boolean;
  completion?: Awaited<RunningJudge["completion"]>;
  oldSession: string;
  oldTranscript: string;
  transcriptIntact: boolean;
  launchedSession?: string;
}

export async function runResumeProbe(
  kind: "questions" | "approvals",
  scenario: string,
  workingDirectory: string
): Promise<ResumeProbeResult> {
  const approval = kind === "approvals";
  const packetFault = scenario.startsWith("packet:") ? scenario.slice("packet:".length) : undefined;
  const boundedFault = packetFault === "missing-cutoff" || packetFault === "missing-fact";
  const faultPath = boundedFault ? `${issuePath}?as_of=${encodeURIComponent(cutoff)}` : askPath;
  const retry = ["401", "503", "missing-grant"].includes(packetFault ?? "");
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
      ...(packetFault && { credentials: { dispatch: { read: "FIXTURE_READER" } } }),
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
    artifact_id: null,
    kind: approval ? "approval" : "question",
    state: "open",
    created_at: created,
    edited_at: null,
    question: "Keep the existing plan?",
    ...(approval && { approval: { documents: [document] } }),
  };
  if (packetFault === "fallback-moved") {
    await writeFile(
      join(workingDirectory, "dispatch"),
      `#!/bin/sh
[ "$*" = 'api --path ${askPath}' ] || exit 92
printf '%s\\n' '${JSON.stringify({ ...row, edited_at: renewed })}'
`,
      { mode: 0o700 }
    );
  } else if (packetFault) {
    let output: string;
    if (boundedFault) {
      const wrongCutoff = packetFault === "missing-cutoff";
      const body = wrongCutoff ? { key: issue, title: "A fact at the wrong time" } : { key: issue };
      output = `printf '%s\\n' '${JSON.stringify(body)}'
printf '%s\\n' 'Left out at ${wrongCutoff ? created : cutoff}: nothing' >&2`;
    } else if (packetFault === "different-item") {
      output = `printf '%s\\n' '${JSON.stringify({ ...row, id: otherAskId })}'`;
    } else if (packetFault === "missing-grant") {
      output = `printf '%s\\n' 'The fixture read credential has no live grant' >&2
exit 1`;
    } else {
      const status = packetFault === "provider-gone" ? "410" : packetFault;
      output = `printf '%s\\n' 'dispatch: status: ${status}' >&2
exit 1`;
    }
    await writeFile(
      join(workingDirectory, "agent-secrets"),
      `#!/bin/sh
[ "$1" = FIXTURE_READER=DISPATCH_TOKEN ] || exit 91
while [ "$#" -gt 1 ]; do shift; done
[ "$1" = '${faultPath}' ] || exit 92
${output}
`,
      { mode: 0o700 }
    );
  }
  let refreshing = false;
  let openedForMissingFact = false;
  let newRequest = false;
  let readFails = false;
  const transport: DispatchRead = async (readConfig, path, cut) => {
    const url = new URL(path, "http://fixture.invalid");
    if (
      readConfig.owner.email !== owner ||
      url.searchParams.getAll("as_of").length !== (cut === undefined ? 0 : 1) ||
      (cut !== undefined && url.searchParams.get("as_of") !== cut)
    )
      throw new Error(`Request lost its owner or evidence cutoff: ${path}`);
    if (refreshing && packetFault && path === faultPath)
      return readAsDispatchOwner(readConfig, path, cut);
    const answer = (body: unknown, expectedCut: string | undefined) => {
      if (cut !== expectedCut) throw new Error(`Unexpected Dispatch evidence cutoff: ${path}`);
      return cut === undefined
        ? body
        : dispatchReadBody(path, {
            code: 0,
            stdout: JSON.stringify(body),
            stderr: `Left out at ${cut}: nothing`,
            timedOut: false,
          });
    };
    const requestedAt = !approval && newRequest ? renewed : created;
    const evidenceAt = requestedAt === renewed ? "2026-01-02T00:00:00.000000Z" : cutoff;
    url.searchParams.delete("as_of");
    switch (`${url.pathname}${url.search}`) {
      case askPath:
        if (readFails) throw new Error("Dispatch answered 503 for the ask");
        if (refreshing && packetFault === "missing-fact" && cut === undefined) {
          if (openedForMissingFact) throw new Error("The closing ask read returned no response");
          openedForMissingFact = true;
        }
        return answer(
          { ...row, asked_of_at: requestedAt === renewed ? renewed : null },
          cut === undefined ? undefined : requestedAt
        );
      case `/api/v2/asks/${otherAskId}`:
        return answer({ ...row, id: otherAskId }, cut === undefined ? undefined : created);
      case approvalEventsPath: {
        if (!approval) throw new Error(`Unexpected approval event scope: ${path}`);
        const opened = {
          id: 1001,
          type: "ask.opened",
          seq: 41,
          issue_key: issue,
          project: work.project,
          artifact_id: null,
          created_at: created,
          payload: row,
        };
        return answer(
          {
            items: newRequest
              ? [{ ...opened, id: 1002, type: "ask.handed_back", seq: 42 }, opened]
              : [opened],
            next: null,
          },
          cut === undefined ? undefined : created
        );
      }
      case issuePath:
        return answer({ key: issue, title: "An existing plan", resolved_repo: null }, evidenceAt);
      case commentsPath:
        return answer(
          { items: [], total: 0, next: null },
          cut === undefined ? undefined : evidenceAt
        );
      case `/api/v2/artifacts/${document.artifact_id}/versions/2`:
        if (!approval) throw new Error(`Unexpected approval document read: ${path}`);
        return answer({ number: 2, markdown: "The unchanged plan." }, created);
      default:
        throw new Error(`Unexpected Dispatch fixture route ${path}`);
    }
  };
  const oldPacketDir = await prepareDispatchPackets({ ...work, ...oldRequest }, config, transport);
  const oldPacket = await Bun.file(join(oldPacketDir, "facts.json")).json();
  if (oldPacket.facts.cannotRead !== undefined)
    throw new Error(`Cannot seed the sealed first read: ${oldPacket.facts.cannotRead}`);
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

  newRequest = !packetFault && scenario !== "same" && scenario !== "same-act";
  readFails = scenario === "read-failed";
  refreshing = true;
  const active = setTimeout(() => {
    throw new Error("Fixture judge did not exit");
  }, 12_000);
  try {
    const refreshed = async () => {
      if (scenario === "expired")
        throw new Error("Fixture source is unreadable during renewal check");
      if (packetFault === "provider-gone") {
        await transport(config, askPath);
        throw new Error("The fixture expected an answered 410");
      }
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
    const prepare = packetFault === "fallback-moved" ? undefined : refreshed;
    const resumed = await resumeJudge(session, config, prepare).catch((error) => {
      if (!(error instanceof Error)) throw error;
      if (scenario === "published" && error.name === "LedgerConflictError") return undefined;
      if (scenario === "read-failed" && error.message.includes("Dispatch answered 503"))
        return undefined;
      if (retry && error.message.startsWith("The judgement packet source read failed:"))
        return undefined;
      throw error;
    });
    const completion = await resumed?.completion;
    const entries = await ledger.readDays();
    let unrelatedVerdict: ProxyEntry | undefined;
    if (packetFault === "404") {
      const second = crypto.randomUUID();
      const otherWork = { ...work, ...oldRequest, item: `dispatch://${issue}/ask/${otherAskId}` };
      await ledger.append(
        newEntry({
          ...first,
          ...otherWork,
          id: undefined,
          session: second,
          actor: second,
          judge_session: second,
        })
      );
      const unrelated = await resumeJudge(second, config, () =>
        prepareDispatchPackets(otherWork, config, transport)
      );
      const exit = (await unrelated.completion).exitCode;
      if (exit !== 0) throw new Error(`The unrelated judge exited ${exit}`);
      unrelatedVerdict = (await ledger.readDays()).findLast(
        (entry) => entry.judge_session === second
      );
    }
    return {
      entries,
      unrelatedVerdict,
      modelStarted: await Bun.file(observedModel).exists(),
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
