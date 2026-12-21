/**
 * Canonical plan tasks shared by owner-cases and owner-walk. The replay reuses the ParsedText it
 * obtained while storing a document's text; owner-walk captures the blocks listed by its served
 * Dispatch. Scorers consume these records, never a second Markdown grammar or entity decoder.
 */
import { z } from "zod";
import { issueKey, nonEmpty } from "./record-values";

/** One `plan_task` block of a stored text (`planTasks`): its id, its decoded attributes and its
 *  body: the canonical markdown of each content block it holds, a block that holds no other block,
 *  in document order with a blank line between two, leaving out every block a nested `plan_task`
 *  holds. So the body holds neither its own opening or closing line and attributes, nor a
 *  container's, nor another task's text. */
export const PlanTask = z.strictObject({
  id: z.string(),
  steps: z.string().nullable(),
  parent: z.string().nullable(),
  serves: z.string().optional(),
  owner: z.string().optional(),
  body: z.string(),
});
export type PlanTask = z.infer<typeof PlanTask>;

/** A text document's stored state after a write that stored its text (`storedText` on the write's
 *  line, replay-writes.ts): the document's id, its issue and its name; the document as a reference
 *  to one of its blocks names it before its `#b-`, which Legion's daemon reads each task's `parent`
 *  against (`reference`, the `document` of plan.FromBlocks, as dispatch.DocumentRef writes it):
 *  `dispatch://<issue>/spec` for its issue's primary document, `dispatch://<issue>/artifact/<slug>`
 *  for any other, null for one the replay knows neither as its issue's primary nor by a slug; the
 *  markdown stored, and its plan tasks (PlanTask) in document order, an empty list where the text
 *  holds none. */
export const StoredText = z.strictObject({
  artifact: nonEmpty,
  issue: issueKey,
  name: nonEmpty,
  reference: nonEmpty.nullable(),
  markdown: z.string(),
  planTasks: z.array(PlanTask),
});
export type StoredText = z.infer<typeof StoredText>;

/** A block of a text, at any depth, as Dispatch's parser lists it: its id and its type, its range of
 *  the text's UTF-8 bytes, the markdown in that range, and a typed block's attributes, each value
 *  decoded, a `minutes` value as the JSON number Dispatch serves (dispatch-blocks.ts ParsedBlock;
 *  model.ArtifactBlock, as the text route lists it). */
export type TextBlock = {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
  readonly markdown: string;
  readonly attributes?: readonly { readonly name: string; readonly value: string | number }[];
};

/** Whether `outer`'s range holds `inner`'s. */
const holds = (outer: TextBlock, inner: TextBlock) =>
  outer.from <= inner.from && inner.to <= outer.to;

/** The plan tasks of a text whose blocks at every depth are `blocks`: each block of type
 *  `plan_task`, in the order listed, its body the content blocks its range holds (PlanTask), in the
 *  order of their ranges. A block that holds the next block in that order is a container, whose
 *  own lines no content block holds; a nested `plan_task` and every block it holds are left out. */
export function planTasks(blocks: readonly TextBlock[]): PlanTask[] {
  return blocks.flatMap((task) => {
    if (task.type !== "plan_task") return [];
    const held = blocks
      .filter((block) => block !== task && holds(task, block))
      .sort((a, b) => a.from - b.from || b.to - a.to);
    const body: string[] = [];
    let nested: TextBlock | undefined;
    for (const [index, block] of held.entries()) {
      if (nested !== undefined && holds(nested, block)) continue;
      if (block.type === "plan_task") {
        nested = block;
        continue;
      }
      const next = held[index + 1];
      if (next === undefined || !holds(block, next)) body.push(block.markdown);
    }
    const attributes = new Map(task.attributes?.map((each) => [each.name, String(each.value)]));
    const serves = attributes.get("serves");
    const owner = attributes.get("owner");
    return [
      {
        id: task.id,
        steps: attributes.get("steps") ?? null,
        parent: attributes.get("parent") ?? null,
        ...(serves === undefined ? {} : { serves }),
        ...(owner === undefined ? {} : { owner }),
        body: body.join("\n\n"),
      },
    ];
  });
}
