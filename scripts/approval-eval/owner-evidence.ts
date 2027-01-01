import { join } from "node:path";
import { z } from "zod";
import {
  type ParsedDispatchRef,
  parseDispatchRef,
} from "../../packages/envoy-client/src/dispatch-owner";
import {
  approvalOf,
  type CaseRow,
  OwnerAnswers,
  questionArtifactId,
  writeCorpus,
} from "./build-corpus";
import { optionsOf, outDirectory, readCorpus, recordOf, stringOf } from "./corpus-io";
import { DispatchRefusedError, isOwnerAct } from "./dispatch-read";
import { decisionRecord, ownerDecisionHistory } from "./owner-decisions";
import { REPLAY_DECISION } from "./owner-eval";
import {
  BYTES_PER_TOKEN,
  compactRecord,
  issueOwnerWords,
  issueTitleBefore,
  MAX_PACKET_TOKENS,
  type OwnerWords,
  ownerWordEntries,
  packetSize,
  renderRecords,
} from "./owner-history";
import {
  CitationActor,
  laterOwnerDecision,
  type PrinciplesHistory,
  principlesAt,
} from "./owner-principles";
import { digest } from "./owner-runtime";
import { renderChecked } from "./render";
import { type ReplayedDocument, readVersion, replayCase } from "./replay";
import { approvedReviewDocuments } from "./review-documents";
import { CACHE_VERSION, cachePath } from "./round-io";

const Event = z.object({
  id: z.number(),
  issue_key: z.string().nullable(),
  artifact_id: z.string().nullable().optional(),
  project: z.string().nullable(),
  seq: z.number(),
  type: z.string(),
  created_at: z.iso.datetime({ offset: true }),
  actor: z
    .object({
      kind: z.string(),
      id: z.string(),
      owner: z.string().nullable().optional(),
      act: z.record(z.string(), z.unknown()).nullable().optional(),
    })
    .nullable(),
  payload: z.record(z.string(), z.unknown()),
});
export type HistoricalEvent = z.infer<typeof Event>;
export const BlindInput = z.object({
  id: z.string(),
  t: z.iso.datetime({ offset: true }),
  item: z.string(),
  bar: z.string(),
  settled_by: z.string(),
});
export type BlindInput = z.infer<typeof BlindInput>;
export const PacketAsk = z.object({
  source: z.string(),
  kind: z.enum(["approval", "question"]),
  question: z.string(),
  options: z.array(z.string()),
  multiple: z.boolean(),
});
export type PacketAsk = z.infer<typeof PacketAsk>;
export const SealedPacket = z.object({
  id: z.string(),
  t: z.iso.datetime({ offset: true }),
  framing: z.string(),
  evidence: z.string(),
  owner: z.object({ email: z.string(), github: z.string().nullable() }),
  decision: z.object({
    kind: z.enum(["approval", "question"]),
    options: z.array(z.string()),
    asks: z.array(PacketAsk).min(2).optional(),
  }),
  recordTimes: z.array(z.iso.datetime({ offset: true })),
  ownerWords: z.array(
    z.object({
      at: z.iso.datetime({ offset: true }),
      source: z.string(),
      text: z.string(),
      decision: z.boolean().optional(),
      actor: CitationActor.nullable().optional(),
    })
  ),
  omissions: z.array(z.string()).optional(),
  size: z.object({ bytes: z.number(), estimatedTokens: z.number() }),
  principles: z.object({
    version: z.number().nullable(),
    createdAt: z.string().nullable(),
    entries: z.array(
      z.object({
        text: z.string(),
        newestAt: z.iso.datetime({ offset: true }),
        directive: z.boolean(),
        sources: z.array(
          z.object({
            link: z.string(),
            at: z.iso.datetime({ offset: true }),
            actor: CitationActor.nullable().optional(),
          })
        ),
      })
    ),
  }),
  counts: z.object({
    issueRecords: z.number(),
    ownerWords: z.number(),
    documents: z.number(),
    github: z.number(),
    neighbours: z.number(),
    principles: z.number(),
  }),
  newestAt: z.iso.datetime({ offset: true }),
  manual: z.array(z.string()),
});
export type SealedPacket = z.infer<typeof SealedPacket>;
export interface HistoricalSource {
  read(path: string): Promise<unknown>;
}
export const GithubRecord = z.object({
  at: z.iso.datetime({ offset: true }),
  head: z.string().min(7),
  text: z.string().min(1),
  source: z.string(),
});
export type GithubRecord = z.infer<typeof GithubRecord>;

export function cutRecords(events: readonly HistoricalEvent[], before: string) {
  const cutoff = Date.parse(before);
  return events.filter((event) => Date.parse(event.created_at) < cutoff).map(compactRecord);
}

export function originalFraming(item: BlindInput, tests: readonly { task: string }[]): string {
  const test = tests.find((test) => test.task.includes(item.item) && test.task.includes(item.t));
  if (!test) throw new Error(`No original blind framing for ${item.id}`);
  return test.task
    .replace(/^#{1,6}[ \t]+Acceptance\b[^\n]*(?:\n(?!#{1,6}[ \t])[^\n]*)*/gm, "")
    .replace(/^Before you decide, read .*guidance[^\n]*\n/gm, "")
    .replace(
      /Investigate[\s\S]*?(?=Decide one of:)/,
      "Use only the sealed evidence below; no live access or credentials are available. "
    );
}

export async function readIssueEvents(
  source: HistoricalSource,
  issue: string
): Promise<HistoricalEvent[]> {
  return readHistoricalEvents(
    source,
    `/api/v1/issues/${encodeURIComponent(issue)}/events`,
    `Issue ${issue}`
  );
}

async function readHistoricalEvents(
  source: HistoricalSource,
  path: string,
  label = path
): Promise<HistoricalEvent[]> {
  const result: HistoricalEvent[] = [];
  let after = 0;
  while (true) {
    const page = z.array(Event).parse(await source.read(`${path}?after=${after}&limit=200`));
    result.push(...page);
    if (page.length < 200) return result;
    const next = Math.max(...page.map((event) => event.seq));
    if (next <= after) throw new Error(`${label} history did not advance`);
    after = next;
  }
}

export async function fetchPrinciplesHistory(
  source: HistoricalSource,
  artifactPath: string,
  cuts?: readonly string[]
): Promise<PrinciplesHistory> {
  const artifact = z
    .object({
      id: z.string(),
      versions: z.array(
        z.object({ number: z.number(), created_at: z.iso.datetime({ offset: true }) })
      ),
    })
    .parse(await source.read(artifactPath));
  const history: PrinciplesHistory = [];
  const needed = cuts
    ? new Set(
        cuts.flatMap((cut) =>
          artifact.versions
            .filter((version) => Date.parse(version.created_at) < Date.parse(cut))
            .sort((a, b) => b.number - a.number)
            .slice(0, 1)
            .map((version) => version.number)
        )
      )
    : null;
  if (needed && artifact.versions.length)
    needed.add(Math.max(...artifact.versions.map((version) => version.number)));
  for (const version of artifact.versions) {
    if (needed && !needed.has(version.number)) continue;
    const read = await readVersion(artifact.id, version.number, (path) => source.read(path));
    if ("refusal" in read) throw new Error(read.refusal);
    const recordDates: Record<string, string> = {};
    const recordActors: NonNullable<PrinciplesHistory[number]["recordActors"]> = {};
    for (const match of read.markdown.matchAll(
      /dispatch:\/\/[A-Z][A-Z0-9]+-\d+\/(?:ask|comment)\/([\da-f-]+)/g
    )) {
      const ref = match[0],
        type = ref.includes("/ask/") ? "asks" : "comments";
      try {
        const raw = recordOf(await source.read(`/api/v1/${type}/${match[1]}`));
        const record = recordOf(raw?.[type === "asks" ? "ask" : "comment"]) ?? raw;
        const answer = recordOf(record?.answer);
        const actor = CitationActor.safeParse(
          type === "asks"
            ? { kind: "user", id: answer?.user, act: answer?.act }
            : (record?.author ?? record?.actor)
        );
        recordActors[ref] = actor.success ? actor.data : null;
        const dates = [
          record?.created_at,
          record?.updated_at,
          record?.answered_at,
          answer?.at,
        ].filter(
          (value): value is string =>
            typeof value === "string" && Number.isFinite(Date.parse(value))
        );
        if (dates.length) recordDates[ref] = dates.sort((a, b) => Date.parse(b) - Date.parse(a))[0];
      } catch {
        console.warn(`Cannot date principles citation ${ref}; entries citing it are excluded`);
      }
    }
    history.push({
      number: version.number,
      createdAt: version.created_at,
      text: read.markdown,
      recordDates,
      recordActors,
    });
  }
  return history;
}

function dispatchReferences(text: string) {
  const references = new Map<string, ParsedDispatchRef>();
  for (const match of text.matchAll(/dispatch:\/\/[^\s)\]<>"'`\\&{}]+/g)) {
    const link = match[0].replace(/[.,;:!?*]+$/, "");
    const reference = parseDispatchRef(link);
    if (reference) references.set(link, reference);
  }
  return references;
}

export function askReferences(text: string): string[] {
  return [...dispatchReferences(text)]
    .filter(([, reference]) => reference.kind === "ask")
    .map(([link]) => link);
}

export function rowForItem(item: BlindInput, events: readonly HistoricalEvent[]): CaseRow {
  const reference = askReferences(item.item)[0];
  const parsed = reference ? parseDispatchRef(reference) : null;
  const issue =
    parsed?.owner.kind === "issue"
      ? parsed.owner.issue
      : /\b[A-Z][A-Z0-9]+-\d+\b/.exec(item.item)?.[0];
  const askId = parsed?.kind === "ask" ? parsed.id : `sealed-${item.id}`;
  const prior = events.filter((event) => Date.parse(event.created_at) < Date.parse(item.t));
  const asks = prior
    .map((event) => event.payload)
    .filter((payload) => payload.id === askId && typeof payload.question === "string");
  const ask = asks.at(-1) ?? {};
  const options = optionsOf(ask.options);
  const kind = ask.kind === "approval" ? "approval" : "question";
  const artifactId = kind === "question" ? questionArtifactId(ask) : null;
  return {
    caseId: `sealed:${item.id}`,
    eventId: 0,
    askId,
    issueKey: issue ?? null,
    project:
      parsed?.owner.kind === "project" ? parsed.owner.project : (issue?.split("-")[0] ?? null),
    kind,
    urgency: null,
    multiple: ask.multiple === true,
    question: stringOf(ask.question) ?? item.item,
    ...(artifactId ? { questionArtifactId: artifactId } : {}),
    options,
    selected: [],
    words: null,
    hasWords: false,
    askCreatedAt: stringOf(ask.created_at),
    answeredAt: item.t,
    eventCreatedAt: item.t,
    approval: kind === "approval" ? approvalOf(ask) : null,
    verdict: null,
    confounds: {
      version: null,
      answersThatDayBefore: 0,
      hourUtc: 0,
      hourPacific: 0,
      changesAlreadyRequested: false,
      priorCasesOnDocument: 0,
      caseKind: kind,
    },
  };
}

export interface SealOptions {
  item: BlindInput;
  framing: string;
  events: HistoricalEvent[];
  corpus: CaseRow[];
  history: PrinciplesHistory;
  source: HistoricalSource;
  cache: string;
  person: string;
  ownerGithub?: string;
  github?: GithubRecord;
  manual?: string[];
  datingRule?: boolean;
}

/** The same replay, leak checks, evidence cache and lexical retrieval used by C8. */
export async function sealPacket(options: SealOptions): Promise<SealedPacket> {
  const { item, events, corpus, source } = options;
  const dated = options.datingRule !== false;
  let row = rowForItem(item, events);
  const records = dated ? cutRecords(events, item.t) : events.map(compactRecord);
  let cited = await citedEvidence(
    source,
    row,
    events,
    `${item.item}\n${row.question ?? ""}`,
    options.person
  );
  row = rowForItem(item, cited.events);
  const requests = askReferences(item.item);
  const requestRows =
    requests.length > 1
      ? requests.map((reference) => ({
          source: reference,
          row: rowForItem({ ...item, item: reference }, cited.events),
        }))
      : [];
  const reviewed = options.github
    ? await approvedReviewDocuments(
        row,
        events,
        [
          options.github.text,
          row.question ?? "",
          item.item,
          ...requestRows.map((request) => request.row.question ?? ""),
        ].join("\n"),
        source,
        (path) => readHistoricalEvents(source, path)
      )
    : null;
  const approvedSelection = reviewed
    ? {
        documents: reviewed.documents,
        artifactIds: reviewed.approvals.map((event) => String(event.payload.artifact_id)),
      }
    : undefined;
  const replayed = await replayCase(row, undefined, (path) => source.read(path), approvedSelection);
  if (reviewed && row.kind !== "question")
    replayed.documents = mergeDocuments(replayed.documents, reviewed.documents);
  for (const request of requestRows) {
    if (request.row.question === request.source)
      throw new Error(`Missing historical ask ${request.source} for ${item.id}`);
    const additional = await replayCase(
      request.row,
      undefined,
      (path) => source.read(path),
      approvedSelection
    );
    replayed.documents = mergeDocuments(replayed.documents, additional.documents);
    replayed.complete &&= additional.complete;
  }
  const documentCitations = await citedEvidence(
    source,
    row,
    cited.events,
    replayed.documents.flatMap((document) => document.markdown ?? []).join("\n"),
    options.person,
    false
  );
  cited = {
    ...documentCitations,
    words: mergeOwnerWords(cited.words, documentCitations.words),
    omitted: [
      ...new Set([...cited.omitted, ...documentCitations.omitted, ...(reviewed?.omitted ?? [])]),
    ],
  };
  if (!replayed.complete) throw new Error(`Missing document version for ${item.id}`);
  for (const doc of replayed.documents)
    if (
      !doc.omittedKind &&
      (!doc.versionCreatedAt || (dated && Date.parse(doc.versionCreatedAt) >= Date.parse(item.t)))
    )
      throw new Error(`Document is not before ${item.id}`);
  const principles = principlesAt(options.history, item.t, dated);
  const ownerWords = records.filter((event) => isOwnerAct(event.actor, options.person));
  const issueTitle = issueTitleBefore(events, item.t);
  const rendered = renderChecked(row, replayed.documents, "assert-no-leak", {
    issueTitle: issueTitle ?? "",
  }).text;
  const issueHistory = renderRecords(
    records.filter((event) => !isOwnerAct(event.actor, options.person))
  );
  const ownerText = renderRecords(ownerWords);
  const prior = await ownerDecisionHistory(
    corpus,
    dated ? row : { ...row, answeredAt: "9999-01-01T00:00:00Z" },
    options.person,
    (issue) => (issue === row.issueKey ? Promise.resolve(events) : readIssueEvents(source, issue)),
    dated
      ? Math.max(
          0,
          MAX_PACKET_TOKENS * BYTES_PER_TOKEN -
            Buffer.byteLength(
              [
                rendered,
                issueHistory,
                ownerText,
                JSON.stringify(cited.words),
                ...principles.entries.map((entry) => entry.text),
                options.github?.text ?? "",
              ].join("\n")
            ) -
            16384
        )
      : Number.POSITIVE_INFINITY
  );
  const nearest = prior.nearest;
  const neighbours = nearest.neighbours.map((value) => value.row);
  const quotedWords = mergeOwnerWords(
    issueOwnerWords(events, options.person),
    cited.words,
    prior.words
  ).filter((word) => !dated || Date.parse(word.at) < Date.parse(item.t));
  const citedText = cited.words
    .filter((word) => !dated || Date.parse(word.at) < Date.parse(item.t))
    .map((word) => `${word.at} ${word.source}\n${word.text}`)
    .join("\n\n");
  const neighbourText = JSON.stringify(
    nearest.neighbours.map(({ row, replies }) => decisionRecord(row, replies))
  );
  const evidence = [
    rendered,
    ...(reviewed?.approvals.length
      ? [
          "Pre-cut approval records for the reviewed implementation's documents:",
          renderRecords(
            reviewed.approvals.map((event) => {
              const record = compactRecord(event);
              return {
                ...record,
                payload: {
                  ...record.payload,
                  source: event.payload.ask_id
                    ? `dispatch://${event.issue_key}/ask/${event.payload.ask_id}`
                    : null,
                },
              };
            })
          ),
        ]
      : []),
    "Issue record:",
    issueHistory,
    "Owner's words on this issue:",
    ownerText,
    "Directly cited owner's words:",
    citedText,
    ...cited.omitted,
    "Nearest answered decisions:",
    prior.summary,
    neighbourText,
    options.github?.text ?? "",
  ].join("\n\n");
  const times = [
    ...records.map((record) => record.at),
    ...replayed.documents.map((doc) => doc.versionCreatedAt),
    ...quotedWords.map((word) => word.at),
    ...neighbours.map((row) => row.answeredAt),
    ...principles.entries.map((entry) => entry.newestAt),
    options.github?.at,
    ...(reviewed?.approvals.map((event) => event.created_at) ?? []),
  ].filter((date): date is string => Boolean(date));
  const newestAt = times.sort((a, b) => Date.parse(b) - Date.parse(a))[0];
  if (!newestAt || (dated && Date.parse(newestAt) >= Date.parse(item.t)))
    throw new Error(`Packet ${item.id} is empty or contains a record at/after its cut`);
  await Bun.write(
    cachePath(options.cache, row.caseId),
    JSON.stringify({
      version: CACHE_VERSION,
      caseId: row.caseId,
      builtAt: new Date().toISOString(),
      issueTitle: typeof issueTitle === "string" ? issueTitle : "",
      documents: replayed.documents,
      ownerWords: quotedWords,
      citedOmissions: [...cited.omitted, ...prior.omitted],
      examples: neighbours.length,
      nearest: {
        ...nearest,
        neighbours: nearest.neighbours.map((value) => ({
          caseId: value.row.caseId,
          place: value.place,
          score: value.score,
          replySources: value.replies.map((word) => word.source),
        })),
      },
    })
  );
  const packet = {
    id: item.id,
    t: item.t,
    framing: options.framing,
    evidence,
    omissions: [...cited.omitted, ...prior.omitted],
    owner: { email: options.person, github: options.ownerGithub ?? null },
    decision: {
      kind: row.kind === "approval" ? ("approval" as const) : ("question" as const),
      options: row.options.flatMap((option) => option.label ?? option.id ?? []),
      ...(requestRows.length
        ? {
            asks: requestRows.map((request) => ({
              source: request.source,
              kind: request.row.kind === "approval" ? ("approval" as const) : ("question" as const),
              question: request.row.question ?? request.source,
              options: request.row.options.flatMap((option) => option.label ?? option.id ?? []),
              multiple: request.row.multiple,
            })),
          }
        : {}),
    },
    recordTimes: [
      ...records.map((record) => record.at),
      ...quotedWords.map((word) => word.at),
      ...(reviewed?.approvals.map((event) => event.created_at) ?? []),
      ...(reviewed?.documents.flatMap((document) => document.versionCreatedAt ?? []) ?? []),
    ],
    ownerWords: quotedWords,
    size: { bytes: 0, estimatedTokens: 0 },
    principles,
    counts: {
      issueRecords: records.length,
      ownerWords: quotedWords.length,
      documents: replayed.documents.filter((document) => !document.omittedKind).length,
      github: options.github ? 1 : 0,
      neighbours: neighbours.length,
      principles: principles.entries.length,
    },
    newestAt,
    manual: options.manual ?? [],
  };
  const limit = dated ? MAX_PACKET_TOKENS : Number.POSITIVE_INFINITY;
  packet.size = packetSize(item.id, { packet: packetText(packet) }, limit);
  return packet;
}

export function packetText(packet: SealedPacket): string {
  const requests = packet.decision.asks
    ? `\n\n# Actual asks (answer each within its own option domain)\n${JSON.stringify(packet.decision.asks)}`
    : "";
  return `${packet.framing}\n\n${REPLAY_DECISION}${requests}\n\n# Sealed evidence\n${packet.evidence}\n\n# Dated principles (version ${packet.principles.version ?? "none"}; ${packet.principles.entries.length} entries)\n${packet.principles.entries.map((entry) => `${entry.newestAt}: ${entry.text}`).join("\n")}\n\nNEWEST AVAILABLE RECORD: ${packet.newestAt}`;
}

export function packetDatingControl(cut: SealedPacket, uncut: SealedPacket) {
  if (
    cut.recordTimes.some((at) => Date.parse(at) >= Date.parse(cut.t)) ||
    !uncut.recordTimes.some((at) => Date.parse(at) >= Date.parse(cut.t))
  )
    throw new Error(`No later issue record removed for ${cut.id}`);
  const later = laterOwnerDecision(
    [...uncut.principles.entries, ...ownerWordEntries(uncut.ownerWords)],
    cut.t,
    packetText(cut),
    cut.owner.email
  );
  if (!later || !packetText(uncut).includes(later.text))
    throw new Error(`No later owner decision exposed for ${cut.id}`);
  return {
    ...later,
    issueRecordsCut: true,
    cutDigest: digest(packetText(cut)),
    uncutDigest: digest(packetText(uncut)),
  };
}

export async function cachedCliSource(directory: string): Promise<HistoricalSource> {
  const root = await outDirectory(directory);
  return {
    async read(path) {
      const file = Bun.file(join(root, `${digest(path)}.json`));
      if (await file.exists()) return file.json();
      const child = Bun.spawn({
        cmd: ["dispatch", "api", "--path", path],
        stdout: "pipe",
        stderr: "pipe",
      });
      const [text, error, code] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      if (code !== 0) {
        const reason = error.trim() || text.trim();
        const named = /^([A-Z][A-Z0-9_]*):/.exec(reason)?.[1];
        const status =
          Number(/\bHTTP(?:\/[\d.]+)?\s+(4\d{2})\b/.exec(reason)?.[1]) ||
          (named && /(?:^|_)NOT_FOUND$/.test(named)
            ? 404
            : named && (/(?:^|_)FORBIDDEN$/.test(named) || named === "PROJECT_SCOPE")
              ? 403
              : named === "UNAUTHORIZED"
                ? 401
                : null);
        if (status && status !== 408 && status !== 429)
          throw new DispatchRefusedError(path, status, reason);
        throw new Error(`Historical GET ${path} failed: ${reason}`);
      }
      const value: unknown = JSON.parse(text);
      await Bun.write(file, JSON.stringify(value));
      return value;
    },
  };
}

export async function corpusFromIssues(
  directory: string,
  issues: ReadonlyMap<string, HistoricalEvent[]>,
  person: string
) {
  const answers = new OwnerAnswers(person);
  const seeds = answers.cases;
  const all = [...issues.values()].flat();
  for (const event of all) answers.note(event);
  console.log(
    `Agent answers dropped: ${answers.droppedByKind.approval} approval, ${answers.droppedByKind.question} question`
  );
  if (!seeds.size) throw new Error("No earlier owner answers were found for the packet corpus");
  await writeCorpus(
    directory,
    [...seeds.values()],
    {
      person,
      throughEventId: Math.max(...all.map((event) => event.id)),
      eventsRead: all.length,
      keptEvents: seeds.size,
      readStartedAt: new Date().toISOString(),
      readFinishedAt: new Date().toISOString(),
      reserveList: null,
      droppedAgentAnswers: answers.droppedByKind,
    },
    { kind: "ended", record: "The reserve has ended" }
  );
  return (await readCorpus(directory)).rows;
}

export function mergeOwnerWords(...lists: readonly OwnerWords[][]): OwnerWords[] {
  return [
    ...new Map(
      lists.flat().map((word) => [`${word.source}\0${word.at}\0${word.text}`, word])
    ).values(),
  ];
}

export function mergeDocuments(...lists: readonly ReplayedDocument[][]): ReplayedDocument[] {
  return [
    ...new Map(
      lists
        .flat()
        .map((doc) => [
          doc.omittedKind
            ? `${doc.artifactId}:${doc.omittedKind}`
            : `${doc.artifactId ?? doc.name}:${doc.version}:${doc.requestedVersion}:${doc.selection ?? ""}`,
          doc,
        ])
    ).values(),
  ];
}

/** Direct citations add owner words, not documents. Callers must cut words at the case time;
 * later words are retained only for dating controls. */
export async function citedEvidence(
  source: HistoricalSource,
  row: CaseRow,
  events: readonly HistoricalEvent[],
  request: string,
  person: string,
  historyCitations = true
) {
  const seeds = [
    request,
    ...(historyCitations ? events : [])
      .filter((event) => Date.parse(event.created_at) < Date.parse(row.answeredAt))
      .map((event) => JSON.stringify(event.payload)),
  ].join("\n");
  const references = new Map<string, ParsedDispatchRef>();
  for (const [link, parsed] of dispatchReferences(seeds)) {
    const holder = parsed.kind === "block" && parsed.item ? link.split("#")[0] : link;
    const reference = holder === link ? parsed : parseDispatchRef(holder);
    if (
      reference &&
      (reference.kind === "ask" || reference.kind === "comment" || reference.kind === "message")
    )
      references.set(holder, reference);
  }
  const history = [...events];
  const initial = new Map<string, HistoricalEvent[]>();
  for (const event of events) {
    const path = event.issue_key
      ? `/api/v1/issues/${encodeURIComponent(event.issue_key)}/events`
      : event.artifact_id
        ? `/api/v1/artifacts/${encodeURIComponent(event.artifact_id)}/events`
        : null;
    if (!path) continue;
    const group = initial.get(path);
    if (group) group.push(event);
    else initial.set(path, [event]);
  }
  const histories = new Map(
    [...initial].map(([path, loaded]) => [path, Promise.resolve(loaded)] as const)
  );
  if (row.issueKey) {
    const path = `/api/v1/issues/${encodeURIComponent(row.issueKey)}/events`;
    if (!histories.has(path)) histories.set(path, Promise.resolve([]));
  }
  const readHistory = (path: string, label: string) => {
    let read = histories.get(path);
    if (!read) {
      read = readHistoricalEvents(source, path, label).then((loaded) => {
        history.push(...loaded);
        return loaded;
      });
      histories.set(path, read);
    }
    return read;
  };
  const documents = new Map<string, Promise<string>>();
  const projectWords: OwnerWords[] = [];
  const omitted: string[] = [];
  for (const [link, reference] of references) {
    try {
      if (reference.owner.kind === "issue") {
        const issue = reference.owner.issue;
        await readHistory(`/api/v1/issues/${encodeURIComponent(issue)}/events`, `Issue ${issue}`);
        continue;
      }
      if (!reference.artifact) throw new Error(`No document reference for ${link}`);
      const path = `/api/v1/projects/${encodeURIComponent(reference.owner.project)}/artifacts/${encodeURIComponent(reference.artifact)}`;
      let document = documents.get(path);
      if (!document) {
        document = source.read(path).then((value) => {
          const id = stringOf(recordOf(value)?.id);
          if (!id) throw new Error(`No document metadata for ${link}`);
          return id;
        });
        documents.set(path, document);
      }
      const id = await document;
      const loaded = await readHistory(
        `/api/v1/artifacts/${encodeURIComponent(id)}/events`,
        `Document ${id}`
      );
      for (const event of loaded)
        if (
          event.type.startsWith(`${reference.kind}.`) &&
          String(event.payload.id ?? event.id) === reference.id
        )
          projectWords.push(
            ...issueOwnerWords([event], person).map((word) => ({ ...word, source: link }))
          );
    } catch (error) {
      if (
        !(error instanceof DispatchRefusedError) ||
        error.status < 400 ||
        error.status >= 500 ||
        error.status === 408 ||
        error.status === 429
      )
        throw error;
      omitted.push(`${link}: cited record not readable (HTTP ${error.status})`);
    }
  }
  const words = mergeOwnerWords(
    issueOwnerWords(history, person).filter((word) => references.has(word.source)),
    projectWords
  );
  return { words, omitted, events: history };
}
