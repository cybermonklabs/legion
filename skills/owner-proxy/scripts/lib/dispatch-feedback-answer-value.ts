import { type JsonObject, list, text } from "./dispatch-feedback-read.ts";

export interface AnswerValue {
  selected: string[];
  text: string | null;
}

export function readAnswerValue(answer: JsonObject): AnswerValue {
  return {
    selected: list(answer.selected, "answer selected").map((label) => text(label, "option label")),
    text: answer.text === null ? null : text(answer.text, "answer text"),
  };
}

export function sameAnswer(left: AnswerValue, right: AnswerValue): boolean {
  const leftText = left.text?.trim() ? left.text : null;
  const rightText = right.text?.trim() ? right.text : null;
  const leftOptions = new Set(left.selected);
  const rightOptions = new Set(right.selected);
  return (
    leftText === rightText &&
    leftOptions.size === rightOptions.size &&
    left.selected.every((label) => rightOptions.has(label))
  );
}
