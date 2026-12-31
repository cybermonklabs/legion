import { isDeepStrictEqual } from "node:util";
import { PROJECT_KEY } from "./config.ts";
import { asObject, isStrings } from "./json.ts";
import { requireDispatchReadAnswer, UnreadableJudgeFact } from "./judge-read-failures.ts";
import { scopedLearningEvent } from "./learning-daily-events.ts";
import type { DailyCitedContext } from "./learning-daily-find-check.ts";
import {
  type DailyReadConfig,
  dailyFactReader,
  readDailyFact,
} from "./learning-daily-history-read.ts";
import { issueKey, uuid, verifiedOwnerActor } from "./learning-daily-store-identity.ts";
import { nativeOwnerPost, type OwnerWords } from "./learning-daily-store-native.ts";
import { learningDispatchGet } from "./learning-dispatch-read.ts";
import { answerText, dispatchAnswerText } from "./learning-records.ts";
import { timestampMicros } from "./timestamp.ts";

function location(row: Record<string, unknown>, fallback: string) {
  if (typeof row.issue_key === "string" && issueKey.test(row.issue_key))
    return `dispatch://${row.issue_key}`;
  if (typeof row.artifact_id !== "string" || !uuid.test(row.artifact_id)) return;
  const project =
    typeof row.project === "string" && PROJECT_KEY.test(row.project) ? row.project : fallback;
  return `dispatch://${project}/artifact/${row.artifact_id}`;
}

const mismatch = Symbol("related Dispatch response mismatch");
type RelatedRead = <T>(
  path: string,
  decode: (body: unknown) => T | typeof mismatch | undefined
) => Promise<T | undefined>;
type RelatedAnswer = { body: unknown } | { outcome: string };

async function relatedWord(
  hit: unknown,
  owner: string,
  project: string,
  read: RelatedRead
): Promise<(OwnerWords & { at: string }) | undefined> {
  const { id, kind, ask: preview, author } = asObject(hit) ?? {};
  if (typeof id !== "string" || !uuid.test(id)) return;
  if (kind === "comment") {
    if (!verifiedOwnerActor(author, owner)) return;
    const row = await read(`/api/v1/comments/${id}`, (body) => {
      const comment = asObject(asObject(body)?.comment);
      if (!comment) return;
      if (comment.id !== id || !matchesHit(comment, hit)) return mismatch;
      return nativeOwnerPost(body, "comment", id, owner);
    });
    if (!row) return;
    const root = location(row, project);
    if (root && typeof row.created_at === "string")
      return { project, link: `${root}/comment/${id}`, text: row.body, at: row.created_at };
  }
  if (kind !== "ask" || asObject(asObject(preview)?.answer)?.user !== owner) return;
  const row = await read(`/api/v1/asks/${id}`, (body) => {
    const ask = asObject(asObject(body)?.ask);
    if (!ask) return;
    if (ask.id !== id || !matchesHit(ask, hit)) return mismatch;
    return ask;
  });
  const reply = asObject(row?.answer);
  if (!row || reply?.user !== owner || reply.act != null || typeof reply.at !== "string") return;
  const root = location(row, project);
  const text = typeof reply.text === "string" ? reply.text : "";
  const selected = isStrings(reply.selected) ? reply.selected : [];
  if (root && (text.trim() || selected.length)) {
    return {
      project,
      link: `${root}/ask/${id}`,
      text,
      selected,
      at: reply.at,
      context: typeof row.question === "string" ? row.question : undefined,
    };
  }
}

function matchesHit(row: Record<string, unknown>, hit: unknown) {
  const preview = asObject(hit);
  return ["issue_key", "artifact_id", "project"].every(
    (field) => preview?.[field] == null || preview[field] === row[field]
  );
}

type CitedScope = Parameters<typeof dailyFactReader>[1];
type RelatedReads = NonNullable<DailyCitedContext["relatedReads"]>;

function relatedRead(
  config: DailyReadConfig,
  scope: CitedScope,
  reads: Map<string, Promise<RelatedAnswer>>,
  outcomes: RelatedReads
): RelatedRead {
  return async (path, decode) => {
    let pending = reads.get(path);
    if (!pending) {
      pending = readDailyFact<RelatedAnswer>(config, scope, path, async () => {
        const answer = await learningDispatchGet(path);
        if (answer.status === 404 || answer.status === 410)
          return { outcome: `not found (${answer.status})` };
        if ([400, 409, 422].includes(answer.status)) return { outcome: `HTTP ${answer.status}` };
        return { body: requireDispatchReadAnswer(path, answer) };
      });
      reads.set(path, pending);
    }
    const answer = await pending;
    if ("outcome" in answer) {
      outcomes.push({ path, outcome: answer.outcome });
      return;
    }
    const value = decode(answer.body);
    if (value === mismatch) {
      outcomes.push({ path, outcome: "mismatch" });
      return;
    }
    return value;
  };
}

function citedItemLink(link: string) {
  const ref =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)(?:\/artifact\/([^/#]+))?\/(ask|comment|message)\/([^/#]+)(?:#b-([^/#]+))?$/.exec(
      link
    );
  if (!ref) return;
  const [, scope, rawArtifact, kind, rawId, rawPart] = ref;
  let artifact: string | undefined;
  let id: string;
  let part: string | undefined;
  try {
    artifact = rawArtifact === undefined ? undefined : decodeURIComponent(rawArtifact);
    id = decodeURIComponent(rawId).toLowerCase();
    part = rawPart === undefined ? undefined : decodeURIComponent(rawPart);
  } catch {
    return;
  }
  if (kind !== "ask" && kind !== "comment" && kind !== "message") return;
  if (!uuid.test(id) || (part !== undefined && (kind !== "ask" || !/^[a-z0-9-]+$/i.test(part))))
    return;
  if (artifact === undefined && issueKey.test(scope)) return { issue: scope, kind, id, part };
  if (
    artifact !== undefined &&
    PROJECT_KEY.test(scope) &&
    /^[\w.-]+$/.test(artifact) &&
    artifact !== "." &&
    artifact !== ".." &&
    kind !== "message"
  ) {
    return { project: scope, artifact, kind, id, part };
  }
}

function matchesCitedAnswer(
  answer: Record<string, unknown> | null | undefined,
  owner: string,
  source?: OwnerWords
) {
  if (
    typeof answer?.user !== "string" ||
    answer.user.toLowerCase() !== owner ||
    answer.act != null ||
    typeof answer.at !== "string"
  )
    return false;
  const at = timestampMicros(answer.at);
  const text = answerText(answer.text);
  const selected = isStrings(answer.selected) ? [...new Set(answer.selected)].sort() : [];
  if (at === undefined || (!text && !selected.length)) return false;
  if (!source) return true;
  return (
    (dispatchAnswerText(answer.text) ?? text ?? selected.join(", ")) === source.text &&
    (source.at === undefined || at === timestampMicros(source.at)) &&
    (source.selected === undefined ||
      (isStrings(answer.selected) &&
        isDeepStrictEqual(selected, [...new Set(source.selected)].sort())))
  );
}

function matchesCitedReply(
  value: unknown,
  ask: Record<string, unknown>,
  part: string,
  source: OwnerWords,
  owner: string
) {
  const reply = asObject(value);
  const block = asObject(reply?.reply_block);
  const askId = reply?.ask_id;
  if (
    !reply ||
    typeof reply.id !== "string" ||
    !uuid.test(reply.id) ||
    typeof askId !== "string" ||
    askId !== ask.id ||
    reply.issue_key !== ask.issue_key ||
    reply.artifact_id !== ask.artifact_id ||
    reply.deleted_at != null ||
    !verifiedOwnerActor(reply.author, owner) ||
    typeof reply.body !== "string" ||
    !reply.body.trim() ||
    reply.body !== source.text ||
    typeof reply.created_at !== "string" ||
    block?.block_id !== part ||
    block.node !== `ask/${askId}#${part}`
  )
    return false;
  const at = timestampMicros(reply.created_at);
  return at !== undefined && (source.at === undefined || at === timestampMicros(source.at));
}

async function citedThread(
  source: OwnerWords,
  owner: string,
  config: DailyReadConfig,
  scope: CitedScope
) {
  if ("specEdit" in source) return JSON.stringify(source.specEdit);
  if (!source.link.startsWith("dispatch://")) return JSON.stringify(source);
  const read = dailyFactReader(config, scope);
  const unreadable = () => new UnreadableJudgeFact(`Cannot prove the cited record ${source.link}`);
  const pinned = /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/artifact\/([\da-f-]+)@v(\d+)$/i.exec(
    source.link
  );
  if (pinned && source.eventId !== undefined) {
    const [, rootScope, artifact, version] = pinned;
    if (uuid.test(artifact) && (issueKey.test(rootScope) || rootScope === source.project)) {
      const issue = issueKey.test(rootScope) ? rootScope : null;
      const root = issue ? `/api/v1/issues/${issue}` : `/api/v1/artifacts/${artifact}`;
      const event = await scopedLearningEvent(root, source.eventId, read, (review) => {
        const payload = asObject(review?.payload);
        if (
          review?.type !== "artifact.changes_requested" ||
          !verifiedOwnerActor(review.actor, owner) ||
          (review.issue_key ?? null) !== issue ||
          (review.project != null && review.project !== source.project) ||
          (review.artifact_id != null && review.artifact_id !== artifact) ||
          payload?.artifact_id !== artifact ||
          payload.version !== Number(version) ||
          payload.ask_id !== null ||
          payload.reason !== source.text
        )
          throw unreadable();
      });
      return JSON.stringify(event);
    }
  }
  const target = citedItemLink(source.link);
  if (!target || (target.project !== undefined && target.project !== source.project))
    return readDailyFact(config, scope, "cited Dispatch reference", async () => {
      throw unreadable();
    });
  const { issue, artifact, kind, id, part } = target;
  const artifactId =
    artifact === undefined || uuid.test(artifact)
      ? artifact
      : await read(
          `/api/v1/projects/${target.project}/artifacts/${encodeURIComponent(artifact)}`,
          (body) => {
            const metadata = asObject(body);
            if (
              !metadata ||
              metadata.project !== target.project ||
              metadata.issue_key !== null ||
              metadata.slug !== artifact ||
              typeof metadata.id !== "string" ||
              !uuid.test(metadata.id)
            )
              throw unreadable();
            return metadata.id;
          }
        );
  const path =
    kind === "message" ? `/api/v1/issues/${issue}/messages/${id}` : `/api/v1/${kind}s/${id}`;
  return read(path, (body) => {
    const envelope = asObject(body);
    const item = asObject(envelope?.[kind]);
    if (
      !envelope ||
      !item ||
      item.id !== id ||
      (item.project != null && item.project !== source.project) ||
      item.issue_key !== (issue ?? null) ||
      (artifactId !== undefined && item.artifact_id !== artifactId) ||
      !Array.isArray(envelope.replies)
    )
      throw unreadable();
    if (kind === "ask") {
      const current = asObject(item.answer);
      const answer =
        part === undefined || current?.id === part
          ? current
          : Array.isArray(envelope.answers)
            ? envelope.answers.map(asObject).find((row) => row?.id === part)
            : undefined;
      const cited =
        matchesCitedAnswer(answer, owner, part === undefined ? undefined : source) ||
        (part !== undefined &&
          source.selected === undefined &&
          envelope.replies.some((reply) => matchesCitedReply(reply, item, part, source, owner)));
      if (!cited || typeof item.question !== "string" || !item.question.trim()) throw unreadable();
    } else if (
      (kind !== "comment" && kind !== "message") ||
      !nativeOwnerPost(body, kind, id, owner)
    ) {
      throw unreadable();
    }
    return JSON.stringify(envelope);
  });
}

export function dailyCitedContext(
  config: DailyReadConfig,
  fallbackAt: string,
  excludedAsks: ReadonlySet<string>,
  possiblyOwnAsk?: (ref: string) => boolean | Promise<boolean>
) {
  const owner = config.owner.email.toLowerCase();
  const threads = new Map<string, Promise<string>>();
  const related = new Map<string, Map<string, Promise<RelatedAnswer>>>();
  return async (source: OwnerWords, decision: string): Promise<DailyCitedContext> => {
    const scope: CitedScope = {
      kind: "proxy",
      item: source.link,
      project: source.project,
      revision: source.eventId ?? source.at ?? "current",
      arrived: null,
    };
    let thread = threads.get(source.link);
    if (!thread) {
      thread = citedThread(source, owner, config, scope);
      threads.set(source.link, thread);
    }
    const record = await thread;
    const q = Array.from(decision).reduce(
      (text, point) => (text.length + point.length <= 1000 ? text + point : text),
      ""
    );
    const query = new URLSearchParams([
      ["q", q],
      ["kind", "comment"],
      ["kind", "ask"],
      ["limit", "20"],
    ]);
    const relatedReads: RelatedReads = [];
    const cached = related.get(source.link) ?? new Map();
    related.set(source.link, cached);
    const read = relatedRead(config, scope, cached, relatedReads);
    const results = await read(`/api/v1/search/results?${query}`, (body) => {
      const hits = asObject(body)?.results;
      return Array.isArray(hits) ? hits : undefined;
    });
    const earlier: OwnerWords[] = [];
    const later: OwnerWords[] = [];
    const at = Date.parse(source.at ?? fallbackAt);
    const citedId = citedItemLink(source.link)?.id;
    for (const hit of results ?? []) {
      const id = asObject(hit)?.id;
      if (typeof id === "string" && (id.toLowerCase() === citedId || excludedAsks.has(id)))
        continue;
      const word = await relatedWord(hit, owner, source.project, read);
      if (!word || word.link === source.link || !Number.isFinite(Date.parse(word.at))) continue;
      if (asObject(hit)?.kind === "ask" && (await possiblyOwnAsk?.(word.link))) continue;
      (Date.parse(word.at) < at ? earlier : later).push(word);
    }
    return { record, earlier, later, ...(relatedReads.length && { relatedReads }) };
  };
}
