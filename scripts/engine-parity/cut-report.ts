import { parseArgs } from "node:util";
import { type BlockCutRecord, compareBlockCuts } from "./block-cuts.ts";
import { stableJSON } from "./canonical.ts";
import { jsonlWriter, records } from "./jsonl.ts";

const { values } = parseArgs({
  options: {
    inputs: { type: "string" },
    base: { type: "string" },
    head: { type: "string" },
    out: { type: "string" },
  },
});
if (!values.inputs || !values.base || !values.head || !values.out) {
  console.error(
    "usage: bun cut-report.ts --inputs <jsonl> --base <jsonl> --head <jsonl> --out <jsonl>"
  );
  process.exit(2);
}
const inputs = records<{ id: string; source: string; md?: string }>(values.inputs);
const heads = records<BlockCutRecord>(values.head);
const report = jsonlWriter(values.out);
const classes: Record<string, number> = {};
let examined = 0;
let mismatches = 0;
for (const base of records<BlockCutRecord>(values.base)) {
  const head = heads.next().value;
  const input = inputs.next().value;
  if (!input || !head || input.id !== base.id || head.id !== base.id) {
    throw Error("the cut dumps do not follow the inputs line for line");
  }
  const result = compareBlockCuts(base, head);
  const inventory = [];
  for (const block of head.blocks.filter((block) => block.context === "item")) {
    examined++;
    const modes = (["body", "latest"] as const).filter(
      (mode) => stableJSON(block[`parsed_${mode}`]) !== stableJSON(block[`in_place_${mode}`])
    );
    if (block.refusal || modes.length === 0) continue;
    const previous = base.blocks.find(
      (other) => other.context === "item" && other.from === block.from && other.to === block.to
    );
    const compared = compareBlockCuts(
      { ...base, blocks: previous ? [previous] : [] },
      { ...head, blocks: [block] }
    );
    const shape = compared.counts?.trailingWhitespaceCodeLines
      ? "trailing whitespace-only code lines"
      : "code-span continuation tab";
    const outcome =
      previous &&
      previous.refusal === block.refusal &&
      modes.every((mode) => stableJSON(previous[mode]) === stableJSON(block[mode]))
        ? "unchanged main final answer"
        : "candidate final answer changed";
    const name = `${shape}: ${outcome}`;
    classes[name] = (classes[name] ?? 0) + 1;
    mismatches++;
    inventory.push({ from: block.from, to: block.to, modes, shape, outcome });
  }
  if (
    inventory.length > 0 ||
    result.fields.some(([, difference]) => difference !== undefined) ||
    (result.counts?.bytesOnly ?? 0) > 0
  ) {
    report.write({ input, inventory, ...result, base, head });
  }
}
if (!inputs.next().done || !heads.next().done) throw Error("a cut dump ended before its inputs");
report.close();
console.log(JSON.stringify({ examined, mismatches, classes }));
