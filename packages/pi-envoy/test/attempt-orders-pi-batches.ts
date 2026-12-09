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
 * (`orderBatch`), and a run's peak is one batch's, however many orders its shard holds.
 *
 * The launcher picks the seed once, drawing one where ATTEMPT_ORDERS_SEED is unset, builds the
 * shard's plan once and prints each kind's plan. It writes each batch's own orders, with their row
 * names, to a file of its scratch directory that ATTEMPT_ORDERS_BATCH_FILE names, so a batch
 * builds no graph, cover or plan of its own. It hands each batch Bun's JUnit reporter with a
 * report of its own and reads it: the run fails when a batch exits non-zero, writes no report, or
 * reports other rows than its orders in their order, or a row skipped. Given Bun's
 * `--reporter=junit --reporter-outfile=<path>`, as Bazel's runner appends them, it writes one report
 * there: each batch's testsuites as Bun wrote them, and a failed entry of the launcher's own for
 * each batch whose report is missing or does not hold its orders. After the batches it prints, for
 * each kind, its passed orders of the whole shard and the seconds Bun's reports give their rows.
 */
import {
  appendFileSync,
  createReadStream,
  createWriteStream,
  existsSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, relative } from "node:path";
import { pipeline } from "node:stream/promises";
import { ATTEMPT_KINDS } from "@legion/pi-shared/attempt-table";
import {
  type OrderShard,
  orderCover,
  orderSeed,
  orderShard,
  type ShardOrder,
  type ShardPlan,
  shardPlan,
} from "@legion/pi-shared/test/attempt-order-shards";
import {
  type AttemptKind,
  type AttemptOrder,
  formatSelectedOrder,
  ordersFor,
} from "@legion/pi-shared/test/attempt-orders";

/**
 * Each kind's count of seeded random orders: 8% of its transition cover's orders, rounded down to
 * hundreds. The seeded orders may add a tenth of the cover's time, so after the batches the
 * launcher prints, for each kind, the milliseconds its passed cover orders and seeded orders took
 * (.github/ci-notes/ci.md#the-attempt-order-covers-each-hosts-shards-one-leg-each gives the counts
 * and readings).
 */
const RANDOM_ORDERS: Readonly<Record<AttemptKind, number>> = { plain: 900, command: 500 };

/**
 * The orders one batch holds at most. Each batch starts Bun, loads the harness and reads its
 * orders from its batch file, so a smaller batch gives a shard more of those starts, and a larger
 * one a higher peak.
 */
const BATCH_ORDERS = 300;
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
  readonly seed: number;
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
  const cover = orderCover(environment);
  const plans = ATTEMPT_KINDS.map((kind) => ({
    kind,
    plan: shardPlan(
      ordersFor("pi", kind, "not-applicable"),
      shard,
      { seed, count: RANDOM_ORDERS[kind] },
      cover
    ),
  }));
  const orders = plans.flatMap(({ kind, plan }) => plan.orders.map((held) => ({ kind, held })));
  return { shard, seed, plans, orders, batches: Math.ceil(orders.length / BATCH_ORDERS) };
}

function batchOrders(shard: PiShard, index: number): readonly PiShardOrder[] {
  return shard.orders.slice(index * BATCH_ORDERS, (index + 1) * BATCH_ORDERS);
}

/** The batch file of batch `index` of `shard`, whose orders are `orders`. */
function batchFile(shard: PiShard, index: number, orders: readonly PiShardOrder[]): BatchFile {
  const first = index * BATCH_ORDERS;
  return {
    summary: `pi shard ${shard.shard.index}/${shard.shard.count} batch ${index}/${shard.batches} holds orders ${first} to ${first + orders.length - 1} of ${shard.orders.length}, of seed ${shard.seed}`,
    orders: orders.map(({ kind, held }) => ({
      kind,
      name: formatSelectedOrder(held.selection, held.index),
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
  for (const [, name, value] of text.matchAll(ATTRIBUTE))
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
  const counted = attributes(root[1]);
  const totals = Object.fromEntries(
    TOTALS.map((name) => [name, Number(counted.get(name) ?? Number.NaN)])
  ) as Totals;
  const uncounted = TOTALS.filter((name) => !Number.isFinite(totals[name]));
  if (uncounted.length > 0) return `its <testsuites> gives no ${uncounted.join(", ")}`;
  const suites = empty ? "" : xml.slice(root.index + root[0].length, end);
  const rows = [...suites.matchAll(TESTCASE)].map(([, row, body]) => {
    const read = attributes(row);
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
  const misnamed = orders.findIndex(
    (order, at) => at < rows.length && rows[at].name !== order.name
  );
  if (misnamed >= 0)
    faults.push(
      `its row ${misnamed} is ${JSON.stringify(rows[misnamed].name)}, not ${JSON.stringify(orders[misnamed].name)}`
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

/** A failed entry of the launcher's own, for a batch whose report does not hold its orders. */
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

/**
 * Runs the shard ATTEMPT_ORDERS_SHARD names in batches, each a run of `argv`, a `bun test`
 * command, and answers the exit status: 0 when every batch passed whole.
 */
async function runOrderBatches(argv: readonly string[]): Promise<number> {
  const { command, outfile } = batchCommand(argv);
  const shard = piShard(process.env, orderSeed());
  for (const { plan } of shard.plans) console.log(plan.summary);
  const named = `pi shard ${shard.shard.index}/${shard.shard.count}`;
  const total = shard.orders.length;
  if (total === 0) {
    console.error(`${named} holds no orders, so no batch runs`);
    return 1;
  }
  console.log(
    `${named} holds ${total} orders of seed ${shard.seed}, run in ${shard.batches} batches of at most ${BATCH_ORDERS}, each a bun test process of its own`
  );
  const spent: Record<AttemptKind, Tally> = {
    plain: { cover: { orders: 0, ms: 0 }, seeded: { orders: 0, ms: 0 } },
    command: { cover: { orders: 0, ms: 0 }, seeded: { orders: 0, ms: 0 } },
  };
  const totals: Totals = { tests: 0, assertions: 0, failures: 0, skipped: 0, time: 0 };
  let failed = 0;
  const scratch = mkdtempSync(join(tmpdir(), "pi-order-batches-"));
  const suites = join(scratch, "testsuites.xml");
  const started = performance.now();
  let rowSeconds = 0;
  try {
    writeFileSync(suites, "");
    for (let index = 0; index < shard.batches; index++) {
      const orders = batchOrders(shard, index);
      const first = index * BATCH_ORDERS;
      const batch = `batch ${index}/${shard.batches} (orders ${first} to ${first + orders.length - 1})`;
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
      const status = await child.exited;
      const ended =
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
        faults.push(`it ended with ${ended} and reported no failed row`);
      if (faults.length > 0) {
        appendFileSync(suites, launcherEntry(batch, `${batch}: ${faults.join("; ")}`));
        totals.tests++;
        totals.failures++;
      }
      rowSeconds += seconds;
      const verdict = [...(failures > 0 ? [`${failures} rows failed`] : []), ...faults];
      if (status !== 0 || child.signalCode !== null || verdict.length > 0) failed++;
      console.log(
        `${named} ${batch}: ${ended}, ${passed} of ${orders.length} orders passed; its rows took ${seconds.toFixed(1)} s of its ${((performance.now() - batchStarted) / 1000).toFixed(1)} s${verdict.length > 0 ? `; ${verdict.join("; ")}` : ""}`
      );
    }
    for (const { kind, plan } of shard.plans) {
      const { cover, seeded } = spent[kind];
      console.log(
        `Completed ${cover.orders + seeded.orders} of ${plan.orders.length} orders for pi/${kind}/not-applicable: ${cover.orders} transition-cover orders in ${Math.round(cover.ms)} ms, ${seeded.orders} seeded orders in ${Math.round(seeded.ms)} ms`
      );
    }
    console.log(
      `${named} ran its ${shard.batches} batches in ${((performance.now() - started) / 1000).toFixed(1)} s, of which their rows took ${rowSeconds.toFixed(1)} s`
    );
    if (failed > 0) console.error(`${named}: ${failed} of ${shard.batches} batches failed`);
    if (outfile !== undefined) await writeReport(outfile, totals, suites);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
  return failed === 0 ? 0 : 1;
}

if (import.meta.main) process.exit(await runOrderBatches(process.argv.slice(2)));
