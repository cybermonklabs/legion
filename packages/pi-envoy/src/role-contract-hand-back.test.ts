import { describe, expect, test } from "bun:test";
import {
  EnvoyApiError,
  type EnvoyClient,
  type UnsubscribeInput,
} from "@legion/envoy-client/transport";
import { until } from "@legion/test-fixtures/wait";
import { createFixtureRoleTopics, roleFixtureOf } from "../test/role-owner-fixture";
import { createHandBackLedger, type HandBackOutcome } from "./hand-back-ledger";
import { obligationKey, type RoleAuthorityEffect, type RoleAuthorityEvent } from "./role-authority";
import { readRoleTopics } from "./role-topics";

const TOPIC = "notifications.role.contract-alpha";
const SESSION = "ses_contract_a";
const roleOf = (topic: string) => topic.slice("notifications.role.".length);
const superseded = () => new EnvoyApiError({
  method: "POST", url: "http://listener/v1/interests/unsubscribe", status: 409,
  responseBody: JSON.stringify({ error: "newer call stands", reason: "interest_order_superseded" }),
});

function handBackHarness(started?: (topic: string, session: string) => (outcome: HandBackOutcome) => void) {
  const sent: UnsubscribeInput[] = [];
  const answers: PromiseWithResolvers<void>[] = [];
  const topics = createFixtureRoleTopics({
    roleTopics: readRoleTopics(undefined), owns: () => false,
    follow: () => [],
  });
  const fixture = roleFixtureOf(topics);
  fixture.transition({ kind: "arrival", session: SESSION });
  const client = {
    unsubscribe: (input: UnsubscribeInput) => {
      sent.push(input);
      const answer = Promise.withResolvers<void>();
      answers.push(answer);
      return answer.promise;
    },
  } as unknown as EnvoyClient;
  const ledger = createHandBackLedger({
    client: () => client, clientInstanceID: "instance-1", warn: () => undefined,
    started: (instance) => {
      fixture.releasing.add(instance);
      const key = obligationKey(instance);
      const at = key.lastIndexOf("@");
      const complete = started?.(`notifications.role.${key.slice(0, at)}`, key.slice(at + 1));
      return (outcome) => {
        fixture.releasing.delete(instance);
        fixture.transition({ kind: "releaseAnswer", key: instance,
          ok: outcome === "handed back", superseded: outcome === "superseded" });
        complete?.(outcome);
      };
    },
  });
  const execute = (effects: readonly RoleAuthorityEffect[]): Promise<boolean> => {
    const flights = effects.flatMap((effect) => effect.kind === "release" ? [ledger.release(effect)] : []);
    return Promise.all(flights).then(() => effects.some((effect) => effect.kind === "adopt"));
  };
  const transition = (event: RoleAuthorityEvent) => execute(fixture.transition(event));
  const record = (topic: string) => fixture.transition({ kind: "holdRecorded", role: roleOf(topic), session: SESSION });
  const release = (topic: string) => transition({ kind: "handBackRecorded", role: roleOf(topic), session: SESSION });
  const adopt = () => fixture.transition({ kind: "registrationStarted", session: SESSION, subjects: [] });
  const settle = () => transition({ kind: "settleObligations", role: undefined });
  const stop = async () => {
    for (const effect of fixture.transition({ kind: "shutdown" }))
      if (effect.kind === "handBackAll") await ledger.handBackAll(effect);
  };
  return { fixture, sent, answers, record, release, adopt, settle, stop };
}

describe("K7: a hand-back answer clears only its own instance", () => {
  test.each(["succeeds", "fails"] as const)(
    "an older hand-back that %s leaves a newer hold of the same role and session owed",
    async (outcome) => {
      const h = handBackHarness();
      const older = h.release(TOPIC);
      h.record(TOPIC);
      if (outcome === "succeeds") h.answers[0]?.resolve();
      else h.answers[0]?.reject(new Error("listener failed"));
      await older;
      const settling = h.settle();
      h.answers[1]?.resolve();
      await settling;
      expect(h.sent.map((input) => [input.sessionID, input.topics, input.clientInstanceID])).toEqual([
        [SESSION, [TOPIC], "instance-1"], [SESSION, [TOPIC], "instance-1"],
      ]);
    }
  );

  test("each in-flight hand-back answers the callback captured before its own send", async () => {
    const starts: Array<[string, string]> = [];
    const completed: Array<[number, HandBackOutcome]> = [];
    const h = handBackHarness((topic, session) => {
      const index = starts.length;
      starts.push([topic, session]);
      return (outcome) => completed.push([index, outcome]);
    });
    const first = h.release(TOPIC);
    const second = h.release(TOPIC);
    expect(starts).toEqual([[TOPIC, SESSION], [TOPIC, SESSION]]);
    expect(completed).toEqual([]);
    h.answers[1]?.reject(superseded());
    await second;
    h.answers[0]?.resolve();
    await first;
    expect(completed).toEqual([[1, "superseded"], [0, "handed back"]]);
  });
});

describe("K11: a hand-back names the process that holds the role", () => {
  test("a role move's hand-back and a stop's hand-back each name this process", async () => {
    const h = handBackHarness();
    const moving = h.release(TOPIC);
    h.answers[0]?.resolve();
    await moving;
    h.record(TOPIC);
    const stopping = h.stop();
    h.answers[1]?.resolve();
    await stopping;
    expect(h.sent).toEqual([
      { sessionID: SESSION, topics: [TOPIC], clientInstanceID: "instance-1" },
      { sessionID: SESSION, topics: [TOPIC], clientInstanceID: "instance-1" },
    ]);
  });
});

describe("a hand-back the listener refuses as superseded", () => {
  test("settlement does not resend it and the stop still names it", async () => {
    const h = handBackHarness();
    const moving = h.release(TOPIC);
    h.answers[0]?.reject(superseded());
    await moving;
    h.adopt();
    await h.settle();
    const beforeStop = h.sent.length;
    const stopping = h.stop();
    h.answers[beforeStop]?.resolve();
    await stopping;
    expect({ beforeStop, afterStop: h.sent.map((input) => [input.sessionID, input.topics, input.clientInstanceID]) }).toEqual({
      beforeStop: 1,
      afterStop: [[SESSION, [TOPIC], "instance-1"], [SESSION, [TOPIC], "instance-1"]],
    });
  });
});

describe("settlement keeps exact hold debt visible", () => {
  test("the stop names a failed first hold and an unanswered second hold", async () => {
    const h = handBackHarness();
    const second = "notifications.role.contract-beta";
    h.record(TOPIC);
    h.record(second);
    const settling = h.settle();
    h.answers[0]?.reject(new Error("the first release failed"));
    await until("the first release's failed answer",
      () => h.fixture.owner.state.obligations.abandoned.some((instance) =>
        obligationKey(instance) === `${roleOf(TOPIC)}@${SESSION}`));
    const stopping = h.stop();
    const atStop = h.sent.map((input) => [...input.topics].sort());
    h.answers[2]?.resolve();
    await stopping;
    h.answers[1]?.resolve();
    await settling;
    expect(atStop).toEqual([[TOPIC], [second], [TOPIC, second]]);
  });

  test("adoption during a second release does not resend the first hold in the same settlement", async () => {
    const h = handBackHarness();
    const second = "notifications.role.contract-beta";
    h.record(TOPIC);
    h.record(second);
    const settling = h.settle();
    h.answers[0]?.reject(new Error("the first release failed"));
    await until("the first release's failed answer before adoption",
      () => h.fixture.owner.state.obligations.abandoned.some((instance) =>
        obligationKey(instance) === `${roleOf(TOPIC)}@${SESSION}`));
    h.adopt();
    h.answers[1]?.reject(superseded());
    expect(await settling).toBe(false);
    const afterFirst = h.sent.map((input) => [...input.topics]);
    h.adopt();
    const next = h.settle();
    h.answers[2]?.resolve();
    await next;
    const afterNext = h.sent.map((input) => [...input.topics]);
    const stopping = h.stop();
    h.answers[3]?.resolve();
    await stopping;
    expect({ afterFirst, afterNext, atStop: h.sent.map((input) => [...input.topics]) }).toEqual({
      afterFirst: [[TOPIC], [second]],
      afterNext: [[TOPIC], [second], [TOPIC]],
      atStop: [[TOPIC], [second], [TOPIC], [second]],
    });
  });
});
