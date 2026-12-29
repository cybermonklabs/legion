import { DELIVERY_DUPLICATE_WINDOW_HOURS } from "../../../packages/contracts/src/dispatch-api-constants.ts";
import {
  DIRECT_OUTCOMES,
  type DirectCount,
  type DirectOutcome,
  type JudgedPost,
} from "./direct-posts.ts";
import { PROGRAMS, READS_COMMENTS } from "./session-lists.ts";
import { PROGRAM_NAMES, table } from "./tables.ts";

export interface DirectPosts {
  readonly after: DirectCount | null;
  readonly before: DirectCount;
}

const LABELS: Readonly<Record<DirectOutcome, string>> = {
  missed: "Missed",
  same_words_later: "Perhaps missed: only the same words came, after another turn began",
  shown_twice: "Shown twice",
  same_words_again: "Perhaps shown twice: the same words came again, after another turn began",
  shown_once: "Shown once",
  expired: `Expired: no stored row for more than ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours after the send`,
  no_transcript: "Not seen: no stored transcript",
  no_send_time: "Not seen: no recorded time of the send",
  no_later_row: "Not seen: no stored row after the send",
  in_claude_turn: "Not seen: sent while a turn of Claude Code ran",
  no_later_turn: "Not seen: no later turn",
};
const PLUGIN_NAMES: Readonly<Record<JudgedPost["readsComments"], string>> = {
  yes: "Reads comments",
  no: "Older plugin",
  unknown: "Plugin not known",
};

function postTable(posts: readonly JudgedPost[]): string {
  if (posts.length === 0) return "None.";
  return table(
    ["Finding", "Post", "Kind", "Session", "Program", "Plugin before the send", "Sent", "Shown"],
    posts.map((post) => [
      LABELS[post.outcome],
      `\`${post.postId}\``,
      post.broadcast ? "Broadcast copy" : "Direct post",
      `\`${post.sessionId}\``,
      PROGRAM_NAMES[post.program],
      post.plugin === null ? "Not listed before the send" : post.plugin || "Listed with no name",
      post.sentAt ?? "Not recorded",
      post.shown,
    ])
  );
}

export function directPostsReport({ after, before }: DirectPosts): string[] {
  const both = (number: (count: DirectCount) => number): string =>
    after === null ? `${number(before)}` : `${number(after)} / ${number(before)}`;
  const numbers = (columns: readonly ((post: JudgedPost) => boolean)[]) =>
    DIRECT_OUTCOMES.map((outcome) => [
      LABELS[outcome],
      ...columns.map((isIn) =>
        both(({ posts }) => posts.filter((post) => post.outcome === outcome && isIn(post)).length)
      ),
    ]);
  const { posts } = after ?? before;
  const found = (outcome: DirectOutcome) => posts.filter((post) => post.outcome === outcome);
  const missed = (reads: JudgedPost["readsComments"]) =>
    postTable(found("missed").filter((post) => post.readsComments === reads));
  return [
    "",
    "## Direct posts and broadcast copies",
    "",
    `Posts sent to a session: ${both((count) => count.posts.length)}. None of them is in the numbers of comments above.`,
    "",
    table(
      ["Finding", ...PROGRAMS.map((program) => PROGRAM_NAMES[program]), "All"],
      numbers([
        ...PROGRAMS.map((program) => (post: JudgedPost) => post.program === program),
        () => true,
      ])
    ),
    "",
    table(
      ["Finding", ...READS_COMMENTS.map((reads) => PLUGIN_NAMES[reads])],
      numbers(READS_COMMENTS.map((reads) => (post: JudgedPost) => post.readsComments === reads))
    ),
    "",
    `Left out: a typed command ${both(({ leftOut }) => leftOut.command)}, withdrawn by a Stop ${both(({ leftOut }) => leftOut.withdrawn)}, pending, queued or failed ${both(({ leftOut }) => leftOut.notSent)}, a \`btw\` with an answer ${both(({ leftOut }) => leftOut.btwAnswered)}, with none ${both(({ leftOut }) => leftOut.btwNotAnswered)}.`,
    "",
    "### Missed on a plugin that reads comments: each one is a fault",
    "",
    missed("yes"),
    "",
    "### Missed on an older plugin: only counted",
    "",
    missed("no"),
    "",
    "### Missed, plugin not known: read each by hand",
    "",
    missed("unknown"),
    "",
    "### Not certain: read each by hand",
    "",
    postTable(posts.filter((post) => post.notCertain)),
    "",
    "### Shown twice",
    "",
    postTable(found("shown_twice")),
  ];
}
