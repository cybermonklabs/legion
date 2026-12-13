// list-spacing.ts - the class of an empty list item followed by a blank line inside another list
// item, such as
//
//   - t
//
//     -
//
//     para
//
// which main refuses under each whole-document read and fact that runs its guard
// (browserListSpacing in pmdoc/list_spacing.go at main), and which main's display then reads block
// by block, while the engine reads one tree. The guard's own refusal is the recognizer, so the
// class holds exactly the texts main's reader finds the shape in, with no second reading of the
// Markdown that could disagree with it; a text main refuses first for another reason is outside
// it.
export const LIST_SPACING_CLASS = "empty-item-blank-line-in-item";

/** The words of main's guard refusal; matched in the comparison, never printed. */
const GUARD = "an empty list item followed by a blank line inside another list item";

/** Main's answer to one field of a text in the class: the guard's refusal, another refusal, a
 *  display answer (display.go reaches it block by block, since its whole-body read runs the same
 *  guard first), any other answer, or no answer. */
export type MainAnswer =
  | "refuses the shape"
  | "refuses otherwise"
  | "falls back block by block"
  | "answers"
  | "no answer";
export type HeadAnswer = "refuses" | "answers" | "no answer";

export interface FieldAnswer {
  tree?: unknown;
  value?: unknown;
  refusal?: { message: string };
  unsupported?: string;
}

const answered = (answer: FieldAnswer | undefined) =>
  answer !== undefined && answer.unsupported === undefined;

/** Where main refuses any of `reference`'s fields with the guard, each field's answer at main and
 *  at the head; undefined otherwise. Both maps are keyed by field name (`read:<policy>`,
 *  `fact:<name>`). */
export function listSpacing(
  reference: Record<string, FieldAnswer | undefined>,
  candidate: Record<string, FieldAnswer | undefined>
): [string, MainAnswer, HeadAnswer][] | undefined {
  const guarded = (answer: FieldAnswer | undefined) =>
    answer?.refusal?.message.includes(GUARD) ?? false;
  if (!Object.values(reference).some(guarded)) return undefined;
  return Object.keys(reference)
    .sort()
    .map((field) => {
      const main = reference[field];
      const head = candidate[field];
      const mainAnswer: MainAnswer = !answered(main)
        ? "no answer"
        : guarded(main)
          ? "refuses the shape"
          : main?.refusal
            ? "refuses otherwise"
            : /^(read|fact):display/.test(field)
              ? "falls back block by block"
              : "answers";
      const headAnswer: HeadAnswer = !answered(head)
        ? "no answer"
        : head?.refusal
          ? "refuses"
          : "answers";
      return [field, mainAnswer, headAnswer];
    });
}
