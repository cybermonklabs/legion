// Each opt-in row deliberately retains the positive semantic answer and must exit 1. Run each
// in its own process; a setup/import failure does not satisfy the mutation-control command.
import { expect, test } from "bun:test";
import { CARD_DELIVERED_ENTRY, cardTimes, cardTimesReducer } from "../src/card-age";
import { handledAttemptsReducer } from "../src/session-records";
import { ANSWERS_SENT_ENTRY, answersReducer, onWholeBranch } from "../src/session-answers-context";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import { HANDLED_ATTEMPT_ENTRY } from "@legion/pi-shared/dispatch-user-turn";
import { fullAnswer, resumedAcross } from "@legion/pi-shared/test/session-reducers";

const control = process.env.LEGION_RESUME_NEGATIVE_CONTROL;
const START = Date.parse("2026-12-01T00:00:00Z");
const HOUR = 3_600_000;
class Fence extends Error {}
const fence = (operation: string) => new Fence(operation);
const row = (id: string, hour: number, fields: Record<string, unknown>) => ({
  id,
  timestamp: new Date(START + hour * HOUR).toISOString(),
  ...fields,
});

test.skipIf(control !== "path-file")(
  "negative control: file-scoped card times must fail the independent branch answer",
  () => {
    const entries = [
      row("root", 0, { type: "message", message: { role: "user" } }),
      row("abandoned", 99, {
        type: "custom",
        customType: CARD_DELIVERED_ENTRY,
        data: { event_id: "abandoned-event", at: START + 99 * HOUR },
      }),
      row("cut", 100, { type: "message", message: { role: "assistant" } }),
    ];
    const branch = [entries[0]!, entries[2]!];
    const mutant = { ...cardTimesReducer(fence), scope: "file" as const };
    const actual = resumedAcross(
      mutant,
      entries,
      branch,
      ["abandoned-event"],
      ["cut"],
      START + 101 * HOUR
    );
    const expected = cardTimes(branch, ["abandoned-event"]);
    expect(actual, "CONTROL_PATH_FILE").toEqual(expected);
  }
);

test.skipIf(control !== "handled-fence")(
  "negative control: suppressing an old handled-attempt fence must fail the refusal assertion",
  () => {
    const entries = [
      row("handled", 0, {
        type: "custom",
        customType: HANDLED_ATTEMPT_ENTRY,
        data: { message_id: "old", attempt: 1 },
      }),
      row("cut", 100, { type: "message", message: { role: "assistant" } }),
    ];
    const correct = handledAttemptsReducer(fence);
    const mutant: typeof correct = {
      ...correct,
      read(state, now, query) {
        try {
          return correct.read(state, now, query);
        } catch (error) {
          if (!(error instanceof Fence)) throw error;
          return { attempts: new Set(), messages: new Set() };
        }
      },
    };
    expect(
      () =>
        resumedAcross(
          mutant,
          entries,
          entries,
          { attempts: ["old#1"], messages: [] },
          ["cut"],
          START + 101 * HOUR
        ),
      "CONTROL_HANDLED_FENCE"
    ).toThrow(Fence);
  }
);

test.skipIf(control !== "four-answers")(
  "negative control: four-answer truncation must fail the complete anchored answer",
  () => {
    const entries: Record<string, unknown>[] = [];
    const messages: unknown[] = [];
    for (let index = 0; index < 10; index++) {
      const message = { role: "user", timestamp: index };
      messages.push(message);
      entries.push(
        row(`message-${index}`, index, { type: "message", message }),
        row(`answer-${index}`, index, {
          type: "custom",
          customType: ANSWERS_SENT_ENTRY,
          data: { after: `user@${index}`, blocks: [`${SESSION_ANSWERS_MARKER}\nanswer ${index}`] },
        })
      );
    }
    const correct = answersReducer(fence);
    const mutant: typeof correct = {
      ...correct,
      read(state, now, query) {
        const answer = correct.read(state, now, query);
        return { ...answer, records: answer.records.slice(-4) };
      },
    };
    const actual = fullAnswer(mutant, entries, entries, START + 12 * HOUR, {
      messages,
      position: true,
    });
    const expected = onWholeBranch(entries, messages);
    expect(actual, "CONTROL_FOUR_ANSWERS").toEqual(expected);
  }
);
