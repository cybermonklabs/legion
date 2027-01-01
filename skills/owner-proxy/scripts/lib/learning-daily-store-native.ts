import { askItem } from "../kinds/dispatch/shape.ts";
import { PROJECT_KEY } from "./config.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import {
  type DailyReadConfig,
  getDailyFact,
  readDailyFact,
} from "./learning-daily-history-read.ts";
import { issueKey, uuid, verifiedOwnerActor } from "./learning-daily-store-identity.ts";
import { dispatchAnswerText, dispatchLesson } from "./learning-records.ts";
import { isSelectedSample, type LearningSamples } from "./learning-samples.ts";

export interface OwnerWords {
  link: string;
  project: string;
  text: string;
  at?: string;
  eventId?: number;
  context?: string;
  selected?: string[];
}

type NativeEvent = Record<string, unknown> & { id: number; created_at: string };

export function sourceTime(value: unknown): string | undefined {
  if (typeof value !== "string") return;
  const at = Date.parse(value);
  if (Number.isFinite(at)) return value.endsWith("Z") ? value : new Date(at).toISOString();
}

export function nativeAskRef(event: NativeEvent, owner: string): string | undefined {
  const body = asObject(event.payload);
  const answer = asObject(body?.answer);
  if (
    event.type !== "ask.answered" ||
    !verifiedOwnerActor(event.actor, owner) ||
    typeof answer?.user !== "string" ||
    answer.user.toLowerCase() !== owner ||
    answer.act != null ||
    typeof body?.id !== "string" ||
    !uuid.test(body.id)
  )
    return;
  const root = eventRoot(event);
  if (root) return `${root}/ask/${body.id}`;
}

function eventRoot({ project, issue_key, artifact_id }: NativeEvent): string | undefined {
  if (typeof project !== "string" || !PROJECT_KEY.test(project)) return;
  if (issue_key != null) {
    if (typeof issue_key === "string" && issueKey.test(issue_key)) return `dispatch://${issue_key}`;
  } else if (typeof artifact_id === "string" && uuid.test(artifact_id)) {
    return `dispatch://${project}/artifact/${artifact_id}`;
  }
}

export function nativeOwnerPost(
  envelope: unknown,
  kind: "comment" | "message",
  id: string,
  owner: string
): (Record<string, unknown> & { body: string }) | undefined {
  const post = asObject(asObject(envelope)?.[kind]);
  if (
    !post ||
    post.id !== id ||
    post.deleted_at ||
    !verifiedOwnerActor(post.author, owner) ||
    typeof post.body !== "string" ||
    !post.body.trim()
  )
    return;
  return { ...post, body: post.body };
}

async function ownerPostText(
  config: DailyReadConfig,
  scope: { item: string; project: string; revision: number },
  kind: "comment" | "message",
  path: string,
  post: Record<string, unknown>,
  owner: string
) {
  const { body, created_at } = post;
  const binding = { kind: "proxy" as const, ...scope, arrived: null };
  if (
    typeof body !== "string" ||
    (post.body_truncated === true &&
      (typeof created_at !== "string" || !Number.isFinite(Date.parse(created_at))))
  ) {
    return readDailyFact(
      config,
      binding,
      `Dispatch event ${scope.revision} owner's post`,
      async () => {
        throw new UnreadableJudgeFact("Dispatch did not return the owner's post text and date");
      }
    );
  }
  if (post.body_truncated !== true || typeof created_at !== "string") return body;
  const cut = `${path}?as_of=${encodeURIComponent(created_at)}`;
  return readDailyFact(config, binding, cut, async () => {
    const held = nativeOwnerPost(await getDailyFact(cut), kind, String(post.id), owner);
    if (
      !held ||
      held.created_at !== created_at ||
      (held.issue_key ?? null) !== (post.issue_key ?? null) ||
      (held.artifact_id ?? null) !== (post.artifact_id ?? null) ||
      held.body.length <= body.length ||
      !held.body.startsWith(body)
    )
      throw new UnreadableJudgeFact("Dispatch did not prove the full text at the owner's post");
    return held.body;
  });
}

export async function nativeDailyWords(
  event: NativeEvent,
  config: DailyReadConfig,
  records: readonly ProxyEntry[],
  samples: LearningSamples,
  excluded: {
    ask(ref: string): boolean;
    possiblyOwnAsk?: (ref: string) => boolean | Promise<boolean>;
    seen: ReadonlySet<string>;
    answers: ReadonlySet<number>;
  }
): Promise<OwnerWords | undefined> {
  const owner = config.owner.email.toLowerCase();
  const { id: eventId, type, actor, project, issue_key, artifact_id, payload, created_at } = event;
  const body = asObject(payload);
  const root = eventRoot(event);
  const at = sourceTime(created_at);
  if (
    typeof project !== "string" ||
    !root ||
    !body ||
    !at ||
    excluded.answers.has(eventId) ||
    !verifiedOwnerActor(actor, owner)
  )
    return;
  if (type === "artifact.changes_requested") {
    const { artifact_id: artifact, ask_id, reason, version } = body;
    if (
      ask_id !== null ||
      typeof artifact !== "string" ||
      !uuid.test(artifact) ||
      (artifact_id != null && artifact_id !== artifact) ||
      typeof version !== "number" ||
      !Number.isSafeInteger(version) ||
      version < 1 ||
      typeof reason !== "string" ||
      !reason.trim()
    )
      return;
    const artifactRoot = issue_key ? `${root}/artifact/${artifact}` : root;
    return { link: `${artifactRoot}@v${version}`, project, text: reason, at, eventId };
  }
  if (typeof body.id !== "string" || !uuid.test(body.id)) return;
  if (
    (body.issue_key != null && issue_key !== body.issue_key) ||
    (artifact_id != null && body.artifact_id != null && artifact_id !== body.artifact_id)
  )
    return;

  const message = type === "message.answered" && issue_key != null && body.issue_key === issue_key;
  if (message || type === "comment.created" || type === "comment.answered") {
    const ref =
      typeof body.ask_id === "string" && uuid.test(body.ask_id)
        ? `${root}/ask/${body.ask_id}`
        : root;
    if (excluded.ask(ref)) return;
    const kind = message ? "message" : "comment";
    const link = `${root}/${kind}/${body.id}`;
    if (excluded.seen.has(link)) return;
    if (ref !== root && (await excluded.possiblyOwnAsk?.(ref))) return;
    const path = message
      ? `/api/v1/issues/${issue_key}/messages/${body.id}`
      : `/api/v1/comments/${body.id}`;
    const text = await ownerPostText(
      config,
      { item: link, project, revision: eventId },
      kind,
      path,
      body,
      owner
    );
    if (text.trim()) return { link, project, text, context: ref, at, eventId };
    return;
  }
  const ref = nativeAskRef(event, owner);
  if (!ref || excluded.ask(ref) || (body.kind !== "question" && body.kind !== "approval")) return;
  const context = typeof body.question === "string" ? body.question : ref;
  const native = asObject(body.answer);
  const answerAt = sourceTime(native?.at) ?? at;

  const item = askItem({ ...body, project, issue_key, artifact_id }, body.kind);
  const kind = body.kind === "question" ? "questions" : "approvals";
  if (item.item !== ref || isSelectedSample(samples, kind, item.item, item.revision)) return;
  if (kind === "questions" && (await excluded.possiblyOwnAsk?.(ref))) return;
  const answer = dispatchLesson(
    {
      id: eventId,
      at: created_at,
      state: "closed",
      item,
      ownerAnswer: body.answer,
      previousAnswer: body.previous_answer,
    },
    kind,
    owner,
    records
  );
  if (!answer) return;
  const text = dispatchAnswerText(asObject(body.answer)?.text) ?? answer.answer;
  return {
    link: answer.link,
    project,
    text,
    selected: answer.selected,
    context,
    at: answerAt,
    eventId,
  };
}
