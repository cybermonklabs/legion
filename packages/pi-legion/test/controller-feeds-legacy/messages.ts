import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import type { LegacyScenario, LegacyStep, RecordedSend } from "../controller-feeds-legacy-support";
import { conversation } from "../controller-start-omp-support";

type Sender = "person" | "agent";
type Kind = "comments" | "messages";

interface Address {
  readonly label: string;
  readonly sender: Sender;
  readonly kind: Kind;
  readonly target: (scenario: LegacyScenario) => string;
  readonly write: (scenario: LegacyScenario, words: string) => Promise<unknown>;
}

const AttemptSchema = z.looseObject({
  attempt: z.number(),
  state: z.string(),
  session_id: z.string().nullable(),
  target: z.string().optional(),
  error: z.string().nullable().optional(),
});

const PostSchema = z.looseObject({
  id: z.string(),
  author: z.looseObject({
    kind: z.string(),
    id: z.string(),
    act: z.looseObject({ session: z.string() }).optional(),
  }),
  target: z.string().nullish(),
  deliveries: z.array(AttemptSchema),
});
type Post = z.infer<typeof PostSchema>;

const PostReadSchema = z.union([
  z.looseObject({ comment: PostSchema }).transform((read) => read.comment),
  z.looseObject({ message: PostSchema }).transform((read) => read.message),
]);

const BroadcastSchema = z.looseObject({
  id: z.string(),
  recipients: z.array(z.looseObject({ session_id: z.string(), message: PostSchema })),
});

const text = (value: unknown): string => (typeof value === "string" ? value : "");

function send(
  scenario: LegacyScenario,
  sender: Sender,
  route: string,
  body: Record<string, unknown>
): Promise<unknown> {
  if (sender === "person") return scenario.live.asPerson("POST", route, body);
  return scenario.asArchitect("POST", route, {
    ...body,
    ...(route.startsWith("/api/v1/issues/")
      ? { actor: { kind: "session", id: scenario.architect } }
      : {}),
  });
}

function authoredBy(post: Post): string {
  if (post.author.kind === "session") return `session ${post.author.id}`;
  if (post.author.act !== undefined) return `session ${post.author.act.session}`;
  return `${post.author.kind} ${post.author.id}`;
}

function expectedAuthor(scenario: LegacyScenario, sender: Sender): string {
  return sender === "person" ? "user alice" : `session ${scenario.architect}`;
}

function sendsOf(scenario: LegacyScenario, post: string): RecordedSend[] {
  return scenario.sends.filter((each) => text(each.body.idempotency_key).startsWith(`${post}:`));
}

async function settledPost(scenario: LegacyScenario, kind: Kind, id: string): Promise<Post> {
  return await until(`Dispatch to settle each delivery of ${kind} ${id}`, async () => {
    const read = PostReadSchema.parse(await scenario.live.asPerson("GET", `/api/v1/${kind}/${id}`));
    return read.deliveries.every((each) => each.state !== "pending") ? read : undefined;
  });
}

async function readOnce(
  scenario: LegacyScenario,
  said: string[],
  label: string,
  sender: Sender,
  kind: Kind,
  target: string,
  written: Post,
  words: string
): Promise<void> {
  const { session, controller } = scenario;
  const post = `${label} ${written.id}`;
  said.push(words);
  scenario.record(label, written.id);
  expect(
    `${post}: by ${authoredBy(written)}, attempts when written ${written.deliveries.length}`
  ).toBe(`${post}: by ${expectedAuthor(scenario, sender)}, attempts when written 1`);
  const settled = await settledPost(scenario, kind, written.id);
  expect(
    settled.deliveries.map(
      (each) =>
        `${post}: attempt ${each.attempt} to ${each.target ?? settled.target} ${each.state}, session ${each.session_id ?? "none"}, error ${each.error ?? "none"}`
    )
  ).toEqual([`${post}: attempt 1 to ${target} sent, session ${controller}, error none`]);
  const role = target.startsWith("role:") ? target.slice("role:".length) : undefined;
  expect(
    sendsOf(scenario, written.id).map((each) => ({
      post,
      target: each.target,
      role: each.body.role,
      message: each.body.message,
      names: text(each.body.payload).includes(written.id),
    }))
  ).toEqual([
    { post, target: controller, role, message: expect.stringContaining(words), names: true },
  ]);
  const turn = await session.nextTurn(`the controller's model request for ${label}`);
  expect(conversation(turn.request)).toContain(words);
  turn.reply(`Read ${label}.`);
  await scenario.settles(`the turn of ${label} to settle`);
}

function threadRoot(scenario: LegacyScenario, label: string): string {
  const root = scenario.writes.find((each) => each.what === label);
  if (root === undefined) throw new Error(`no post ${label} was written before its reply`);
  return root.id;
}

function issueKey(scenario: LegacyScenario): string {
  const issue = scenario.writes.find((each) => each.what === "the issue the posts are on");
  if (issue === undefined) throw new Error("the messages step made no issue");
  return issue.id;
}

const ADDRESSES: readonly Address[] = (["person", "agent"] as const).flatMap(
  (sender): Address[] => {
    const who = sender === "person" ? "a person's" : "an agent's";
    const comment = (
      label: string,
      target: (scenario: LegacyScenario) => string,
      body: (scenario: LegacyScenario, words: string) => Record<string, unknown>
    ): Address => ({
      label,
      sender,
      kind: "comments",
      target,
      write: (scenario, words) =>
        send(
          scenario,
          sender,
          `/api/v1/issues/${issueKey(scenario)}/comments`,
          body(scenario, words)
        ),
    });
    const message = (
      label: string,
      target: (scenario: LegacyScenario) => string,
      body: (scenario: LegacyScenario, words: string) => Record<string, unknown>
    ): Address => ({
      label,
      sender,
      kind: "messages",
      target,
      write: (scenario, words) =>
        send(
          scenario,
          sender,
          `/api/v1/issues/${issueKey(scenario)}/messages`,
          body(scenario, words)
        ),
    });
    const toSession = (scenario: LegacyScenario): string => `session:${scenario.controller}`;
    const toRole = (scenario: LegacyScenario): string => `role:${scenario.role}`;
    return [
      {
        label: `${who} direct message`,
        sender,
        kind: "messages",
        target: toSession,
        write: (scenario, words) =>
          send(scenario, sender, `/api/v1/agents/${scenario.controller}/messages`, {
            body: words,
            delivery: "steer",
          }),
      },
      comment(`${who} comment naming the session`, toSession, (scenario, words) => ({
        body: words,
        delivery: "steer",
        mentions: [{ target: toSession(scenario) }],
      })),
      comment(`${who} comment naming the role`, toRole, (scenario, words) => ({
        body: words,
        delivery: "steer",
        mentions: [{ target: toRole(scenario) }],
      })),
      comment(`${who} comment linking the session`, toSession, (scenario, words) => ({
        body: `${words} for [the controller](dispatch://agent/${scenario.controller})`,
      })),
      comment(`${who} comment linking the role`, toRole, (scenario, words) => ({
        body: `${words} for [the controller](dispatch://role/${scenario.role})`,
      })),
      message(`${who} issue message to the session`, toSession, (scenario, words) => ({
        body: words,
        delivery: "steer",
        target: toSession(scenario),
      })),
      message(`${who} issue message to the role`, toRole, (scenario, words) => ({
        body: words,
        delivery: "steer",
        target: toRole(scenario),
      })),
      sender === "person"
        ? comment(`${who} reply in a comment thread`, toSession, (scenario, words) => ({
            body: words,
            reply_to: threadRoot(scenario, `${who} comment naming the session`),
          }))
        : comment(`${who} reply in a comment thread`, toSession, (scenario, words) => ({
            body: words,
            reply_to: threadRoot(scenario, `${who} comment naming the session`),
            mentions: [{ target: toSession(scenario) }],
          })),
      message(`${who} reply to an issue message`, toRole, (scenario, words) => ({
        body: words,
        in_reply_to: threadRoot(scenario, `${who} issue message to the role`),
        ...(sender === "person" ? {} : { delivery: "steer", target: toRole(scenario) }),
      })),
    ];
  }
);

async function broadcast(scenario: LegacyScenario, said: string[], sender: Sender): Promise<void> {
  const label = `${sender === "person" ? "a person's" : "an agent's"} broadcast`;
  const words = `BROADCAST-${sender.toUpperCase()}-${randomUUID().slice(0, 8)}`;
  const created = BroadcastSchema.parse(
    await send(scenario, sender, "/api/v2/broadcasts", {
      body: words,
      delivery: "steer",
      session_ids: [scenario.controller, scenario.architect],
    })
  );
  scenario.record(label, created.id);
  const copies = (sessions: readonly string[]): string[] =>
    sessions.map((each) => `${label} ${created.id} to ${each}`).sort();
  expect(copies(created.recipients.map((each) => each.session_id))).toEqual(
    copies([scenario.controller, scenario.architect])
  );
  const copy = (session: string): Post => {
    const found = created.recipients.find((each) => each.session_id === session);
    if (found === undefined) throw new Error(`${label}: ${created.id} has no copy for ${session}`);
    return found.message;
  };
  const architectCopy = copy(scenario.architect);
  scenario.record(`${label} to the architect`, architectCopy.id);
  const architectPost = `${label} to the architect ${architectCopy.id}`;
  const architectRead = await settledPost(scenario, "messages", architectCopy.id);
  expect(
    architectRead.deliveries.map(
      (each) => `${architectPost}: ${each.state}, session ${each.session_id ?? "none"}`
    )
  ).toEqual([`${architectPost}: sent, session ${scenario.architect}`]);
  expect(
    sendsOf(scenario, architectCopy.id).map((each) => `${architectPost}: sent to ${each.target}`)
  ).toEqual([`${architectPost}: sent to ${scenario.architect}`]);
  await readOnce(
    scenario,
    said,
    `${label} to the controller`,
    sender,
    "messages",
    `session:${scenario.controller}`,
    copy(scenario.controller),
    words
  );
}

async function run(scenario: LegacyScenario): Promise<void> {
  const { session } = scenario;
  const turnsBefore = session.turns.length;
  const sendsBefore = scenario.sends.length;
  const issue = await scenario.live.createIssue(
    scenario.projects.controller,
    "Posts addressed to the controller"
  );
  scenario.record("the issue the posts are on", issue.key);
  const said: string[] = [];
  for (const address of ADDRESSES) {
    const words = `POST-${randomUUID().slice(0, 8)}`;
    const written = PostSchema.parse(await address.write(scenario, words));
    await readOnce(
      scenario,
      said,
      address.label,
      address.sender,
      address.kind,
      address.target(scenario),
      written,
      words
    );
  }
  for (const sender of ["person", "agent"] as const) await broadcast(scenario, said, sender);

  const posts = new Set(scenario.writes.map((each) => each.id));
  const stray = scenario.sends
    .slice(sendsBefore)
    .filter((each) => !posts.has(text(each.body.idempotency_key).split(":")[0]));
  expect(stray).toEqual([]);
  expect(session.turns.length - turnsBefore).toBe(said.length);
  const last = session.turns.at(-1);
  if (last === undefined) throw new Error("the controller made no model request");
  const messages = z.array(z.unknown()).parse(last.request.body.messages);
  expect(
    said.map(
      (words) =>
        `${words} in ${messages.filter((each) => JSON.stringify(each).includes(words)).length} messages`
    )
  ).toEqual(said.map((words) => `${words} in 1 messages`));
}

export const step: LegacyStep = {
  name: "messages reach the addressed controller",
  order: 30,
  run,
};
