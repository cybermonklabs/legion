import type { Card } from "./cards.ts";
import { type Attempt, attemptSession, type DirectPost } from "./dispatch-records.ts";
import { grouped } from "./grouped.ts";
import { type PersonTurn, personTurnsOf } from "./person-turns.ts";
import { namesBySession } from "./rule.ts";
import type { PluginAtSend, Program, SessionLists } from "./session-lists.ts";
import {
  readAgain,
  SESSIONS_AT_A_TIME,
  type SecondRead,
  type SessionHead,
  type TranscriptSource,
} from "./transcripts.ts";
import { notReadAfter, turnAfter } from "./turns.ts";

export const DIRECT_OUTCOMES = [
  "missed",
  "shown_twice",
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
  readonly outcome: DirectOutcome;
}

export interface DirectCount {
  readonly leftOut: {
    readonly command: number;
    readonly withdrawn: number;
    readonly notSent: number;
    readonly btw: number;
  };
  readonly posts: readonly JudgedPost[];
}

export interface DirectInput {
  readonly posts: readonly DirectPost[];
  readonly lists: SessionLists;
  readonly after: boolean;
}

interface SentPost extends PluginAtSend {
  readonly post: DirectPost;
  readonly sessionId: string;
  readonly sends: readonly Attempt[];
  readonly firstSentAt: number;
}

const SHOWS_A_POST = ["comment.created", "message.created", "message.answered"];
const CLOCKS_DIFFER_MS = 5_000;

function sentPosts({ posts, lists, after }: DirectInput): {
  readonly leftOut: DirectCount["leftOut"];
  readonly sent: readonly SentPost[];
} {
  const leftOut = { command: 0, withdrawn: 0, notSent: 0, btw: 0 };
  const sent: SentPost[] = [];
  for (const post of posts) {
    if (post.command) {
      leftOut.command += 1;
      continue;
    }
    for (const [sessionId, attempts] of grouped(
      post.attempts,
      (one) => attemptSession(one) ?? ""
    )) {
      const landed = attempts.filter(
        ({ state, withdrawnAt }) => state === "sent" && withdrawnAt === null
      );
      const [first] = landed;
      const last = landed.at(-1);
      if (first === undefined || last === undefined) {
        if (attempts.some(({ withdrawnAt }) => withdrawnAt !== null)) leftOut.withdrawn += 1;
        else leftOut.notSent += 1;
        continue;
      }
      const plugin = lists.pluginAt(sessionId, last.settledAt ?? last.createdAt);
      const sends = landed.filter(
        ({ attempt, delivery, replyId }) =>
          delivery !== "btw" ||
          (after && attempt === 1 && replyId === null && plugin.readsComments !== "yes")
      );
      if (sends.length === 0) leftOut.btw += 1;
      else {
        const firstSentAt = Date.parse(first.createdAt);
        sent.push({ post, sessionId, sends, firstSentAt, ...plugin });
      }
    }
  }
  return { leftOut, sent: sent.sort((left, right) => left.firstSentAt - right.firstSentAt) };
}

function timesShown(
  sent: readonly SentPost[],
  cards: readonly Card[],
  turns: readonly PersonTurn[]
): Map<SentPost, number> {
  const shown = new Map(
    sent.map((one) => {
      const names = namesBySession([one.post]).get(one.sessionId);
      const own = cards.filter(
        ({ commentId = "", eventId = "", oneLine, type }) =>
          !oneLine &&
          (type === undefined || SHOWS_A_POST.includes(type)) &&
          (names?.has(commentId) || names?.has(eventId))
      );
      return [one, own.length];
    })
  );
  for (const turn of turns) {
    const named = sent.filter(
      ({ firstSentAt, post }) =>
        turn.postId === post.id ||
        (turn.words === post.words && turn.at >= firstSentAt - CLOCKS_DIFFER_MS)
    );
    const post = named.filter((one) => shown.get(one) === 0).at(-1) ?? named.at(-1);
    if (post !== undefined) shown.set(post, (shown.get(post) ?? 0) + 1);
  }
  return shown;
}

function outcomeOf(
  { sends }: SentPost,
  shown: number,
  sentAt: readonly string[],
  read: SecondRead | undefined
): DirectOutcome {
  if (shown > sends.length) return "shown_twice";
  if (shown > 0) return "shown_once";
  if (read === undefined) return "no_transcript";
  const { conversation, session } = read;
  const turns = sentAt.map((time) => turnAfter(conversation, Date.parse(time), session.openCallAt));
  return (
    notReadAfter(turns, sentAt, session.format) ??
    (turns.at(-1)?.laterAt === undefined ? "no_later_turn" : "missed")
  );
}

async function readTurns(
  source: TranscriptSource,
  heads: readonly SessionHead[],
  sent: ReadonlyMap<string, readonly SentPost[]>,
  from: string
): Promise<Map<string, PersonTurn[]>> {
  const formats = new Map(heads.map(({ id, format }) => [id, format]));
  const turns = new Map<string, PersonTurn[]>(heads.map(({ id }) => [id, []]));
  for await (const row of source.prompts([...formats.keys()], from)) {
    const posts = sent.get(row.sessionId) ?? [];
    const own = personTurnsOf(formats.get(row.sessionId) ?? "", row).filter(({ postId, words }) =>
      posts.some(({ post }) => postId === post.id || words === post.words)
    );
    turns.get(row.sessionId)?.push(...own);
  }
  return turns;
}

export async function countDirectPosts(
  source: TranscriptSource,
  from: string,
  input: DirectInput
): Promise<DirectCount> {
  const { leftOut, sent } = sentPosts(input);
  const names = namesBySession(input.posts);
  const bySession = grouped(sent, ({ sessionId }) => sessionId);
  const heads = new Map((await source.heads([...bySession.keys()])).map((head) => [head.id, head]));
  const posts: JudgedPost[] = [];
  const ids = [...bySession.keys()];
  for (let start = 0; start < ids.length; start += SESSIONS_AT_A_TIME) {
    const group = ids.slice(start, start + SESSIONS_AT_A_TIME);
    const stored = group.flatMap((id) => heads.get(id) ?? []);
    const read = await readAgain(source, stored, names, from);
    const turns = await readTurns(source, stored, bySession, from);
    for (const sessionId of group) {
      const own = bySession.get(sessionId) ?? [];
      const second = read.get(sessionId);
      const shown = timesShown(own, second?.session.cards ?? [], turns.get(sessionId) ?? []);
      for (const one of own) {
        const settled = one.sends.map(({ settledAt }) => settledAt);
        const sentAt = settled.includes(null) ? [] : settled.filter((time) => time !== null).sort();
        const times = shown.get(one) ?? 0;
        posts.push({
          postId: one.post.id,
          sessionId,
          broadcast: one.post.broadcast,
          program: input.lists.find(sessionId, second?.session.format).program,
          plugin: one.plugin,
          readsComments: one.readsComments,
          sentAt: sentAt.at(-1) ?? null,
          shown: times,
          outcome: outcomeOf(one, times, sentAt, second),
        });
      }
    }
  }
  return { leftOut, posts };
}
