import { DELIVERY_DUPLICATE_WINDOW_MS } from "../../../packages/contracts/src/dispatch-api-constants.ts";
import type { Card } from "./cards.ts";
import type { Attempt, CommentRecord } from "./dispatch-records.ts";
import { grouped } from "./grouped.ts";
import type { List, Program, SessionLists, SessionStanding } from "./session-lists.ts";
import { type ConversationRow, turnAfter } from "./turns.ts";

export const CASES = [
  "case_1",
  "case_2",
  "case_3",
  "case_4",
  "case_5",
  "case_6",
  "case_7",
] as const;
export type Case = (typeof CASES)[number];

export const UNSEEN = [
  "no_transcript",
  "no_send_time",
  "no_later_row",
  "in_claude_turn",
  "no_later_turn",
] as const;

export type Outcome =
  | Case
  | (typeof UNSEEN)[number]
  | "shown_once"
  | "edit"
  | "retry"
  | "other_repeat"
  | "loss"
  | "expired"
  | "rules_broken"
  | "other_id"
  | "refused"
  | "in_turn";

export interface StoredSession {
  readonly id: string;
  readonly host: string;
  readonly cwd: string | null;
  readonly format: string;
  readonly parent: string | null;
  readonly startedAt: string | null;
  readonly endedAt: string | null;
  readonly openCallAt: string | null;
  readonly cards: readonly Card[];
}

export interface SecondRead {
  readonly conversation: readonly ConversationRow[];
  readonly cards: readonly Card[];
}

export interface Judged {
  readonly commentId: string;
  readonly sessionId: string;
  readonly program: Program;
  readonly list: List;
  readonly rulesLoadedSince: boolean;
  readonly cards: number;
  readonly sentAt: string | null;
  readonly outcome: Outcome;
}

export interface WindowCount {
  readonly comments: number;
  readonly leftOut: {
    readonly ownComment: number;
    readonly pendingOrQueued: number;
    readonly btw: number;
  };
  readonly pairs: readonly Judged[];
}

export interface WindowInput {
  readonly comments: readonly CommentRecord[];
  readonly stored: ReadonlyMap<string, StoredSession>;
  readonly lists: SessionLists;
  readonly releaseAt: string;
  readonly after: boolean;
}

export interface WindowPairs extends Omit<WindowCount, "pairs"> {
  readonly pairs: readonly Pair[];
}

interface Frame {
  readonly event: string;
  readonly attempt?: Attempt;
}
type FramedCard = Card & { readonly frame: Frame };

const AGENT_SUBJECT =
  /^notifications\.(?:agent\.(?:[^.]+\.)?|dispatch\.agent\.[^.]+\.)(?<session>[^.]+)$/;
const MAY_HAVE_LANDED = "may already have been delivered";
const OURS: readonly Program[] = ["omp", "claude", "codex"];
const SHOWS_A_COMMENT = [
  "comment.created",
  "comment.edited",
  "message.created",
  "message.answered",
  "message.edited",
];

const isRetry = (attempt: Attempt): boolean =>
  attempt.attempt > 1 || attempt.requestedByKind !== null;

const mayHaveLanded = (attempt: Attempt): boolean =>
  attempt.state === "failed" && attempt.error?.includes(MAY_HAVE_LANDED) === true;

const subjectSession = (subject: string): string | undefined =>
  AGENT_SUBJECT.exec(subject)?.groups?.session;

function attemptSession(attempt: Attempt): string | undefined {
  if (attempt.sessionId) return attempt.sessionId;
  if (attempt.target.startsWith("session:")) return attempt.target.slice("session:".length);
  return attempt.resolvedSessionId ?? undefined;
}

function afterRelease(comment: CommentRecord, releaseAt: number): CommentRecord {
  if (Date.parse(comment.createdAt) >= releaseAt) return comment;
  const since = ({ createdAt }: { readonly createdAt: string }): boolean =>
    Date.parse(createdAt) >= releaseAt;
  return {
    ...comment,
    events: comment.events.filter(since),
    attempts: comment.attempts.filter(since),
  };
}

export function sessionsOf(comment: CommentRecord): string[] {
  const sessions = [
    ...comment.attempts.map(attemptSession),
    ...comment.events.flatMap((event) =>
      [...event.publishedDestinations, ...Object.keys(event.refusedDestinations)].map(
        subjectSession
      )
    ),
  ];
  return [...new Set(sessions.filter((id) => id !== undefined))].sort();
}

function framesOf(comment: CommentRecord): Map<string, Frame> {
  const frames = new Map<string, Frame>();
  for (const event of comment.events) frames.set(`dispatch-${event.id}`, { event: event.id });
  for (const attempt of comment.attempts) {
    if (attempt.envelopeId === null) continue;
    const event = comment.events.find(({ type, createdAt }) =>
      attempt.mentionAddedAt === null
        ? type === "comment.created"
        : Date.parse(createdAt) === Date.parse(attempt.mentionAddedAt)
    );
    frames.set(attempt.envelopeId, { event: event?.id ?? "", attempt });
  }
  return frames;
}

export function namesBySession(comments: readonly CommentRecord[]): Map<string, Set<string>> {
  const names = new Map<string, Set<string>>();
  for (const comment of comments) {
    const own = [comment.id, comment.askId ?? comment.id, ...framesOf(comment).keys()];
    for (const sessionId of sessionsOf(comment)) {
      const known = names.get(sessionId) ?? new Set<string>();
      for (const name of own) known.add(name);
      names.set(sessionId, known);
    }
  }
  return names;
}

function frameOf(card: Card, comment: CommentRecord, frames: Map<string, Frame>): Frame {
  const known = card.eventId === undefined ? undefined : frames.get(card.eventId);
  if (known !== undefined) return known;
  const type = card.type?.endsWith(".edited") === true ? "comment.edited" : "comment.created";
  const event = comment.events
    .filter((candidate) => candidate.type === type && Date.parse(candidate.createdAt) <= card.at)
    .at(-1);
  return { event: event?.id ?? card.eventId ?? "" };
}

class Pair {
  readonly attempts: readonly Attempt[];
  readonly copies: CommentRecord["events"];
  readonly cards: readonly FramedCard[];
  readonly sends: readonly (string | null)[];
  readonly standing: SessionStanding;
  readonly rules: boolean;

  constructor(
    readonly comment: CommentRecord,
    readonly sessionId: string,
    readonly session: StoredSession | undefined,
    private readonly input: WindowInput,
    private readonly frames: Map<string, Frame>,
    private readonly knownIds: ReadonlySet<string>
  ) {
    this.standing = input.lists.find(sessionId, session?.format);
    this.rules = input.after && this.standing.rules;
    this.attempts = comment.attempts.filter((attempt) => attemptSession(attempt) === sessionId);
    this.copies = comment.events.filter((event) =>
      event.publishedDestinations.some((subject) => subjectSession(subject) === sessionId)
    );
    this.cards = this.shownIn(session?.cards);
    this.sends = [
      ...this.copies.map((event) => event.publishedAt),
      ...this.attempts
        .filter(
          (attempt) =>
            !this.runsAsSideQuestion(attempt) &&
            attempt.withdrawnAt === null &&
            (attempt.state === "sent" || mayHaveLanded(attempt))
        )
        .map((attempt) => attempt.settledAt),
    ];
  }

  private shownIn(cards: readonly Card[] = []): FramedCard[] {
    return cards
      .filter(
        (card) =>
          !card.oneLine &&
          (card.type === undefined || SHOWS_A_COMMENT.includes(card.type)) &&
          (card.commentId === this.comment.id ||
            (card.eventId !== undefined && this.frames.has(card.eventId)))
      )
      .map((card) => ({ ...card, frame: frameOf(card, this.comment, this.frames) }))
      .sort((left, right) => left.at - right.at);
  }

  runsAsSideQuestion(attempt: Attempt): boolean {
    return (
      attempt.delivery === "btw" &&
      (!this.input.after || this.rules || isRetry(attempt) || attempt.replyId !== null)
    );
  }

  wasRefused(): boolean {
    return (
      this.attempts.some(
        (attempt) =>
          !this.runsAsSideQuestion(attempt) &&
          (attempt.withdrawnAt !== null || (attempt.state === "failed" && !mayHaveLanded(attempt)))
      ) ||
      this.comment.events.some((event) =>
        Object.keys(event.refusedDestinations).some(
          (subject) => subjectSession(subject) === this.sessionId
        )
      )
    );
  }

  private parentWasShown(version: string): boolean {
    const { session } = this;
    if (session?.parent == null || session.startedAt === null) return false;
    const forkedAt = Date.parse(session.startedAt);
    const parent = this.input.stored.get(session.parent);
    return this.shownIn(parent?.cards).some(
      (card) => card.frame.event === version && card.at < forkedAt
    );
  }

  private repeat(card: FramedCard, earlier: readonly FramedCard[]): Outcome {
    const { program } = this.standing;
    const { attempt } = card.frame;
    if (attempt !== undefined && isRetry(attempt)) {
      const unheard = this.attempts.some(
        (first) =>
          first.target === attempt.target &&
          first.attempt < attempt.attempt &&
          first.delivery === attempt.delivery &&
          (first.state === "queued" || mayHaveLanded(first))
      );
      const thatSendWasShown =
        earlier.some((shown) => shown.frame.attempt !== undefined) || this.copies.length === 0;
      return unheard && thatSendWasShown ? "case_5" : "retry";
    }
    if (earlier.some(({ frame }) => frame.attempt !== undefined && isRetry(frame.attempt))) {
      return "case_4";
    }
    const last = earlier.at(-1);
    if (last !== undefined && card.at - last.at > DELIVERY_DUPLICATE_WINDOW_MS) return "case_2";
    if (program !== "claude" && program !== "codex") return "other_repeat";
    return last === undefined ? "case_3" : "case_1";
  }

  private shown(cards: readonly FramedCard[]): Outcome {
    const versions = grouped(cards, (card) => card.frame.event);
    const repeats = [...versions.values()].flatMap((same) =>
      same.slice(1).map((card, index) => this.repeat(card, same.slice(0, index + 1)))
    );
    for (const [version, [first]] of versions) {
      if (first === undefined || (first.frame.attempt && isRetry(first.frame.attempt))) continue;
      if (this.parentWasShown(version)) repeats.push(this.repeat(first, []));
    }
    const found =
      repeats.find((outcome) => CASES.some((name) => name === outcome)) ??
      repeats.find((outcome) => outcome === "other_repeat");
    if (found !== undefined) {
      if (this.rules) return "rules_broken";
      return OURS.includes(this.standing.program) ? found : "other_repeat";
    }
    if (repeats.length > 0) return "retry";
    return versions.size > 1 ? "edit" : "shown_once";
  }

  private shownUnderAnotherId(cards: readonly Card[]): boolean {
    const { askId, authorId, createdAt, id } = this.comment;
    return cards.some(
      (card) =>
        card.commentId === id ||
        (askId !== null &&
          card.commentId === undefined &&
          card.askId === askId &&
          card.author === authorId &&
          card.at >= Date.parse(createdAt) &&
          card.eventId !== undefined &&
          !this.knownIds.has(card.eventId))
    );
  }

  private inTheProgramOf(other: StoredSession, laterAt: number | undefined): boolean {
    const { session } = this;
    return (
      session !== undefined &&
      other.id !== session.id &&
      other.format === session.format &&
      other.host === session.host &&
      other.cwd !== null &&
      other.cwd === session.cwd &&
      other.endedAt !== null &&
      (laterAt === undefined
        ? !this.input.lists.find(other.id, other.format).live
        : Date.parse(other.endedAt) <= laterAt)
    );
  }

  private lossCase(laterAt: number | undefined): Outcome {
    const { program } = this.standing;
    if (this.rules) return "rules_broken";
    const others = sessionsOf(this.comment).flatMap((id) => this.input.stored.get(id) ?? []);
    if (
      (program === "omp" || program === "claude") &&
      others.some(
        (other) => this.inTheProgramOf(other, laterAt) && this.shownIn(other.cards).length > 0
      )
    ) {
      return "case_6";
    }
    const roleReachedAnother = this.comment.attempts.some(
      (attempt) =>
        attempt.target.startsWith("role:") &&
        attempt.state === "sent" &&
        attempt.withdrawnAt === null &&
        ![undefined, this.sessionId].includes(attemptSession(attempt))
    );
    return this.copies.length > 0 && roleReachedAnother && OURS.includes(program)
      ? "case_7"
      : "loss";
  }

  private notShown(again: SecondRead | undefined, sentAt: readonly string[]): Outcome {
    const { session, standing } = this;
    if (session === undefined || again === undefined) return "no_transcript";
    if (this.shownUnderAnotherId(again.cards)) return "other_id";
    const turns = sentAt.map((time) =>
      turnAfter(again.conversation, Date.parse(time), session.openCallAt)
    );
    const last = turns.at(-1);
    const lastSentAt = sentAt.at(-1);
    if (last === undefined || lastSentAt === undefined) return "no_send_time";
    if (last.laterAt === undefined && last.open && standing.live) return "in_turn";
    if (last.nextRowAt === undefined) return "no_later_row";
    if (session.format === "claude" && turns.some((turn) => turn.sentInATurn)) {
      return "in_claude_turn";
    }
    if (last.nextRowAt - Date.parse(lastSentAt) > DELIVERY_DUPLICATE_WINDOW_MS) return "expired";
    if (last.laterAt === undefined && !standing.live) return "no_later_turn";
    return this.lossCase(last.laterAt);
  }

  judged(again: SecondRead | undefined): Judged {
    const cards = this.cards.length > 0 ? this.cards : this.shownIn(again?.cards);
    const sentAt = this.sends.includes(null)
      ? []
      : this.sends.filter((time) => time !== null).sort();
    return {
      commentId: this.comment.id,
      sessionId: this.sessionId,
      program: this.standing.program,
      list: this.standing.list,
      rulesLoadedSince: this.input.after && this.standing.rulesLoadedSince,
      cards: cards.length,
      sentAt: sentAt.at(-1) ?? null,
      outcome:
        cards.length > 0
          ? this.shown(cards)
          : this.sends.length === 0
            ? "refused"
            : this.notShown(again, sentAt),
    };
  }
}

export function pairsOf(input: WindowInput): WindowPairs {
  const releaseAt = Date.parse(input.releaseAt);
  const comments = input.after
    ? input.comments.map((comment) => afterRelease(comment, releaseAt))
    : input.comments;
  const framesByComment = new Map(comments.map((comment) => [comment, framesOf(comment)]));
  const knownIds = new Set([...framesByComment.values()].flatMap((frames) => [...frames.keys()]));
  const leftOut = { ownComment: 0, pendingOrQueued: 0, btw: 0 };
  const pairs: Pair[] = [];
  let sent = 0;
  for (const [comment, frames] of framesByComment) {
    const sessions = sessionsOf(comment);
    if (sessions.length > 0) sent += 1;
    for (const sessionId of sessions) {
      if (comment.authorKind === "session" && comment.authorId === sessionId) {
        leftOut.ownComment += 1;
        continue;
      }
      const session = input.stored.get(sessionId);
      const pair = new Pair(comment, sessionId, session, input, frames, knownIds);
      if (pair.sends.length === 0 && pair.cards.length === 0 && !pair.wasRefused()) {
        if (pair.attempts.some((attempt) => pair.runsAsSideQuestion(attempt))) leftOut.btw += 1;
        else leftOut.pendingOrQueued += 1;
        continue;
      }
      pairs.push(pair);
    }
  }
  return { comments: sent, leftOut, pairs };
}
