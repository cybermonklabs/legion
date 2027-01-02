import { readFileSync } from "node:fs";
import { createInterface } from "node:readline";
import { parseArgs } from "node:util";
import { Fragment, type Node as PmNode, Slice } from "@milkdown/kit/prose/model";
import { ReplaceStep, Step } from "@milkdown/kit/prose/transform";
import { seenIn } from "../src/engine-window";
import { mapOf, type Went } from "../src/steps/carry";
import { batchOf, type CaseFile, linesOf } from "./cases";
import { rng, schema, Writer } from "./texts";

const { values } = parseArgs({
  options: {
    docs: { type: "string" },
    writers: { type: "string", default: "6" },
    seconds: { type: "string", default: "60" },
    away: { type: "string", default: "0" },
  },
});
const AWAY = Number(values.away);
const SECONDS = Number(values.seconds);
const EVERY = 200;
const say = (line: string) => process.stdout.write(`${line}\n`);
const late = (run: () => void) => (AWAY ? setTimeout(run, AWAY) : run());
const shown: number[] = [];
const saved: number[] = [];
let lag = 0;
let enters = 0;
const LETTER = new Slice(Fragment.from(schema.text("x")), 0, 0);

interface Letter {
  readonly key: string;
  readonly typed: number;
  readonly enter: boolean;
}
interface Commit {
  readonly key: string;
  readonly step: { readonly from: number };
  readonly map: Went;
}

class Doc {
  readonly texts: PmNode[];
  readonly typed = new Map<string, number>();
  readonly pages: Page[] = [];
  constructor(
    readonly number: number,
    doc: PmNode
  ) {
    this.texts = [doc];
  }
  take(from: number, steps: readonly Commit[], of: number): void {
    steps.forEach((commit, i) => {
      const at = from + i;
      if (at + 1 !== this.texts.length) throw new Error(`step ${at} came after ${this.texts.length - 1}`);
      const next = Step.fromJSON(schema, commit.step as never).apply(this.texts[at] as PmNode).doc;
      if (!next) throw new Error("a step of the server does not fit");
      this.texts.push(next);
    });
    this.pages.forEach((page, i) => {
      late(() => page.take(from, steps, i === of));
    });
  }
}

class Page {
  private version = 0;
  private waiting: Letter[] = [];
  private out = 0;
  private typed = 0;
  private batches = 0;
  private readonly writer: Writer;
  constructor(
    readonly doc: Doc,
    readonly name: string,
    private at: number,
    seed: number
  ) {
    this.writer = new Writer(rng(seed));
  }
  get rests(): boolean {
    return !this.waiting.length && this.version === this.doc.texts.length - 1;
  }
  type(enter: boolean): void {
    const key = `${this.name}:${++this.typed}/0`;
    const now = performance.now();
    if (enter) enters++;
    else this.doc.typed.set(key, now);
    this.waiting.push({ key, typed: now, enter });
    this.flush();
  }
  take(from: number, steps: readonly Commit[], own: boolean): void {
    const now = performance.now();
    steps.forEach((commit, i) => {
      if (from + i !== this.version) throw new Error("a page lost a step");
      this.version++;
      this.at = mapOf(commit.map).map(this.at, own ? 1 : -1);
      const typed = this.doc.typed.get(commit.key);
      if (typed !== undefined && !own) shown.push(now - typed);
    });
    if (own) {
      for (const letter of this.waiting.splice(0, this.out)) saved.push(now - letter.typed);
      this.out = 0;
    }
    this.flush();
  }
  private line(): Slice {
    const { paragraph } = schema.nodes as { paragraph: NonNullable<typeof schema.nodes.paragraph> };
    const lines = [paragraph.create(), paragraph.create({ blockId: this.writer.id() })];
    return new Slice(Fragment.from(lines), 1, 1);
  }
  private flush(): void {
    if (this.out || !this.waiting.length) return;
    const { version, at } = this;
    const letters = this.waiting.slice();
    this.out = letters.length;
    const first = this.typed - letters.length;
    let end = at;
    const steps = letters.map(({ enter }) => {
      const step = new ReplaceStep(end, end, enter ? this.line() : LETTER);
      end += enter ? 2 : 1;
      return [step];
    });
    const batch = batchOf(this.name, "type", steps, this.doc.texts[version] as PmNode, version, first);
    const line = JSON.stringify({
      doc: this.doc.number,
      page: this.doc.pages.indexOf(this),
      version,
      batch,
      at: [[at, at], ...seenIn(batch.waiting, schema)],
      ids: [this.writer.id(), this.writer.id()],
      letters: letters.length,
    });
    this.batches++;
    late(() => say(line));
  }
}

const r = rng(99);
const docs = (values.docs as string).split(",").map((path, number) => {
  const file = JSON.parse(readFileSync(path, "utf8")) as CaseFile;
  const doc = new Doc(
    number,
    schema.topNodeType.create(
      null,
      file.blocks.map(({ block }) => schema.nodeFromJSON(block))
    )
  );
  const lines = linesOf(doc.texts[0] as PmNode).filter(({ node }) => node.content.size > 45);
  for (let i = 0; i < Number(values.writers); i++) {
    const line = lines.splice(r.int(lines.length), 1)[0];
    if (!line) throw new Error("fewer lines than writers");
    doc.pages.push(new Page(doc, `d${number}w${i}`, line.pos + 30, 1000 * number + i));
  }
  return doc;
});
const pages = docs.flatMap((doc) => doc.pages);
const q = (all: number[], p: number) => {
  const sorted = [...all].sort((a, b) => a - b);
  return Math.round(sorted[Math.min(sorted.length - 1, Math.floor(sorted.length * p))] ?? 0);
};

const input = createInterface({ input: process.stdin });
input.on("line", (line) => {
  if (line === "go") return void start();
  const { doc, page, from, steps } = JSON.parse(line) as {
    doc: number;
    page: number;
    from: number;
    steps: Commit[];
  };
  (docs[doc] as Doc).take(from, steps, page);
});
say("ready");

async function start(): Promise<void> {
  const began = performance.now();
  const end = began + SECONDS * 1000;
  await Promise.all(
    pages.map(async (page) => {
      let next = began + r() * EVERY;
      while (next < end) {
        await Bun.sleep(Math.max(0, next - performance.now()));
        lag = Math.max(lag, performance.now() - next);
        page.type(r() < 1 / 60);
        next += EVERY * (0.5 + r());
      }
    })
  );
  const stopped = performance.now();
  while (!pages.every((page) => page.rests)) {
    if (performance.now() - stopped > 30_000) break;
    await Bun.sleep(20);
  }
  const rested = pages.every((page) => page.rests);
  const typed = docs.reduce((sum, doc) => sum + doc.typed.size, 0);
  const more = docs.reduce(
    (sum, { texts }) => sum + (texts.at(-1) as PmNode).content.size - (texts[0] as PmNode).content.size,
    0
  );
  const line = (all: number[]) => `median ${q(all, 0.5)} p95 ${q(all, 0.95)} p99 ${q(all, 0.99)} most ${q(all, 1)} ms`;
  say(
    `#${typed} letters and ${enters} times Enter typed, ${more} places more in the texts (${typed + 2 * enters} expected), ${rested ? "all pages came to rest" : "the pages did not come to rest"} ${Math.round(performance.now() - stopped)} ms after the last one; the writers' own clock was late by ${Math.round(lag)} ms at most; letter to saved ${line(saved)}; letter to another page ${line(shown)}`
  );
  input.close();
  process.stdin.destroy();
}
