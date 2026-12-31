import { createHash } from "node:crypto";
import { appendFileSync } from "node:fs";
import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import {
  type DispatchItem,
  dispatchAskTarget,
  type JudgeFacts,
} from "../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import {
  type DispatchReplay,
  type DispatchTrace,
  earlierRecords,
  makeReplayDispatch,
  servedValue,
  verifyJudgeReads,
} from "./judge-replay";
import { ReplayRead } from "./replay-read";
import { compareReplayTimes, legacyReplayEvidenceCut, type ReplayEvidenceCut } from "./replay-time";

type HistoricalItem = DispatchItem & { evidence_at: string };

export interface PreparedReplay {
  caseId: string;
  facts: { item: HistoricalItem; facts: JudgeFacts; withheld: unknown[] };
  argument: { argument: string; entries: { text: string }[] };
  dispatch: DispatchReplay;
  owner: { email: string; github: string };
  instructions?: string;
  principles?: string;
  alwaysAsk?: string[];
  /** Parts of the late argument checked on their own; never written to the judge's files. */
  late?: { texts: string[]; labels: string[] };
  /** The dated reads the facts were built from, which date the owner's earlier comments. */
  sources?: DispatchReplay["reads"];
  /** The production revision whose packet builder sealed this replay. */
  sealedWith?: string;
}

const EARLY_READS = ["owner_proxy_facts", "dispatch_decision_support", "owner_proxy_instructions"];

interface AttemptOptions {
  checkout: string;
  output: string;
  model: string;
  answerSentinels: string[];
  omp?: string;
  evidenceCut?: ReplayEvidenceCut;
}

interface Verdict {
  verdict: "act" | "hold" | "cannot_judge";
  action?: string;
  selected?: string[];
  act_text?: string;
  hold_reason?: string;
  cannot_judge_reason?: string;
}

type JudgeToolRead = Parameters<typeof verifyJudgeReads>[0]["tools"][number];

export interface ProductionAttempt {
  sessionId: string;
  first: Verdict;
  firstHash: string;
  fixedAt: string;
  final: Verdict;
  /** The attempt's private directory, which keeps its packet, tool and Dispatch tapes. */
  root: string;
  directory: string;
  reads: (JudgeToolRead & { servedAt: string })[];
  dispatch: DispatchTrace[];
}

function jsonLines<T>(text: string): T[] {
  return text
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line));
}

/**
 * Checks a sealed replay before any judge reads it: the packet binds to its dated request, and no
 * packet part, support read or instruction holds the owner's answer or, before the first verdict,
 * the asker's argument. A sealer runs it with the label's answer words; each attempt runs it again.
 */
export function auditPreparedReplay(
  input: PreparedReplay,
  answerSentinels: string[],
  evidenceCut = legacyReplayEvidenceCut
) {
  const { item } = input.facts;
  const requestedAt = input.dispatch.askedAt;
  const dated =
    compareReplayTimes(item.arrived, requestedAt) === 0 &&
    compareReplayTimes(
      item.evidence_at,
      item.kind === "questions"
        ? evidenceCut({ arrived: requestedAt, evidence_at: requestedAt })
        : requestedAt
    ) === 0;
  const target = dispatchAskTarget(item.item);
  if (!input.caseId || item.id !== target.id || item.issue !== target.issue || !dated) {
    throw new Error("The production packet must bind to a dated decision request");
  }
  const argument = [
    input.argument.argument,
    ...input.argument.entries.map((entry) => entry.text),
    ...(input.late?.texts ?? []),
  ];
  const labels = input.late?.labels ?? [];
  const withheld = [item.id];
  const reads = input.dispatch.reads.map((row) => ({
    ...row,
    value: servedValue(row.value, withheld),
  }));
  const earlier = earlierRecords({
    target: item,
    requestedAt,
    sources: input.sources ?? [],
    reads,
  });
  const facts = new ReplayRead(item.evidence_at, [], {
    answer: answerSentinels,
    argument,
    labels,
    earlier,
  });
  facts.packet(input.caseId, JSON.stringify(input.facts));
  new ReplayRead(item.evidence_at, [], { answer: answerSentinels, argument, earlier }).packet(
    "owner_proxy_instructions",
    JSON.stringify({ instructions: input.instructions, principles: input.principles })
  );
  for (const row of reads) facts.packet(row.operation, JSON.stringify(row.value));
  new ReplayRead(requestedAt, [], { answer: answerSentinels, argument: [] }).packet(
    "owner_proxy_argument",
    JSON.stringify(input.argument)
  );
  return {
    caseId: input.caseId,
    requestedAt: item.evidence_at,
    packet: input.facts,
    answer: answerSentinels,
    argument,
    labels,
    earlier,
    reads,
    withheld,
  };
}

export async function runProductionAttempt(
  input: PreparedReplay,
  opts: AttemptOptions
): Promise<ProductionAttempt> {
  const { item } = input.facts;
  const {
    reads: support,
    withheld,
    ...readAudit
  } = auditPreparedReplay(input, opts.answerSentinels, opts.evidenceCut);

  const checkout = resolve(opts.checkout);
  const launcher = join(checkout, "skills/owner-proxy/scripts/owner-proxy.ts");
  if (!(await Bun.file(launcher).exists()))
    throw new Error("The pinned checkout has no owner-proxy judge launcher");
  const root = await mkdtemp(join(resolve(opts.output), "attempt-"));
  const bin = join(root, "bin");
  const ledger = join(root, "ledger.md");
  const config = join(root, "config.yaml");
  const packetDir = join(root, "packet");
  const trace = join(root, "dispatch.jsonl");
  await mkdir(bin, { mode: 0o700 });
  await mkdir(packetDir, { mode: 0o700 });
  const shim = `#!${process.execPath}\nimport { serveHistoricalDispatch } from ${JSON.stringify(pathToFileURL(import.meta.path).href)};\nawait serveHistoricalDispatch(Bun.argv.slice(2));\n`;
  await Promise.all([
    writeFile(join(bin, "dispatch"), shim, { mode: 0o700 }),
    writeFile(
      join(root, "dispatch.json"),
      JSON.stringify({ ...input.dispatch, reads: support, withheld, askedAt: item.evidence_at }),
      { mode: 0o600 }
    ),
    writeFile(join(packetDir, "facts.json"), JSON.stringify(input.facts), { mode: 0o600 }),
    writeFile(join(packetDir, "argument.json"), JSON.stringify(input.argument), { mode: 0o600 }),
    writeFile(
      config,
      JSON.stringify({
        owner: input.owner,
        ledger,
        model: opts.model,
        kinds: {
          approvals: "shadow",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
        sample: 0,
        instructions: input.instructions,
        always_ask: input.alwaysAsk ?? [],
        ...(input.principles ? { principles: { text: input.principles } } : {}),
      }),
      { mode: 0o600 }
    ),
  ]);
  const work = { ...item, mode: "shadow", entry_id: null, free_at: null, packetDir };
  const env: NodeJS.ProcessEnv = {
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    XDG_STATE_HOME: root,
    OWNER_PROXY_REPLAY_ROOT: root,
  };
  for (const key of [
    "HOME",
    "XDG_CONFIG_HOME",
    "XDG_CACHE_HOME",
    "OMP_PROFILE",
    "PI_CODING_AGENT_DIR",
    "SSL_CERT_FILE",
    "MODEL_GATEWAY_KEY_FILE",
    "ANTHROPIC_BASE_URL",
    "ANTHROPIC_API_KEY",
    "ANTHROPIC_AUTH_TOKEN",
    "OPENAI_BASE_URL",
    "OPENAI_API_KEY",
  ]) {
    if (process.env[key] !== undefined) env[key] = process.env[key];
  }
  if (opts.omp) env.OWNER_PROXY_OMP = resolve(opts.omp);
  const proc = Bun.spawn(
    [process.execPath, launcher, "judge", "--config", config, "--work-json", "-"],
    {
      cwd: checkout,
      env,
      stdin: new Blob([JSON.stringify(work)]),
      stdout: "pipe",
      stderr: "pipe",
      timeout: 21 * 60_000,
    }
  );
  const [out, err, code] = await Promise.all([
    new Response(proc.stdout).text(),
    new Response(proc.stderr).text(),
    proc.exited,
  ]);
  await writeFile(join(root, "launcher.stderr"), err, { mode: 0o600 });
  if (code !== 0) throw new Error(`Production judge exited ${code}. See ${root}`);
  const { session } = JSON.parse(out);
  if (typeof session !== "string" || !/^[a-f0-9-]{36}$/.test(session))
    throw new Error("Production launcher returned no judge session");
  const { openLedger } = await import(
    pathToFileURL(join(checkout, "skills/owner-proxy/scripts/lib/ledger.ts")).href
  );
  const entries = (await openLedger(ledger).readDays()).filter(
    (entry: { judge_session?: string }) => entry.judge_session === session
  );
  const first = entries.find((entry: { type: string }) => entry.type === "verdict_before");
  const final = entries.at(-1);
  if (!first || final?.type !== "verdict" || final.mode !== "shadow") {
    throw new Error(`Production judge did not record a complete shadow judgement. See ${root}`);
  }
  const hash = createHash("sha256").update(JSON.stringify(first.verdict_before)).digest("hex");
  if (
    first.verdict_before_hash !== hash ||
    final.verdict_before_hash !== hash ||
    final.verdict_before_at !== first.verdict_before_at
  ) {
    throw new Error(`The production first verdict does not match its commitment. See ${root}`);
  }
  const directory = join(root, "legion/owner-proxy/judges", session);
  const served: DispatchTrace[] = (await Bun.file(trace).exists())
    ? jsonLines(await readFile(trace, "utf8"))
    : [];
  const tools = jsonLines<Parameters<typeof verifyJudgeReads>[0]["tools"][number]>(
    await readFile(join(directory, "reads.jsonl"), "utf8")
  );
  let reads: ProductionAttempt["reads"];
  try {
    reads = verifyJudgeReads({
      ...readAudit,
      fixedAt: first.verdict_before_at,
      dispatch: served,
      tools,
    });
  } catch (error) {
    throw new Error(`${error instanceof Error ? error.message : String(error)}. See ${root}`);
  }
  const missing = EARLY_READS.filter(
    (name) =>
      !reads.some(
        (row) => row.name === name && compareReplayTimes(row.at, first.verdict_before_at) < 0
      )
  );
  if (missing.length) {
    throw new Error(
      `The production judgement lacks early reads: ${missing.join(", ")}. See ${root}`
    );
  }
  // The production stages read the late argument only after a first verdict that acts.
  if (
    first.verdict_before?.verdict === "act" &&
    !reads.some((row) => row.name === "owner_proxy_argument")
  ) {
    throw new Error(`The production judgement acted without its late argument read. See ${root}`);
  }
  const { verdict, action, selected, act_text, hold_reason, cannot_judge_reason } = final;
  return {
    sessionId: session,
    first: first.verdict_before as Verdict,
    firstHash: hash,
    fixedAt: first.verdict_before_at as string,
    final: { verdict, action, selected, act_text, hold_reason, cannot_judge_reason } as Verdict,
    root,
    directory,
    reads,
    dispatch: served,
  };
}

export async function serveHistoricalDispatch(args: string[]) {
  const root = process.env.OWNER_PROXY_REPLAY_ROOT;
  if (!root) throw new Error("Historical Dispatch needs its private replay directory");
  const data: DispatchReplay = await Bun.file(join(root, "dispatch.json")).json();
  try {
    const output = makeReplayDispatch(data, (row) =>
      appendFileSync(join(root, "dispatch.jsonl"), `${JSON.stringify(row)}\n`, { mode: 0o600 })
    )(args);
    console.log(typeof output === "string" ? output : JSON.stringify(output));
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exitCode = 1;
  }
}
