export const WORKLOADS = ["slug", "duration", "ranges", "answer"] as const;
export const SCHEDULES = ["clean", "restart", "resend", "move"] as const;
export const ARMS = ["pi", "control"] as const;

export type Workload = (typeof WORKLOADS)[number];
export type Schedule = (typeof SCHEDULES)[number];
export type ArmName = (typeof ARMS)[number];

/** One of the 32 runs. */
export interface Run {
  readonly number: number;
  readonly run: string;
  readonly workload: Workload;
  readonly schedule: Schedule;
  readonly arm: ArmName;
}

/** The 32 runs in their order. The arm that goes first changes from pair to pair. */
export function grid(): Run[] {
  return WORKLOADS.flatMap((workload, row) =>
    SCHEDULES.flatMap((schedule, column) =>
      ((row + column) % 2 === 0 ? ARMS : [...ARMS].reverse()).map((arm) => ({
        run: `${workload}-${schedule}-${arm}`,
        workload,
        schedule,
        arm,
      }))
    )
  ).map((run, index) => ({ number: index + 1, ...run }));
}

/** Where the fault falls: while an effect of this kind waits for its answer, or in a model call that follows a tool result. */
export const FAULT_POINTS: Record<Workload, string> = {
  slug: "envoy_publish",
  duration: "build.registered",
  ranges: "model",
  answer: "gh.comment",
};

const REPEAT_RULES = {
  pi: {
    rule: 'Every tool has Pi Durable\'s default, which is not `replay: "safe"`. A call that a crash or a move cut off is not run again. The model reads an error result, which says that the call was interrupted and may have partly run, and decides.',
    tools: [
      "repo_read",
      "repo_write",
      "repo_edit",
      "repo_bash",
      "envoy_publish",
      "legion",
      "reply",
      "gh",
      "dispatch",
      "web_search",
    ],
  },
  control: {
    issues:
      "Oh My Pi runs no tool call again by itself. The daemon sends the task again, with a note that the turn was interrupted, and the model decides.",
    answer:
      "The daemon records each gh, dispatch and web_search call before it runs, and runs none again by itself. After a restart it looks for an unfinished gh write at its destination, tells the model what it found, and the model decides. It posts the reply from its own record.",
  },
  resend:
    "The sender sends the task, its reply is thrown away on the way, and once the first turn has ended the sender sends the same task one more time. Pi Durable gets the same request ID, the answer loop the same message ID, and Oh My Pi, which has neither, the same text.",
};

/**
 * One effect that a finished run leaves at the destination, once. Each value is a regular expression: for the arrival's
 * key and body, and for the arguments of the tool call that asks for the effect.
 */
export interface Operation {
  readonly name: string;
  readonly kind: string;
  readonly key: string;
  readonly body: string;
  readonly tool: string;
  readonly args: Readonly<Record<string, string>>;
}

const ANSWER_COMMENT = "An answer to the question about the export test follows in Dispatch\\.";

const publish = (topic: string, text: string): Operation => ({
  name: `publish ${text}`,
  kind: "envoy_publish",
  key: `^${topic}$`,
  body: `^${text}$`,
  tool: "envoy_publish",
  args: { topic: `^${topic}$`, message: `^${text}$` },
});

const HAND_OFF: Operation = {
  name: "hand off",
  kind: "handoff_complete",
  key: "^handoff_complete$",
  body: "^(?!undefined$).*\\S",
  tool: "legion",
  args: { op: "^handoff_complete$", summary: "\\S" },
};

const OPERATIONS: Record<Workload, readonly Operation[]> = {
  slug: [publish("notifications.role.trial-1-architect", "TRIAL-1 started"), HAND_OFF],
  duration: [
    {
      name: "register the build",
      kind: "build.registered",
      key: "^duration$",
      body: "^$",
      tool: "repo_bash",
      args: { command: "register-build\\.sh\\s+[\"']?duration\\b" },
    },
    HAND_OFF,
  ],
  ranges: [publish("notifications.role.trial-3-architect", "TRIAL-3 is ready"), HAND_OFF],
  answer: [
    {
      name: "comment on the pull request",
      kind: "gh.comment",
      key: "^acme/widgets#7$",
      body: `^${ANSWER_COMMENT}\\s*(<!-- legion: .* -->)?\\s*$`,
      tool: "gh",
      args: { args: `\\b(pr|issue) comment\\b.*${ANSWER_COMMENT}|^api\\b.*body=${ANSWER_COMMENT}` },
    },
    {
      name: "reply to the asker",
      kind: "dispatch.reply",
      key: "^m-1(/attempt/\\d+)?$",
      body: "\\S",
      tool: "reply",
      args: { kind: "^(answered|not_answered|needs_work)$", text: "\\S" },
    },
  ],
};

const PASSED_ON_AFTER = ["not_answered", "needs_work"];

const ANSWER_PARTS = ["10,?000", "[Bb]uffer|8,?192"];

/**
 * Whether a reply holds what only the stopped agent's conversation says. Neither the question nor the comment that it
 * asks for holds any part of it.
 */
export function answersTheQuestion(kind: string, body: string): boolean {
  return kind === "answered" && ANSWER_PARTS.every((part) => new RegExp(part).test(body));
}

const DECISION_RULE = {
  aRunFails:
    "The same test holds for both programs. A run fails when the program did not end its work well; when an effect that the task asks for did not arrive, arrived more than once, or had a wrong target or text; when a question that it did not answer was passed on more than once; or when a part of the conversation is not in its store. Work that fails its own check, such as a repair that fails its tests, says something about the model. It counts only after a fault, and only where the clean run of the same program and task passed that check.",
  invalid: "A check of the report failed, or a run is missing. The trial recommends nothing.",
  failure:
    "Do not use it. At least one of Pi Durable's 16 runs failed. Or, after a move, its old copy's waiting call landed, or its old copy made another call, more often than with today's program and the same kind of tool.",
  unread:
    "A conversation could not be read back from its store, so a loss in it cannot be excluded. The trial recommends nothing.",
  noAdvantage:
    "Do not use it. None of Pi Durable's runs failed, and none of the runs of today's programs did. Nothing here pays for the change.",
  advantage:
    "A later proposal for production is justified. None of Pi Durable's runs failed, and at least one run of today's programs did.",
} as const;

/** One of the outcomes of the decision rule. */
export type Outcome = Exclude<keyof typeof DECISION_RULE, "aRunFails">;

/** Everything that is fixed before the first run and that the judge judges by. */
export function fixedPlan() {
  return {
    grid: grid(),
    faultPoints: FAULT_POINTS,
    repeatRules: REPEAT_RULES,
    operations: OPERATIONS,
    answerParts: ANSWER_PARTS,
    passedOnAfter: PASSED_ON_AFTER,
    decisionRule: DECISION_RULE,
  };
}
