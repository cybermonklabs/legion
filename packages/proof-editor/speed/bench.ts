import { createReadStream, createWriteStream } from "node:fs";
import { createInterface } from "node:readline";
import { parseArgs } from "node:util";

const { values } = parseArgs({
  options: {
    engine: { type: "string" },
    schema: { type: "string" },
    requests: { type: "string" },
    out: { type: "string" },
    calls: { type: "string", default: "200" },
    warm: { type: "string", default: "300" },
    "warm-for": { type: "string", default: "60" },
  },
});
const clock = globalThis as { speedClock?: () => number };
let first = 0;
let last = 0;
clock.speedClock = () => {
  last = performance.now();
  first ||= last;
  return last;
};
await import(values.engine as string);
const { dispatchEngine } = globalThis as unknown as {
  dispatchEngine: { install(schema: string): void; ready(): boolean; call(request: string): string };
};
dispatchEngine.install(await Bun.file(values.schema as string).text());
while (!dispatchEngine.ready()) await Bun.sleep(1);

const out = createWriteStream(values.out as string);
const calls = Number(values.calls);
for (const path of (values.requests as string).split(",")) {
  const lines: string[] = [];
  for await (const line of createInterface({ input: createReadStream(path) })) lines.push(line);
  const { rows, form, text } = JSON.parse(lines[0] as string) as { rows: number; form: string; text: string };
  const cases = lines.slice(1).map((line) => JSON.parse(line) as { between: number; edit: string; near: boolean; request: string });
  const call = (one: (typeof cases)[number]) => {
    const request = new TextDecoder().decode(new TextEncoder().encode(form === "whole" ? `${one.request.slice(0, -1)}${text}}` : one.request));
    first = 0;
    const began = performance.now();
    const answer = dispatchEngine.call(request);
    return { all: performance.now() - began, began, request, answer };
  };
  const began = performance.now();
  for (let i = 0; i < Number(values.warm) && performance.now() - began < Number(values["warm-for"]) * 1000; i++)
    call(cases[(i * 37) % cases.length] as (typeof cases)[number]);
  for (const between of new Set(cases.map((one) => one.between))) {
    const own = cases.filter((one) => one.between === between);
    const all: number[] = [];
    for (let i = 0; i < calls; i++) {
      const one = own[i % own.length] as (typeof own)[number];
      const got = call(one);
      const answer = JSON.parse(got.answer) as { error?: { message: string }; times?: Record<string, number> };
      if (answer.error && i < 3) console.log(`Bun ${rows} blocks, ${between} between: ${answer.error.message}`);
      all.push(got.all);
      const { times = {} } = answer;
      const known = Object.values(times).reduce((sum, n) => sum + n, 0);
      out.write(
        `${JSON.stringify({ engine: "Bun", form, rows, between, edit: one.edit, near: one.near, bytes: got.request.length, out: got.answer.length, all: got.all, parts: { ...times, text: got.all - known }, ...(answer.error ? { error: answer.error.message } : {}) })}\n`
      );
    }
    all.sort((a, b) => a - b);
    const q = (p: number) => (all[Math.min(all.length - 1, Math.floor(all.length * p))] as number).toFixed(2).padStart(8);
    console.log(`Bun ${String(rows).padStart(6)} blocks ${form.padEnd(6)} ${String(between).padStart(3)} between: median ${q(0.5)} ms, p99 ${q(0.99)}, most ${q(1)}`);
  }
}
out.end();
