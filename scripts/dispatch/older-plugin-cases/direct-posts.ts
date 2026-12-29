import type { Card } from "./cards.ts";
import { type Attempt, attemptSession, type DirectPost } from "./dispatch-records.ts";
import { grouped } from "./grouped.ts";
import type { PersonTurn } from "./person-turns.ts";
import { namesBySession } from "./rule.ts";
import type { PluginAtSend, Program, SessionLists } from "./session-lists.ts";
import {
  readAgain,
  readTurns,
  SESSIONS_AT_A_TIME,
  type SecondRead,
  type TranscriptSource,
} from "./transcripts.ts";
import { type ConversationRow, notReadAfter, turnAfter } from "./turns.ts";
import type { TimeWindow } from "./windows.ts";

export const DIRECT_OUTCOMES = [
  "missed",
  "same_words_later",
  "shown_twice",
  "same_words_again",
  "shown_once",
  "expired",
  "no_transcript",
  "no_send_time",
  "no_later_row",
  "in_claude_turn",
  "no_later_turn",
] as const;
export type DirectOutcome = (typeof DIRECT_OUTCOMES)[number];

export interface JudgedPost extends PluginAtSend {
  readonly postId: string;
  readonly sessionId: string;
  readonly broadcast: boolean;
  readonly program: Program;
  readonly sentAt: string | null;
  readonly shown: number;
  readonly notCertain: boolean;
  readonly outcome: DirectOutcome;
}

export interface DirectCount {
  readonly leftOut: {
    readonly command: number;
    readonly withdrawn: number;
    readonly notSent: number;
    readonly btwAnswered: number;
    readonly btwNotAnswered: number;
  };
  readonly posts: readonly JudgedPost[];
}

export interface DirectInput {
  readonly posts: readonly DirectPost[];
  readonly lists: SessionLists;
  readonly after: boolean;
}

interface Send extends PluginAtSend {
  readonly createdAt: number;
  readonly sentAt: string | null;
}

interface SentPost {
  readonly post: DirectPost;
  readonly sessionId: string;
  readonly sends: readonly [Send, ...Send[]];
  readonly nextSendAt: number;
}

const SHOWS_A_POST = ["comment.created", "message.created", "message.answered"];
const CLOCKS_DIFFER_MS = 5_000;
const WORST_FIRST: readonly PluginAtSend["readsComments"][] = ["yes", "unknown", "no"];

const wasSent = ({ state, withdrawnAt }: Attempt): boolean =>
  state === "sent" && withdrawnAt === null;

function sentPosts(
  { posts, lists, after }: DirectInput,
  { to }: TimeWindow
): {
  readonly leftOut: DirectCount["leftOut"];
  readonly sent: readonly SentPost[];
} {
  const leftOut = { command: 0, withdrawn: 0, notSent: 0, btwAnswered: 0, btwNotAnswered: 0 };
  const sent: SentPost[] = [];
  for (const post of posts) {
    if (post.command && !post.broadcast) {
      leftOut.command += 1;
      continue;
    }
    for (const [sessionId, all] of grouped(post.attempts, (one) => attemptSession(one) ?? "")) {
      const attempts = all.filter(({ createdAt }) => createdAt < to);
      if (attempts.length === 0) continue;
      const landed = attempts
        .filter(wasSent)
        .map((one) => ({ ...one, ...lists.pluginAt(sessionId, one.settledAt ?? one.createdAt) }));
      const [send, ...more] = landed
        .filter(
          ({ attempt, delivery, readsComments, replyId }) =>
            delivery !== "btw" ||
            (after && attempt === 1 && replyId === null && readsComments !== "yes")
        )
        .map(({ createdAt, plugin, readsComments, settledAt }) => ({
          plugin,
          readsComments,
          createdAt: Date.parse(createdAt),
          sentAt: settledAt,
        }));
      if (send !== undefined) {
        const later = all.filter((one) => one.createdAt >= to && wasSent(one));
        const nextSendAt = Math.min(...later.map(({ createdAt }) => Date.parse(createdAt)));
        sent.push({ post, sessionId, sends: [send, ...more], nextSendAt });
      } else if (landed.some(({ replyId }) => replyId !== null)) leftOut.btwAnswered += 1;
      else if (landed.length > 0) leftOut.btwNotAnswered += 1;
      else if (attempts.some(({ withdrawnAt }) => withdrawnAt !== null)) leftOut.withdrawn += 1;
      else leftOut.notSent += 1;
    }
  }
  sent.sort((left, right) => left.sends[0].createdAt - right.sends[0].createdAt);
  return { leftOut, sent };
}

function anotherTurnBegan(
  sends: SentPost["sends"],
  turnAt: number,
  conversation: readonly ConversationRow[]
): boolean {
  const sentAt = sends
    .map(({ createdAt, sentAt }) => (sentAt === null ? createdAt : Date.parse(sentAt)))
    .filter((time) => time <= turnAt + CLOCKS_DIFFER_MS);
  const earlier = conversation.filter((row) => Date.parse(row.at) < turnAt);
  return turnAfter(earlier, Math.max(sends[0].createdAt, ...sentAt), null).laterAt !== undefined;
}

interface TimesShown {
  readonly shown: number;
  readonly sameWordsLater: number;
}

function timesShown(
  sent: readonly SentPost[],
  cards: readonly Card[],
  turns: readonly PersonTurn[],
  conversation: readonly ConversationRow[]
): Map<SentPost, TimesShown> {
  const times = new Map(
    sent.map((one) => {
      const names = namesBySession([one.post]).get(one.sessionId);
      const own = cards.filter(
        ({ at, commentId = "", eventId = "", oneLine, type }) =>
          at < one.nextSendAt &&
          !oneLine &&
          (type === undefined || SHOWS_A_POST.includes(type)) &&
          (names?.has(commentId) || names?.has(eventId))
      );
      return [one, { shown: own.length, sameWordsLater: 0 }];
    })
  );
  for (const turn of turns) {
    const named = [...times].filter(
      ([{ nextSendAt, post, sends }]) =>
        turn.at < nextSendAt &&
        (turn.postId === post.id ||
          (!post.broadcast &&
            turn.words === post.words &&
            turn.at >= sends[0].createdAt - CLOCKS_DIFFER_MS))
    );
    const found =
      named.filter(([, { shown, sameWordsLater }]) => shown + sameWordsLater === 0).at(-1) ??
      named.at(-1);
    if (found === undefined) continue;
    const [post, counted] = found;
    if (turn.postId === undefined && anotherTurnBegan(post.sends, turn.at, conversation)) {
      counted.sameWordsLater += 1;
    } else counted.shown += 1;
  }
  return times;
}

interface Finding {
  readonly send: Send;
  readonly laterTurn: boolean;
  readonly outcome: DirectOutcome;
}

function notShown({ nextSendAt, sends }: SentPost, read: SecondRead | undefined): Finding {
  const afterSend = (send: Send): Finding => {
    const { sentAt } = send;
    if (read === undefined) return { send, laterTurn: false, outcome: "no_transcript" };
    if (sentAt === null) return { send, laterTurn: false, outcome: "no_send_time" };
    const { conversation, session } = read;
    const rows = conversation.filter((row) => Date.parse(row.at) < nextSendAt);
    const turn = turnAfter(rows, Date.parse(sentAt), session.openCallAt);
    const laterTurn = turn.laterAt !== undefined;
    const outcome =
      notReadAfter([turn], [sentAt], session.format) ?? (laterTurn ? "missed" : "no_later_turn");
    return { send, laterTurn, outcome };
  };
  const findings = sends.map(afterSend);
  const having = (outcome: DirectOutcome) => findings.filter((one) => one.outcome === outcome);
  const [missed] = having("missed").sort(
    (left, right) =>
      WORST_FIRST.indexOf(left.send.readsComments) - WORST_FIRST.indexOf(right.send.readsComments)
  );
  const found =
    having("in_claude_turn")[0] ??
    missed ??
    having("expired")[0] ??
    afterSend(sends.at(-1) ?? sends[0]);
  return { ...found, laterTurn: findings.some(({ laterTurn }) => laterTurn) };
}

function findingOf(
  post: SentPost,
  { shown, sameWordsLater }: TimesShown,
  read: SecondRead | undefined
): Finding {
  const { sends } = post;
  if (shown === 0) {
    const finding = notShown(post, read);
    return sameWordsLater === 0 ? finding : { ...finding, outcome: "same_words_later" };
  }
  const outcome =
    shown > sends.length
      ? "shown_twice"
      : shown + sameWordsLater > sends.length
        ? "same_words_again"
        : "shown_once";
  return { send: sends.at(-1) ?? sends[0], laterTurn: false, outcome };
}

const isNotCertain = ({ laterTurn, outcome }: Finding): boolean =>
  outcome === "same_words_later" ||
  outcome === "same_words_again" ||
  (laterTurn && (outcome === "in_claude_turn" || outcome === "expired"));

export async function countDirectPosts(
  source: TranscriptSource,
  window: TimeWindow,
  input: DirectInput
): Promise<DirectCount> {
  const { leftOut, sent } = sentPosts(input, window);
  const names = namesBySession(input.posts);
  const bySession = grouped(sent, ({ sessionId }) => sessionId);
  const idsAndDigests = new Map(
    [...bySession].map(([id, own]) => [
      id,
      new Set(own.flatMap(({ post }) => [post.id, post.words])),
    ])
  );
  const heads = new Map((await source.heads([...bySession.keys()])).map((head) => [head.id, head]));
  const posts: JudgedPost[] = [];
  const ids = [...bySession.keys()];
  for (let start = 0; start < ids.length; start += SESSIONS_AT_A_TIME) {
    const group = ids.slice(start, start + SESSIONS_AT_A_TIME);
    const stored = group.flatMap((id) => heads.get(id) ?? []);
    const read = await readAgain(source, stored, names, window.from);
    const turns = await readTurns(source, stored, idsAndDigests, window.from);
    for (const sessionId of group) {
      const second = read.get(sessionId);
      const times = timesShown(
        bySession.get(sessionId) ?? [],
        second?.session.cards ?? [],
        turns.get(sessionId) ?? [],
        second?.conversation ?? []
      );
      for (const [one, counted] of times) {
        const finding = findingOf(one, counted, second);
        const { plugin, readsComments, sentAt } = finding.send;
        posts.push({
          postId: one.post.id,
          sessionId,
          broadcast: one.post.broadcast,
          program: input.lists.programSeen(sessionId, second?.session.format),
          plugin,
          readsComments,
          sentAt,
          shown: counted.shown,
          notCertain: isNotCertain(finding),
          outcome: finding.outcome,
        });
      }
    }
  }
  return { leftOut, posts };
}
