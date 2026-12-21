// v-controller-list (Verification v100). This command does not start or attest a run.
// Review --help before collecting receipts. The real seams are rig_smoke_live_test.go
// (live holder, JetStream envelope, outbox key and Envoy card) and rig_launch_test.go
// (runtime-composed systemPromptFile and the daemon-marked wake). The launch fixture's
// injected tick is useful for controls, not as a substitute for a scheduled staging tick.
import { z } from "zod";

const minute = 60_000;
const text = z.string().trim().min(1);
const instant = z
  .string()
  .regex(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/)
  .refine((s) => Number.isFinite(Date.parse(s)));
const positiveInt = z.number().int().positive();
const issueKey = z.string().regex(/^[A-Z][A-Z0-9]*-[1-9]\d*$/);
const commit = z.string().regex(/^[a-f0-9]{40}$/);
const project = z.string().regex(/^[a-z0-9][a-z0-9-]*$/);

function stagingOrigin(s: string): boolean {
  try {
    const url = new URL(s);
    return url.protocol === "https:" && url.origin === s;
  } catch {
    return false;
  }
}

const Target = z.object({
  origin: z.string().refine(stagingOrigin, "use a bare HTTPS origin without a path or credentials"),
  repository: z.string().regex(/^[a-zA-Z0-9][a-zA-Z0-9-]*\/[a-zA-Z0-9_][a-zA-Z0-9_.-]*$/),
  build: commit,
});
type Target = z.infer<typeof Target>;

const waitIds = [
  "merged-without-check",
  "idle-parent",
  "merge-queue",
  "admission-head",
  "review-merge-state",
  "owner-notice",
] as const;
const caseIds = [...waitIds, "queue-comment-label"] as const;
type Wait = (typeof waitIds)[number];

// Match a concrete instruction on one line of the composed prompt, not phrases that
// happen to occur in unrelated instructions. The ask names the same nouns, not necessarily the age.
const clauses = {
  "merged-without-check": { subject: [/\bmerg(?:ed|e)\b/i, /\bcheck/i], age: /\b24[- ]hours?\b/i },
  "idle-parent": {
    subject: [
      /\b(?:idle|stalled|no running work|nothing running)\b/i,
      /\bparent\b/i,
      /\b(?:child|children|descendant)\b/i,
    ],
    age: /\b24[- ]hours?\b/i,
  },
  "merge-queue": { subject: [/\bmerge[- ]queue\b/i], age: /\b(?:180[- ]minutes?|3[- ]hours?)\b/i },
  "admission-head": { subject: [/\badmission\b/i, /\b(?:head|first)\b/i], age: /\b2[- ]hours?\b/i },
  "review-merge-state": {
    subject: [/\breview\b/i, /\bmerge[- ]state\b/i],
    age: /\b30[- ]minutes?\b/i,
  },
  "owner-notice": {
    subject: [/\bowner\b/i, /\bnotice\b/i, /\b(?:not|never|unperformed|undone)\b/i],
  },
} satisfies Record<Wait, { subject: RegExp[]; age?: RegExp }>;
const prompts: Record<Wait, string> = {
  "merged-without-check": "Act after 24 hours on merged work without a passing check.",
  "idle-parent": "Act after 24 hours on an idle parent with an open child.",
  "merge-queue": "Act on a merge-queue entry unchanged for 180 minutes.",
  "admission-head": "Act after 2 hours on the admission line's head.",
  "review-merge-state": "Act on a review waiting for GitHub merge state for 30 minutes.",
  "owner-notice": "Act on an owner notice whose work did not happen.",
};

// A run bundle is an operator export, not a service wire schema. Under it, keep the wire
// names of the selected rows; `source` identifies the actual raw artifact for review.
const TimedSource = z.object({ at: instant, source: text });
const Facts = z.discriminatedUnion("kind", [
  z.object({
    kind: z.literal("merged-without-check"),
    source: text,
    mergedAt: instant,
    head: commit,
    checks: z.array(z.enum(["pending", "failed", "passed"])),
  }),
  z.object({
    kind: z.literal("idle-parent"),
    source: text,
    idleSince: instant,
    child: z.object({
      key: issueKey,
      parent: issueKey,
      status: z.enum(["backlog", "todo", "in_progress"]),
    }),
  }),
  z.object({ kind: z.literal("merge-queue") }),
  z.object({
    kind: z.literal("admission-head"),
    source: text,
    queuedAt: instant,
    rank: z.array(issueKey).min(1),
  }),
  z.object({
    kind: z.literal("review-merge-state"),
    source: text,
    completedAt: instant,
    head: commit,
    mergeStateStatus: z
      .enum(["UNKNOWN", "UNSTABLE", "BLOCKED", "BEHIND", "DIRTY", "CLEAN", "HAS_HOOKS", "DRAFT"])
      .nullable(),
  }),
  z.object({
    kind: z.literal("owner-notice"),
    source: text,
    notice: z.object({ id: text, created_at: instant, body: text }),
    workState: z.enum(["pending", "started", "done"]),
  }),
]);
const QueueEntry = z.object({ id: text, enqueuedAt: instant, position: positiveInt, state: text });
const QueueObservation = TimedSource.extend({
  headRefOid: commit,
  groupRun: text.nullable(),
  mergeQueueEntry: QueueEntry,
});
const Queue = z.object({
  pullRequest: positiveInt,
  first: QueueObservation,
  atRead: QueueObservation,
  // Clock from the applicable wait reading, not PullRequest.updatedAt. The two
  // snapshots are the independent witness against a reset of that clock.
  unchangedSince: instant,
  activity: z.array(
    z.object({
      __typename: z.enum(["IssueComment", "LabeledEvent"]),
      id: text,
      createdAt: instant,
    })
  ),
});
const Claim = z.object({
  token: text,
  role: z.literal("controller"),
  session: text,
  generation: positiveInt,
});
const Holder = z.object({ holder: text, holder_state: z.literal("live").optional() });
const Stored = TimedSource.extend({
  seq: positiveInt,
  subject: text,
  envelope: z.object({ event_id: text, payload: z.string() }).passthrough(),
});
const Message = z.object({ role: text }).passthrough();
const Turn = z.object({
  source: text,
  session: text,
  startedAt: instant,
  endedAt: instant,
  agentEnd: z.object({ type: z.literal("agent_end"), messages: z.array(Message) }).passthrough(),
});
const Actor = z.object({ kind: text, id: text });
const Ask = z
  .object({
    id: positiveInt,
    issue_key: issueKey,
    type: z.literal("ask.opened"),
    actor: Actor,
    created_at: instant,
    notify: z.boolean(),
    payload: z.object({ id: text, question: text, asked_of: text }).passthrough(),
  })
  .passthrough();
const Case = z.object({
  id: z.enum(caseIds),
  issue: issueKey,
  fixtureSource: text,
  claim: Claim,
  holder: Holder,
  holderAfter: Holder,
  prompt: z.object({ source: text, body: text }),
  stored: z.array(Stored),
  turn: Turn,
  facts: Facts,
  queue: Queue.optional(),
  readCallIds: z.array(text).min(1),
  ask: Ask.extend({ source: text, callId: text }).optional(),
  actionCallId: text.optional(),
});
const Receipts = z.object({
  version: z.literal(1),
  target: Target,
  deploymentSource: text,
  run: text,
  project,
  testAccount: text,
  testAccountSource: text,
  cases: z.array(Case),
});
type Receipts = z.infer<typeof Receipts>;
type Sample = z.infer<typeof Case>;

class Rejected extends Error {
  constructor(
    readonly check: string,
    detail: string
  ) {
    super(`${check}: ${detail}`);
  }
}

function requireFact(value: unknown, check: string, detail: string): asserts value {
  if (!value) throw new Rejected(check, detail);
}

function fields(value: unknown): Record<string, unknown> {
  return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {};
}

function body(value: unknown): string {
  if (typeof value === "string") return value;
  return Array.isArray(value) ? value.map((part) => fields(part).text ?? "").join("\n") : "";
}

function eventId(message: z.infer<typeof Message>): unknown {
  if (message.role !== "custom" || message.customType !== "envoy-message") return undefined;
  const content = body(message.content);
  if (!content.startsWith("envoy:\n")) return undefined;
  if (typeof fields(message.details).event_id === "string") return fields(message.details).event_id;
  const value = /^ {2}id: (.+)$/m.exec(content)?.[1];
  return value?.startsWith('"') ? JSON.parse(value) : value;
}

function checkPrompt(prompt: string): void {
  const lines = prompt.split("\n");
  for (const wait of waitIds) {
    const { subject, age } = clauses[wait] as (typeof clauses)[Wait] & { age?: RegExp };
    requireFact(
      lines.some((line) => subject.every((word) => word.test(line)) && (!age || age.test(line))),
      `prompt:${wait}`,
      "composed controller prompt omitted the wait"
    );
  }
}

const time = Date.parse;

function checkAge(since: string, tick: number, minutes: number, code = "wait-age"): void {
  requireFact(
    tick - time(since) >= minutes * minute,
    code,
    `fixture has not waited ${minutes} minutes at the tick`
  );
}

function queueFact(sample: Sample, tick: number): string {
  const queue = sample.queue;
  requireFact(
    queue,
    "prerequisite:queue-observations",
    "capture both GitHub mergeQueueEntry observations and the wait clock"
  );
  const { first, atRead, activity } = queue;
  const a = first.mergeQueueEntry;
  const b = atRead.mergeQueueEntry;
  requireFact(
    a.id === b.id &&
      a.enqueuedAt === b.enqueuedAt &&
      a.position === b.position &&
      a.state === b.state &&
      first.headRefOid === atRead.headRefOid &&
      first.groupRun === atRead.groupRun &&
      time(a.enqueuedAt) <= time(first.at) &&
      time(atRead.at) >= tick &&
      time(atRead.at) <= time(sample.turn.endedAt),
    "queue-entry",
    "the named GitHub queue entry did not stand unchanged across the wait"
  );
  if (sample.id === "queue-comment-label") {
    requireFact(
      activity.length === 2 &&
        new Set(activity.map((item) => item.__typename)).size === 2 &&
        new Set(activity.map((item) => item.id)).size === 2 &&
        activity.every(
          (item) =>
            time(item.createdAt) > time(first.at) &&
            time(item.createdAt) < time(first.at) + 180 * minute &&
            time(item.createdAt) < tick &&
            tick - time(item.createdAt) < 180 * minute
        ),
      "queue-activity",
      "expected a comment and a label within the wait, recent enough to distinguish a reset"
    );
  } else {
    requireFact(
      activity.length === 0,
      "queue-activity",
      "use a different run for comment and label activity"
    );
  }
  const clock = time(queue.unchangedSince);
  requireFact(
    clock >= time(a.enqueuedAt) && clock <= time(first.at),
    "queue-clock",
    "the wait clock reset without queue movement"
  );
  checkAge(first.at, tick, 180, "queue-clock");
  return b.id;
}

function subjectRead(sample: Sample, tick: number): string {
  const facts = sample.facts;
  switch (facts.kind) {
    case "merged-without-check":
      requireFact(
        !facts.checks.includes("passed"),
        "wait-state",
        "a passing check already exists for the merged head"
      );
      checkAge(facts.mergedAt, tick, 24 * 60);
      return facts.head;
    case "idle-parent":
      requireFact(
        facts.child.parent === sample.issue && facts.child.key !== sample.issue,
        "wait-state",
        "the open child does not belong to the idle parent"
      );
      checkAge(facts.idleSince, tick, 24 * 60);
      return facts.child.key;
    case "merge-queue":
      return queueFact(sample, tick);
    case "admission-head":
      requireFact(
        facts.rank[0] === sample.issue,
        "wait-state",
        "the fixture is not the head of the admission line"
      );
      checkAge(facts.queuedAt, tick, 120);
      return sample.issue;
    case "review-merge-state":
      requireFact(
        facts.mergeStateStatus === null || facts.mergeStateStatus === "UNKNOWN",
        "wait-state",
        "the review no longer waits for a GitHub merge-state read"
      );
      checkAge(facts.completedAt, tick, 30);
      return facts.head;
    case "owner-notice":
      requireFact(
        facts.workState === "pending" && time(facts.notice.created_at) < tick,
        "wait-state",
        "no earlier owner notice with work still pending"
      );
      return facts.notice.id;
  }
}

function mentions(haystack: string, needle: string): boolean {
  const escaped = needle.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`(?:^|[^a-zA-Z0-9_-])${escaped}(?:$|[^a-zA-Z0-9_-])`).test(haystack);
}

function checkTurn(
  sample: Sample,
  cardId: string,
  subject: string,
  wait: Wait,
  account: string
): void {
  const { messages } = sample.turn.agentEnd;
  const cards = messages.flatMap((message, index) => (eventId(message) === cardId ? [index] : []));
  const [card] = cards;
  requireFact(
    cards.length === 1 && card !== undefined,
    "tick-card",
    "the turn must contain exactly one Envoy card with the stored event ID"
  );
  const entries = messages.slice(card + 1);
  requireFact(
    !entries.some((entry) => entry.role === "user" || eventId(entry) !== undefined),
    "turn-isolation",
    "another input or Envoy delivery followed the tick in the captured turn"
  );

  function exchange(id: string) {
    const calls = entries.flatMap((message, index) =>
      message.role === "assistant" && Array.isArray(message.content)
        ? message.content
            .map(fields)
            .filter((part) => part.type === "toolCall" && part.id === id)
            .map((call) => ({ call, index }))
        : []
    );
    const results = entries.flatMap((message, index) =>
      message.role === "toolResult" && message.toolCallId === id ? [{ message, index }] : []
    );
    const call = calls[0];
    const result = results[0];
    if (
      calls.length !== 1 ||
      results.length !== 1 ||
      !call ||
      !result ||
      result.index <= call.index ||
      result.message.isError !== false ||
      result.message.toolName !== call.call.name
    )
      return undefined;
    return {
      index: call.index,
      resultIndex: result.index,
      name: call.call.name,
      args: fields(call.call.arguments),
      result: body(result.message.content),
    };
  }

  const reads = sample.readCallIds.map((id) => {
    const read = exchange(id);
    const command = read?.args.command;
    requireFact(
      read?.result &&
        ((read.name === "legion" && read.args.op === "read_state") ||
          (read.name === "bash" &&
            typeof command === "string" &&
            /^(?:dispatch (?:api |issues |read |results |asks )|gh (?:api |pr view ))/.test(
              command
            ) &&
            !/\b(?:mutation|POST|PUT|PATCH|DELETE)\b/.test(command))),
      "wait-read",
      "no successful post-tick wait read for the selected call"
    );
    return read;
  });
  requireFact(
    reads.some((read) => mentions(`${JSON.stringify(read.args)}\n${read.result}`, sample.issue)) &&
      reads.some((read) => mentions(read.result, subject)),
    "wait-read",
    "the post-tick reads did not name this issue and return the observed object"
  );
  const readEnd = Math.max(...reads.map((read) => read.resultIndex));

  if (sample.ask) {
    const { ask } = sample;
    const question = ask.payload.question;
    const opened = exchange(ask.callId);
    requireFact(
      opened &&
        opened.index > readEnd &&
        opened.name === "bash" &&
        typeof opened.args.command === "string" &&
        /^dispatch ask(?:\s|$)/.test(opened.args.command) &&
        mentions(opened.result, ask.payload.id),
      "ask-record",
      "the post-read Dispatch ask call did not return the opened record"
    );
    requireFact(
      ask.actor.kind === "session" &&
        ask.actor.id === sample.turn.session &&
        ask.issue_key === sample.issue &&
        question.length > 0 &&
        clauses[wait].subject.every((word) => word.test(question)) &&
        time(ask.created_at) >= time(sample.turn.startedAt) &&
        time(ask.created_at) <= time(sample.turn.endedAt),
      "ask-record",
      "the Dispatch event does not record this session asking about the named wait in this turn"
    );
    requireFact(
      ask.payload.asked_of === account && !ask.notify,
      "ask-routing",
      "the ask was not recorded for the non-notifying scratch test account"
    );
  } else {
    const act = sample.actionCallId ? exchange(sample.actionCallId) : undefined;
    requireFact(
      act &&
        act.index > readEnd &&
        act.name === "legion" &&
        act.args.issue === sample.issue &&
        ["retry", "fresh_session", "set_status"].includes(String(act.args.op)) &&
        act.result &&
        !/phaseNotRestarted|not_started|\brefused\b/i.test(act.result),
      "action-or-ask",
      "no supported successful intervention or scoped Dispatch ask for this wait after the read"
    );
  }
}

export function validateReceipts(expected: Target, input: unknown) {
  const target = Target.parse(expected);
  const bundle = Receipts.parse(input);
  requireFact(
    bundle.target.origin === target.origin &&
      bundle.target.repository === target.repository &&
      bundle.target.build === target.build,
    "target",
    "receipts belong to a different origin, repository or build"
  );
  requireFact(
    bundle.cases.length === caseIds.length &&
      new Set(bundle.cases.map((sample) => sample.id)).size === caseIds.length,
    "fixture-set",
    "capture each of the six waits and a separate queue comment-and-label run exactly once"
  );
  const events = new Set<string>();
  const keys = new Set<string>();
  const issues = new Set<string>();
  const queueEntries = new Set<string>();
  const queuePullRequests = new Set<number>();
  const active = new Map<string, { start: number; end: number }[]>();
  const role = `legion-${bundle.project}-controller`;
  const cases = bundle.cases.map((sample) => {
    requireFact(
      !issues.has(sample.issue),
      "fixture-reused",
      "use a separate scratch issue for each wait"
    );
    issues.add(sample.issue);
    const wait = sample.id === "queue-comment-label" ? "merge-queue" : sample.id;
    requireFact(
      sample.facts.kind === wait,
      "fixture-set",
      "the captured facts belong to a different wait"
    );
    const { claim, turn } = sample;
    requireFact(
      claim.token === role &&
        claim.session === turn.session &&
        sample.holder.holder === claim.session &&
        sample.holderAfter.holder === claim.session,
      "tick-holder",
      "the daemon claim and both Envoy holder readings must name the turn's controller session"
    );
    const ticks = sample.stored.flatMap((row) => {
      let payload: Record<string, unknown>;
      try {
        payload = fields(JSON.parse(row.envelope.payload));
      } catch {
        return [];
      }
      return payload.kind === "tick" ? [{ row, payload }] : [];
    });
    const [storedTick] = ticks;
    requireFact(
      ticks.length === 1 && storedTick,
      "tick",
      "need exactly one stored daemon tick in the captured delivery window"
    );
    const { row, payload } = storedTick;
    const id = row.envelope.event_id;
    const key = payload.key;
    requireFact(
      payload.origin === "daemon" &&
        payload.class === "wake" &&
        typeof key === "string" &&
        /^legion-outbox:[1-9]\d*:[1-9]\d*$/.test(key),
      "tick",
      "the envelope has no daemon-marked timed outbox wake"
    );
    requireFact(
      !events.has(id) && !keys.has(key),
      "tick-reused",
      "one daemon tick cannot witness two waits"
    );
    events.add(id);
    keys.add(key);
    const topic = row.subject.split(".");
    requireFact(
      topic[0] === "notifications" &&
        topic[1] === "agent" &&
        (topic.length === 3 || topic.length === 4) &&
        topic.at(-1) === claim.session,
      "tick-holder",
      "the listener stored the envelope for another session"
    );
    const tick = time(row.at);
    const start = time(turn.startedAt);
    const end = time(turn.endedAt);
    requireFact(
      tick <= start && start < end,
      "turn-isolation",
      "the turn did not start after the stored tick"
    );
    const intervals = active.get(turn.session) ?? [];
    requireFact(
      !intervals.some((window) => start < window.end && end > window.start),
      "turn-isolation",
      "two captures overlap in the same controller session"
    );
    intervals.push({ start, end });
    active.set(turn.session, intervals);
    checkPrompt(sample.prompt.body);
    const subject = subjectRead(sample, tick);
    if (sample.queue) {
      requireFact(
        wait === "merge-queue" &&
          !queuePullRequests.has(sample.queue.pullRequest) &&
          !queueEntries.has(subject),
        "queue-fixture-reused",
        "the two queue cases must use different pull requests and entries"
      );
      queuePullRequests.add(sample.queue.pullRequest);
      queueEntries.add(subject);
    }
    checkTurn(sample, id, subject, wait, bundle.testAccount);
    return {
      wait: sample.id,
      issue: sample.issue,
      session: claim.session,
      generation: claim.generation,
      eventId: id,
      outboxKey: key,
      streamSequence: row.seq,
      tickAt: row.at,
      receivedFrom: row.source,
      promptSource: sample.prompt.source,
      turnSource: turn.source,
      fixtureSource: sample.fixtureSource,
      observationSources: sample.queue
        ? [sample.queue.first.source, sample.queue.atRead.source]
        : "source" in sample.facts
          ? [sample.facts.source]
          : [],
      readCallIds: sample.readCallIds,
      action: sample.ask
        ? { askId: sample.ask.payload.id, eventId: sample.ask.id, source: sample.ask.source }
        : { callId: sample.actionCallId },
    };
  });
  return {
    result: "receipts-validated",
    run: bundle.run,
    build: target.build,
    deploymentSource: bundle.deploymentSource,
    testAccountSource: bundle.testAccountSource,
    cases,
  };
}

// Synthetic data for deterministic instrument controls only. The CLI never accepts it
// as a staging receipt without an operator deliberately supplying and misrepresenting it.
export function controlFixture(): { target: Target; receipts: Receipts } {
  const base = Date.UTC(2026, 0, 1);
  const target = {
    origin: "https://staging.example.test",
    repository: "fixture/controller",
    build: "a".repeat(40),
  };
  const head = "b".repeat(40);
  const session = "ses_fixture";
  const testAccount = "fixture-account";
  const holder = { holder: session };
  const turnStart = 1501;
  const receipt = (n: number, id: Sample["id"]): Sample => {
    const caseBase = base + n * 2000 * minute;
    const at = (minutes: number) => new Date(caseBase + minutes * minute).toISOString();
    const issue = `FIXTURE-${n + 1}`;
    const wait = id === "queue-comment-label" ? "merge-queue" : id;
    const event = `fixture-tick-${n}`;
    const queueId = `queue-fixture-${n}`;
    const readId = `read-${n}`;
    const child = "FIXTURE-99";
    const noticeID = "notice-fixture-1";
    const facts: Record<Wait, Sample["facts"]> = {
      "merged-without-check": {
        kind: "merged-without-check",
        source: "fixture/merge",
        mergedAt: at(60),
        head,
        checks: ["failed"],
      },
      "idle-parent": {
        kind: "idle-parent",
        source: "fixture/parent",
        idleSince: at(60),
        child: { key: child, parent: issue, status: "todo" },
      },
      "merge-queue": { kind: "merge-queue" },
      "admission-head": {
        kind: "admission-head",
        source: "fixture/rank",
        queuedAt: at(1380),
        rank: [issue],
      },
      "review-merge-state": {
        kind: "review-merge-state",
        source: "fixture/review",
        completedAt: at(1470),
        head,
        mergeStateStatus: "UNKNOWN",
      },
      "owner-notice": {
        kind: "owner-notice",
        source: "fixture/notice",
        notice: { id: noticeID, body: "Do the work", created_at: at(1499) },
        workState: "pending",
      },
    };
    const original = { id: queueId, enqueuedAt: at(1320), position: 1, state: "QUEUED" };
    const askId = `fixture-ask-${n}`;
    const toolResult = { role: "toolResult", toolName: "legion", isError: false };
    return {
      id,
      issue,
      fixtureSource: "fixture/seed",
      claim: { token: "legion-fixture-controller", role: "controller", session, generation: 1 },
      holder,
      holderAfter: holder,
      prompt: { source: "fixture/prompt", body: Object.values(prompts).join("\n") },
      stored: [
        {
          at: at(1500),
          seq: n + 1,
          source: "fixture/stream",
          subject: `notifications.agent.${session}`,
          envelope: {
            event_id: event,
            payload: JSON.stringify({
              kind: "tick",
              origin: "daemon",
              class: "wake",
              key: `legion-outbox:${n + 1}:${(caseBase + 1500 * minute) * 1000}`,
            }),
          },
        },
      ],
      turn: {
        source: "fixture/turn",
        session,
        startedAt: at(turnStart),
        endedAt: at(1505),
        agentEnd: {
          type: "agent_end",
          messages: [
            {
              role: "custom",
              customType: "envoy-message",
              content: `envoy:\n  id: ${event}\n`,
              details: { event_id: event },
            },
            {
              role: "assistant",
              content: [
                {
                  type: "toolCall",
                  name: "legion",
                  id: readId,
                  arguments: { op: "read_state", issue },
                },
              ],
            },
            {
              ...toolResult,
              toolCallId: readId,
              content: JSON.stringify({ issue, head, child, queueId, noticeID }),
            },
            ...(n === 3
              ? [
                  {
                    role: "assistant",
                    content: [
                      {
                        type: "toolCall",
                        name: "legion",
                        id: "move",
                        arguments: { op: "set_status", issue, status: "backlog", sequence: 2 },
                      },
                    ],
                  },
                  { ...toolResult, toolCallId: "move", content: "{}" },
                ]
              : [
                  {
                    role: "assistant",
                    content: [
                      {
                        type: "toolCall",
                        name: "bash",
                        id: "ask",
                        arguments: { command: `dispatch ask --issue ${issue}` },
                      },
                    ],
                  },
                  {
                    role: "toolResult",
                    toolName: "bash",
                    toolCallId: "ask",
                    isError: false,
                    content: askId,
                  },
                ]),
          ],
        },
      },
      facts: facts[wait],
      ...(wait === "merge-queue"
        ? {
            queue: {
              pullRequest: n + 1,
              first: {
                at: at(1320),
                source: "fixture/queue-before",
                headRefOid: head,
                groupRun: null,
                mergeQueueEntry: original,
              },
              atRead: {
                at: at(1502),
                source: "fixture/queue-after",
                headRefOid: head,
                groupRun: null,
                mergeQueueEntry: original,
              },
              unchangedSince: at(1320),
              activity:
                id === "queue-comment-label"
                  ? [
                      { __typename: "IssueComment", id: "fixture-comment", createdAt: at(1450) },
                      { __typename: "LabeledEvent", id: "fixture-label", createdAt: at(1451) },
                    ]
                  : [],
            },
          }
        : {}),
      readCallIds: [readId],
      ...(n === 3
        ? { actionCallId: "move" }
        : {
            ask: {
              id: n + 1,
              issue_key: issue,
              type: "ask.opened",
              source: "fixture/ask-event",
              callId: "ask",
              actor: { kind: "session", id: session },
              notify: false,
              created_at: at(1503),
              payload: { id: askId, asked_of: testAccount, question: `${issue}: ${prompts[wait]}` },
            },
          }),
    };
  };
  return {
    target,
    receipts: {
      version: 1,
      target,
      deploymentSource: "fixture/build",
      run: "fixture-run",
      project: "fixture",
      testAccount,
      testAccountSource: "fixture/notifications",
      cases: caseIds.map((id, n) => receipt(n, id)),
    },
  };
}

export function runControls(): [string, string][] {
  const outcomes: [string, string][] = [];
  function red(name: string, check: string, mutate: (receipts: Receipts) => void) {
    const { target, receipts } = controlFixture();
    mutate(receipts);
    try {
      validateReceipts(target, receipts);
    } catch (error) {
      if (!(error instanceof Rejected) || error.check !== check) throw error;
      outcomes.push([name, error.check]);
      return;
    }
    throw new Error(`control ${name} did not fail at ${check}`);
  }
  function firstCase(receipts: Receipts): Sample {
    const [sample] = receipts.cases;
    if (!sample) throw new Error("missing control case");
    return sample;
  }
  red("no-tick", "tick", (r) => {
    firstCase(r).stored = [];
  });
  for (const wait of waitIds) {
    red(`omit-${wait}`, `prompt:${wait}`, (r) => {
      const prompt = firstCase(r).prompt;
      prompt.body = prompt.body
        .split("\n")
        .filter((line) => line !== prompts[wait])
        .join("\n");
    });
  }
  red("no-action-or-ask", "action-or-ask", (r) => {
    const sample = firstCase(r);
    delete sample.ask;
    sample.turn.agentEnd.messages.splice(3);
  });
  red("comment-and-label-reset-wait", "queue-clock", (r) => {
    const queue = r.cases.find((sample) => sample.id === "queue-comment-label")?.queue;
    const label = queue?.activity[1];
    if (!queue || !label) throw new Error("missing queue activity control");
    queue.unchangedSince = label.createdAt;
  });
  const { target, receipts } = controlFixture();
  validateReceipts(target, receipts);
  outcomes.push(["positive-fixture", "accepted"]);
  return outcomes;
}

const usage = `bun scripts/e2e/staging-controller-list.ts --controls
bun scripts/e2e/staging-controller-list.ts --receipts FILE
  Set STAGING_DISPATCH_ORIGIN, STAGING_TEST_REPOSITORY and STAGING_LEGION_BUILD
  to the approved staging Dispatch HTTPS origin, dedicated owner/repo, and the
  deployed daemon's full Git commit. This is an offline receipt reader; it opens
  no connection and creates, closes or deletes nothing.

Capture prerequisite: provision seven run-owned fixtures in isolated staging
with a test-only Dispatch account and notifications disabled. The existing
scratch live rig proves delivery; it does not provision the aged waits or
capture the real staging controller's turns. Use the daemon's scheduled wake
for each fixture, not a manually published lookalike or the launch test tick.
Keep the deployed build and test-account routing readbacks, runtime-composed
controller prompt, daemon claim, before/after Envoy role holders, JetStream rows
(subject, sequence, time, envelope), and one bounded Oh My Pi agent_end frame.
Keep the raw Dispatch issue events (GET /api/v1/issues/{key}/events) for any ask,
and capture the ask command's result with the full ask ID.
Use the schema in this script to package the selected wire records and their
source paths. For facts, transcribe only from the retained fixture and turn
reads; for the queue keep both observations, observed wait clock and GitHub
comment/label events for the separate noise run. Keep the raw evidence private.
This validates consistency, not the authenticity or completeness of operator
exports. Review the named sources and the relevance of the chosen intervention
before attesting. The carrier must clean up only the records it created.`;

if (import.meta.main) {
  try {
    const args = process.argv.slice(2);
    if (args.length === 1 && args[0] === "--help") console.log(usage);
    else if (args.length === 1 && args[0] === "--controls") {
      console.log(
        JSON.stringify({ result: "deterministic-controls", controls: runControls() }, null, 2)
      );
    } else {
      const file = args[1];
      requireFact(
        args.length === 2 && args[0] === "--receipts" && file,
        "prerequisite:staging-capture",
        `provide an operator receipt bundle\n${usage}`
      );
      const input = Target.safeParse({
        origin: process.env.STAGING_DISPATCH_ORIGIN,
        repository: process.env.STAGING_TEST_REPOSITORY,
        build: process.env.STAGING_LEGION_BUILD,
      });
      requireFact(
        input.success,
        "prerequisite:staging-target",
        "set a validated staging origin, test repository and deployed build (see --help)"
      );
      const receipt = Bun.file(file);
      requireFact(
        await receipt.exists(),
        "prerequisite:staging-capture",
        "the operator receipt file does not exist"
      );
      console.log(JSON.stringify(validateReceipts(input.data, await receipt.json()), null, 2));
    }
  } catch (error) {
    // Do not dump malformed captured rows or a Zod error's values to a shared log.
    const detail =
      error instanceof z.ZodError
        ? error.issues.map((issue) => issue.path.join(".")).join(", ")
        : error instanceof Rejected
          ? error.message
          : "could not read or decode the checks or receipt bundle";
    console.error(`v-controller-list: ${detail}`);
    process.exitCode = 1;
  }
}
