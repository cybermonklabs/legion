import { describe, expect, test } from "bun:test";
import type { EnvoyClient, UnsubscribeInput } from "@legion/envoy-client/transport";
import { createHandBackLedger } from "./hand-back-ledger";

const TOPIC = "notifications.role.contract-alpha";
const SESSION = "ses_contract_a";

function handBackHarness() {
  const sent: UnsubscribeInput[] = [];
  const answers: PromiseWithResolvers<void>[] = [];
  const client = {
    unsubscribe: (input: UnsubscribeInput) => {
      sent.push(input);
      const answer = Promise.withResolvers<void>();
      answers.push(answer);
      return answer.promise;
    },
  } as unknown as EnvoyClient;
  const ledger = createHandBackLedger({
    client: () => client,
    clientInstanceID: "instance-1",
    warn: () => undefined,
  });
  return { ledger, sent, answers };
}

describe("K7: a hand-back answer clears only its own instance", () => {
  test.each(["succeeds", "fails"] as const)(
    "an older hand-back that %s leaves a newer hold of the same role and session owed",
    async (outcome) => {
      const { ledger, sent, answers } = handBackHarness();
      const older = ledger.handBackOrAbandon(TOPIC, SESSION, {});
      ledger.recordEndedHold(TOPIC, SESSION);
      if (outcome === "succeeds") answers[0]?.resolve();
      else answers[0]?.reject(new Error("listener failed"));
      await older;
      const settling = ledger.settleEnded(
        () => true,
        () => "release"
      );
      answers[1]?.resolve();
      await settling;
      expect(sent.map((input) => [input.sessionID, input.topics, input.clientInstanceID])).toEqual([
        [SESSION, [TOPIC], "instance-1"],
        [SESSION, [TOPIC], "instance-1"],
      ]);
    }
  );
});

describe("K11: a hand-back names the process that holds the role", () => {
  test("a role move's hand-back and a stop's hand-back each name this process", async () => {
    const { ledger, sent, answers } = handBackHarness();
    const moving = ledger.handBackOrAbandon(TOPIC, SESSION, {});
    answers[0]?.resolve();
    await moving;
    const stopping = ledger.handBackAll({ topic: TOPIC, id: SESSION }, () => undefined);
    answers[1]?.resolve();
    await stopping;
    expect(sent).toEqual([
      { sessionID: SESSION, topics: [TOPIC], clientInstanceID: "instance-1" },
      { sessionID: SESSION, topics: [TOPIC], clientInstanceID: "instance-1" },
    ]);
  });
});
