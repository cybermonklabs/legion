import {
  DELIVERY_DUPLICATE_WINDOW_HOURS,
  DELIVERY_DUPLICATE_WINDOW_MS,
} from "../../../packages/contracts/src/dispatch-api-constants.ts";
import type { DirectCount } from "./direct-posts.ts";
import { directPostsReport } from "./direct-posts-report.ts";
import { grouped } from "./grouped.ts";
import { CASES, type Judged, type Outcome, UNSEEN, type WindowCount } from "./rule.ts";
import { LISTS, type List, PROGRAMS, type Program } from "./session-lists.ts";
import { PROGRAM_NAMES, table } from "./tables.ts";
import type { TimeWindow } from "./windows.ts";

export interface WindowReport extends WindowCount {
  readonly window: TimeWindow;
  readonly commentsRead: Readonly<Record<Program, number>>;
  readonly numbers: readonly {
    readonly outcome: Outcome;
    readonly list: List;
    readonly program: Program;
    readonly pairs: number;
    readonly sessions: number;
  }[];
  readonly directPosts: DirectCount;
}

export interface Report {
  readonly releaseAt: string;
  readonly countedAt: string;
  readonly listsReadAtCount: boolean;
  readonly after: WindowReport | null;
  readonly before: WindowReport;
}

const LABELS: Readonly<Record<Outcome, string>> = {
  case_1: "Case 1: a second card, and no other case",
  case_2: `Case 2: a second card after more than ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours`,
  case_3: "Case 3: a fork was shown what its parent was",
  case_4: "Case 4: the copy came after a Retry",
  case_5: "Case 5: a Retry after a mention that Dispatch did not hear of",
  case_6: "Case 6: another session of the program was shown it",
  case_7: "Case 7: the role's mention reached another session",
  loss: "Lost, and neither case 6 nor 7 by the records",
  expired: `Expired: no stored row for more than ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours after the send`,
  rules_broken: "A second or missing card with the rules loaded",
  edit: "No case: an edit",
  retry: "No case: a person's Retry",
  other_repeat: "No case: another repeat",
  other_id: "No loss: a card under another id",
  refused: "No loss: withheld or refused",
  shown_once: "Shown once",
  in_turn: "To read again when the turn ends",
  no_transcript: "Not seen: no stored transcript",
  no_send_time: "Not seen: no recorded time of the send",
  no_later_row: "Not seen: no stored row after the send",
  in_claude_turn: "Not seen: sent while a turn of Claude Code ran",
  no_later_turn: "Not seen: not live, and no later turn",
};
const OUTCOMES = Object.keys(LABELS).filter((name): name is Outcome => name in LABELS);
const LIST_NAMES: Readonly<Record<List, string>> = {
  attached: "On the attached list",
  without: "Listed without comment-once",
  with: "Listed with comment-once",
  none: "Not listed",
};
const REPEATS: readonly Outcome[] = [...CASES, "other_repeat"];

export function windowReport(
  window: TimeWindow,
  count: WindowCount,
  directPosts: DirectCount
): WindowReport {
  const groups = grouped(count.pairs, (pair) => [pair.outcome, pair.list, pair.program].join(" "));
  const read = (program: Program): number =>
    new Set(
      count.pairs
        .filter((pair) => pair.program === program && !isUnseen(pair))
        .map((pair) => pair.commentId)
    ).size;
  return {
    window,
    ...count,
    commentsRead: {
      omp: read("omp"),
      claude: read("claude"),
      codex: read("codex"),
      other: read("other"),
      unknown: read("unknown"),
    },
    numbers: [...groups.values()].flatMap((pairs) => {
      const [first] = pairs;
      if (first === undefined) return [];
      const { outcome, list, program } = first;
      const sessions = new Set(pairs.map((pair) => pair.sessionId)).size;
      return [{ outcome, list, program, pairs: pairs.length, sessions }];
    }),
    directPosts,
  };
}

function isUnseen(pair: Judged): boolean {
  return UNSEEN.some((outcome) => outcome === pair.outcome);
}

function isForNow(pair: Judged): boolean {
  if (pair.outcome === "rules_broken") return true;
  if (pair.program === "other" || pair.program === "unknown") return false;
  return (
    ["case_6", "case_7", "loss"].includes(pair.outcome) ||
    (pair.rulesLoadedSince && REPEATS.includes(pair.outcome))
  );
}

function sum(
  report: WindowReport,
  of: "pairs" | "sessions",
  where: { readonly outcome: Outcome; readonly list?: List; readonly program?: Program }
): number {
  return report.numbers
    .filter(
      (row) =>
        row.outcome === where.outcome &&
        (where.list === undefined || row.list === where.list) &&
        (where.program === undefined || row.program === where.program)
    )
    .reduce((total, row) => total + row[of], 0);
}

function pairTable(pairs: readonly Judged[]): string {
  return table(
    ["Finding", "Comment", "Session", "Program", "List", "Sent"],
    pairs.map((pair) => [
      pair.rulesLoadedSince ? `${LABELS[pair.outcome]} (rules loaded since)` : LABELS[pair.outcome],
      `\`${pair.commentId}\``,
      `\`${pair.sessionId}\``,
      PROGRAM_NAMES[pair.program],
      LIST_NAMES[pair.list],
      pair.sentAt ?? "Not recorded",
    ])
  );
}

function unseen(report: Report): string[] {
  const window = report.after ?? report.before;
  const byProgram = (outcome: Outcome): string => {
    const parts = PROGRAMS.map((program) => {
      const sessions = sum(window, "sessions", { outcome, program });
      return `${PROGRAM_NAMES[program]} ${sessions}`;
    });
    return `${sum(window, "sessions", { outcome })} (${parts.join(", ")})`;
  };
  const limits = [
    `Sessions whose transcript is not stored: ${byProgram("no_transcript")}.`,
    `Sessions with no card of a comment whose send has no recorded time: ${byProgram("no_send_time")}.`,
    `Sessions with no card and no stored row after the send: ${byProgram("no_later_row")}. The stored transcript can be behind, the session can have ended, or it can wait.`,
    `Sessions with no card of a comment that was sent while a turn of Claude Code ran: ${byProgram("in_claude_turn")}. Claude Code can show a card there in a form that the store does not hold.`,
    `Sessions with no card that are not live and had no later turn: ${byProgram("no_later_turn")}. Each can be case 7, or can have ended before its copy came.`,
    "Case 6 where the frame was the topic's, or one that a role's hand-over brought. Dispatch records no session for either, so there is no number.",
  ];
  if (
    report.after !== null &&
    Date.parse(report.countedAt) - Date.parse(report.releaseAt) <= DELIVERY_DUPLICATE_WINDOW_MS
  ) {
    limits.push(`Case 2, which needs ${DELIVERY_DUPLICATE_WINDOW_HOURS} hours after the release.`);
  }
  if (!report.listsReadAtCount) {
    limits.push(
      "Which sessions are live: no read of the hubs' lists at the time of the count was given, so a session that waits counts as not live."
    );
  }
  const since = new Set(
    window.pairs.filter((pair) => pair.rulesLoadedSince).map((pair) => pair.sessionId)
  ).size;
  if (since > 0) {
    limits.push(
      `When ${since} sessions of the attached list loaded the rules. Each repeat and each loss of theirs is in "Report at once".`
    );
  }
  return limits;
}

export function renderReport(report: Report): string {
  const { after, before } = report;
  const both = (number: (window: WindowReport) => number): string =>
    after === null ? `${number(before)}` : `${number(after)} / ${number(before)}`;
  const span = ({ window, comments }: WindowReport): string =>
    `${window.from} to ${window.to}, ${comments} comments sent to a session`;
  const lines = [
    "# Cases of an older plugin",
    "",
    `- Release: ${report.releaseAt}. Counted: ${report.countedAt}.`,
    ...(after === null ? [] : [`- After the release: ${span(after)}.`]),
    `- Before the release: ${span(before)}.`,
    "",
    after === null
      ? "Each number is a pair of a comment and a session."
      : "Each number is a pair of a comment and a session: after the release / before it.",
    "",
    table(
      ["Finding", ...PROGRAMS.map((program) => PROGRAM_NAMES[program]), "All"],
      [
        ...OUTCOMES.map((outcome) => [
          LABELS[outcome],
          ...PROGRAMS.map((program) =>
            both((window) => sum(window, "pairs", { outcome, program }))
          ),
          both((window) => sum(window, "pairs", { outcome })),
        ]),
        [
          "Comments read",
          ...PROGRAMS.map((program) => both((window) => window.commentsRead[program])),
          both(
            (window) =>
              new Set(window.pairs.filter((p) => !isUnseen(p)).map((p) => p.commentId)).size
          ),
        ],
      ]
    ),
    "",
    `Left out: the session's own comment ${both((window) => window.leftOut.ownComment)}, pending or queued ${both((window) => window.leftOut.pendingOrQueued)}, a \`btw\` with no card ${both((window) => window.leftOut.btw)}.`,
  ];
  if (after !== null) {
    lines.push(
      "",
      "## By plugin list, after the release",
      "",
      table(
        ["Finding", ...LISTS.map((list) => LIST_NAMES[list])],
        OUTCOMES.map((outcome) => [
          LABELS[outcome],
          ...LISTS.map((list) => sum(after, "pairs", { outcome, list })),
        ])
      )
    );
    for (const [title, pairs] of [
      ["Report at once", after.pairs.filter(isForNow)],
      ["Read again when the turn ends", after.pairs.filter((pair) => pair.outcome === "in_turn")],
      [
        "Read by hand: a card under another id",
        after.pairs.filter((pair) => pair.outcome === "other_id"),
      ],
    ] as const) {
      if (pairs.length > 0) lines.push("", `## ${title}`, "", pairTable(pairs));
    }
  }
  lines.push(
    ...directPostsReport({
      after: after === null ? null : after.directPosts,
      before: before.directPosts,
    }),
    "",
    "## What this report cannot see",
    "",
    "A case can have happened in each of these:",
    "",
    ...unseen(report).map((limit) => `- ${limit}`),
    ""
  );
  return lines.join("\n");
}
