import {
  appendFileSync,
  createReadStream,
  createWriteStream,
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, relative } from "node:path";
import { pipeline } from "node:stream/promises";
import {
  eighthName,
  formatShardOrder,
  type OrderDraw,
  type OrderShard,
  orderDraw,
  orderSeed,
  orderShard,
  rerunAgain,
  type ShardOrder,
  type ShardPlan,
  shardPlan,
} from "@legion/pi-shared/test/attempt-order-shards";
import {
  type AttemptKind,
  type AttemptOrder,
  ordersFor,
} from "@legion/pi-shared/test/attempt-orders";
import { ATTEMPT_KINDS } from "@legion/pi-shared/test/attempt-table";

const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 900, command: 500 };

const BATCH_ORDERS = 300;
const RUN_BOUND_MS = 480_000;
const BATCH_FILE_VARIABLE = "ATTEMPT_ORDERS_BATCH_FILE";
const USAGE = `the launcher, \`bun run test:orders:pi\`, writes each batch of the shard's orders to a file of its own and names it in ${BATCH_FILE_VARIABLE}`;

type Environment = Readonly<Record<string, string | undefined>>;

interface PiShardOrder {
  readonly kind: AttemptKind;
  readonly held: ShardOrder;
}

interface PiShard {
  readonly shard: OrderShard;
  readonly seed: number;
  readonly draw: OrderDraw;
  readonly plans: readonly { readonly kind: AttemptKind; readonly plan: ShardPlan }[];
  readonly orders: readonly PiShardOrder[];
  readonly batches: number;
}

export interface BatchOrder {
  readonly kind: AttemptKind;
  readonly name: string;
  readonly order: AttemptOrder;
}

interface BatchFile {
  readonly summary: string;
  readonly orders: readonly BatchOrder[];
}

function piShard(environment: Environment, seed: number): PiShard {
  const shard = orderShard(environment);
  const draw = orderDraw(environment);
  const plans = ATTEMPT_KINDS.map((kind) => ({
    kind,
    plan: shardPlan(ordersFor("pi", kind, "not-applicable"), shard, draw, {
      seed,
      count: RANDOM_ORDERS[kind],
    }),
  }));
  const orders = plans.flatMap(({ kind, plan }) => plan.orders.map((held) => ({ kind, held })));
  return { shard, seed, draw, plans, orders, batches: Math.ceil(orders.length / BATCH_ORDERS) };
}

function drawn(shard: PiShard): string {
  const { eighth, secondSeed } = shard.draw;
  const seeds =
    secondSeed === shard.seed ? `seed ${shard.seed}` : `seeds ${shard.seed} and ${secondSeed}`;
  return `${eighthName(eighth)} and ${seeds}`;
}

function batchOrders(shard: PiShard, index: number): readonly PiShardOrder[] {
  return shard.orders.slice(index * BATCH_ORDERS, (index + 1) * BATCH_ORDERS);
}

function batchFile(shard: PiShard, index: number, orders: readonly PiShardOrder[]): BatchFile {
  const first = index * BATCH_ORDERS;
  return {
    summary: `pi shard ${shard.shard.index}/${shard.shard.count} batch ${index}/${shard.batches} holds orders ${first} to ${first + orders.length - 1} of ${shard.orders.length}, of ${drawn(shard)}`,
    orders: orders.map(({ kind, held }) => ({
      kind,
      name: formatShardOrder(held),
      order: held.order,
    })),
  };
}

export function orderBatch(environment: Environment = process.env): BatchFile {
  const path = environment[BATCH_FILE_VARIABLE];
  if (path === undefined || path === "")
    throw new Error(`${BATCH_FILE_VARIABLE} is unset, so this process holds no batch: ${USAGE}`);
  const batch: BatchFile = JSON.parse(readFileSync(path, "utf8"));
  if (typeof batch.summary !== "string" || !Array.isArray(batch.orders))
    throw new Error(`${BATCH_FILE_VARIABLE} names ${path}, which holds no batch: ${USAGE}`);
  return batch;
}

const LAUNCHER = "bun ./test/attempt-orders-pi-batches.ts bun test <flags> <file>";

function batchCommand(argv: readonly string[]): {
  readonly command: readonly string[];
  readonly outfile: string | undefined;
} {
  if (argv[0] !== "bun" || argv[1] !== "test")
    throw new Error(
      `${LAUNCHER} runs one bun test command in batches, and was given ${JSON.stringify(argv)}`
    );
  const command = ["test"];
  let reporter: string | undefined;
  let outfile: string | undefined;
  for (let at = 2; at < argv.length; at++) {
    const word = argv[at];
    if (word === undefined) break;
    const equals = word.indexOf("=");
    const flag = equals < 0 ? word : word.slice(0, equals);
    if (flag !== "--reporter" && flag !== "--reporter-outfile") {
      command.push(word);
      continue;
    }
    const value: string | undefined = equals < 0 ? argv[++at] : word.slice(equals + 1);
    if (value === undefined) throw new Error(`${LAUNCHER}: ${flag} names no value`);
    if (flag === "--reporter") reporter = value;
    else outfile = value;
  }
  if (reporter !== undefined && reporter !== "junit")
    throw new Error(
      `${LAUNCHER}: --reporter=${reporter}, where the launcher writes Bun's JUnit report alone, merged from its batches'`
    );
  if ((reporter === undefined) !== (outfile === undefined))
    throw new Error(`${LAUNCHER}: --reporter=junit and --reporter-outfile=<path> come together`);
  return { command, outfile };
}

const TOTALS = ["tests", "assertions", "failures", "skipped", "time"] as const;
type Totals = Record<(typeof TOTALS)[number], number>;
type Outcome = "passed" | "failed" | "skipped";

interface BatchReport {
  readonly suites: string;
  readonly totals: Totals;
  readonly rows: readonly { readonly outcome: Outcome; readonly seconds: number }[];
  readonly faults: readonly string[];
}

const ROOT = /<testsuites((?:\s+[\w:-]+="[^"]*")*)\s*(\/?)>/;
const TESTCASE = /<testcase((?:\s+[\w:-]+="[^"]*")*)\s*(?:\/>|>([\s\S]*?)<\/testcase>)/g;
const ATTRIBUTE = /([\w:-]+)="([^"]*)"/g;
const ENTITY = /&(?:#x([0-9a-fA-F]+)|#([0-9]+)|(quot|amp|lt|gt|apos));/g;
const NAMED: Readonly<Record<string, string>> = {
  quot: '"',
  amp: "&",
  lt: "<",
  gt: ">",
  apos: "'",
};
const ESCAPED: Readonly<Record<string, string>> = {
  "&": "&amp;",
  "<": "&lt;",
  ">": "&gt;",
  '"': "&quot;",
  "\n": "&#10;",
};

function attributes(text: string): ReadonlyMap<string, string> {
  const read = new Map<string, string>();
  for (const [, name, value] of text.matchAll(ATTRIBUTE)) {
    if (name === undefined || value === undefined) continue;
    read.set(
      name,
      value.replace(ENTITY, (_, hex?: string, decimal?: string, named?: string) =>
        hex !== undefined
          ? String.fromCodePoint(Number.parseInt(hex, 16))
          : decimal !== undefined
            ? String.fromCodePoint(Number(decimal))
            : (NAMED[named ?? ""] ?? "")
      )
    );
  }
  return read;
}

function escaped(value: string): string {
  return value.replace(/[&<>"\n]/g, (character) => ESCAPED[character] ?? character);
}

function readBatchReport(path: string, orders: readonly BatchOrder[]): BatchReport | string {
  if (!existsSync(path)) return "it wrote no report";
  const xml = readFileSync(path, "utf8");
  const root = ROOT.exec(xml);
  const end = xml.lastIndexOf("</testsuites>");
  const empty = root?.[2] === "/";
  if (root === null || (!empty && end < root.index)) return "its report holds no <testsuites>";
  const counted = attributes(root[1] ?? "");
  const totals = Object.fromEntries(
    TOTALS.map((name) => [name, Number(counted.get(name) ?? Number.NaN)])
  ) as Totals;
  const uncounted = TOTALS.filter((name) => !Number.isFinite(totals[name]));
  if (uncounted.length > 0) return `its <testsuites> gives no ${uncounted.join(", ")}`;
  const suites = empty ? "" : xml.slice(root.index + root[0].length, end);
  const rows = [...suites.matchAll(TESTCASE)].map(([, row, body]) => {
    const read = attributes(row ?? "");
    const outcome: Outcome =
      body === undefined || !/<(failure|error|skipped)\b/.test(body)
        ? "passed"
        : /<(failure|error)\b/.test(body)
          ? "failed"
          : "skipped";
    return { name: read.get("name") ?? "", outcome, seconds: Number(read.get("time")) };
  });
  const faults: string[] = [];
  if (rows.length !== totals.tests)
    faults.push(`its <testsuites> counts ${totals.tests} tests and holds ${rows.length} rows`);
  if (rows.length !== orders.length)
    faults.push(`it reports ${rows.length} rows for its ${orders.length} orders`);
  const misnamed = orders.findIndex((order, at) => {
    const row = rows[at];
    return row !== undefined && row.name !== order.name;
  });
  const misnamedRow = rows[misnamed];
  const misnamedOrder = orders[misnamed];
  if (misnamedRow !== undefined && misnamedOrder !== undefined)
    faults.push(
      `its row ${misnamed} is ${JSON.stringify(misnamedRow.name)}, not ${JSON.stringify(misnamedOrder.name)}`
    );
  const skipped = rows.filter((row) => row.outcome === "skipped").length;
  if (skipped > 0) faults.push(`it skipped ${skipped} rows`);
  const failures = rows.filter((row) => row.outcome === "failed").length;
  if (failures !== totals.failures || skipped !== totals.skipped)
    faults.push("its failure or skipped count disagrees with its rows");
  const untimed = rows.filter((row) => !Number.isFinite(row.seconds)).length;
  if (untimed > 0) faults.push(`${untimed} of its rows give no time`);
  return { suites, totals, rows, faults };
}

function launcherEntry(name: string, message: string): string {
  const file = escaped(relative(process.cwd(), import.meta.path));
  return `\n  <testsuite name="${file}" file="${file}" tests="1" assertions="0" failures="1" skipped="0" time="0">\n    <testcase name="${escaped(name)}" classname="" time="0" file="${file}"><failure message="${escaped(message)}" /></testcase>\n  </testsuite>\n`;
}

async function writeReport(path: string, totals: Totals, suites: string): Promise<void> {
  writeFileSync(
    path,
    `<?xml version="1.0" encoding="UTF-8"?>\n<testsuites name="bun test" ${TOTALS.map((name) => `${name}="${totals[name]}"`).join(" ")}>`
  );
  await pipeline(createReadStream(suites), createWriteStream(path, { flags: "a" }));
  appendFileSync(path, "</testsuites>\n");
}

interface Tally {
  readonly cover: { orders: number; ms: number };
  readonly seeded: { orders: number; ms: number };
}

const MEMORY_SAMPLE_MS = 50;

function failure(error: unknown): string {
  if (error instanceof Error && "code" in error && typeof error.code === "string")
    return error.code;
  return String(error);
}

const PPID = /^PPid:\s*(\d+)$/m;
const VM_RSS = /^VmRSS:\s*(\d+) kB$/m;
const VM_HWM = /^VmHWM:\s*(\d+) kB$/m;
const ZOMBIE = /^State:\s*Z\b/m;

function statusBytes(status: string, field: RegExp): number | undefined {
  const value = field.exec(status);
  return value === null ? undefined : Number(value[1]) * 1024;
}

class ShardMemory {
  readonly #root: number | undefined;
  readonly #errors = new Map<string, string>();
  readonly #unavailable: string | undefined;
  readonly #highWaterAfterPlan: number | undefined;
  #highWater: number | undefined;
  #peak: number | undefined;
  #samples = 0;
  #dropped = 0;
  #largestFamily = 0;
  #childMaxRss: number | undefined;
  #timer: ReturnType<typeof setInterval> | undefined;
  #started = 0;
  #windowMs = 0;

  constructor() {
    if (process.platform !== "linux") {
      this.#unavailable = `the samples read /proc/<pid>/status, which is Linux's, and this host is ${process.platform}`;
      return;
    }
    let root: number;
    try {
      root = Number(readlinkSync("/proc/self"));
    } catch (error) {
      this.#unavailable = `/proc/self names no process: ${failure(error)}`;
      return;
    }
    if (!Number.isInteger(root) || root <= 0) {
      this.#unavailable = "/proc/self names no process number";
      return;
    }
    this.#root = root;
    this.#highWaterAfterPlan = this.#ownHighWater();
  }

  start(): void {
    if (this.#root === undefined || this.#timer !== undefined) return;
    this.#started = performance.now();
    this.#timer = setInterval(() => this.#sample(), MEMORY_SAMPLE_MS);
  }

  stop(): void {
    if (this.#timer === undefined) return;
    clearInterval(this.#timer);
    this.#timer = undefined;
    this.#windowMs = performance.now() - this.#started;
    this.#highWater = this.#ownHighWater();
  }

  batchEnded(batch: string, child: { resourceUsage(): { maxRSS: number } | undefined }): void {
    try {
      const usage = child.resourceUsage();
      if (usage === undefined) this.#error("resource usage", `${batch} gave no resource usage`);
      else this.#childMaxRss = Math.max(this.#childMaxRss ?? 0, usage.maxRSS);
    } catch (error) {
      this.#error("resource usage", `${batch}: ${failure(error)}`);
    }
  }

  line(shard: PiShard): string {
    const unavailable =
      this.#unavailable ??
      (this.#peak === undefined ? "no sample read the launcher's tree while a batch ran" : null);
    return `pi-shard-memory ${JSON.stringify({
      shard: `${shard.shard.index}/${shard.shard.count}`,
      seed: shard.seed,
      eighth: shard.draw.eighth,
      second_seed: shard.draw.secondSeed,
      sampled_peak_tree_rss_bytes: this.#peak ?? null,
      sample_interval_ms: MEMORY_SAMPLE_MS,
      samples: this.#samples,
      dropped_samples: this.#dropped,
      sampling_window_ms: Math.round(this.#windowMs),
      largest_live_processes: this.#largestFamily,
      child_max_rss_bytes: this.#childMaxRss ?? null,
      launcher_vmhwm_after_plan_bytes: this.#highWaterAfterPlan ?? null,
      launcher_vmhwm_bytes: this.#highWater ?? null,
      unavailable,
      metric_errors: [...this.#errors.values()],
    })}`;
  }

  #error(kind: string, detail: string): void {
    if (!this.#errors.has(kind)) this.#errors.set(kind, detail);
  }

  #ownHighWater(): number | undefined {
    try {
      const bytes = statusBytes(readFileSync("/proc/self/status", "utf8"), VM_HWM);
      if (bytes === undefined) this.#error("VmHWM", "/proc/self/status holds no VmHWM");
      return bytes;
    } catch (error) {
      this.#error("VmHWM", `/proc/self/status: ${failure(error)}`);
      return undefined;
    }
  }

  #sample(): void {
    const root = this.#root;
    if (root === undefined) return;
    try {
      const children = new Map<number, number[]>();
      const resident = new Map<number, number | undefined>();
      const zombies = new Set<number>();
      for (const name of readdirSync("/proc")) {
        if (!/^\d+$/.test(name)) continue;
        let status: string;
        try {
          status = readFileSync(`/proc/${name}/status`, "utf8");
        } catch (error) {
          const code = failure(error);
          if (code !== "ENOENT" && code !== "ESRCH")
            this.#error(`status ${code}`, `/proc/${name}/status: ${code}`);
          continue;
        }
        const parent = PPID.exec(status);
        if (parent === null) continue;
        const pid = Number(name);
        resident.set(pid, statusBytes(status, VM_RSS));
        if (ZOMBIE.test(status)) zombies.add(pid);
        const siblings = children.get(Number(parent[1]));
        if (siblings === undefined) children.set(Number(parent[1]), [pid]);
        else siblings.push(pid);
      }
      if (!resident.has(root)) {
        this.#error("launcher", `/proc/${root}/status could not be read`);
        this.#dropped++;
        return;
      }
      let bytes = 0;
      const family = [root];
      for (let at = 0; at < family.length; at++) {
        const pid = family[at];
        if (pid === undefined) break;
        const rss = resident.get(pid);
        if (rss !== undefined) bytes += rss;
        else if (!zombies.has(pid)) {
          this.#error("VmRSS", `/proc/${pid}/status, a live process of the tree, holds no VmRSS`);
          this.#dropped++;
          return;
        }
        family.push(...(children.get(pid) ?? []));
      }
      this.#peak = Math.max(this.#peak ?? 0, bytes);
      this.#samples++;
      this.#largestFamily = Math.max(this.#largestFamily, family.length);
    } catch (error) {
      this.#error("sample", failure(error));
      this.#dropped++;
    }
  }
}

async function runOrderBatches(argv: readonly string[]): Promise<number> {
  const launched = performance.now();
  const { command, outfile } = batchCommand(argv);
  const shard = piShard(process.env, orderSeed());
  for (const { plan } of shard.plans) console.log(plan.summary);
  const named = `pi shard ${shard.shard.index}/${shard.shard.count}`;
  const again = rerunAgain("pi", shard.shard, shard.seed, shard.draw);
  const total = shard.orders.length;
  if (total === 0) {
    console.error(`${named} holds no orders, so no batch runs`);
    return 1;
  }
  console.log(
    `${named} holds ${total} orders of ${drawn(shard)}, run in ${shard.batches} batches of at most ${BATCH_ORDERS}, each a bun test process of its own; ${again}`
  );
  const memory = new ShardMemory();
  const spent: Record<AttemptKind, Tally> = {
    plain: { cover: { orders: 0, ms: 0 }, seeded: { orders: 0, ms: 0 } },
    command: { cover: { orders: 0, ms: 0 }, seeded: { orders: 0, ms: 0 } },
  };
  const totals: Totals = { tests: 0, assertions: 0, failures: 0, skipped: 0, time: 0 };
  let failed = 0;
  let ran = 0;
  let ended = 0;
  const scratch = mkdtempSync(join(tmpdir(), "pi-order-batches-"));
  const suites = join(scratch, "testsuites.xml");
  const started = performance.now();
  let rowSeconds = 0;
  const launcherFailure = (batch: string, message: string): void => {
    appendFileSync(suites, launcherEntry(batch, message));
    totals.tests++;
    totals.failures++;
  };
  const outOfTime = (batch: string, what: string): void => {
    const message = `${named} reached the launcher's ${RUN_BOUND_MS / 1000} s bound ${((performance.now() - launched) / 1000).toFixed(1)} s after its start, so ${what}, and the run fails: ${ran} of its ${total} orders ran, in the ${ended} of its ${shard.batches} batches that ended; it holds ${drawn(shard)}, and ${again}`;
    console.error(message);
    launcherFailure(batch, message);
    failed++;
  };
  try {
    writeFileSync(suites, "");
    memory.start();
    for (let index = 0; index < shard.batches; index++) {
      const orders = batchOrders(shard, index);
      const first = index * BATCH_ORDERS;
      const batch = `batch ${index}/${shard.batches} (orders ${first} to ${first + orders.length - 1})`;
      const left = launched + RUN_BOUND_MS - performance.now();
      if (left <= 0) {
        outOfTime(batch, `it starts no ${batch}`);
        break;
      }
      const reportPath = join(scratch, `batch-${index}.xml`);
      const filePath = join(scratch, `batch-${index}.json`);
      const file = batchFile(shard, index, orders);
      writeFileSync(filePath, JSON.stringify(file));
      const batchStarted = performance.now();
      const child = Bun.spawn(
        [process.execPath, ...command, "--reporter=junit", `--reporter-outfile=${reportPath}`],
        {
          env: { ...process.env, [BATCH_FILE_VARIABLE]: filePath },
          stdin: "ignore",
          stdout: "inherit",
          stderr: "inherit",
        }
      );
      const outOfBound = Promise.withResolvers<"bound">();
      const bound = setTimeout(() => outOfBound.resolve("bound"), left);
      const exited = await Promise.race([child.exited, outOfBound.promise]);
      clearTimeout(bound);
      if (exited === "bound") {
        child.kill("SIGKILL");
        await child.exited;
        memory.batchEnded(batch, child);
        outOfTime(
          batch,
          `it stopped ${batch}, which had run for ${((performance.now() - batchStarted) / 1000).toFixed(1)} s`
        );
        break;
      }
      const status = exited;
      memory.batchEnded(batch, child);
      const ending =
        child.signalCode === null ? `exit status ${status}` : `signal ${child.signalCode}`;
      const report = readBatchReport(reportPath, file.orders);
      rmSync(reportPath, { force: true });
      rmSync(filePath, { force: true });
      const faults = typeof report === "string" ? [report] : [...report.faults];
      let passed = 0;
      let seconds = 0;
      let failures = 0;
      if (typeof report !== "string") {
        appendFileSync(suites, report.suites);
        for (const name of TOTALS) totals[name] += report.totals[name];
        for (const [at, row] of report.rows.entries()) {
          if (Number.isFinite(row.seconds)) seconds += row.seconds;
          if (row.outcome === "failed") failures++;
          const order = orders[at];
          if (row.outcome !== "passed" || order === undefined || faults.length > 0) continue;
          passed++;
          const kind = spent[order.kind];
          const into = order.held.selection.selection === "random" ? kind.seeded : kind.cover;
          into.orders++;
          into.ms += row.seconds * 1000;
        }
      }
      if ((status !== 0 || child.signalCode !== null) && failures === 0)
        faults.push(`it ended with ${ending} and reported no failed row`);
      if (faults.length > 0) launcherFailure(batch, `${batch}: ${faults.join("; ")}`);
      rowSeconds += seconds;
      ran += orders.length;
      ended++;
      const verdict = [...(failures > 0 ? [`${failures} rows failed`] : []), ...faults];
      if (status !== 0 || child.signalCode !== null || verdict.length > 0) failed++;
      console.log(
        `${named} ${batch}: ${ending}, ${passed} of ${orders.length} orders passed; its rows took ${seconds.toFixed(1)} s of its ${((performance.now() - batchStarted) / 1000).toFixed(1)} s${verdict.length > 0 ? `; ${verdict.join("; ")}` : ""}`
      );
    }
    memory.stop();
    for (const { kind, plan } of shard.plans) {
      const { cover, seeded } = spent[kind];
      console.log(
        `Completed ${cover.orders + seeded.orders} of ${plan.orders.length} orders for pi/${kind}/not-applicable: ${cover.orders} transition-cover orders in ${Math.round(cover.ms)} ms, ${seeded.orders} seeded orders in ${Math.round(seeded.ms)} ms`
      );
    }
    console.log(
      `${named} ran ${ended} of its ${shard.batches} batches in ${((performance.now() - started) / 1000).toFixed(1)} s, of which their rows took ${rowSeconds.toFixed(1)} s`
    );
    if (failed > 0) console.error(`${named}: ${failed} of ${shard.batches} batches failed`);
    if (outfile !== undefined) await writeReport(outfile, totals, suites);
  } finally {
    memory.stop();
    console.log(memory.line(shard));
    rmSync(scratch, { recursive: true, force: true });
  }
  return failed === 0 ? 0 : 1;
}

if (import.meta.main) process.exit(await runOrderBatches(process.argv.slice(2)));
