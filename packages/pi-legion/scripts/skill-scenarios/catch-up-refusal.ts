/** Why the catch-up of a case cannot be written from the record as of its moment: the stage
 * records the reason in `rebuild.jsonl` and refuses the case (rebuild.ts). */
export class CatchUpRefusal extends Error {}
