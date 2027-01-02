import { createReadStream } from "node:fs";
import { createInterface } from "node:readline";
import { Step } from "@milkdown/kit/prose/transform";
import { sound } from "../src/steps/carry";
import { stepsOp, type StepsAnswer, type StepsRequest } from "../src/engine-steps";
import { windowOf } from "../src/engine-window";
import { schema } from "./texts";

const read = async (path: string) => {
  const lines: string[] = [];
  for await (const line of createInterface({ input: createReadStream(path) })) lines.push(line);
  return lines.map((line) => JSON.parse(line));
};
const [, , wholePath, windowPath] = process.argv;
const [head, ...whole] = await read(wholePath as string);
const [, ...part] = await read(windowPath as string);
const blocks = JSON.parse(head.text) as object[];
const answers = stepsOp(schema);
const run = (request: StepsRequest): StepsAnswer => {
  const answer = answers(request, 0);
  if ("outside" in answer) throw new Error(answer.outside);
  return answer;
};
const counts: Record<string, number> = {};
const count = (name: string) => {
  counts[name] = (counts[name] ?? 0) + 1;
};
const applied = (answer: StepsAnswer) => {
  let doc = schema.topNodeType.create(
    null,
    blocks.map((block) => schema.nodeFromJSON(block))
  );
  for (const { step } of answer.steps) {
    const next = Step.fromJSON(schema, step as never).apply(doc);
    if (!next.doc) throw new Error(next.failed as string);
    doc = next.doc;
  }
  return doc;
};
const rebuilt = (answer: StepsAnswer, entries: readonly [number, number, number][]) =>
  schema.topNodeType.create(
    null,
    answer.blocks.flatMap((one) =>
      "block" in one
        ? [schema.nodeFromJSON(one.block)]
        : entries
            .slice(one[0], one[1])
            .flatMap(([from, to]) => blocks.slice(from, to).map((block) => schema.nodeFromJSON(block)))
    )
  );
const sizes = blocks.map((block) => schema.nodeFromJSON(block).nodeSize);
whole.forEach((one, i) => {
  const sent = JSON.parse(part[i].request) as StepsRequest;
  const chosen = windowOf(sizes, sent.since.map(({ map }) => map), part[i].at).map(({ from, to, size }) => [from, to, size]);
  count(JSON.stringify(chosen) === JSON.stringify(part[i].entries) ? "Go and the proof choose the same window" : "GO CHOOSES ANOTHER WINDOW");
  const name = `${one.between} ${one.edit} ${one.near ? "near" : "far"}`;
  const full = run({ ...JSON.parse(`${one.request.slice(0, -1)}[]}`), blocks } as StepsRequest);
  const all = applied(full);
  if (!sound(all)) count("whole: the text breaks the schema");
  if (!rebuilt(full, one.entries).eq(all)) count("whole: the blocks are not what the steps give");
  const ways = full.results.map(({ way, why }) => `${way ?? "-"}${why ? ` ${why}` : ""}`).join("+");
  count(`result ${one.edit} ${one.between ? (one.near ? "near" : "far") : "newest"}: ${ways || "as sent"}, ${full.steps.length} steps`);
  try {
    const less = run(JSON.parse(part[i].request) as StepsRequest);
    const text = applied(less);
    if (!text.eq(all)) {
      count("WINDOW: another text");
      console.log(name, JSON.stringify(full.steps).slice(0, 600), "\n   ", JSON.stringify(less.steps).slice(0, 600));
    } else if (!rebuilt(less, part[i].entries).eq(all)) count("WINDOW: the blocks are not what the steps give");
    else if (JSON.stringify(less.steps) !== JSON.stringify(full.steps) || JSON.stringify(less.results) !== JSON.stringify(full.results)) count("window: the same text, other steps or results");
    else count("window: the same");
  } catch (error) {
    count(`WINDOW: ${(error as Error).message.slice(0, 90)}`);
  }
});
console.log(JSON.stringify(counts, null, 1));
