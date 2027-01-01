import { z } from "zod";
import { DIRECT_OUTCOMES } from "./direct-posts.ts";
import { OUTCOMES, type WindowReport } from "./report.ts";
import { LISTS, PROGRAMS, READS_COMMENTS } from "./session-lists.ts";

const Pair = z.strictObject({
  commentId: z.string(),
  sessionId: z.string(),
  program: z.enum(PROGRAMS),
  list: z.enum(LISTS),
  rulesLoadedSince: z.boolean(),
  cards: z.number(),
  sentAt: z.string().nullable(),
  outcome: z.enum(OUTCOMES),
});
const Post = z.strictObject({
  postId: z.string(),
  sessionId: z.string(),
  broadcast: z.boolean(),
  program: z.enum(PROGRAMS),
  plugin: z.string().nullable(),
  readsComments: z.enum(READS_COMMENTS),
  sentAt: z.string().nullable(),
  shown: z.number(),
  notCertain: z.boolean(),
  outcome: z.enum(DIRECT_OUTCOMES),
});
const Count: z.ZodType<WindowReport> = z.strictObject({
  window: z.strictObject({ from: z.string(), to: z.string() }),
  comments: z.number(),
  leftOut: z.strictObject({
    ownComment: z.number(),
    pendingOrQueued: z.number(),
    btw: z.number(),
  }),
  pairs: z.array(Pair),
  commentsRead: z.record(z.enum(PROGRAMS), z.number()),
  numbers: z.array(
    z.strictObject({
      outcome: z.enum(OUTCOMES),
      list: z.enum(LISTS),
      program: z.enum(PROGRAMS),
      pairs: z.number(),
      sessions: z.number(),
    })
  ),
  directPosts: z.strictObject({
    leftOut: z.strictObject({
      command: z.number(),
      withdrawn: z.number(),
      notSent: z.number(),
      btwAnswered: z.number(),
      btwNotAnswered: z.number(),
    }),
    posts: z.array(Post),
  }),
});
const Saved = z.object({ before: Count });

export function countBefore(text: string, releaseAt: string): WindowReport {
  const read = Saved.safeParse(JSON.parse(text));
  if (!read.success) {
    throw new Error("the file of --before holds no count of a day before the release");
  }
  const { before } = read.data;
  if (before.window.to > releaseAt) {
    throw new Error("the day that the file of --before counts is not before the release");
  }
  return before;
}
