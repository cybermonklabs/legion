import { expect } from "bun:test";
import type { SourceEvent } from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { newEntry, parseEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  admitsDispatchRepairCorrection,
  dispatchLesson,
  learningAnswer,
} from "../../../../skills/owner-proxy/scripts/lib/learning-records.ts";
import task10Capture from "./t7-task10-captured-rows.json";

const owner = "owner@example.test";
const kind = "questions";
const project = "SMOKE";
const ask = "861ed017-ac56-4ae6-9b40-65f4da98dd6b";
const item = `dispatch://${project}-297/ask/${ask}`;
const at = "2026-01-02T13:00:00.000Z";
const answeredAt = "2026-01-02T13:01:00.000Z";
const scope = { item, project, revision: null };
const metadata = { kind, actor: "agent:fixture", session: "fixture", at, mode: "shadow" };
const act = { session: "fixture-sender", token_id: "fixture-token" };
const previous = {
  at,
  id: "b54ba03c-8497-4ff5-959e-c7cc67f25411",
  user: owner,
  act,
  selected: ["Ship"],
  text: "Ship before checking the backup.",
};
const event = {
  id: 11,
  at: answeredAt,
  state: "closed" as const,
  item: { ...scope, arrived: null },
  ownerAnswer: {
    at: answeredAt,
    user: owner,
    selected: ["Ship"],
    text: "Check the backup before shipping.",
  },
};

export const t7AnswerRegressions: { name: string; run: () => void | Promise<void> }[] = [
  {
    name: "Round 6 modern repair alias rejects a mismatched token",
    run() {
      const confirmed = newEntry({ ...metadata, ...scope, type: "confirmed", source_event_id: 9 });
      const attempt = newEntry({
        ...metadata,
        ...scope,
        type: "review_repair_attempt",
        stage: "repair",
        session: act.session,
        repair_of: confirmed.id,
        correction_id: "authorizing-owner-answer",
        write_request: {
          source: "dispatch",
          authority: "owner",
          path: `/api/v1/asks/${ask}/answer`,
        },
      });
      const receipt = { at, id: previous.id, link: item, source_event_id: 10 };
      const checkpoint = newEntry({
        ...metadata,
        ...scope,
        type: "review_repair_attempt",
        stage: "repaired",
        state: "final",
        session: act.session,
        attempt_id: attempt.id,
        repair_of: confirmed.id,
        correction_id: attempt.correction_id,
        judge_session: act.session,
        token_id: act.token_id,
        receipt,
      });
      const completion = newEntry({
        ...metadata,
        type: "review_repaired",
        entry_id: confirmed.id,
        correction_id: attempt.correction_id,
        repair: receipt,
      });
      const journal = [confirmed, attempt, checkpoint];
      const completed = [...journal, completion];
      const predecessor = { ...previous, source_event_id: 10 };
      const correction = {
        ...event,
        previousAnswer: predecessor,
        ownerAnswer: { ...event.ownerAnswer, selected: ["Hold"] },
      };
      const lesson = dispatchLesson(correction, kind, owner, journal);
      if (!lesson) throw new Error("The proved predecessor should teach a correction");
      expect(lesson).toMatchObject({ trigger: "correction", corrects: checkpoint.id });
      expect(dispatchLesson(correction, kind, owner, completed)).toEqual(lesson);
      expect(
        dispatchLesson(
          { ...correction, previousAnswer: { ...previous, act: undefined } },
          kind,
          owner,
          [confirmed, completion]
        )
      ).toBeUndefined();

      expect(
        dispatchLesson({ ...correction, previousAnswer: previous }, kind, owner, journal)
      ).toEqual({ ...lesson, previous_answer: previous });
      for (const sourceEvent of [correction.id, correction.id + 1]) {
        const future = { ...checkpoint, receipt: { ...receipt, source_event_id: sourceEvent } };
        const after = {
          ...correction,
          previousAnswer: { ...predecessor, source_event_id: sourceEvent },
        };
        expect(dispatchLesson(after, kind, owner, [confirmed, attempt, future])).toBeUndefined();
      }

      const mismatches = [
        ["token", { ...predecessor, act: { ...act, token_id: "wrong-token" } }],
        ["session", { ...predecessor, act: { ...act, session: "wrong-session" } }],
        ["source event", { ...predecessor, source_event_id: 9 }],
      ] as const;
      for (const [field, previousAnswer] of mismatches) {
        const mismatch = { ...correction, previousAnswer };
        expect(
          dispatchLesson(mismatch, kind, owner, journal),
          `${field} before notice`
        ).toBeUndefined();
        expect(
          dispatchLesson(mismatch, kind, owner, completed),
          `${field} after notice`
        ).toBeUndefined();
      }
    },
  },
  {
    name: "Round 6 ordinary confirmed text correction",
    run() {
      const confirmed = newEntry({
        ...metadata,
        ...scope,
        type: "confirmed",
        source_id_kind: "event",
        source_id: "9",
        source_event_id: 9,
        acted_at: at,
        judge_session: act.session,
        token_id: act.token_id,
        read_back: { answer: previous },
      });
      const correction = { ...event, previousAnswer: previous };
      expect(dispatchLesson(correction, kind, owner, [confirmed])).toMatchObject({
        trigger: "correction",
        corrects: confirmed.id,
        selected: ["Ship"],
        answer: "Check the backup before shipping.",
      });

      const withFooter = [
        previous.text,
        "The owner's proxy wrote this.",
        `Owner proxy act ${confirmed.id} (judge ${act.session}).`,
      ].join("\r\n\r\n");
      for (const [priorText, ownerText] of [
        [previous.text, withFooter],
        [withFooter, previous.text],
      ]) {
        const prior = { ...previous, text: priorText };
        const unchanged = {
          ...correction,
          previousAnswer: prior,
          ownerAnswer: { ...event.ownerAnswer, text: ownerText },
        };
        expect(
          dispatchLesson(unchanged, kind, owner, [{ ...confirmed, read_back: { answer: prior } }])
        ).toBeUndefined();
      }
    },
  },
  {
    name: "Task 10 captured repair receipts preserve attribution and deduplicate the writer label",
    run() {
      const { state } = task10Capture.event;
      if (state !== "closed") throw new Error("The captured owner correction must be closed.");
      const correction: SourceEvent = { ...task10Capture.event, state };
      const captureOwner = task10Capture.owner;
      const original = parseEntry(task10Capture.original);
      const checkpoint = parseEntry(task10Capture.checkpoint);
      const completion = parseEntry(task10Capture.completion);
      const journal = [
        original,
        parseEntry(task10Capture.authorization),
        parseEntry(task10Capture.attempt),
        checkpoint,
      ];
      const completed = [...journal, completion];
      expect(correction.previousAnswer).not.toHaveProperty("id");
      expect(checkpoint.receipt).toMatchObject({
        id: "861ed017-ac56-4ae6-9b40-65f4da98dd6b:2026-12-30T08:24:19.000Z",
        source_event_id: 10,
      });

      const expected = {
        trigger: "correction",
        source: "dispatch",
        corrects: checkpoint.id,
        answer_event_id: "11",
        answer: "Verify the restore before removal.",
      };
      const lesson = dispatchLesson(correction, kind, captureOwner, journal);
      expect(lesson).toMatchObject(expected);
      expect(dispatchLesson(correction, kind, captureOwner, completed)).toEqual(lesson);
      expect(
        dispatchLesson(correction, kind, captureOwner, [original, completion])
      ).toBeUndefined();

      const label = parseEntry(task10Capture.label);
      expect(label).toMatchObject(expected);
      expect(label.event_id).toBeUndefined();
      expect(learningAnswer(label, captureOwner)).toBe(true);
      expect(admitsDispatchRepairCorrection(label, completed, captureOwner)).toBe(true);
      expect(admitsDispatchRepairCorrection(label, [original, completion], captureOwner)).toBe(
        false
      );
      expect(
        admitsDispatchRepairCorrection(
          { ...label, corrects: completion.id },
          [original, completion],
          captureOwner
        )
      ).toBe(false);
      expect(dispatchLesson(correction, kind, captureOwner, [...completed, label])).toBeUndefined();
    },
  },
];
