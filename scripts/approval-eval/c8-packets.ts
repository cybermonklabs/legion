import { writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { parseArgs } from "node:util";
import type { WireKind } from "../../skills/owner-proxy/scripts/kinds/dispatch/shape.ts";
import type { SourceItem } from "../../skills/owner-proxy/scripts/kinds/registry.ts";
import { captureCommand } from "../../skills/owner-proxy/scripts/lib/commands.ts";
import type { dispatchAskTarget } from "../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import type { dispatchItemRoot } from "../../skills/owner-proxy/scripts/lib/dispatch-item-evidence.ts";
import type {
  DispatchItem,
  JudgeFacts,
} from "../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { readSampleJournalInput } from "../../skills/owner-proxy/scripts/lib/sample-journal-file.ts";
import { approvalOf, type CaseRow, questionArtifactId } from "./build-corpus";
import {
  approvalTargetVersion,
  listOf,
  optionsOf,
  outDirectory,
  pool,
  readCorpus,
  recordOf,
  verdictOf,
} from "./corpus-io";
import { type DispatchPrincipal, ownerViewPrincipal } from "./dispatch-principal";
import { type DispatchReplay, replayOperation, servedValue } from "./judge-replay";
import { recommendedOptions } from "./owner-eval";
import { PrinciplesHistory, principlesAt } from "./owner-principles";
import { auditPreparedReplay, type PreparedReplay } from "./production-attempt";
import { holdsPhrase } from "./replay-read";
import { compareReplayTimes } from "./replay-time";
import { type AnsweredRoundDraw, answeredRoundDraws } from "./spec-round-samples";

type DatedGet = (path: string, cut?: string) => Promise<unknown>;
type DatedRead = (operation: string, at: string) => Promise<unknown>;
type HistoricalItem = PreparedReplay["facts"]["item"];

interface PacketSource {
  read: DatedRead;
  principal: DispatchPrincipal;
}

/** The production judge's own packet functions, loaded from the pinned checkout. */
export interface PacketBuilder {
  revision: string;
  decisionEvidenceCut(item: Pick<DispatchItem, "arrived" | "evidence_at">): string;
  dispatchFacts(work: DispatchItem, owner: string, get: DatedGet): Promise<JudgeFacts>;
  dispatchArgument(work: DispatchItem, get: DatedGet): Promise<string>;
}

export interface SealingPacketBuilder extends PacketBuilder {
  dispatchAskTarget: typeof dispatchAskTarget;
  dispatchItemRoot: typeof dispatchItemRoot;
  askItem(value: unknown, kind: WireKind): SourceItem | Promise<SourceItem>;
}

const PINNED_SKILLS = ["skills/owner-proxy", "skills/dispatch-decision-support"];

export async function loadPacketBuilder(
  checkout: string,
  revision: string
): Promise<PacketBuilder> {
  const root = resolve(checkout);
  const status = Bun.spawnSync(
    ["git", "status", "--porcelain=v2", "--branch", "--", ...PINNED_SKILLS],
    { cwd: root }
  );
  const lines = status.stdout.toString().split("\n").filter(Boolean);
  if (status.exitCode !== 0 || !lines.includes(`# branch.oid ${revision}`))
    throw new Error("The packet builder checkout does not match the round revision");
  if (lines.some((line) => !line.startsWith("# ")))
    throw new Error("The packet builder checkout has uncommitted skill changes");
  // The round names its production revision at run time, and this branch does not carry it.
  const module = await import(
    pathToFileURL(join(root, "skills/owner-proxy/scripts/lib/judge-packet.ts")).href
  );
  for (const name of ["decisionEvidenceCut", "dispatchFacts", "dispatchArgument"]) {
    if (typeof module[name] !== "function") throw new Error(`The pinned checkout has no ${name}`);
  }
  return {
    revision,
    decisionEvidenceCut: module.decisionEvidenceCut,
    dispatchFacts: module.dispatchFacts,
    dispatchArgument: module.dispatchArgument,
  };
}

async function loadSealingPacketBuilder(
  checkout: string,
  revision: string
): Promise<SealingPacketBuilder> {
  const root = resolve(checkout);
  const packet = await loadPacketBuilder(root, revision);
  const asks = await import(
    pathToFileURL(join(root, "skills/owner-proxy/scripts/lib/dispatch-ask.ts")).href
  );
  const { dispatchAskTarget } = asks;
  const dispatchItemRoot =
    asks.dispatchItemRoot ??
    (
      await import(
        pathToFileURL(join(root, "skills/owner-proxy/scripts/lib/dispatch-item-evidence.ts")).href
      )
    ).dispatchItemRoot;
  if (typeof dispatchAskTarget !== "function" || typeof dispatchItemRoot !== "function")
    throw new Error("The pinned checkout cannot resolve Dispatch ask targets and roots");
  return {
    ...packet,
    dispatchAskTarget,
    dispatchItemRoot,
    async askItem(value, kind) {
      const { askItem } = await import(
        pathToFileURL(join(root, "skills/owner-proxy/scripts/kinds/dispatch/shape.ts")).href
      );
      if (typeof askItem !== "function")
        throw new Error("The pinned checkout cannot resolve the Dispatch ask revision");
      return askItem(value, kind);
    },
  };
}

async function readDispatch(operation: string, at?: string) {
  const url = new URL(operation, "https://example.invalid");
  if (at !== undefined) url.searchParams.set("as_of", at);
  const result = await captureCommand(
    ["dispatch", "api", "--path", `${url.pathname}${url.search}`],
    { timeoutMs: 45_000 }
  );
  if (result.code !== 0) {
    // Keep the route and a transport or HTTP status, so callers can retry 502 to 504; never the
    // response body or the command's other output.
    const status = /\b(?:HTTP|status)\D{0,3}([1-5]\d\d)\b/i.exec(result.stderr)?.[1];
    const detail = [
      result.timedOut ? "timed out" : `exit ${result.code}`,
      ...(status ? [`HTTP ${status}`] : []),
    ].join(", ");
    if (at === undefined)
      throw new Error(`The Dispatch source refused ${url.pathname} (${detail})`);
    throw new Error(`The as-of source refused ${url.pathname} at ${at} (${detail})`);
  }
  return JSON.parse(result.stdout.replace(/^Left out at [^\n]+: nothing\r?\n/, ""));
}

const text = (value: unknown) => (typeof value === "string" ? value : "");

/**
 * Records the dated reads the production decision support makes: the issue's asks, which its
 * reader reads first, and the lookup it falls back to when the reader returns nothing (for a
 * question the issue title, for an approval the facts subject, searched for the owner's answered
 * asks of the project and read one by one). Every read is at the decision evidence cut. The query
 * repeats the private `exactDecisions` and `questionLookup` of the pinned judge-context.ts.
 */
async function recordDecisionLookups(
  caseId: string,
  item: HistoricalItem,
  subject: string,
  owner: string,
  cut: string,
  get: DatedGet
) {
  if (item.issue) await get(`/api/v1/issues/${item.issue}/asks`, cut).catch(() => null);
  const title =
    item.kind === "questions" && item.issue
      ? text(recordOf(await get(`/api/v1/issues/${item.issue}`, cut).catch(() => null))?.title)
      : "";
  const topic = item.kind === "questions" ? title.trim() || (item.issue ?? "") : subject;
  const query =
    topic
      .match(/[a-z][\w-]{3,}/gi)
      ?.slice(0, 6)
      .join(" ") ?? topic;
  if (!query) return;
  const params = new URLSearchParams({
    q: query,
    project: item.project,
    kind: "ask",
    limit: "20",
  });
  const results = recordOf(await get(`/api/v1/search?${params}`, cut))?.results;
  if (!Array.isArray(results)) throw new Error(`${caseId}: unreadable historical decision search`);
  let exact = 0;
  for (const hit of results) {
    const id = text(recordOf(hit)?.id);
    if (id === item.id || !/^[0-9a-f-]{36}$/.test(id)) continue;
    const preview = recordOf(recordOf(recordOf(hit)?.ask)?.answer);
    if (text(preview?.user).toLowerCase() !== owner.toLowerCase()) continue;
    const ask = recordOf(recordOf(await get(`/api/v1/asks/${id}`, cut))?.ask);
    const decision = recordOf(ask?.answer);
    const date = text(decision?.at);
    const answeredByOwner = text(decision?.user).toLowerCase() === owner.toLowerCase();
    if (!text(ask?.issue_key) || !date || !answeredByOwner) continue;
    if (!(compareReplayTimes(date, cut) <= 0))
      throw new Error(`${caseId}: the dated source served a later owner decision on ask ${id}`);
    const selected = listOf(decision?.selected).filter((choice) => typeof choice === "string");
    if (selected.length === 0 && !text(decision?.text)) continue;
    if (++exact === 8) break;
  }
}

/**
 * Seals one owner decision as the production judge would have met it when it was requested. The
 * production builder reads the facts and the late argument; this function serves it the dated
 * source, records each read, and refuses owner words that its source cannot date before its cut.
 */
export async function prepareCase(
  row: CaseRow,
  owner: PreparedReplay["owner"],
  history: PrinciplesHistory,
  production: SealingPacketBuilder,
  { read, principal }: PacketSource,
  sourceRef?: string
) {
  const { caseId, issueKey, askId, decisionRequestedAt: at, askCreatedAt, answeredAt } = row;
  if (
    (!issueKey && !sourceRef) ||
    !row.project ||
    !askCreatedAt ||
    !at ||
    !/^[a-f0-9-]{36}$/.test(askId) ||
    !(compareReplayTimes(askCreatedAt, at) <= 0 && compareReplayTimes(at, answeredAt) < 0)
  ) {
    throw new Error(`${caseId}: no dated request for this owner answer`);
  }
  const ref = sourceRef ?? `dispatch://${issueKey}/ask/${askId}`;
  const target = production.dispatchAskTarget(ref);
  const askPath = `/api/v1/asks/${askId}`;
  const envelope = await read(askPath, at);
  const ask = recordOf(recordOf(envelope)?.ask);
  if (
    !ask ||
    ask.id !== askId ||
    target.id !== askId ||
    target.project !== row.project ||
    ask.issue_key !== (target.issue ?? null) ||
    (!target.issue &&
      target.artifact !== (ask.artifact_id ?? recordOf(ask.approval)?.artifact_id)) ||
    ask.kind !== row.kind ||
    ask.question !== row.question ||
    ask.answer != null
  )
    throw new Error(`${caseId}: the as-of ask does not match the unanswered corpus request`);
  for (const revised of [ask.edited_at, ask.asked_of_at]) {
    if (typeof revised === "string" && !(compareReplayTimes(revised, at) <= 0))
      throw new Error(`${caseId}: the as-of ask was revised after the request`);
  }
  const documents = (row.approval?.documents ?? []).map((document) => {
    const version = approvalTargetVersion(document);
    if (!document.artifactId || !document.name || version === null)
      throw new Error(`${caseId}: approval has no pinned document binding`);
    return { artifact_id: document.artifactId, name: document.name, version };
  });
  const item: HistoricalItem = {
    ...target,
    item: ref,
    kind: row.kind === "approval" ? "approvals" : "questions",
    arrived: at,
    revision:
      row.kind === "approval"
        ? {
            documents: documents
              .map(({ artifact_id, version }) => ({ artifact_id, version }))
              .sort((a, b) => a.artifact_id.localeCompare(b.artifact_id)),
          }
        : typeof ask.edited_at === "string"
          ? ask.edited_at
          : null,
    documents,
    evidence_at: at,
  };
  if (item.kind === "questions") item.evidence_at = production.decisionEvidenceCut(item);
  const supportAt = production.decisionEvidenceCut(item);

  const artifactPath =
    !item.issue && typeof ask.artifact_id === "string"
      ? `/api/v1/artifacts/${ask.artifact_id}`
      : undefined;
  const dated =
    (limit: string, tape: DispatchReplay["reads"]): DatedGet =>
    async (path, cut) => {
      if (cut === undefined) {
        throw new Error(`${caseId}: the packet builder asked for ${path} without a date`);
      }
      if (!(compareReplayTimes(cut, limit) <= 0))
        throw new Error(`${caseId}: the packet builder asked for ${path} after its cut`);
      const value = await read(path, cut);
      tape.push({ operation: replayOperation(path), at: cut, value });
      return value;
    };
  const projectRequest = (limit: string, tape: DispatchReplay["reads"]): DatedGet => {
    const evidence = dated(limit, tape);
    return async (path, cut) => {
      if (path !== askPath) return evidence(path, path === artifactPath ? (cut ?? limit) : cut);
      if (cut !== undefined && compareReplayTimes(cut, at) !== 0)
        throw new Error(
          `${caseId}: the packet builder asked for the target outside its request time`
        );
      return envelope;
    };
  };
  const sources: DispatchReplay["reads"] = [];
  const facts = await production.dispatchFacts(
    item,
    owner.email,
    projectRequest(item.evidence_at, sources)
  );
  if (facts.cannotRead) throw new Error(`${caseId}: ${facts.cannotRead}`);
  const root = production.dispatchItemRoot(item);
  const commentLink = `${root.link}/comment/`;
  for (const { link } of facts.evidence) {
    if (!link.includes("/comment/")) continue;
    const id = link.startsWith(commentLink) ? link.slice(commentLink.length) : "";
    const dates = sources
      .filter(({ operation }) => operation === `${root.path}/comments`)
      .flatMap(({ at: cut, value }) =>
        listOf(value).flatMap((comment) => {
          const record = recordOf(comment);
          if (text(record?.id) !== id) return [];
          const dates = [compareReplayTimes(record?.created_at, cut)];
          if (record?.edited_at != null) dates.push(compareReplayTimes(record.edited_at, cut));
          return dates;
        })
      );
    if (!id || dates.length === 0 || dates.some((order) => Number.isNaN(order)))
      throw new Error(`${caseId}: cannot date the owner's words at ${link}`);
    if (dates.some((order) => order > 0))
      throw new Error(`${caseId}: the dated source served later owner words at ${link}`);
  }

  const argument = await production.dispatchArgument(item, projectRequest(at, []));
  const support: DispatchReplay["reads"] = [];
  await recordDecisionLookups(
    caseId,
    item,
    facts.subject,
    owner.email,
    supportAt,
    dated(supportAt, support)
  );
  const options = row.kind === "question" ? optionsOf(ask.options) : [];
  const question = text(ask.question);
  const offered = options.flatMap(({ label }) => (label ? [label] : []));
  if (row.kind === "question" && row.selected.some((choice) => !offered.includes(choice)))
    throw new Error(`${caseId}: the owner's selection is not among the dated offered options`);
  const principles = principlesAt(history, at)
    .entries.map(({ text }) => text)
    .join("\n");
  const binding = { source: ref, id: askId, field: "argument" };
  const factsPacket = { item, facts: { subject: facts.subject, evidence: facts.evidence } };
  const early = JSON.stringify([
    factsPacket,
    principles,
    support.map(({ value }) => servedValue(value, [askId])),
  ]);
  const prepared: PreparedReplay = {
    caseId,
    owner,
    sealedWith: production.revision,
    principles,
    facts: { ...factsPacket, withheld: argument ? [binding] : [] },
    argument: {
      argument,
      entries: argument ? [{ ...binding, text: argument }] : [],
      ...(row.kind === "question" && { option_labels: offered, multiple: ask.multiple === true }),
    },
    late: {
      texts: [question, ...options.map(({ description }) => description ?? "")].filter(Boolean),
      labels: offered.filter((label) => !holdsPhrase(early, label)),
    },
    sources,
    dispatch: {
      askedAt: at,
      whoami: { email: owner.email, id: owner.email },
      sourcePrincipal: principal,
      reads: support,
    },
  };
  auditPreparedReplay(
    prepared,
    row.words?.trim() ? [row.words] : [],
    production.decisionEvidenceCut
  );
  const recommended = row.kind === "question" ? recommendedOptions({ question, options }) : [];
  return {
    prepared,
    label: {
      caseId,
      answeredAt,
      answerRef: row.answerBlockId ? `${ref}#b-${row.answerBlockId}` : ref,
      action: row.kind === "approval" ? row.verdict : "answer",
      options: row.selected,
      ...(row.kind === "question" ? { question, offered } : {}),
      words: row.words ?? undefined,
      recommended,
      recommendedWords: options
        .filter(({ label }) => label && recommended.includes(label))
        .map(({ label, description }) => [label, description].filter(Boolean).join(": "))
        .join("\n"),
    },
  };
}

export async function sealSampledCase(
  row: CaseRow,
  draw: AnsweredRoundDraw,
  owner: { email: string; github: string },
  history: PrinciplesHistory,
  production: SealingPacketBuilder,
  { read, principal }: PacketSource
) {
  const { sample } = draw;
  const item = sample.item;
  const target = production.dispatchAskTarget(item.key);
  const revision: unknown = JSON.parse(item.revision);
  const at = item.kind === "questions" && typeof revision === "string" ? revision : item.arrivedAt;
  if (
    item.project !== target.project ||
    !(
      compareReplayTimes(item.arrivedAt, at) <= 0 &&
      compareReplayTimes(at, item.sourceObservedAt) <= 0
    )
  )
    throw new Error(`${item.key}: the sample has no matching request date or project`);
  const path = `/api/v1/asks/${target.id}`;
  const envelope = recordOf(await read(path, at));
  const ask = recordOf(envelope?.ask);
  const kind = item.kind === "approvals" ? "approval" : "question";
  if (
    !ask ||
    ask.id !== target.id ||
    ask.kind !== kind ||
    ask.answer != null ||
    ask.issue_key !== (target.issue ?? null) ||
    typeof ask.created_at !== "string" ||
    typeof ask.question !== "string"
  ) {
    throw new Error(`${item.key}: no matching unanswered request at the sample's request time`);
  }
  const recorded = await production.askItem(ask, kind);
  if (recorded.item !== item.key || JSON.stringify(recorded.revision) !== item.revision)
    throw new Error(
      `${item.key}: the dated request differs from the revision of the answered draw`
    );
  const options = optionsOf(ask.options);
  const sealed = await prepareCase(
    {
      ...row,
      askId: target.id,
      issueKey: target.issue ?? null,
      project: target.project,
      kind,
      question: ask.question,
      questionArtifactId: questionArtifactId(ask) ?? undefined,
      options,
      askCreatedAt: ask.created_at,
      decisionRequestedAt: at,
      approval: kind === "approval" ? approvalOf(ask) : null,
      verdict: kind === "approval" ? verdictOf(row.selected, options) : null,
    },
    owner,
    history,
    production,
    {
      principal,
      read: (request, cut) =>
        request === path && compareReplayTimes(cut, at) === 0
          ? Promise.resolve(envelope)
          : read(request, cut),
    },
    item.key
  );
  return {
    prepared: sealed.prepared,
    label: {
      ...sealed.label,
      sampled: true,
      answerRef: row.answerBlockId ? `${sample.ask}#b-${row.answerBlockId}` : sample.ask,
    },
  };
}

export async function runPacketSeal(argv: string[], read: DatedGet = readDispatch) {
  try {
    const { values } = parseArgs({
      args: argv,
      options: {
        corpus: { type: "string" },
        out: { type: "string" },
        "owner-github": { type: "string" },
        principles: { type: "string" },
        roster: { type: "string" },
        checkout: { type: "string" },
        revision: { type: "string" },
        "sample-journal": { type: "string" },
        "sample-from": { type: "string" },
        "sample-through": { type: "string" },
      },
    });
    if (
      !values.corpus ||
      !values.out ||
      !values["owner-github"] ||
      !values.principles ||
      !values.roster ||
      !values.checkout ||
      !values.revision
    ) {
      throw new Error(
        "Use --corpus <corpus output> --out <private directory> --owner-github <login> --principles <history JSON> --roster <case IDs JSON> --checkout <pinned production checkout> --revision <commit>"
      );
    }
    const production = await loadSealingPacketBuilder(values.checkout, values.revision);
    const out = await outDirectory(values.out);
    const corpus = await readCorpus(values.corpus);
    const owner = { email: corpus.snapshot.person, github: values["owner-github"] };
    const roster: string[] = await Bun.file(values.roster).json();
    const history = PrinciplesHistory.parse(await Bun.file(values.principles).json());
    if (!Array.isArray(roster) || !roster.length || new Set(roster).size !== roster.length)
      throw new Error("Supply a nonempty, distinct roster");
    const bySample = new Map<string, AnsweredRoundDraw>();
    if (values["sample-journal"]) {
      if (!values["sample-from"] || !values["sample-through"]) {
        throw new Error("A sample journal needs --sample-from and --sample-through");
      }
      const journal = await readSampleJournalInput(values["sample-journal"]);
      for (const draw of answeredRoundDraws(
        journal,
        owner.email,
        values["sample-from"],
        values["sample-through"]
      )) {
        const askId = draw.sample.ask.split("/").at(-1);
        const rows = [...corpus.byCaseId.values()].filter(
          (row) => row.askId === askId && compareReplayTimes(row.answeredAt, draw.answer.at) === 0
        );
        if (rows.length !== 1)
          throw new Error(`The corpus did not record exactly one answer for ${draw.sample.ask}`);
        const { caseId } = rows[0];
        bySample.set(caseId, draw);
        if (!roster.includes(caseId)) roster.push(caseId);
      }
    }
    const whoami = await read("/api/v1/whoami");
    const principal = ownerViewPrincipal(whoami, [owner.email]);
    if (!principal)
      throw new Error(
        "The packet sealer's Dispatch source has the wrong principal. It must authenticate the corpus owner with their full person view."
      );
    const source = { read, principal };
    const result = new Map<string, Awaited<ReturnType<typeof prepareCase>>>();
    await pool(roster, 4, async (id) => {
      const row = corpus.byCaseId.get(id);
      if (!row) throw new Error(`The roster names an unknown case: ${id}`);
      const sample = bySample.get(id);
      result.set(
        id,
        sample
          ? await sealSampledCase(row, sample, owner, history, production, source)
          : await prepareCase(row, owner, history, production, source)
      );
    });
    const ordered = roster.map((id) => {
      const entry = result.get(id);
      if (!entry) throw new Error(`No sealed packet for ${id}`);
      return entry;
    });
    await Promise.all([
      writeFile(join(out, "cases.json"), JSON.stringify(ordered.map(({ prepared }) => prepared)), {
        mode: 0o600,
        flag: "wx",
      }),
      writeFile(join(out, "labels.json"), JSON.stringify(ordered.map(({ label }) => label)), {
        mode: 0o600,
        flag: "wx",
      }),
    ]);
    return { code: 0, message: `${result.size} dated cases sealed with separate scoring labels.` };
  } catch (error) {
    return { code: 2, message: String(error) };
  }
}

if (import.meta.main) {
  const result = await runPacketSeal(Bun.argv.slice(2));
  if (result.code === 0) console.log(result.message);
  else console.error(result.message);
  process.exitCode = result.code;
}
