import { beforeEach, expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { AGENT_STREAM_INTERRUPT_ANSWER_MS } from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { type HostRecord, projectRecords } from "@legion/envoy-client/host/records";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { STOP_WITHDREW } from "@legion/pi-shared/stop-told";
import { RecordedDispatch } from "@legion/pi-shared/test/recorded-dispatch";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { until } from "@legion/test-fixtures/wait";
import { FOLLOW_SAVE_WAIT_MS } from "../src/follow-saves";
import {
  bootRecordedHost,
  ConfirmedJournal,
  earlierRow,
  type JournalRow,
  personMail,
  RECORDED_AGENT,
  RECORDED_MESSAGE,
  RECORDED_SESSION,
} from "./confirmed-host";
import { rowProbe, settle, useExtensionHarness } from "./extension-harness";

const STOP_SAVE_WAIT_MS = AGENT_STREAM_INTERRUPT_ANSWER_MS - 1_000;

let passHeld: (limitMs: number) => number;

export const passStopLimit = (): number => passHeld(STOP_SAVE_WAIT_MS);

export const passFollowLimit = (): number => passHeld(FOLLOW_SAVE_WAIT_MS);

export const MINUTE = 60_000;

export const HOUR = 60 * MINUTE;

export const beginsRecords = (row: JournalRow): boolean =>
  (hostRecordsFromEntry(row) ?? []).some((record) =>
    Bun.deepMatch({ kind: "initialization" }, record)
  );

export const settlement = (
  host: { readonly settled: (inbox: string) => readonly string[] },
  inbox: string
) =>
  until(
    "the host to settle the frame",
    rowProbe(() => host.settled(inbox).length > 0)
  );

export const typedRows = (journal: ConfirmedJournal): JournalRow[] =>
  journal.rows.filter((row) => row.type === "message");

export const names = (row: JournalRow, id: string): boolean => JSON.stringify(row).includes(id);

export type Reached = "nothing" | "stored" | "answered";

export function dispatchReaching(step: "accept" | "state" | "reply", reached: Reached) {
  const dispatch = new RecordedDispatch();
  const answer = dispatch.answer.bind(dispatch);
  const asked = Promise.withResolvers<void>();
  dispatch.answer = (url, init) => {
    if (!url.pathname.endsWith(`/${step}`)) return answer(url, init);
    const stored = reached === "nothing" ? undefined : answer(url, init);
    asked.resolve();
    return reached === "answered" ? stored : Promise.withResolvers<Response>().promise;
  };
  return { dispatch, asked: asked.promise };
}

export function holdRequest(dispatch: RecordedDispatch, part: string) {
  const answer = dispatch.answer.bind(dispatch);
  const held = Promise.withResolvers<void>();
  let isAsked = false;
  dispatch.answer = (url, init) => {
    if (!url.pathname.includes(part)) return answer(url, init);
    isAsked = true;
    const missing = { code: "NOT_FOUND", error: "no artifact" };
    return held.promise.then(() => answer(url, init) ?? Response.json(missing, { status: 404 }));
  };
  return { isAsked: () => isAsked, letGo: () => held.resolve() };
}

export function issueComment(id: string, body?: string): string {
  const direct = JSON.parse(
    personMail({ event: `comment-${id}`, message: id, ...(body !== undefined && { body }) })
  );
  const { event, delivery } = JSON.parse(direct.payload);
  const { in_reply_to: _, target, ...post } = event.payload;
  const payload = {
    event: {
      ...event,
      issue_key: "CORE-1",
      type: "comment.created",
      payload: {
        ...post,
        artifact_id: null,
        artifact_name: "spec.md",
        artifact_slug: "spec",
        ask_id: null,
        issue_key: "CORE-1",
        mentions: [],
        project_key: "CORE",
        reply_to: null,
      },
    },
    delivery: { ...delivery, comment_id: id, target },
  };
  return JSON.stringify({ ...direct, payload: JSON.stringify(payload) });
}

export function cutShort(raw: string): string {
  const mail = JSON.parse(raw);
  const { event, delivery } = JSON.parse(mail.payload);
  const payload = { ...event.payload, body_truncated: true };
  return JSON.stringify({
    ...mail,
    payload: JSON.stringify({ event: { ...event, payload }, delivery }),
  });
}

export function shownByEarlierBuild(raw: string, at: number): JournalRow[] {
  const { event_id, dedupe_key } = JSON.parse(raw) as Record<string, string>;
  return [
    earlierRow(
      "custom_message",
      {
        customType: "envoy-message",
        content: renderInbound(raw, RECORDED_SESSION, RECORDED_AGENT).content,
        display: true,
        details: { event_id, dedupe_key },
      },
      at
    ),
    earlierRow(
      "custom",
      { customType: "envoy-replay-delivered", data: { event_id, dedupe_key, at } },
      at
    ),
  ];
}

export const WORDS = "Where is the dashboard?";

export const RUNLINE = "!echo run >> runs";

export const runsIn = (cwd: string): string =>
  existsSync(join(cwd, "runs")) ? readFileSync(join(cwd, "runs"), "utf8") : "";

export const pictured = (name: string): string =>
  personMail({
    body: `see ${name}\n\n![${name}.png](dispatch://LEGION-1/artifact/${name}@v1)`,
    message: randomUUID(),
    event: `pictured-${name}`,
  });

export interface StoppedHost {
  readonly dispatch: RecordedDispatch;
  journal(): ConfirmedJournal;
  queued(id: string): boolean;
  give(sequence: number, raw: string, message?: { readonly givenAgain?: boolean }): string;
  settled(inbox: string): readonly string[];
  shown(text: string): readonly unknown[];
  stopAnswers(): readonly unknown[];
}

export const PICTURED = `${WORDS}\n\n![shot.png](dispatch://LEGION-1/artifact/shot@v1)`;

export function recorded(journal: ConfirmedJournal, attempt = 1, id = RECORDED_MESSAGE) {
  const { sessionId, journalId } = journal;
  const saved = journal.reopened().rows.flatMap((row) => hostRecordsFromEntry(row) ?? []);
  const view = projectRecords({ sessionId, journalId }, saved as HostRecord[]);
  if (view.kind !== "found") throw new Error("the journal's records cannot be read");
  return [...view.value.completionByAttempt.values()].find(
    ({ identity: { person } }) => person?.id === id && person.attempt === attempt
  )?.outcome.kind;
}

export async function staysWaiting(host: StoppedHost, inbox: string): Promise<void> {
  await settle();
  expect(host.settled(inbox)).toEqual([]);
}

export type Place = "queued by Oh My Pi" | "not yet handed to Oh My Pi";

export async function bringTo(
  place: Place,
  host: StoppedHost,
  sequence: number,
  raw: string,
  id: string
) {
  const picture =
    place === "queued by Oh My Pi" ? undefined : holdRequest(host.dispatch, "/artifacts/");
  const inbox = host.give(sequence, raw);
  await until(
    `the message to be ${place}`,
    rowProbe(() => (picture === undefined ? host.queued(id) : picture.isAsked()))
  );
  return { inbox, letGo: () => picture?.letGo() };
}

const replyPath = (id: string, post: boolean): string =>
  post ? `/api/v1/comments/${id}/direct-replies` : `/api/v1/messages/${id}/reply`;

export const toldNotKnown = (id = RECORDED_MESSAGE, post = false, attempt = 1) => ({
  path: replyPath(id, post),
  body: expect.objectContaining({ attempt, error: expect.stringContaining("not known") }),
});

export const toldWithdrawn = (post = false) => ({
  path: replyPath(RECORDED_MESSAGE, post),
  body: expect.objectContaining({ attempt: 1, error: STOP_WITHDREW }),
});

export async function leftOut(host: StoppedHost): Promise<void> {
  await until(
    "the Stop's answer",
    rowProbe(() => {
      passStopLimit();
      return host.stopAnswers().length > 0;
    })
  );
  expect(host.stopAnswers()).toEqual([expect.objectContaining({ withdrawn: [] })]);
  expect(host.dispatch.replies).toEqual([]);
}

export async function toldOnceSaved(
  host: StoppedHost & Pick<ReturningHost, "beat">,
  post = false
): Promise<void> {
  await until("the person to be told once the store answers", async () => {
    await host.beat();
    return host.dispatch.replies.length > 0;
  });
  expect(host.dispatch.replies).toEqual([toldNotKnown(RECORDED_MESSAGE, post)]);
}

export interface ReturningHost extends StoppedHost {
  readonly typed: readonly unknown[];
  abortTurn(): Promise<void>;
  beat(): Promise<void>;
  kill(): Promise<void>;
  pressStop(): Promise<() => readonly string[]>;
  startTurn(): Promise<void>;
  switchTo(next: ConfirmedJournal, reason: "new" | "resume"): Promise<void>;
}

export type Return = "the process is killed" | "the session is left and opened again";

export async function comeBack(
  way: Return,
  host: ReturningHost,
  label: string,
  between: () => void = () => undefined
): Promise<ReturningHost> {
  const left = host.journal();
  if (way === "the process is killed") {
    const dispatch = new RecordedDispatch(host.dispatch);
    const kept = left.reopened();
    await host.kill();
    between();
    return await bootRecordedHost(label, kept, { dispatch });
  }
  await host.switchTo(new ConfirmedJournal([], "ses_after_new"), "new");
  between();
  await host.switchTo(left.reopened(), "resume");
  return host;
}

export function service(): RecordedDispatch {
  const dispatch = new RecordedDispatch();
  dispatch.oncePerMessage = true;
  return dispatch;
}

export const reached = (host: ReturningHost): number =>
  typedRows(host.journal()).length + host.shown(WORDS).length;

export type RecordedTestHost = Awaited<ReturnType<typeof bootRecordedHost>>;

const ANOTHER = "55555555-5555-4555-8555-555555555555";

export async function queueAnotherFirst(host: RecordedTestHost): Promise<void> {
  host.give(9, personMail({ message: ANOTHER, event: "dispatch-another", body: "First this." }));
  await until(
    "Oh My Pi to queue the other message",
    rowProbe(() => host.queued(ANOTHER))
  );
}

export async function giveCardAtStep(host: RecordedTestHost): Promise<void> {
  await until(
    "Oh My Pi to queue the card",
    rowProbe(() => host.queuedCards() > 0)
  );
  await host.step();
  expect(host.queued(RECORDED_MESSAGE)).toBe(true);
}

export function useRecordedRows({ holdsStops = false } = {}): void {
  useExtensionHarness();
  restoreEnvironment(["ENVOY_ROLE_TOPICS"]);
  beforeEach(() => {
    const arm = globalThis.setTimeout;
    const limits = [FOLLOW_SAVE_WAIT_MS, ...(holdsStops ? [STOP_SAVE_WAIT_MS] : [])];
    const held = new Map(limits.map((limitMs) => [limitMs, [] as (() => void)[]]));
    passHeld = (limitMs) => {
      const waits = held.get(limitMs)?.splice(0) ?? [];
      for (const pass of waits) pass();
      return waits.length;
    };
    globalThis.setTimeout = ((run: () => void, ms?: number, ...rest: []) => {
      const limit = ms === undefined ? undefined : held.get(ms);
      if (limit === undefined) return arm(run, ms, ...rest);
      limit.push(run);
      return arm(() => undefined, 0);
    }) as unknown as typeof setTimeout;
  });
}
