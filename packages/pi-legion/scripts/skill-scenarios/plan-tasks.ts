/**
 * Canonical plan tasks shared by owner-cases and owner-walk. The replay reuses the ParsedText it
 * obtained while storing an upload; owner-walk captures the blocks listed by its served Dispatch.
 * Scorers consume these records, never a second Markdown grammar or entity decoder.
 */
import { z } from "zod";

/** One `plan_task` block of a stored text (`planTasks`): its id, the value of its `steps` attribute
 *  as the parser decodes it, null where the block names none, and its body: the canonical markdown
 *  of each block it holds, in document order with a blank line between two, never its opening line,
 *  so neither its attributes nor another block's text. */
export const PlanTask = z.strictObject({
  id: z.string(),
  steps: z.string().nullable(),
  body: z.string(),
});
export type PlanTask = z.infer<typeof PlanTask>;

/** A block of a text, at any depth, as Dispatch's parser lists it: its id and its type, its range of
 *  the text's UTF-8 bytes, the markdown in that range, and a typed block's attributes, each value
 *  decoded (dispatch-blocks.ts ParsedBlock; model.ArtifactBlock, as the text route lists it). */
export type TextBlock = {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
  readonly markdown: string;
  readonly attributes?: readonly { readonly name: string; readonly value: string }[];
};

/** The plan tasks of a text whose blocks at every depth are `blocks`: each block of type
 *  `plan_task`, in the order listed, its body the blocks its range holds that no other of those
 *  holds, in the order of their ranges. */
export function planTasks(blocks: readonly TextBlock[]): PlanTask[] {
  return blocks.flatMap((task) => {
    if (task.type !== "plan_task") return [];
    const held = blocks
      .filter((block) => block !== task && task.from <= block.from && block.to <= task.to)
      .sort((a, b) => a.from - b.from || b.to - a.to);
    let coveredTo = -1;
    const body = held.filter((block) => {
      if (block.to <= coveredTo) return false;
      coveredTo = block.to;
      return true;
    });
    const steps = task.attributes?.find((attribute) => attribute.name === "steps")?.value;
    return [
      {
        id: task.id,
        steps: steps ?? null,
        body: body.map((block) => block.markdown).join("\n\n"),
      },
    ];
  });
}
