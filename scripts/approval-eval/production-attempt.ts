import { createHash } from "node:crypto";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createConnection, createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import {
  field,
  listField,
  parseModelReply,
  stringField,
} from "../../skills/owner-proxy/scripts/lib/json.ts";
import {
  type DispatchItem,
  dispatchAskTarget,
  type JudgeFacts,
} from "../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { sameRetryRead } from "./c6-retry";
import {
  type DispatchRefusal,
  type DispatchReplay,
  type DispatchTrace,
  earlierRecords,
  JudgeReplayIntegrityError,
  makeDatedDispatch,
  replayOperation,
  servedValue,
  verifyJudgeReads,
} from "./judge-replay";
import { ReplayRead } from "./replay-read";
import { compareReplayTimes, legacyReplayEvidenceCut, type ReplayEvidenceCut } from "./replay-time";
import type { FrozenSpecReads } from "./spec-round-input";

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

interface IncompleteDispatchRead {
  operation: string;
  servedAt: string;
  refusal: Exclude<DispatchRefusal, "withheld" | "source">;
  refused?: string;
  transient?: true;
  skipped?: true;
}

export class IncompleteDispatchCoverage extends Error {
  override readonly name = "IncompleteDispatchCoverage";

  constructor(
    readonly root: string,
    readonly reads: IncompleteDispatchRead[],
    readonly judgeFailure?: string
  ) {
    const names = (unsafe: boolean) =>
      [
        ...new Set(
          reads
            .filter(({ refusal }) => (refusal === "evidence") === unsafe)
            .map(({ operation, refusal }) => `${operation} (${refusal})`)
        ),
      ].join(", ");
    const uncaptured = names(false);
    const withheld = names(true);
    super(
      [
        ...(uncaptured ? [`The replay left dated Dispatch reads uncaptured: ${uncaptured}`] : []),
        ...(withheld ? [`The replay withheld unsafe dated Dispatch replies: ${withheld}`] : []),
        `See ${root}`,
      ].join(". ")
    );
  }
}

export class JudgeEvidenceLeak extends Error {}

export class TransientJudgeFailure extends Error {
  override readonly name = "TransientJudgeFailure";
}

export class InvalidProductionJudgement extends Error {
  override readonly name = "InvalidProductionJudgement";
}

const INVALID_FIRST_VERDICT_REASONS: Record<string, true> = {
  "A verdict must carry its evidence list": true,
  "Evidence requires a link and a quotation": true,
  "An act requires action, text and evidence": true,
  "Selected options must be an array of labels": true,
  "A hold must name a mandatory category or an always_ask entry": true,
  "A cannot-judge verdict needs an established unreadable fact or deployment rule gap": true,
  "Use act, hold or an established cannot_judge reason": true,
  "The judge omitted a required first read": true,
};

function judgeReadError(error: unknown, root?: string) {
  const reason = error instanceof Error ? error.message : String(error);
  const message = root ? `${reason}. See ${root}` : reason;
  if (/: (?:owner's answer in judge evidence|asker's argument before first verdict)/.test(reason))
    return new JudgeEvidenceLeak(message);
  return new JudgeReplayIntegrityError(message, { cause: error });
}

export interface AttemptOptions {
  checkout: string;
  output: string;
  model: string;
  answerSentinels: string[];
  omp?: string;
  evidenceCut?: ReplayEvidenceCut;
  fixedSpec?: FrozenSpecReads;
  readDispatchAt?: (path: string) => Promise<unknown>;
  requireCompleteDispatch?: boolean;
  onDispatchRead?: (row: DispatchTrace) => void;
  retryReads?: readonly Pick<IncompleteDispatchRead, "operation" | "servedAt">[];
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
  const {
    reads: support,
    withheld,
    ...readAudit
  } = (() => {
    try {
      return auditPreparedReplay(input, opts.answerSentinels, opts.evidenceCut);
    } catch (error) {
      throw judgeReadError(error);
    }
  })();
  try {
    return await runProductionLauncher(input, opts, support, withheld, readAudit);
  } catch (error) {
    if (
      error instanceof JudgeEvidenceLeak ||
      error instanceof JudgeReplayIntegrityError ||
      error instanceof IncompleteDispatchCoverage ||
      error instanceof InvalidProductionJudgement ||
      error instanceof TransientJudgeFailure
    ) {
      throw error;
    }
    const reason = error instanceof Error ? error.message : String(error);
    throw new TransientJudgeFailure(`The production launcher failed: ${reason}`, { cause: error });
  }
}

async function runProductionLauncher(
  input: PreparedReplay,
  opts: AttemptOptions,
  support: PreparedReplay["dispatch"]["reads"],
  withheld: string[],
  readAudit: Omit<Parameters<typeof verifyJudgeReads>[0], "fixedAt" | "tools" | "dispatch">
): Promise<ProductionAttempt> {
  const { item } = input.facts;

  const checkout = resolve(opts.checkout);
  const launcher = join(checkout, "skills/owner-proxy/scripts/owner-proxy.ts");
  if (!(await Bun.file(launcher).exists()))
    throw new TransientJudgeFailure("The pinned checkout has no owner-proxy judge launcher");
  const root = await mkdtemp(join(resolve(opts.output), "attempt-"));
  const bin = join(root, "bin");
  const ledger = join(root, "ledger.md");
  const config = join(root, "config.yaml");
  const packetDir = join(root, "packet");
  const trace = join(root, "dispatch.jsonl");
  const specPins = join(root, "spec-pins.json");
  await mkdir(bin, { mode: 0o700 });
  await mkdir(packetDir, { mode: 0o700 });
  const shim = `#!${process.execPath}\nimport { serveHistoricalDispatch } from ${JSON.stringify(pathToFileURL(import.meta.path).href)};\nawait serveHistoricalDispatch(Bun.argv.slice(2));\n`;
  await Promise.all([
    writeFile(join(bin, "dispatch"), shim, { mode: 0o700 }),
    writeFile(join(packetDir, "facts.json"), JSON.stringify(input.facts), { mode: 0o600 }),
    writeFile(join(packetDir, "argument.json"), JSON.stringify(input.argument), { mode: 0o600 }),
    ...(opts.fixedSpec?.documents
      ? [
          writeFile(
            specPins,
            JSON.stringify({
              project: item.project,
              at: opts.fixedSpec.at,
              documents: opts.fixedSpec.documents,
            }),
            { mode: 0o600 }
          ),
        ]
      : []),
    writeFile(
      config,
      JSON.stringify({
        owner: input.owner,
        ledger,
        report_to: `file:${join(root, "report.json")}`,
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
        ...(opts.fixedSpec && {
          specs: opts.fixedSpec.specs,
          learning_to: opts.fixedSpec.learningTo,
        }),
      }),
      { mode: 0o600 }
    ),
  ]);
  const served: DispatchTrace[] = [];
  const abandonedReads: DispatchTrace[] = [];
  const itemRoutes = new Set([
    `/api/v1/asks/${item.id}`,
    ...(item.issue
      ? ["", "/comments", "/asks"].map((suffix) => `/api/v1/issues/${item.issue}${suffix}`)
      : []),
  ]);
  const artifacts = new Set([
    item.artifact,
    ...item.documents.map(({ artifact_id }) => artifact_id),
  ]);
  const dated = makeDatedDispatch(
    { ...input.dispatch, reads: support, withheld, askedAt: item.evidence_at },
    {
      target: item,
      answer: readAudit.answer,
      argument: readAudit.argument,
      labels: readAudit.labels,
      earlier: readAudit.earlier,
      readAt: opts.readDispatchAt,
      requiredRead: (operation) => {
        const path = operation.split("?")[0];
        const artifact = /^\/api\/v1\/(?:issues\/[^/]+\/)?artifacts\/([^/]+)(?:\/|$)/.exec(
          path
        )?.[1];
        return (
          itemRoutes.has(path) ||
          path.startsWith(`/api/v1/asks/${item.id}/`) ||
          (artifact !== undefined && artifacts.has(artifact))
        );
      },
      fixedSpec: opts.fixedSpec,
      log: (row) => served.push(row),
    }
  );
  const lane = await mkdtemp(join(tmpdir().length > 80 ? "/tmp" : tmpdir(), "owner-proxy-"));
  const socket = join(lane, "s");
  const work = { ...item, mode: "shadow", entry_id: null, free_at: null, packetDir };
  const env: NodeJS.ProcessEnv = {
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    XDG_STATE_HOME: root,
    OWNER_PROXY_REPLAY_SOCKET: socket,
    ...(opts.fixedSpec && { OWNER_PROXY_REPLAY_GUIDANCE_AT: opts.fixedSpec.at }),
    ...(opts.fixedSpec?.documents && { OWNER_PROXY_REPLAY_SPEC_PINS: specPins }),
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
  let closeReplay: (() => Promise<void>) | undefined;
  let out: string;
  let code: number;
  let err: string;
  let signal: string | number | null;
  let timedOut: boolean;
  try {
    closeReplay = await listenForReplay(socket, dated.serve, (args) => {
      const path = args[0] === "api" ? args[2] : undefined;
      const url = path?.startsWith("/") ? new URL(path, "https://example.invalid") : undefined;
      const servedAt =
        url?.searchParams.get("as_of") ?? url?.searchParams.get("until") ?? item.evidence_at;
      if (url && !url.searchParams.has("as_of")) url.searchParams.delete("until");
      abandonedReads.push({
        operation: url ? replayOperation(`${url.pathname}${url.search}`) : args.join(" "),
        servedAt,
        refused: "The judge stopped waiting for the read",
        refusal: "unavailable",
        transient: true,
      });
    });
    const timeoutMs = 21 * 60_000;
    const deadline = performance.now() + timeoutMs;
    const proc = Bun.spawn(
      [process.execPath, launcher, "judge", "--config", config, "--work-json", "-"],
      {
        cwd: checkout,
        env,
        stdin: new Blob([JSON.stringify(work)]),
        stdout: "pipe",
        stderr: "pipe",
        timeout: timeoutMs,
      }
    );
    [out, err, code] = await Promise.all([
      new Response(proc.stdout).text(),
      new Response(proc.stderr).text(),
      proc.exited,
    ]);
    signal = proc.signalCode;
    timedOut = signal !== null && performance.now() >= deadline;
    await writeFile(join(root, "launcher.stderr"), err, { mode: 0o600 });
  } finally {
    await closeReplay?.();
    const completed = served.filter(
      (row) => !abandonedReads.some((abandoned) => sameRetryRead(abandoned, row))
    );
    served.splice(0, served.length, ...completed, ...abandonedReads);
    for (const row of completed) opts.onDispatchRead?.(row);
    await rm(lane, { recursive: true, force: true });
    await writeFile(trace, served.map((row) => `${JSON.stringify(row)}\n`).join(""), {
      mode: 0o600,
    });
  }
  const uncovered = opts.requireCompleteDispatch
    ? served.flatMap(
        ({ operation, servedAt, refusal, refused, transient }): IncompleteDispatchRead[] => {
          if (!refusal || refusal === "withheld" || refusal === "source") return [];
          return [{ operation, servedAt, refusal, refused, ...(transient ? { transient } : {}) }];
        }
      )
    : [];
  for (const read of opts.retryReads ?? []) {
    const completed = served.some(
      (row) => sameRetryRead(row, read) && (!row.refusal || row.refusal === "source")
    );
    if (completed || uncovered.some((row) => sameRetryRead(row, read))) continue;
    uncovered.push({
      ...read,
      refusal: "unavailable",
      refused: "A dated read that failed on the prior attempt was not served on retry",
      transient: true,
      skipped: true,
    });
  }
  const usedSpecPaths = new Set(
    served.filter(({ fixedSpec, refusal }) => fixedSpec && !refusal).map(({ read }) => read)
  );
  if (opts.fixedSpec) {
    for (const path of opts.fixedSpec.reads.keys()) {
      if (!usedSpecPaths.has(path)) {
        uncovered.push({
          operation: path,
          servedAt: opts.fixedSpec.at,
          refusal: "unavailable",
          refused: "The judge did not read a required part of its fixed Spec input",
        });
      }
    }
  }
  const readContext = {
    ...readAudit,
    earlier: [...(readAudit.earlier ?? []), ...dated.earlier],
    dispatch: served,
    specAt: opts.fixedSpec?.at,
  };
  const launcherOutcome = timedOut ? "timed out" : signal ? `received ${signal}` : `exited ${code}`;
  const launcherFailure =
    code === 0
      ? undefined
      : new TransientJudgeFailure(
          `Production judge ${launcherOutcome}${err.trim() ? `: ${err.trim()}` : ""}. See ${root}`
        );
  let result: ProductionAttempt;
  try {
    if (launcherFailure && !out.trim()) throw launcherFailure;
    result = await readProductionResult(checkout, root, out, readContext, input.alwaysAsk ?? []);
    if (launcherFailure) throw launcherFailure;
  } catch (error) {
    if (error instanceof JudgeEvidenceLeak || error instanceof JudgeReplayIntegrityError)
      throw error;
    const failure = launcherFailure ?? error;
    if (uncovered.length) {
      const reason = failure instanceof Error ? failure.message : String(failure);
      throw new IncompleteDispatchCoverage(
        root,
        uncovered,
        failure instanceof InvalidProductionJudgement ? undefined : reason
      );
    }
    throw failure;
  }
  if (uncovered.length) throw new IncompleteDispatchCoverage(root, uncovered);
  return result;
}

function completedReply(transcript: readonly unknown[], id: string) {
  let reply = "";
  for (const frame of transcript) {
    const type = field(frame, "type");
    if (type === "message_end") {
      const message = field(frame, "message");
      if (field(message, "role") === "assistant") {
        const text = listField(message, "content")
          .filter((block) => field(block, "type") === "text")
          .map((block) => stringField(block, "text"))
          .join("");
        if (text) reply = text;
      }
    }
    if (field(frame, "id") !== id) continue;
    if (type === "response" && field(frame, "success") === false) {
      throw new TransientJudgeFailure(stringField(frame, "error") || `The model refused ${id}`);
    }
    if (type !== "prompt_result") continue;
    if (field(frame, "status") !== "completed" || !reply)
      throw new TransientJudgeFailure(`The model did not complete ${id}`);
    try {
      return parseModelReply(reply);
    } catch (error) {
      throw new TransientJudgeFailure(`The model returned malformed JSON for ${id}`, {
        cause: error,
      });
    }
  }
  throw new TransientJudgeFailure(`The judgement session ended before completing ${id}`);
}

async function readProductionResult(
  checkout: string,
  root: string,
  out: string,
  readAudit: Omit<Parameters<typeof verifyJudgeReads>[0], "fixedAt" | "tools">,
  alwaysAsk: readonly string[]
): Promise<ProductionAttempt> {
  const { session } = JSON.parse(out);
  if (typeof session !== "string" || !/^[a-f0-9-]{36}$/.test(session))
    throw new Error("Production launcher returned no judge session");
  const directory = join(root, "legion/owner-proxy/judges", session);
  const { openLedger } = await import(
    pathToFileURL(join(checkout, "skills/owner-proxy/scripts/lib/ledger.ts")).href
  );
  const entries = (await openLedger(join(root, "ledger.md")).readDays()).filter(
    (entry: { judge_session?: string }) => entry.judge_session === session
  );
  const first = entries.find((entry: { type: string }) => entry.type === "verdict_before");
  const final = entries.at(-1);
  const toolLog = Bun.file(join(directory, "reads.jsonl"));
  const tools = (await toolLog.exists()) ? jsonLines<JudgeToolRead>(await toolLog.text()) : [];
  if (
    tools.some(
      (row) =>
        row.name === "owner_proxy_argument" &&
        (!first || compareReplayTimes(row.at, first.verdict_before_at) < 0)
    )
  ) {
    throw new JudgeEvidenceLeak(
      `owner_proxy_argument: asker's argument before first verdict. See ${root}`
    );
  }
  let reads: ProductionAttempt["reads"] = [];
  if (first || tools.length) {
    try {
      reads = verifyJudgeReads({
        ...readAudit,
        fixedAt: first?.verdict_before_at ?? new Date().toISOString(),
        tools,
      });
    } catch (error) {
      throw judgeReadError(error, root);
    }
  }
  const transcriptFile = Bun.file(join(directory, "omp.jsonl"));
  const transcript = (await transcriptFile.exists())
    ? jsonLines<unknown>(await transcriptFile.text())
    : undefined;
  if (!first || final?.type !== "verdict" || final.mode !== "shadow") {
    const reason = final?.type === "retry" && typeof final.reason === "string" ? final.reason : "";
    const message = `Production judge did not record a complete shadow judgement${reason ? `: ${reason}` : ""}. See ${root}`;
    if (!first && transcript && Object.hasOwn(INVALID_FIRST_VERDICT_REASONS, reason)) {
      completedReply(transcript, "judgement-1");
      throw new InvalidProductionJudgement(message);
    }
    throw new TransientJudgeFailure(message);
  }
  const hash = createHash("sha256").update(JSON.stringify(first.verdict_before)).digest("hex");
  if (
    first.verdict_before_hash !== hash ||
    final.verdict_before_hash !== hash ||
    final.verdict_before_at !== first.verdict_before_at
  ) {
    throw new JudgeReplayIntegrityError(
      `The production first verdict does not match its commitment. See ${root}`
    );
  }
  const missing = EARLY_READS.filter(
    (name) =>
      !reads.some(
        (row) => row.name === name && compareReplayTimes(row.at, first.verdict_before_at) < 0
      )
  );
  if (missing.length) {
    throw new InvalidProductionJudgement(
      `The production judgement lacks early reads: ${missing.join(", ")}. See ${root}`
    );
  }
  const argument = reads.find((row) => row.name === "owner_proxy_argument");
  if (first.verdict_before?.verdict === "act" && !argument) {
    throw new TransientJudgeFailure(
      `The production judgement acted without its late argument read. See ${root}`
    );
  }
  if (
    transcript &&
    first.verdict_before?.verdict === "act" &&
    stringField(argument?.value, "argument").trim()
  ) {
    const firstTurn = transcript.findIndex(
      (row) => field(row, "type") === "prompt_result" && field(row, "id") === "judgement-1"
    );
    const revision = completedReply(transcript.slice(firstTurn + 1), "judgement-2");
    const { parseVerdict } = await import(
      pathToFileURL(join(checkout, "skills/owner-proxy/scripts/lib/judge-verdict.ts")).href
    );
    try {
      parseVerdict(revision, alwaysAsk);
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error);
      throw new InvalidProductionJudgement(`Invalid revised verdict: ${reason}. See ${root}`);
    }
    const verification = join(directory, "fact-verification");
    if (await Bun.file(join(verification, "omp.stderr")).exists()) {
      const verificationFile = Bun.file(join(verification, "omp.jsonl"));
      const frames = (await verificationFile.exists())
        ? jsonLines<unknown>(await verificationFile.text())
        : [];
      completedReply(frames, "judgement-1");
    }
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
    dispatch: readAudit.dispatch,
  };
}

async function listenForReplay(
  path: string,
  serve: (args: string[]) => Promise<unknown>,
  abandoned: (args: string[]) => void
): Promise<() => Promise<void>> {
  const pending = new Set<Promise<void>>();
  const server = createServer((connection) => {
    const chunks: Buffer[] = [];
    let closed = false;
    connection.on("error", () => {});
    connection.on("close", () => {
      closed = true;
    });
    connection.on("data", (chunk: Buffer) => {
      chunks.push(chunk);
      const received = Buffer.concat(chunks);
      const end = received.indexOf(10);
      if (end < 0) return;
      connection.removeAllListeners("data");
      const line = received.subarray(0, end).toString("utf8");
      let args: string[];
      try {
        const parsed: unknown = JSON.parse(line);
        args =
          Array.isArray(parsed) && parsed.every((arg) => typeof arg === "string") ? parsed : [line];
      } catch {
        args = [line];
      }
      const answered = serve(args)
        .then(
          (value) => ({ value }),
          (error) => ({ refused: error instanceof Error ? error.message : String(error) })
        )
        .then((reply) => {
          if (closed) abandoned(args);
          else connection.end(`${JSON.stringify(reply)}\n`);
        });
      pending.add(answered);
      void answered.then(
        () => pending.delete(answered),
        () => {
          pending.delete(answered);
          abandoned(args);
        }
      );
    });
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(path, () => listening.resolve());
  await listening.promise;
  return async () => {
    server.close();
    await Promise.all(pending);
  };
}

async function requestHistoricalDispatch(args: string[]) {
  const socket = process.env.OWNER_PROXY_REPLAY_SOCKET;
  if (!socket) throw new Error("Historical Dispatch needs its private replay socket");
  const answered = Promise.withResolvers<{ value?: unknown; refused?: string }>();
  const chunks: Buffer[] = [];
  const connection = createConnection(socket, () => {
    connection.write(`${JSON.stringify(args)}\n`);
  });
  connection.on("data", (chunk: Buffer) => chunks.push(chunk));
  connection.on("end", () => {
    try {
      answered.resolve(JSON.parse(Buffer.concat(chunks).toString("utf8")));
    } catch (error) {
      answered.reject(error);
    }
  });
  connection.on("error", answered.reject);
  return answered.promise;
}

export async function serveHistoricalDispatch(args: string[]) {
  const reply = await requestHistoricalDispatch(args);
  if (reply.refused !== undefined) {
    console.error(reply.refused);
    process.exitCode = 1;
    return;
  }
  console.log(typeof reply.value === "string" ? reply.value : JSON.stringify(reply.value));
}
