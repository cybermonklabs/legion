/**
 * The batches of one shard of the Oh My Pi attempt orders, and the launcher that runs a shard in
 * them (package.json's test:orders:pi):
 *
 *   bun ./test/attempt-orders-pi-batches.ts bun test <flags> ./test/attempt-orders-pi-transitions.ts
 *
 * Every simulated process of an order loads the extension afresh, under a module specifier of its
 * own (`PiOrderDriver.start`), and Bun keeps each module a process loads until the process ends:
 * it has no API that unloads one, so one process of a whole shard grows with each order it runs.
 * So the launcher runs the shard's orders in batches of at most BATCH_ORDERS, one after another,
 * each a `bun test` of the command it is given that registers only its own batch's orders
 * (`orderBatch`). A batch process holds at most one batch, while the launcher retains the shard's
 * plan beside it.
 *
 * The launcher picks the fixed seed once, drawing one where ATTEMPT_ORDERS_SEED is unset, reads
 * the eighth of the transition cover and the second seed once (`orderDraw`: from
 * ATTEMPT_ORDERS_EIGHTH and ATTEMPT_ORDERS_SECOND_SEED, or else from the digest file
 * ATTEMPT_ORDERS_DIGEST_FILE names), builds the shard's plan once and prints each kind's plan and
 * the line that runs the shard again. It writes each batch's own orders, with their row
 * names, to a file of its scratch directory that ATTEMPT_ORDERS_BATCH_FILE names, so a batch
 * builds no graph, cover or plan of its own. It hands each batch Bun's JUnit reporter with a
 * report of its own and reads it: the run fails when a batch exits non-zero, writes no report, or
 * reports other rows than its orders in their order, or a row skipped. Given Bun's
 * `--reporter=junit --reporter-outfile=<path>`, as Bazel's runner appends them, it writes one report
 * there: each batch's testsuites as Bun wrote them, and a failed entry of the launcher's own for
 * each batch whose report is missing or does not hold its orders. After the batches it prints, for
 * each kind, its passed orders of the whole shard and the seconds Bun's reports give their rows,
 * and one `pi-shard-memory` line: the memory of the launcher and its batches (ShardMemory).
 *
 * The launcher ends the run RUN_BOUND_MS after its start: it stops the batch process that is
 * running, starts no other, and fails, naming the shard, the eighth, both seeds, the line that
 * runs the shard again and how many orders ran. Bazel bounds the order targets, long tests, at
 * 900 s in CI, so this is their 480 s bound; each order
 * keeps the row guard of the command it is given (`--timeout`).
 */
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

/**
 * Each kind's fixed count of seeded random orders, for each of the run's two seeds. One seed's
 * orders may add a tenth of the whole cover's time. After the batches the launcher prints, for
 * each kind, the milliseconds its passed cover orders and seeded orders took, so a reader can
 * compare them with that bound; nothing enforces it
 * (`.github/ci-notes/ci-job-test-arm64.md#the-attempt-order-targets` gives the readings).
 */
const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 900, command: 500 };

/**
 * The orders one batch holds at most. Each batch starts Bun, loads the harness and reads its
 * orders from its batch file, so a smaller batch gives a shard more of those starts, and a larger
 * one a higher peak.
 */
const BATCH_ORDERS = 300;
/**
 * The bound on a whole run of the launcher, from its start. Bazel bounds the order targets, long
 * tests, at 900 s in CI, so the launcher holds their 480 s itself.
 */
const RUN_BOUND_MS = 480_000;
/** The path of the file that holds the orders of the batch one `bun test` process runs. */
const BATCH_FILE_VARIABLE = "ATTEMPT_ORDERS_BATCH_FILE";
const USAGE = `the launcher, \`bun run test:orders:pi\`, writes each batch of the shard's orders to a file of its own and names it in ${BATCH_FILE_VARIABLE}`;

type Environment = Readonly<Record<string, string | undefined>>;

/** One order of the shard, with the kind whose driver runs it. */
interface PiShardOrder {
  readonly kind: AttemptKind;
  readonly held: ShardOrder;
}

interface PiShard {
  readonly shard: OrderShard;
  /** The fixed seed. */
  readonly seed: number;
  /** The eighth of the transition cover and the second seed. */
  readonly draw: OrderDraw;
  readonly plans: readonly { readonly kind: AttemptKind; readonly plan: ShardPlan }[];
  /** Each kind's orders, in the order of ATTEMPT_KINDS: the order the batches take them in. */
  readonly orders: readonly PiShardOrder[];
  readonly batches: number;
}

/** One order of a batch as its batch file holds it: the kind whose driver runs it, the name of
 *  its row, which its failure starts with, and the order. */
export interface BatchOrder {
  readonly kind: AttemptKind;
  readonly name: string;
  readonly order: AttemptOrder;
}

/** A batch file: the line the batch prints first, and its orders in the order it runs them. */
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

/** The eighth of the transition cover and the seeds `shard`'s orders come from. */
function drawn(shard: PiShard): string {
  const { eighth, secondSeed } = shard.draw;
  const seeds =
    secondSeed === shard.seed ? `seed ${shard.seed}` : `seeds ${shard.seed} and ${secondSeed}`;
  return `${eighthName(eighth)} and ${seeds}`;
}

function batchOrders(shard: PiShard, index: number): readonly PiShardOrder[] {
  return shard.orders.slice(index * BATCH_ORDERS, (index + 1) * BATCH_ORDERS);
}

/** The batch file of batch `index` of `shard`, whose orders are `orders`. */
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

/**
 * The orders of the batch this `bun test` process runs, from the batch file that
 * ATTEMPT_ORDERS_BATCH_FILE names, which the launcher writes. A process without it is refused,
 * since its orders could be no batch of a run.
 */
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

/** The `bun test` command each batch runs, less its first word, and the report it was asked for. */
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

/** One batch's JUnit report, read against the orders the batch holds. */
interface BatchReport {
  /** What Bun wrote between `<testsuites>` and `</testsuites>`, as it wrote it. */
  readonly suites: string;
  readonly totals: Totals;
  /** Each row's outcome and seconds, in the report's order. */
  readonly rows: readonly { readonly outcome: Outcome; readonly seconds: number }[];
  /** Each way the rows are not the batch's orders, one row each, in order, none skipped. */
  readonly faults: readonly string[];
}

// The tags and attributes Bun 1.4.4 writes: an attribute's value holds no `"`, which Bun writes
// `&quot;`, and a row's body no `<` but its tags', so its first `</testcase>` ends it.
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

/** The report Bun wrote at `path`, or why there is none to read. */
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

/** A failed entry of the launcher's own, for a batch whose report does not hold its orders, or
 *  for the batch the launcher's bound stopped or kept from starting. */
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

/** How often, in ms, the launcher samples its process tree's memory while a batch runs. */
const MEMORY_SAMPLE_MS = 50;

/** The errno code of a failed read, or else its message. */
function failure(error: unknown): string {
  if (error instanceof Error && "code" in error && typeof error.code === "string")
    return error.code;
  return String(error);
}

// The fields of /proc/<pid>/status the samples read.
const PPID = /^PPid:\s*(\d+)$/m;
const VM_RSS = /^VmRSS:\s*(\d+) kB$/m;
const VM_HWM = /^VmHWM:\s*(\d+) kB$/m;
const ZOMBIE = /^State:\s*Z\b/m;

/** The kB value `field` matches in a /proc status file, in bytes, or undefined if none. */
function statusBytes(status: string, field: RegExp): number | undefined {
  const value = field.exec(status);
  return value === null ? undefined : Number(value[1]) * 1024;
}

/**
 * The memory of one shard's run, which the line `pi-shard-memory {…}` reports after the batches.
 *
 * Its measure, sampled_peak_tree_rss_bytes, is the largest of its samples. A sample, taken every
 * MEMORY_SAMPLE_MS while the launcher awaits a batch, sums VmRSS over the launcher, which holds
 * the whole shard's plan, and every live process below it, each found through the PPid its
 * /proc/<pid>/status gives; a page two of those processes share counts once for each. The sum
 * holds the launcher and its descendants only: the processes above the launcher, `bun run` and
 * Bazel's runner.sh among them, and the leg's other processes are not in it. A process whose
 * status shows State Z counts no bytes, and a sample in which any other process of the tree shows
 * no VmRSS, or the launcher's status cannot be read, is dropped (dropped_samples). The timer fires
 * only while the launcher's event loop is idle, so no sample falls while the launcher builds the
 * plan or reads a batch's report. So launcher_vmhwm_after_plan_bytes, the kernel's high-water mark
 * of the launcher's own RSS once the plan is built, holds the planning peak, and
 * launcher_vmhwm_bytes the launcher's own peak over the run. child_max_rss_bytes is the largest
 * maxRSS that Bun reports in the resource usage of a batch process once it has exited. It is the
 * runtime's figure, not one the launcher measures for a batch alone, and it shows nothing of the
 * tree's sum. A value no read gave is null, and `unavailable` says why the measure has none;
 * nothing here changes a batch's verdict.
 */
class ShardMemory {
  /** This process's number in /proc, or undefined where /proc names none. */
  readonly #root: number | undefined;
  readonly #errors = new Map<string, string>();
  readonly #unavailable: string | undefined;
  readonly #highWaterAfterPlan: number | undefined;
  #highWater: number | undefined;
  #peak: number | undefined;
  #samples = 0;
  /** Samples dropped because a read left the tree's sum unknown. */
  #dropped = 0;
  #largestFamily = 0;
  #childMaxRss: number | undefined;
  /** The sample timer while it runs. */
  #timer: ReturnType<typeof setInterval> | undefined;
  #started = 0;
  #windowMs = 0;

  /** Made once the plan is built, before the first batch. */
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

  /** Starts the samples, before the first batch. */
  start(): void {
    if (this.#root === undefined || this.#timer !== undefined) return;
    this.#started = performance.now();
    this.#timer = setInterval(() => this.#sample(), MEMORY_SAMPLE_MS);
  }

  /** Ends the samples, after the last batch; a later call does nothing. */
  stop(): void {
    if (this.#timer === undefined) return;
    clearInterval(this.#timer);
    this.#timer = undefined;
    this.#windowMs = performance.now() - this.#started;
    this.#highWater = this.#ownHighWater();
  }

  /** Takes the maxRSS that Bun reports for a batch process that has exited. */
  batchEnded(batch: string, child: { resourceUsage(): { maxRSS: number } | undefined }): void {
    try {
      const usage = child.resourceUsage();
      if (usage === undefined) this.#error("resource usage", `${batch} gave no resource usage`);
      else this.#childMaxRss = Math.max(this.#childMaxRss ?? 0, usage.maxRSS);
    } catch (error) {
      this.#error("resource usage", `${batch}: ${failure(error)}`);
    }
  }

  /** The line that reports the run's memory. */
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

  /** Keeps the first error of each kind, so a read that fails in every sample is printed once. */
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
      // Each process's VmRSS in bytes, undefined where its status holds none.
      const resident = new Map<number, number | undefined>();
      // The processes whose status shows State Z: a zombie holds no resident memory.
      const zombies = new Set<number>();
      for (const name of readdirSync("/proc")) {
        if (!/^\d+$/.test(name)) continue;
        let status: string;
        try {
          status = readFileSync(`/proc/${name}/status`, "utf8");
        } catch (error) {
          const code = failure(error);
          // A process can exit between the read of /proc and the read of its status.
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
          // A live process of the tree with no VmRSS leaves the sum unknown: drop the sample.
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

/**
 * Runs the shard ATTEMPT_ORDERS_SHARD names in batches, each a run of `argv`, a `bun test`
 * command, and answers the exit status: 0 when every batch passed whole within RUN_BOUND_MS of
 * the launcher's start.
 */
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
  // The orders of the batches that ended, and how many batches those are.
  let ran = 0;
  let ended = 0;
  const scratch = mkdtempSync(join(tmpdir(), "pi-order-batches-"));
  const suites = join(scratch, "testsuites.xml");
  const started = performance.now();
  let rowSeconds = 0;
  /** Adds the launcher's own failed entry for `batch`, with `message`, to the report. */
  const launcherFailure = (batch: string, message: string): void => {
    appendFileSync(suites, launcherEntry(batch, message));
    totals.tests++;
    totals.failures++;
  };
  /** Fails the run at the launcher's bound, which kept `batch` from ending: `what` says how. */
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
