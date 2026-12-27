import type { Card } from "./cards.ts";
import type { Attempt, CommentRecord } from "./dispatch-records.ts";
import { grouped } from "./grouped.ts";
import type { List, Program, SessionLists, SessionStanding } from "./session-lists.ts";
import { type ConversationRow, turnAfter } from "./turns.ts";

/** The seven cases that a person accepted on an older plugin. */
export const CASES = [
  "case_1",
  "case_2",
  "case_3",
  "case_4",
  "case_5",
  "case_6",
  "case_7",
] as const;
/** One of the seven cases. */
export type Case = (typeof CASES)[number];

/** The outcomes that say why the count cannot judge a pair. */
export const UNSEEN = ["no_transcript", "behind", "no_later_turn"] as const;

/**
 * What the count finds for a comment and a session. `loss` is a real loss that meets the conditions
 * of neither case 6 nor case 7 in the records. `in_turn` is to be read again when the turn ends.
 */
export type Outcome =
  | Case
  | (typeof UNSEEN)[number]
  | "shown_once"
  | "edit"
  | "retry"
  | "other_repeat"
  | "loss"
  | "rules_broken"
  | "other_id"
  | "refused"
  | "in_turn";

/** One session's stored transcript. */
export interface StoredSession {
  readonly id: string;
  readonly host: string;
  readonly cwd: string | null;
  readonly format: string;
  readonly parent: string | null;
  readonly startedAt: string | null;
  readonly endedAt: string | null;
  /** When the store last loaded the session's host. */
  readonly loadedAt: string | null;
  /** The start of the last tool call that has no end. */
  readonly openCallAt: string | null;
  readonly cards: readonly Card[];
  readonly conversation: readonly ConversationRow[];
}

/** The finding for one comment and one session that Dispatch records it as sent to. */
export interface Judged {
  readonly commentId: string;
  readonly sessionId: string;
  readonly program: Program;
  readonly list: List;
  readonly rulesLoadedSince: boolean;
  readonly cards: number;
  readonly sentAt: string;
  readonly outcome: Outcome;
}

/** The pairs of one window, and the number of those that the rule leaves out. */
export interface WindowCount {
  readonly comments: number;
  readonly leftOut: {
    readonly ownComment: number;
    readonly pendingOrQueued: number;
    readonly btw: number;
  };
  readonly pairs: readonly Judged[];
}

/** What `judgeWindow` reads. */
export interface WindowInput {
  readonly comments: readonly CommentRecord[];
  readonly stored: ReadonlyMap<string, StoredSession>;
  readonly lists: SessionLists;
  readonly releaseAt: string;
  /** Whether the window is after the release. */
  readonly after: boolean;
}

interface Frame {
  readonly event: string;
  readonly attempt?: Attempt;
}
type FramedCard = Card & { readonly frame: Frame };

const HOUR_MS = 60 * 60 * 1000;
const FORGOTTEN_AFTER_MS = 72 * HOUR_MS;
const HANDED_OVER_WITHIN_MS = 60 * 1000;
const AGENT_SUBJECT = "notifications.agent.";
const MAY_HAVE_LANDED = "may already have been delivered";
const OURS: readonly Program[] = ["omp", "claude", "codex"];
const SHOWS_A_COMMENT = ["comment.created", "comment.edited", "message.created", "message.edited"];

const isRetry = (attempt: Attempt): boolean =>
  attempt.attempt > 1 || attempt.requestedByKind !== null;

const mayHaveLanded = (attempt: Attempt): boolean =>
  attempt.state === "failed" && attempt.error?.includes(MAY_HAVE_LANDED) === true;

function subjectSession(subject: string): string | undefined {
  if (!subject.startsWith(AGENT_SUBJECT)) return undefined;
  return subject.slice(AGENT_SUBJECT.length).split(".").at(-1);
}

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

/** Each session that Dispatch records the comment as sent to. */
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
    this.cards = this.shownIn(session);
  }

  shownIn(session: StoredSession | undefined): FramedCard[] {
    return (session?.cards ?? [])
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

  sentAt(): number[] {
    const sent = this.attempts.filter(
      (attempt) =>
        !this.runsAsSideQuestion(attempt) &&
        attempt.withdrawnAt === null &&
        (attempt.state === "sent" || mayHaveLanded(attempt))
    );
    return [
      ...this.copies.map((event) => Date.parse(event.publishedAt ?? event.createdAt)),
      ...sent.map((attempt) => Date.parse(attempt.createdAt)),
    ].sort((left, right) => left - right);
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

  private parentWasShown(): boolean {
    const { session } = this;
    if (session?.parent == null || session.startedAt === null) return false;
    const forkedAt = Date.parse(session.startedAt);
    const parent = this.input.stored.get(session.parent);
    return this.shownIn(parent).some((card) => card.at < forkedAt);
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
    if (last !== undefined && card.at - last.at > FORGOTTEN_AFTER_MS) return "case_2";
    if (program !== "claude" && program !== "codex") return "other_repeat";
    return last === undefined ? "case_3" : "case_1";
  }

  shown(): Outcome {
    const versions = grouped(this.cards, (card) => card.frame.event);
    const repeats = [...versions.values()].flatMap((cards) =>
      cards.slice(1).map((card, index) => this.repeat(card, cards.slice(0, index + 1)))
    );
    const [first] = this.cards;
    const { attempt } = first?.frame ?? {};
    if (first !== undefined && !(attempt && isRetry(attempt)) && this.parentWasShown()) {
      repeats.push(this.repeat(first, []));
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

  private shownUnderAnotherId(): boolean {
    const { askId, authorId, createdAt, id } = this.comment;
    return (this.session?.cards ?? []).some(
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
      others.some((other) => this.inTheProgramOf(other, laterAt) && this.shownIn(other).length > 0)
    ) {
      return "case_6";
    }
    const roleWentElsewhere = this.comment.attempts.some(
      (attempt) =>
        attempt.target.startsWith("role:") &&
        ![undefined, this.sessionId].includes(attemptSession(attempt))
    );
    return this.copies.length > 0 && roleWentElsewhere && OURS.includes(program)
      ? "case_7"
      : "loss";
  }

  notShown(sentAt: number): Outcome {
    const { session, standing } = this;
    if (session === undefined) return "no_transcript";
    if (this.shownUnderAnotherId()) return "other_id";
    const { laterAt, open } = turnAfter(session.conversation, sentAt, session.openCallAt);
    if (laterAt !== undefined) return this.lossCase(laterAt);
    if (
      session.loadedAt === null ||
      Date.parse(session.loadedAt) < sentAt + HANDED_OVER_WITHIN_MS
    ) {
      return "behind";
    }
    if (!standing.live) return "no_later_turn";
    return open ? "in_turn" : this.lossCase(undefined);
  }
}

/** Judges each comment of a window for each session that Dispatch records it as sent to. */
export function judgeWindow(input: WindowInput): WindowCount {
  const releaseAt = Date.parse(input.releaseAt);
  const comments = input.after
    ? input.comments.map((comment) => afterRelease(comment, releaseAt))
    : input.comments;
  const framesByComment = new Map(comments.map((comment) => [comment, framesOf(comment)]));
  const knownIds = new Set([...framesByComment.values()].flatMap((frames) => [...frames.keys()]));
  const leftOut = { ownComment: 0, pendingOrQueued: 0, btw: 0 };
  const pairs: Judged[] = [];
  for (const [comment, frames] of framesByComment) {
    for (const sessionId of sessionsOf(comment)) {
      if (comment.authorKind === "session" && comment.authorId === sessionId) {
        leftOut.ownComment += 1;
        continue;
      }
      const session = input.stored.get(sessionId);
      const pair = new Pair(comment, sessionId, session, input, frames, knownIds);
      const [sentAt] = pair.sentAt();
      if (sentAt === undefined && pair.cards.length === 0 && !pair.wasRefused()) {
        if (pair.attempts.some((attempt) => pair.runsAsSideQuestion(attempt))) leftOut.btw += 1;
        else leftOut.pendingOrQueued += 1;
        continue;
      }
      const outcome =
        pair.cards.length > 0
          ? pair.shown()
          : sentAt === undefined
            ? "refused"
            : pair.notShown(sentAt);
      pairs.push({
        commentId: comment.id,
        sessionId,
        program: pair.standing.program,
        list: pair.standing.list,
        rulesLoadedSince: input.after && pair.standing.rulesLoadedSince,
        cards: pair.cards.length,
        sentAt: new Date(sentAt ?? Date.parse(comment.createdAt)).toISOString(),
        outcome,
      });
    }
  }
  return { comments: comments.length, leftOut, pairs };
}
