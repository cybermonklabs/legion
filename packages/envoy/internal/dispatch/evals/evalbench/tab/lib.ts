// What the Evals tab's browser measurements share (dispatch://INFRA-2918, T27, D16): the Chromium
// Playwright drives (launchOptions), Playwright resolved from packages/dispatch, which locks it; a
// signed-in reader's page of the tab with the instrument that times it; the page's own live frames,
// replayed into what each of its views holds, and the first payload's bytes split by frame, eval
// item and member (splitPayload), each text's bytes on the wire counted by measure's `deflate`
// (deflateWire); the server's log lines, which time the server's steps (LOGGED: the info lines
// every run's server writes, and the debug lines of a split run's, whose DISPATCH_LOG_LEVEL is
// debug under run.sh's `tab` with EVALBENCH_SPLIT=1) and its warnings and errors
// (serverWarnings); and the database the bench's Postgres serves. paint.ts and recompute.ts are
// the two steps that read it, run by evalbench/run.sh's `tab` command with bun.
//
// The split's instruments (each step's `--split 1`) explain a run's numbers and cost the page and
// the server time of their own: a plain run, which judges every bound, runs none of them (the
// architect's ruling on T33's split, dispatch://INFRA-2918/comment/b286546b-9d3c-4361-a987-dc1b3fdc4018).
// Among them is V8's CPU profile of a split run's timed load (startProfile), whose samples to the
// first paint count by function and by source file (profileOf), the app's own functions by their
// total time too (appFunctions), and again in each span between the first payload's frames
// (profileSpans), each frame mapped to its source through the source maps of the split run's web
// build (sourceMapsOf).
//
// The rule the times are judged by is INFRA-979's ruling on the first screen and the machine
// (dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0) as its rulings of 2026-11-29
// amend it (dispatch://INFRA-2918/comment/1d5d8c4f-0ea7-40ec-9f90-65715eabf0e6 and
// dispatch://INFRA-2918/comment/28ffdd9c-b789-44a7-b9dc-8d5d8054f35c), as k4 and k19 of the
// Verification document (v28) state it. Every page is 1440×900 at device scale 1, at the top of
// the page (VIEWPORT), and the first paint ends at its first screen (screenPaint): each section
// with any part in the viewport has drawn its numbers and charts, each other section its header and
// its box. The browser's work is judged at the speed of a reader's computer, a Lighthouse
// BenchmarkIndex of 1500 (REFERENCE_INDEX), and the server's time as measured: each run measures
// the host's index in the same Chromium (benchmarkIndex), runs every page with no CPU throttling,
// whatever the index, and judges each time as the larger of its scaled time, its waits plus its
// main-thread time × index ÷ 1500, and its raw time (speedOf, judge, judgedByRule), the main-thread
// time read from a trace of the load (mainThreadTasks, busyIn), which also splits it by part. Each
// run records the node's CPU model (readCpu), the key heads are compared on. The reader's Chromium
// keeps one profile on disk (launchReader), so a load after two others of the tab runs the code V8
// stored for the app's scripts, which the load's trace shows (codeCacheOf). Only the both-ways run,
// which judges nothing, slows a page's CPU (throttle).
//
// In an interleaved run (run.sh's tab with EVALBENCH_INTERLEAVE_PAIRS, which alternates a frozen web
// build and the candidate in one job, on one host, to measure a cut smaller than the spread between
// hosts) paint.ts runs once per case, variant and pair with --variant and --pair, and every
// RESULT, RECORD, FAIL and THROTTLED line it prints carries `variant=… pair=…` after its `rate=`
// (tagLines, taggedLine). Run as a script (`bun lib.ts --lines <file> --pairs <n> --rate <r> --cases
// <a,b>`, which run.sh does at the end of such a run) this file prints the interleaved summary
// (interleaveCli): for each case, the candidate-to-frozen ratio of each pair's timed load, judged
// and raw, its median and 90th percentile and a 95% interval of the median ratio (interleaveRows).
// It also holds the recompute drive's I/O pressure and disk-counter readers (ioPressureOf,
// mountDeviceOf, diskStatsOf, ioLine, readIoPressure, readDiskStats), the Postgres jsonlog lock
// wait and checkpoint filter (`bun lib.ts pglog --file <path>`, pglogSummary, pglogOutputLines,
// pglogCli), and the project-timeline recompute read-kind and fallback summary
// (`bun lib.ts timeline --serverlog <path>`, timelineRecomputeSummary, timelineRecomputeLines,
// timelineCli).
import { readFileSync, realpathSync, statSync } from "node:fs";
import { createRequire } from "node:module";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
import { SQL } from "bun";

/** The flags of a command line, `--name value` each. */
export function flags(argv: readonly string[]): Map<string, string> {
  const out = new Map<string, string>();
  for (let index = 0; index < argv.length; index += 2) {
    const name = argv[index] ?? "";
    if (!name.startsWith("--") || index + 1 >= argv.length) {
      throw new Error(`flags come as --name value pairs, and ${JSON.stringify(name)} is none`);
    }
    out.set(name.slice(2), argv[index + 1] ?? "");
  }
  return out;
}

/** The value of a flag that must be named. */
export function need(given: Map<string, string>, name: string): string {
  const value = given.get(name);
  if (value === undefined || value === "") throw new Error(`name --${name}`);
  return value;
}

/** A number a flag names, or the default where it names none. */
export function numberOf(given: Map<string, string>, name: string, fallback: number): number {
  const value = given.get(name);
  if (value === undefined) return fallback;
  const parsed = Number(value);
  if (!Number.isFinite(parsed))
    throw new Error(`--${name} is a number, not ${JSON.stringify(value)}`);
  return parsed;
}

/** Whether the step runs the split's instruments (`--split 1`; `--split 0` or none runs none): the
 *  page instrument's recording of the subscribes, the app's marks, the long tasks and the socket's
 *  opening (instrument), and the reads of the server's debug lines, which only a server at debug
 *  writes: a split run's. Every run reads the server's info lines the log names (LOGGED). */
export function splitOf(given: Map<string, string>): boolean {
  return switchOf(given, "split");
}

/** Whether a flag that is 1 or 0 is on (`--<name> 1`; `--<name> 0` or none is off). */
export function switchOf(given: Map<string, string>, name: string): boolean {
  const value = given.get(name) ?? "0";
  if (value !== "0" && value !== "1")
    throw new Error(`--${name} is 1 or 0, not ${JSON.stringify(value)}`);
  return value === "1";
}

let failures = 0;

/** The tag every RESULT, RECORD, FAIL and THROTTLED line carries (an interleaved run's
 *  `variant=… pair=…`, paint.ts), or null for none. */
let lineTag: string | null = null;

/** Sets the tag the lines this step prints from now on carry (taggedLine); null for none. */
export function tagLines(tag: string | null): void {
  lineTag = tag;
}

/** The `rate=<name>` field of a line, after whitespace or at its start, so that a field which only
 *  ends in `rate=` (cpu_throttle_rate) is none. */
const RATE_FIELD = /(^|\s)(rate=[\w-]+)/;

/** `line` with `tag` after its rate field (and before a colon that follows the rate), or at its end
 *  where it has none; `line` as it is where there is no tag. */
export function taggedLine(line: string, tag: string | null): string {
  if (tag === null) return line;
  return RATE_FIELD.test(line)
    ? line.replace(RATE_FIELD, (_whole, space: string, rate: string) => `${space}${rate} ${tag}`)
    : `${line} ${tag}`;
}

/** The tag an interleaved run's paint.ts prints on its lines, from `--variant <candidate|frozen>`
 *  and `--pair <i>` (i from 1), which are named together or not at all; null where neither is. */
export function lineTagOf(given: Map<string, string>): string | null {
  const variant = given.get("variant");
  const pair = given.get("pair");
  if (variant === undefined && pair === undefined) return null;
  if (variant === undefined || pair === undefined)
    throw new Error("--variant and --pair are named together or not at all");
  if (variant !== "candidate" && variant !== "frozen")
    throw new Error(`--variant is candidate or frozen, not ${JSON.stringify(variant)}`);
  if (!/^[1-9][0-9]*$/.test(pair))
    throw new Error(`--pair is a whole number from 1, not ${JSON.stringify(pair)}`);
  return `variant=${variant} pair=${pair}`;
}

/** Prints one measurement, as every evalbench step prints its own. */
export function result(line: string): void {
  console.log(`RESULT ${taggedLine(line, lineTag)}`);
}

/** Prints one measurement that missed its budget or its rule, and marks the step failed. */
export function fail(line: string): void {
  failures++;
  console.log(`FAIL ${taggedLine(line, lineTag)}`);
}

/** Prints one measurement over a budget no check gates at the run's rate, as a RECORD line, which
 *  fails nothing (run.sh's header): at ten times the stated rate, the first paint's database time,
 *  which counts inside the judged 0.4 s there. */
export function recordLine(line: string): void {
  console.log(`RECORD ${taggedLine(line, lineTag)}`);
}

/** Prints a load the kernel throttled the driver during (cpuThrottled), which is not judged, as a
 *  THROTTLED line (paint.ts's header). */
export function throttledLine(line: string): void {
  console.log(`THROTTLED ${taggedLine(line, lineTag)}`);
}

/** Prints what the step did, for the reader of the log. */
export function mark(line: string): void {
  console.log(`MARK ${new Date().toISOString()} ${line}`);
}

/** The exit status of a drive that ran to its end and printed FAIL lines, so run.sh tells it from
 *  a drive that ended in an error (status 1, Bun's for an uncaught error), which measured nothing
 *  it can name. */
const MISSED_EXIT = 3;

/** The exit status of a drive that ran to its end: MISSED_EXIT where it printed a FAIL line, else 0. */
export function exitStatus(): number {
  return failures > 0 ? MISSED_EXIT : 0;
}

/** A text's bytes as the server's live socket sends it in one message, measure deflate's line for
 *  it (measure/deflate.go): `raw`, its UTF-8 bytes; `wire`, the message's permessage-deflate
 *  payload at level 1, flate.BestSpeed, the level the socket sends at (gorilla/websocket's default,
 *  each message compressed alone with no context takeover, api/live_socket.go); and `deflate6`, the
 *  same at level 6, flate's default, what a higher level would send. A gzip of the text counts
 *  neither: zlib's level 1, as Bun runs it, is another encoder than Go's BestSpeed and sends about
 *  a quarter more bytes (on packages/contracts' OpenAPI document, 235 KB against 186 KB). */
export interface WireBytes {
  raw: number;
  wire: number;
  deflate6: number;
}

/** What measures texts on the wire: each text's WireBytes, in the texts' order. */
export type MeasureWire = (texts: readonly string[]) => WireBytes[];

/** measure deflate's line for one text (measure/deflate.go). */
const DEFLATE_LINE = /^raw_bytes=(\d+) wire_l1_bytes=(\d+) deflate_l6_bytes=(\d+)$/;

/** The MeasureWire of the measure command at `command` (paint.ts's --measure, run.sh's
 *  EVALBENCH_MEASURE): one run of `measure deflate` for every text, each written to it as its
 *  UTF-8 byte count in decimal, a newline and its bytes, each answered by one line; a line that
 *  counts other bytes than were written fails the call. */
export function deflateWire(command: string): MeasureWire {
  return (texts) => {
    const sizes = texts.map((text) => Buffer.byteLength(text, "utf8"));
    const input = Buffer.allocUnsafe(sizes.reduce((n, size) => n + `${size}\n`.length + size, 0));
    let at = 0;
    texts.forEach((text, place) => {
      at += input.write(`${sizes[place]}\n`, at, "latin1");
      at += input.write(text, at, "utf8");
    });
    const run = Bun.spawnSync([command, "deflate"], {
      stdin: input,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (run.exitCode !== 0)
      throw new Error(`${command} deflate exited ${run.exitCode}: ${run.stderr.toString().trim()}`);
    const lines = run.stdout.toString().split("\n");
    if (lines.pop() !== "" || lines.length !== texts.length)
      throw new Error(
        `${command} deflate answered ${lines.length} lines for ${texts.length} texts, or its last is cut`
      );
    return lines.map((line, place) => {
      const counted = DEFLATE_LINE.exec(line);
      if (counted === null || Number(counted[1]) !== sizes[place])
        throw new Error(
          `${command} deflate answered ${JSON.stringify(line)} for text ${place + 1} of ${sizes[place]} bytes`
        );
      return { raw: Number(counted[1]), wire: Number(counted[2]), deflate6: Number(counted[3]) };
    });
  };
}

/** Initial offsets are relative to the phase start plus this lead-in. */
export const PHASE_LEAD_IN_MS = 300;
export const PASS_TIMEOUT_MS = 5000;

/** Time reserved for the write schedule and the two settles, with an I/O reserve for the writes,
 *  diagnostics and undo. Offsets can overlap earlier waits, but pass waits are sequential. */
export function phaseBudgetMs(
  writes: readonly { atMs?: number; waitPass?: boolean; timeoutMs?: number; delayMs?: number }[],
  settleMs: number,
  ioReserveMs: number
): number {
  let span = 0;
  for (const write of writes) {
    if (write.atMs !== undefined) span = Math.max(span, PHASE_LEAD_IN_MS + write.atMs);
    if (write.waitPass)
      span += Math.max(0, write.timeoutMs ?? PASS_TIMEOUT_MS) + Math.max(0, write.delayMs ?? 0);
  }
  return span + 2 * settleMs + ioReserveMs;
}

const UTC_DAY_MS = 86_400_000;
const MIDNIGHT_GRACE_MS = 3000;

/** Wait until three seconds past UTC midnight if the phase would reach it, or if its start
 *  falls within those first three seconds. The page still uses yesterday's range at midnight. */
export function phaseMidnightWaitMs(now: number, phaseMs: number): number {
  if (phaseMs >= UTC_DAY_MS - MIDNIGHT_GRACE_MS)
    throw new Error(`phase budget of ${phaseMs} ms does not fit between UTC midnights`);
  const midnight = Math.floor(now / UTC_DAY_MS) * UTC_DAY_MS;
  if (now < midnight + MIDNIGHT_GRACE_MS) return midnight + MIDNIGHT_GRACE_MS - now;
  const next = midnight + UTC_DAY_MS;
  return now + phaseMs < next ? 0 : next + MIDNIGHT_GRACE_MS - now;
}

/** Every text of `texts` measured by one call of `measure`, each distinct text once: a function
 *  that answers a measured text's WireBytes and fails for a text it was not given. */
export function wireOf(measure: MeasureWire, texts: Iterable<string>): (text: string) => WireBytes {
  const distinct = [...new Set(texts)];
  const measured = measure(distinct);
  if (measured.length !== distinct.length)
    throw new Error(`${distinct.length} texts measured as ${measured.length}`);
  const byText = new Map(distinct.map((text, place) => [text, measured[place]]));
  return (text) => {
    const bytes = byText.get(text);
    if (bytes === undefined)
      throw new Error(`a text of ${text.length} characters was not measured on the wire`);
    return bytes;
  };
}

/** The median and the other ranks of xs, null where it holds none. */
export function rank(xs: readonly number[], q: number): number | null {
  if (xs.length === 0) return null;
  const sorted = [...xs].sort((a, b) => a - b);
  return sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))] ?? null;
}

/** A number for a RESULT line: one decimal, or "none". */
export function ms(value: number | null | undefined): string {
  return value === null || value === undefined || !Number.isFinite(value)
    ? "none"
    : value.toFixed(1);
}

// ---------------------------------------------------------------------------------------------
// Chromium

interface Playwright {
  chromium: {
    launch(options: Record<string, unknown>): Promise<Browser>;
    launchPersistentContext(
      userDataDir: string,
      options: Record<string, unknown>
    ): Promise<BrowserContext>;
  };
}

export interface Browser {
  newContext(options: Record<string, unknown>): Promise<BrowserContext>;
  close(): Promise<void>;
  version(): string;
  /** Chromium's tracing of every one of its processes (Playwright's `browser.startTracing`), the
   *  page's main thread among them, until stopTracing answers the trace as JSON. */
  startTracing(
    page: Page | undefined,
    options: { categories: readonly string[]; screenshots: boolean }
  ): Promise<void>;
  stopTracing(): Promise<Buffer>;
}

export interface BrowserContext {
  addInitScript(script: { content: string }): Promise<void>;
  newPage(): Promise<Page>;
  /** The browser the context is one of: a persistent context's own (launchReader) among them. */
  browser(): Browser | null;
  /** A Chrome DevTools Protocol session attached to one page of the context (Chromium alone). */
  newCDPSession(page: Page): Promise<CDPSession>;
  request: {
    get(
      url: string,
      options: Record<string, unknown>
    ): Promise<{ status(): number; json(): Promise<unknown>; dispose(): Promise<void> }>;
  };
  close(): Promise<void>;
}

export interface CDPSession {
  send(method: string, params?: Record<string, unknown>): Promise<unknown>;
}

export interface WebSocketHandle {
  url(): string;
  on(
    event: "framereceived" | "framesent",
    listener: (frame: { payload: string | Buffer }) => void
  ): void;
  on(event: "close", listener: () => void): void;
}

export interface Page {
  goto(url: string, options: Record<string, unknown>): Promise<unknown>;
  on(event: "websocket", listener: (socket: WebSocketHandle) => void): void;
  on(event: "request", listener: (request: { url(): string; method(): string }) => void): void;
  /** Evaluates `script`, an expression the bench owns, in the page; or calls `fn` there with
   *  `arg`, which Playwright hands the page as a value, never as code text. */
  evaluate<T>(script: string): Promise<T>;
  evaluate<T, A>(fn: (arg: A) => T, arg: A): Promise<T>;
  /** Waits until `script`, an expression the bench owns, or `fn` called with `arg` answers true. */
  waitForFunction(
    script: string,
    arg: undefined,
    options: Record<string, unknown>
  ): Promise<unknown>;
  waitForFunction<A>(
    fn: (arg: A) => unknown,
    arg: A,
    options: Record<string, unknown>
  ): Promise<unknown>;
  click(selector: string, options?: Record<string, unknown>): Promise<void>;
  close(): Promise<void>;
}

/** The repository's root, which holds this directory at
 *  packages/envoy/internal/dispatch/evals/evalbench/tab. */
export const REPO_ROOT = resolve(import.meta.dir, "../../../../../../..");

/** The directory of packages/dispatch, whose lock names the Playwright the bench drives. */
function dispatchDir(): string {
  return process.env.EVALBENCH_DISPATCH_DIR ?? join(REPO_ROOT, "packages", "dispatch");
}

/** The Playwright packages/dispatch locks, imported by the path packages/dispatch resolves: Bun's
 *  isolated linker installs Playwright under that package alone, so no static import from this
 *  directory finds it. */
async function playwrightOf(): Promise<Playwright> {
  const requireFromDispatch = createRequire(join(dispatchDir(), "package.json"));
  return import(requireFromDispatch.resolve("@playwright/test"));
}

/** How every Chromium of the bench is launched: headless, the one EVALBENCH_CHROMIUM names (job.sh's
 *  Chrome for Testing), else the build Playwright installed. */
function launchOptions(): Record<string, unknown> {
  const executablePath = process.env.EVALBENCH_CHROMIUM;
  return {
    headless: true,
    ...(executablePath ? { executablePath } : {}),
    args: ["--disable-dev-shm-usage"],
  };
}

/** Launches Chromium, headless, through the Playwright packages/dispatch locks (launchOptions):
 *  each context it makes is held in memory and gone when it closes. */
export async function launchChromium(): Promise<Browser> {
  return (await playwrightOf()).chromium.launch(launchOptions());
}

/** A reader's Chromium whose one context keeps its profile on disk in the directory `profile`
 *  (Chromium's --user-data-dir, through Playwright's launchPersistentContext), launched as
 *  launchChromium launches one: the script files the app loads, and the code V8 compiled for them
 *  and stored beside them, stay in that profile for the next load of the tab, in this browser or
 *  in the next one launched on the same directory (the ruling of 2026-11-29: the header). The
 *  context is a reader's, as readerContext makes one. Closing the context closes the browser. */
export async function launchReader(
  profile: string,
  base: string,
  login: string,
  split: boolean
): Promise<{ browser: Browser; context: BrowserContext }> {
  const context = await (await playwrightOf()).chromium.launchPersistentContext(profile, {
    ...launchOptions(),
    ...readerOptions(base),
  });
  const browser = context.browser();
  if (browser === null) {
    await context.close();
    throw new Error(`Playwright answered no browser for the persistent context in ${profile}`);
  }
  await readerSetup(context, base, login, split);
  return { browser, context };
}

/** The first Chromium whose module scripts consume their V8 code cache on the BackgroundResourceFetch
 *  path: the fix for issue 547300514 (commit 98f6e331) first landed in 159.0.8148.0, so k4's and
 *  k19's hot timed load needs this build or a later one (Verification v27). */
export const MODULE_CACHE_CHROMIUM = "159.0.8148.0";

/** Whether the Chromium version `version` (`major.minor.build.patch`, as `Browser.version()`
 *  answers it) is `least` or later, part by part; a version that is not four numbers is not. */
export function chromiumAtLeast(version: string, least: string): boolean {
  const parts = (text: string) => text.split(".").map(Number);
  const have = parts(version);
  const want = parts(least);
  if (have.length !== 4 || have.some((part) => !Number.isInteger(part))) return false;
  for (let at = 0; at < 4; at++) {
    if (have[at] !== want[at]) return (have[at] ?? 0) > (want[at] ?? 0);
  }
  return true;
}

// ---------------------------------------------------------------------------------------------
// The machine (INFRA-979's ruling, part B: the header)

/** The Lighthouse BenchmarkIndex a reader's computer is taken to have: the low end of Lighthouse's
 *  "High-End Desktop" class (Lighthouse's docs/throttling.md), the ruling's reference. */
export const REFERENCE_INDEX = 1500;

/**
 * Lighthouse's computeBenchmarkIndex, verbatim but for its comments, from Lighthouse v13.6.0's
 * core/lib/page-functions.js
 * (https://github.com/GoogleChrome/lighthouse/blob/v13.6.0/core/lib/page-functions.js), which
 * Lighthouse evaluates in the page under test before it throttles it (getBenchmarkIndex of
 * core/gather/driver/environment.js): the mean of a GC-heavy index (a string of 10,000 characters
 * built in a loop for 500 ms) and an array copy index (100,000 integers copied from one array to
 * another for 500 ms), each the loops a second ÷ 10.
 */
const BENCHMARK_INDEX = `(function computeBenchmarkIndex() {
  function benchmarkIndexGC() {
    const start = Date.now();
    let iterations = 0;

    while (Date.now() - start < 500) {
      let s = '';
      for (let j = 0; j < 10000; j++) s += 'a';
      if (s.length === 1) throw new Error('will never happen, but prevents compiler optimizations');

      iterations++;
    }

    const durationInSeconds = (Date.now() - start) / 1000;
    return Math.round(iterations / 10 / durationInSeconds);
  }

  function benchmarkIndexNoGC() {
    const arrA = [];
    const arrB = [];
    for (let i = 0; i < 100000; i++) arrA[i] = arrB[i] = i;

    const start = Date.now();
    let iterations = 0;

    while (iterations % 10 !== 0 || Date.now() - start < 500) {
      const src = iterations % 2 === 0 ? arrA : arrB;
      const tgt = iterations % 2 === 0 ? arrB : arrA;

      for (let j = 0; j < src.length; j++) tgt[j] = src[j];

      iterations++;
    }

    const durationInSeconds = (Date.now() - start) / 1000;
    return Math.round(iterations / 10 / durationInSeconds);
  }

  return (benchmarkIndexGC() + benchmarkIndexNoGC()) / 2;
})()`;

/** The host's BenchmarkIndex, measured as Lighthouse measures it in a blank page of `browser`, in
 *  a context of its own so no instrument runs beside it; null where the page answered no positive
 *  number or the measurement failed. */
export async function benchmarkIndex(browser: Browser): Promise<number | null> {
  const context = await browser.newContext({});
  try {
    const page = await context.newPage();
    const index = await page.evaluate<number>(BENCHMARK_INDEX);
    return typeof index === "number" && Number.isFinite(index) && index > 0 ? index : null;
  } catch (error) {
    mark(`the BenchmarkIndex was not measured: ${String(error).slice(0, 200)}`);
    return null;
  } finally {
    await context.close();
  }
}

/** How a host's times are judged at the reference's speed (the ruling of 2026-11-29, its point 2,
 *  as its ruling of 08:14Z amends it): on every host the page runs with no CPU throttling, and each
 *  time's main-thread part is scaled at `scale`, index ÷ 1500. */
export interface Speed {
  index: number;
  scale: number;
}

/** The Speed of a host whose index is `index`; null where no index was read. */
export function speedOf(index: number | null): Speed | null {
  if (index === null || !Number.isFinite(index) || index <= 0) return null;
  return { index, scale: index / REFERENCE_INDEX };
}

/** One moment's time from the navigation, in milliseconds: as measured (`raw`); its two parts, its
 *  waits (the raw time less the main thread's busy time before the moment) and its main-thread
 *  time; scaled (`scaled`: the waits plus the main-thread time × index ÷ 1500); and as judged, the
 *  larger of the scaled and the raw time (`judged`, the ruling of
 *  dispatch://INFRA-2918/comment/28ffdd9c-b789-44a7-b9dc-8d5d8054f35c: no host is given credit for
 *  a slower CPU than the reference's). */
export interface Judged {
  raw: number;
  scaled: number;
  judged: number;
  waits: number;
  main: number;
}

/** Judges a moment `raw` ms after the navigation whose main thread was busy `main` ms before it, on
 *  a host of `speed`, in a page whose CPU ran throttled at `throttled` (null where it ran with
 *  none): the larger of its scaled time (its waits plus its main-thread time × index ÷ 1500) and
 *  its raw time, on every host. Null where the moment, the speed or the main-thread time is
 *  unread, and where the page ran under CPU throttling, whose main-thread time is not the host's
 *  own: a load run so has no judged time. */
export function judge(
  raw: number | null,
  main: number | null,
  speed: Speed | null,
  throttled: number | null
): Judged | null {
  if (raw === null || !Number.isFinite(raw) || speed === null || throttled !== null) return null;
  if (main === null || !Number.isFinite(main)) return null;
  const waits = raw - main;
  const scaled = waits + main * speed.scale;
  return { raw, scaled, judged: Math.max(scaled, raw), waits, main };
}

/** Whether `moment` was judged by the rule on a host of `speed` (the check of k4 and k19): its
 *  parts add up to its raw time, its scaled time is its waits plus its main-thread time × index ÷
 *  1500, and its judged time is the larger of the scaled and the raw time, each to within a
 *  microsecond. A moment judged by its scaled time alone on a host below 1500 fails it. */
export function judgedByRule(moment: Judged, speed: Speed): boolean {
  const near = (a: number, b: number) => Math.abs(a - b) < 0.001;
  return (
    near(moment.waits + moment.main, moment.raw) &&
    near(moment.scaled, moment.waits + (moment.main * speed.index) / REFERENCE_INDEX) &&
    near(moment.judged, Math.max(moment.scaled, moment.raw))
  );
}

/** A moment's fields on a RESULT line, each named `<name>_<part>_ms`: its raw, scaled and judged
 *  times side by side, then its waits and its main-thread time (each but the raw `none` where the
 *  moment was not judged). */
export function judgedFields(name: string, raw: number | null, moment: Judged | null): string {
  return (
    `${name}_raw_ms=${ms(raw)} ${name}_scaled_ms=${ms(moment?.scaled)} ${name}_judged_ms=${ms(moment?.judged)} ` +
    `${name}_waits_ms=${ms(moment?.waits)} ${name}_main_ms=${ms(moment?.main)}`
  );
}

/** The node's CPU platform, from /proc/cpuinfo: the first `model name` (null where it names none,
 *  as on an Arm node), the first `cpu family`, `model`, `stepping` and `microcode` (each null where
 *  it names none), and how many logical CPUs it lists (its `processor` entries, the machine's whole
 *  count however few of them the container may use). Heads are compared only between runs on one
 *  CPU model (the ruling of 08:14Z); two node pools whose model names read alike can still be
 *  different CPUs, which the family, model, stepping and microcode tell apart
 *  (dispatch://INFRA-2918/comment/eebb769d-c8c4-4204-904b-0395fe330d43). */
export interface Cpu {
  model: string | null;
  family: string | null;
  modelNumber: string | null;
  stepping: string | null;
  microcode: string | null;
  logical: number;
}

/** The Cpu that the text of /proc/cpuinfo states. */
export function cpuOf(cpuinfo: string): Cpu {
  const first = new Map<string, string | null>();
  let logical = 0;
  for (const line of cpuinfo.split("\n")) {
    const colon = line.indexOf(":");
    if (colon < 0) continue;
    const key = line.slice(0, colon).trim();
    if (key === "processor") logical++;
    else if (!first.has(key)) first.set(key, line.slice(colon + 1).trim() || null);
  }
  const of = (key: string) => first.get(key) ?? null;
  return {
    model: of("model name"),
    family: of("cpu family"),
    modelNumber: of("model"),
    stepping: of("stepping"),
    microcode: of("microcode"),
    logical,
  };
}

/** The Cpu of the node the step runs on (cpuOf over /proc/cpuinfo); none where the file cannot be
 *  read. */
export function readCpu(): Cpu {
  try {
    return cpuOf(readFileSync("/proc/cpuinfo", "utf8"));
  } catch {
    return cpuOf("");
  }
}

/** The machine's fields on a RESULT line: the index and the scale, each in full so index ÷ 1500 can
 *  be checked, the node with its machine type (job.sh), and its CPU model, family, model number,
 *  stepping, microcode and logical CPUs (`unread` where the run read none). The CPU model is a JSON
 *  string, in double quotes with any quote or backslash escaped, as slog's text lines quote a value
 *  with a space (Logged reads that form): `cpu_model="AMD EPYC 7B13"`; each other field is one
 *  word as /proc/cpuinfo states it, JSON-quoted too where it holds a space or a quote. */
export function speedFields(
  speed: Speed | null,
  node: string,
  instanceType: string,
  cpu: Cpu
): string {
  const word = (value: string | null) =>
    value === null ? "unread" : /[\s"\\]/.test(value) ? JSON.stringify(value) : value;
  return (
    `index=${speed?.index ?? "none"} reference_index=${REFERENCE_INDEX} scale=${speed?.scale ?? "none"} ` +
    `node=${node === "" ? "unnamed" : node} instance_type=${instanceType === "" ? "unread" : instanceType} ` +
    `cpu_model=${cpu.model === null ? "unread" : JSON.stringify(cpu.model)} ` +
    `cpu_family=${word(cpu.family)} cpu_model_number=${word(cpu.modelNumber)} ` +
    `cpu_stepping=${word(cpu.stepping)} cpu_microcode=${word(cpu.microcode)} ` +
    `logical_cpus=${cpu.logical === 0 ? "unread" : cpu.logical}`
  );
}

/** The driver container's own cgroup's CPU accounting, cgroup v2's cpu.stat as the container sees
 *  its cgroup at the root of its cgroup namespace: the CPU time the driver (bun, Chromium) used, and
 *  how often and how long the kernel throttled it at its CPU limit. */
const CPU_STAT = "/sys/fs/cgroup/cpu.stat";

/** One reading of cpu.stat (cpuStatOf): when it was read, in milliseconds of the step's own clock
 *  (performance.now), the CPU time used so far (`usage_usec`), the enforcement periods elapsed
 *  (`nr_periods`), those of them the kernel throttled the cgroup in (`nr_throttled`) and how long it
 *  held it throttled in all (`throttled_usec`), in microseconds; each null where the file states
 *  none. */
export interface CpuStat {
  at: number;
  usageUs: number | null;
  periods: number | null;
  throttledPeriods: number | null;
  throttledUs: number | null;
}

/** The CpuStat the text of cpu.stat states, read at `at`: one `<key> <value>` a line. */
export function cpuStatOf(text: string, at: number): CpuStat {
  const values = new Map<string, number>();
  for (const line of text.split("\n")) {
    const [key, value, ...rest] = line.trim().split(/\s+/);
    const parsed = Number(value);
    if (key !== undefined && value !== undefined && rest.length === 0 && Number.isFinite(parsed))
      values.set(key, parsed);
  }
  const of = (key: string) => values.get(key) ?? null;
  return {
    at,
    usageUs: of("usage_usec"),
    periods: of("nr_periods"),
    throttledPeriods: of("nr_throttled"),
    throttledUs: of("throttled_usec"),
  };
}

/** The driver's cpu.stat now (cpuStatOf), null where the file cannot be read. */
export function readCpuStat(): CpuStat | null {
  try {
    return cpuStatOf(readFileSync(CPU_STAT, "utf8"), performance.now());
  } catch {
    return null;
  }
}

/** What the driver did and the kernel did to it between two readings of cpu.stat (cpuSpan): the
 *  wall time between them and the CPU time the driver used in it, in milliseconds, and the
 *  periods the kernel throttled it in and how long it held it throttled; each null where either
 *  reading is unread or states none. */
export interface CpuSpan {
  wallMs: number | null;
  cpuMs: number | null;
  throttledPeriods: number | null;
  throttledMs: number | null;
}

/** The CpuSpan from `before` to `after`. */
export function cpuSpan(before: CpuStat | null, after: CpuStat | null): CpuSpan {
  const moved = (read: (stat: CpuStat) => number | null) => {
    const from = before === null ? null : read(before);
    const to = after === null ? null : read(after);
    return from === null || to === null ? null : to - from;
  };
  const usage = moved((stat) => stat.usageUs);
  const throttledUs = moved((stat) => stat.throttledUs);
  return {
    wallMs: moved((stat) => stat.at),
    cpuMs: usage === null ? null : usage / 1000,
    throttledPeriods: moved((stat) => stat.throttledPeriods),
    throttledMs: throttledUs === null ? null : throttledUs / 1000,
  };
}

/** Whether the kernel throttled the driver within `span`: its count of throttled periods moved.
 *  Null where that count is unread, which judges nothing either way. A load run so is not judged
 *  (ruling 75af800e's point B, dispatch://INFRA-2918/comment/69b1a80f-80bd-4093-a76f-038979a1c726:
 *  no time is judged in a page the CPU was held back in). */
export function cpuThrottled(span: CpuSpan): boolean | null {
  return span.throttledPeriods === null ? null : span.throttledPeriods > 0;
}

/** A span's throttling on a load's line: the periods the kernel throttled the driver in and how
 *  long, each `unread` where cpu.stat was not read. */
export function throttleFields(span: CpuSpan): string {
  return (
    `throttled_periods=${span.throttledPeriods ?? "unread"} ` +
    `throttled_ms=${span.throttledMs === null ? "unread" : ms(span.throttledMs)}`
  );
}

/** A step's `tab driver cpu` line: the driver's CPU time over the step, its wall time, the cores
 *  the driver kept busy on average over it (the one over the other, two decimals), and the
 *  kernel's throttling of it (throttleFields); `unread` where cpu.stat was not read. */
export function driverCpuLine(step: string, span: CpuSpan): string {
  const cores =
    span.cpuMs === null || span.wallMs === null || span.wallMs <= 0
      ? "unread"
      : (span.cpuMs / span.wallMs).toFixed(2);
  return (
    `tab driver cpu step=${step} cpu_ms=${span.cpuMs === null ? "unread" : ms(span.cpuMs)} ` +
    `wall_ms=${span.wallMs === null ? "unread" : ms(span.wallMs)} cores=${cores} ${throttleFields(span)}`
  );
}

/** Slows `page`'s CPU at `rate` before its navigation through a DevTools session, as Lighthouse's
 *  DevTools throttling does (core/lib/emulation.js of v13.6.0: `Emulation.setCPUThrottlingRate`):
 *  the both-ways run's throttled load alone, which judges nothing (paint.ts's header). The session
 *  holds the throttling for as long as it is attached, so its caller keeps it until the page
 *  closes; null where Chromium refused it. */
export async function throttle(
  context: BrowserContext,
  page: Page,
  rate: number
): Promise<CDPSession | null> {
  try {
    const session = await context.newCDPSession(page);
    await session.send("Emulation.setCPUThrottlingRate", { rate });
    return session;
  } catch (error) {
    mark(`Emulation.setCPUThrottlingRate ${rate} was refused: ${String(error).slice(0, 200)}`);
    return null;
  }
}

// ---------------------------------------------------------------------------------------------
// The first screen (INFRA-979's ruling, part A: the header)

/** The reader's viewport: 1440×900 at device scale 1, the page at its top. */
export const VIEWPORT = { width: 1440, height: 900 } as const;

/** Where an element lies in the viewport, in CSS pixels from its top left corner. */
export interface Rect {
  top: number;
  bottom: number;
  left: number;
  right: number;
}

/** Whether any part of `rect` lies in the first screen. */
export function inFirstScreen(rect: Rect): boolean {
  return (
    rect.bottom > rect.top &&
    rect.right > rect.left &&
    rect.top < VIEWPORT.height &&
    rect.bottom > 0 &&
    rect.left < VIEWPORT.width &&
    rect.right > 0
  );
}

/** One section's moments, in milliseconds from the navigation: when its header and its box were
 *  first presented (`shown`, null where the page set no box mark) and when its numbers and charts
 *  were, its job lists' among them (`drawn`); and whether it lies in the first screen. */
export interface SectionPaint {
  id: string;
  shown: number | null;
  drawn: number | null;
  inView: boolean;
}

/** The latest of `times`, null where one of them is unread or there are none. */
export function latest(times: readonly (number | null)[]): number | null {
  return times.length === 0 || times.some((at) => at === null)
    ? null
    : Math.max(...(times as number[]));
}

/** The first paint and the moment every section was drawn: the first paint ends once each section
 *  in the first screen is drawn and each other section shows its box (or, with no box mark, is
 *  drawn). Each is null while a section has not, or where there is no section. */
export function screenPaint(sections: readonly SectionPaint[]): {
  firstPaint: number | null;
  everySection: number | null;
} {
  return {
    firstPaint: latest(sections.map((one) => (one.inView ? one.drawn : (one.shown ?? one.drawn)))),
    everySection: latest(sections.map((one) => one.drawn)),
  };
}

/** One size the page's ResizeObserver reported of a section's element, its border box in CSS
 *  pixels, at its moment in milliseconds since the epoch. */
export interface Size {
  at: number;
  width: number;
  height: number;
}

/** A section box's size when first presented (`shown`) and when its drawing was (`drawn`), each
 *  the last size the page reported by then, and whether it changed between them: whether any size
 *  reported after `shown` and by `drawn` is not the shown one. A size reported in a frame comes
 *  before that frame's presentation (the instrument's `painted`), so the last size by a moment is
 *  the size the browser presented then. The sizes are null where the page reported none by a
 *  moment, and `changed` is null where either moment or either size is unread. */
export function boxChange(
  sizes: readonly Size[],
  shown: number | undefined,
  drawn: number | undefined
): { shown: Size | null; drawn: Size | null; changed: boolean | null } {
  const by = (moment: number | undefined) =>
    moment === undefined ? null : (sizes.findLast((one) => one.at <= moment) ?? null);
  const first = by(shown);
  const last = by(drawn);
  if (shown === undefined || drawn === undefined || first === null || last === null)
    return { shown: first, drawn: last, changed: null };
  const changed = sizes.some(
    (one) =>
      one.at > shown &&
      one.at <= drawn &&
      (one.width !== first.width || one.height !== first.height)
  );
  return { shown: first, drawn: last, changed };
}

/** The instrument each page of the tab runs before any of the app's own scripts. A plain run's
 *  records what the bounds are judged by. For each section (`[data-section]`): when it first reads
 *  `data-state="painted"` or `"failed"` (the section's own `at` and `painted`); when the app first
 *  marks its header and its box shown (`box`: the mark `dispatch:evals-section-box:<id>`) and its
 *  numbers and charts drawn (`drawn`: the mark `dispatch:evals-section:<id>`), each mark set in
 *  the commit that draws what it names (useDrawnMark.ts) and stamped as the app sets it, through
 *  `performance.mark`; and each size of its element's border box that a ResizeObserver reports
 *  (`sizes`), which the browser reports after its own layout of a frame, so the observer forces
 *  no layout. When the Inbox first marks its first screen drawn (`inbox`: the mark
 *  `dispatch:inbox`, INBOX_DRAWN_MARK, set as a section's is), the end of the inbox case's first
 *  paint. When each of the CI section's job lists (`[data-job-list]`) first holds no loading
 *  line, and the section it lies in; when the narrowed cards' loading mark
 *  (`[data-narrowing="loading"]`) shows and when it gives way to the narrowed values; and for every
 *  frame of the page's live socket (`/ws/live`), when it arrived and when the page had painted
 *  after it. A split run's (`split`) records besides: when the page made each live socket and when
 *  it opened (`opened`); when the page sent each subscribe frame, by its sub (`sends`); every
 *  performance mark the app sets that is named `dispatch:…` (`marks`): a snapshot's parse ended
 *  (`dispatch:live-snapshot:<sub>`, api/live-socket.ts), a section or a CI job list committed
 *  its drawing (`dispatch:evals-section:<id>`, `dispatch:evals-job-list:<id>`, useDrawnMark.ts),
 *  and the tab first mounted (`dispatch:evals-tab`, EvalsTab.tsx's MountedMark, TAB_MOUNTED_MARK);
 *  and every long task of the page's main thread, a task of 50 ms or more, with its start and
 *  length (`longTasks`), which says whether the thread was busy between two frames; how long the
 *  page's own handlers of each live frame ran (each frame's `handled`, the app's `message`
 *  listeners of the socket, timed around each call); and the moment each React commit ended
 *  (`commits`), through the hook React's production build calls at the end of every commit, which
 *  React's developer tools install. Every time of a DOM change or a mark is read twice: `at`, the
 *  change, and `painted`, two animation frames later, once the browser has presented it. A split
 *  run's alone, at the presentation of each section's box and drawing marks and of each CI job
 *  list, once a frame, counts the page's DOM (`doms`, domAt): its elements and its SVG elements,
 *  and each section's (`[data-section]`, the cards' among them) with its `data-state`, so the
 *  count at the presentation that ended the first paint is the DOM the first paint drew; each
 *  count reads the document's elements a few times over, work a plain run's page never does.
 *  Times are milliseconds since the epoch, so they compare with the database's commit timestamps
 *  and the server's log; the navigation's own start is `start`. */
export function instrument(split: boolean): string {
  const splitParts = !split
    ? ""
    : `
  record.opened = []; record.sends = []; record.marks = []; record.longTasks = [];
  const SUBSCRIBE = '{"type":"subscribe","sub":"';
  const send = Measured.prototype.send;
  Measured.prototype.send = function (data) {
    if (this.__evalbenchSocket !== undefined && typeof data === "string" && data.startsWith(SUBSCRIBE)) {
      const end = data.indexOf('"', SUBSCRIBE.length);
      if (end > 0) record.sends.push({ socket: this.__evalbenchSocket, sub: data.slice(SUBSCRIBE.length, end), at: now() });
    }
    return send.call(this, data);
  };
  opened = (socket, ws) => {
    const entry = { socket, made: now() };
    record.opened.push(entry);
    ws.addEventListener("open", () => { entry.open = now(); });
  };
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries())
      if (entry.name.startsWith("dispatch:")) record.marks.push({ name: entry.name, at: performance.timeOrigin + entry.startTime });
  }).observe({ type: "mark", buffered: true });
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries())
      record.longTasks.push({ at: performance.timeOrigin + entry.startTime, ms: entry.duration });
  }).observe({ type: "longtask", buffered: true });
  record.commits = [];
  window.__REACT_DEVTOOLS_GLOBAL_HOOK__ = { supportsFiber: true, isDisabled: false, renderers: new Map(),
    inject: () => 1, onCommitFiberRoot: () => { record.commits.push(now()); }, onPostCommitFiberRoot: () => {},
    onCommitFiberUnmount: () => {}, setStrictMode: () => {} };
  const timed = new WeakMap();
  Measured.prototype.addEventListener = function (type, listener, options) {
    if (type !== "message" || this.__evalbenchSocket === undefined || typeof listener !== "function")
      return listen.call(this, type, listener, options);
    let wrapped = timed.get(listener);
    if (wrapped === undefined) {
      wrapped = function (event) {
        const began = now();
        try {
          return listener.call(this, event);
        } finally {
          const frame = this.__evalbenchFrame;
          if (frame !== undefined) frame.handled = (frame.handled || 0) + now() - began;
        }
      };
      timed.set(listener, wrapped);
    }
    return listen.call(this, type, wrapped, options);
  };
  const unlisten = Native.prototype.removeEventListener;
  Measured.prototype.removeEventListener = function (type, listener, options) {
    return unlisten.call(this, type, (typeof listener === "function" && timed.get(listener)) || listener, options);
  };`;
  // A split run's count of the page's DOM at a presentation (the doc above), none in a plain run.
  const domParts = !split
    ? ""
    : `
  record.doms = [];
  const SVG = "http://www.w3.org/2000/svg";
  let counted = null;
  const countDom = (frame, at) => {
    if (frame === counted) return;
    counted = frame;
    const sections = [];
    for (const element of document.querySelectorAll("[data-section]"))
      sections.push({ id: element.getAttribute("data-section"), state: element.getAttribute("data-state"),
        elements: element.getElementsByTagName("*").length, svg: element.getElementsByTagNameNS(SVG, "*").length });
    record.doms.push({ at, elements: document.getElementsByTagName("*").length,
      svg: document.getElementsByTagNameNS(SVG, "*").length, sections });
  };`;
  const presented = !split
    ? "() => { entry.painted = now(); }"
    : "(frame) => { entry.painted = now(); if (dom) countDom(frame, entry.painted); }";
  return `(() => {
  const record = { start: performance.timeOrigin, sections: {}, jobLists: {}, narrowing: {}, frames: [], sockets: 0 };
  window.__evalbench = record;
  const now = () => performance.timeOrigin + performance.now();${domParts}
  const stamp = (entry, dom) => {
    entry.at = now();
    requestAnimationFrame(() => requestAnimationFrame(${presented}));
    return entry;
  };
  let opened = null;
  const Native = window.WebSocket;
  const listen = Native.prototype.addEventListener;
  class Measured extends Native {
    constructor(url, protocols) {
      super(url, protocols);
      if (!String(url).includes("/ws/live")) return;
      const socket = ++record.sockets;
      this.__evalbenchSocket = socket;
      if (opened !== null) opened(socket, this);
      let index = 0;
      listen.call(this, "message", () => {
        const entry = { socket, index: index++ };
        record.frames.push(entry);
        this.__evalbenchFrame = entry;
        stamp(entry);
      });
    }
  }
  window.WebSocket = Measured;${splitParts}
  const sectionOf = (id) => record.sections[id] || (record.sections[id] = { state: null, sizes: [] });
  const BOX = "dispatch:evals-section-box:";
  const DRAWN = "dispatch:evals-section:";
  const INBOX = ${JSON.stringify(INBOX_DRAWN_MARK)};
  const setMark = performance.mark;
  performance.mark = function (name, options) {
    const entry = setMark.call(this, name, options);
    if (typeof name === "string") {
      const box = name.startsWith(BOX);
      if (box || name.startsWith(DRAWN)) {
        const section = sectionOf(name.slice(box ? BOX.length : DRAWN.length));
        const key = box ? "box" : "drawn";
        if (section[key] === undefined) section[key] = stamp({}, true);
      } else if (name === INBOX && record.inbox === undefined) record.inbox = stamp({}, true);
    }
    return entry;
  };
  const sized = new ResizeObserver((entries) => {
    const at = now();
    for (const entry of entries) {
      const id = entry.target.getAttribute("data-section");
      if (id === null) continue;
      const border = entry.borderBoxSize && entry.borderBoxSize[0];
      sectionOf(id).sizes.push({ at, width: border ? border.inlineSize : entry.contentRect.width,
        height: border ? border.blockSize : entry.contentRect.height });
    }
  });
  const watched = new WeakSet();
  const check = () => {
    for (const element of document.querySelectorAll("[data-section]")) {
      const section = sectionOf(element.getAttribute("data-section"));
      const state = element.getAttribute("data-state");
      section.state = state;
      if (!watched.has(element)) {
        watched.add(element);
        sized.observe(element);
      }
      if ((state === "painted" || state === "failed") && section.at === undefined) stamp(section);
    }
    for (const element of document.querySelectorAll("[data-job-list]")) {
      const id = element.getAttribute("data-job-list");
      if (record.jobLists[id] !== undefined) continue;
      if (element.querySelector('[role="status"]') !== null) continue;
      const owner = element.closest("[data-section]");
      record.jobLists[id] = stamp({ failed: (element.textContent || "").includes("could not load"),
        section: owner === null ? null : owner.getAttribute("data-section") }, true);
    }
    const loading = document.querySelector('[data-narrowing="loading"]') !== null;
    if (loading && record.narrowing.loading === undefined) record.narrowing.loading = stamp({});
    if (!loading && record.narrowing.loading !== undefined && record.narrowing.narrowed === undefined
      && document.querySelector('[data-narrowing="narrowed"]') !== null) record.narrowing.narrowed = stamp({});
  };
  new MutationObserver(check).observe(document, { subtree: true, childList: true, attributes: true,
    attributeFilter: ["data-state", "data-narrowing", "role"] });
})();`;
}

/** One time the instrument read: the DOM change and the presentation after it. */
export interface Stamp {
  at?: number;
  painted?: number;
}

/** One `dispatch:` performance mark the app set, at its moment in milliseconds since the epoch. */
export interface Mark {
  name: string;
  at: number;
}

/** What the instrument holds of one page; the split's records are empty in a plain run. */
export interface Instrumented {
  start: number;
  /** Each section: its state and when it first read painted or failed (the stamp), when its box
   *  and its drawing were first marked, and each size its element reported (instrument). */
  sections: Record<
    string,
    Stamp & { state: string | null; box?: Stamp; drawn?: Stamp; sizes: Size[] }
  >;
  /** Each CI job list: when it first held no loading line, whether it failed, and its section. */
  jobLists: Record<string, Stamp & { failed: boolean; section: string | null }>;
  narrowing: { loading?: Stamp; narrowed?: Stamp };
  /** When the Inbox first marked its first screen drawn (INBOX_DRAWN_MARK), none before. */
  inbox?: Stamp;
  /** Each live frame: its socket and place, and in a split run how long the page's own handlers of
   *  it ran (`handled`, ms). */
  frames: (Stamp & { socket: number; index: number; handled?: number })[];
  /** Each live socket the page made, when it made it and when it opened (none before). */
  opened: { socket: number; made: number; open?: number }[];
  /** Each subscribe frame the page sent, by its socket and sub, when it sent it. */
  sends: { socket: number; sub: string; at: number }[];
  /** Every `dispatch:` mark set, the ones the app has cleared since among them, each once. */
  marks: Mark[];
  /** Every long task of the page's main thread: when it began and how long it ran. */
  longTasks: { at: number; ms: number }[];
  /** When each React commit ended. */
  commits: number[];
  /** The page's DOM at each presentation of a section's mark or a CI job list, once a frame: a
   *  split run's alone, none in a plain run. */
  doms: DomCount[];
}

/** The page's DOM as the instrument counted it at one presentation (`doms`): when, in
 *  milliseconds since the epoch, its elements and its SVG elements (those of SVG's namespace), and
 *  each section's (`[data-section]`, in the document's order) with its `data-state` then. */
export interface DomCount {
  at: number;
  elements: number;
  svg: number;
  sections: { id: string; state: string | null; elements: number; svg: number }[];
}

/** The last of `doms` counted at or before `moment`, milliseconds since the epoch, null where none
 *  was: at the first paint, the count the presentation that ended it took (instrument). The moment
 *  is a presentation's own, read back from its time since the navigation, so a count 10 µs after
 *  it is taken as at it; the next presentation comes a frame later. */
export function domAt(doms: readonly DomCount[], moment: number): DomCount | null {
  return doms.findLast((one) => one.at <= moment + 0.01) ?? null;
}

/** The `tab paint dom` line, `head` the case and the rate: when the DOM was counted, in
 *  milliseconds from `start`, the navigation (`at_ms`), its elements and SVG elements, and each
 *  section's, `<id>:<elements>/<svg>:<state>`, the state `stateOf` gives it (`drawn` or `box` at
 *  the first paint), else its `data-state` then (`closed`), else `none`; every number `none` where
 *  no count was taken (`count` null). */
export function domLine(
  head: string,
  count: DomCount | null,
  start: number,
  stateOf: (id: string) => string | null
): string {
  const sections = (count?.sections ?? []).map(
    (one) => `${one.id}:${one.elements}/${one.svg}:${stateOf(one.id) ?? one.state ?? "none"}`
  );
  return (
    `tab paint dom ${head} at_ms=${ms(count === null ? null : count.at - start)} ` +
    `elements=${count?.elements ?? "none"} svg=${count?.svg ?? "none"} sections=[${sections.join(",")}]`
  );
}

/** Reads the instrument's record off the page: in a split run, the marks its observer has been
 *  handed so far and every mark the page's timeline still holds, which an observer not yet called
 *  has not been handed. */
export async function readInstrument(page: Page): Promise<Instrumented> {
  const record = await page.evaluate<Instrumented>(
    `(() => { const r = window.__evalbench; const split = r.marks !== undefined;
       const held = !split ? [] : performance.getEntriesByType("mark").filter((entry) => entry.name.startsWith("dispatch:"))
         .map((entry) => ({ name: entry.name, at: performance.timeOrigin + entry.startTime }));
       return { start: r.start, sections: r.sections, jobLists: r.jobLists, narrowing: r.narrowing,
         inbox: r.inbox,
         frames: r.frames, opened: r.opened || [], sends: r.sends || [],
         marks: (r.marks || []).concat(held), longTasks: r.longTasks || [], commits: r.commits || [],
         doms: r.doms || [] }; })()`
  );
  const seen = new Set<string>();
  record.marks = record.marks.filter((one) => {
    const key = `${one.name} ${one.at}`;
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
  return record;
}

// The functions below run in the page, through Playwright's evaluate and waitForFunction, which
// send their source text and hand each its argument as a value: each reads nothing but its argument
// and the instrument's record (`__evalbench`), so no value from outside the bench becomes code.

declare global {
  /** The instrument's record, which the page holds from the instrument's first line on. */
  var __evalbench: Instrumented | undefined;
}

/** The instrument's record of each live frame whose key (frameKey: `socket:index`) is one of
 *  `wanted`: when it arrived and when the page presented it (readFrames), none before the
 *  instrument ran. */
export function framesIn(wanted: readonly string[]): (Stamp & { socket: number; index: number })[] {
  const record = globalThis.__evalbench;
  const keys = new Set(wanted);
  return (record?.frames ?? [])
    .filter((frame) => keys.has(`${frame.socket}:${frame.index}`))
    .map((frame) => ({
      socket: frame.socket,
      index: frame.index,
      at: frame.at,
      painted: frame.painted,
    }));
}

/** The instrument's record of each live frame of the page whose key is one of `keys`
 *  (framesIn), read without the rest of the record. */
export function readFrames(
  page: Page,
  keys: readonly string[]
): Promise<(Stamp & { socket: number; index: number })[]> {
  return page.evaluate(framesIn, [...keys]);
}

/** Whether every section of `want` has drawn (its drawing presented) or been refused (its failed
 *  state presented), and, with the CI section among them, every CI job list, two at least, has
 *  drawn: paint.ts's wait for every section's drawing. */
export function sectionsDrawn(want: readonly string[]): boolean {
  const record = globalThis.__evalbench;
  if (record === undefined) return false;
  const done = (one: Instrumented["sections"][string] | undefined) =>
    one !== undefined &&
    (one.drawn?.painted !== undefined || (one.state === "failed" && one.painted !== undefined));
  if (!want.every((id) => done(record.sections[id]))) return false;
  const lists = Object.values(record.jobLists);
  return (
    !want.includes("ci") || (lists.length >= 2 && lists.every((one) => one.painted !== undefined))
  );
}

/** Whether every section of `want` has presented its painted or failed state, and, with the CI
 *  section among them, every CI job list, two at least, has drawn: recompute.ts's wait for a
 *  page's first paint. */
export function sectionsPainted(want: readonly string[]): boolean {
  const record = globalThis.__evalbench;
  if (record === undefined) return false;
  if (!want.every((id) => record.sections[id]?.painted !== undefined)) return false;
  const lists = Object.values(record.jobLists);
  return (
    !want.includes("ci") || (lists.length >= 2 && lists.every((one) => one.painted !== undefined))
  );
}

/** The first moment the mark `name` was set on a page, in milliseconds since the epoch. */
export function firstMark(record: Instrumented, name: string): number | undefined {
  let first: number | undefined;
  for (const one of record.marks)
    if (one.name === name && (first === undefined || one.at < first)) first = one.at;
  return first;
}

/** The mark the Evals tab sets in the commit in which it first mounts, `dispatch:evals-tab`
 *  (EvalsTab.tsx's MountedMark, through useDrawnMark.ts), which a split run's instrument records
 *  (`marks`) and paint.ts's split states as `tab_mounted_ms`. */
export const TAB_MOUNTED_MARK = "dispatch:evals-tab";

/** The mark the Inbox sets in the commit in which it first draws its rows, its empty state or its
 *  refusal in place of its skeleton, `dispatch:inbox` (Inbox.tsx, through useDrawnMark.ts): the
 *  end of the inbox case's first paint, which the instrument stamps (`inbox`). */
export const INBOX_DRAWN_MARK = "dispatch:inbox";

/** Whether the Inbox has drawn its first screen and the browser has presented it (the instrument's
 *  `inbox` stamp): paint.ts's wait for the inbox case's first paint. */
export function inboxDrawn(): boolean {
  return globalThis.__evalbench?.inbox?.painted !== undefined;
}

/** The inbox case's first paint, in milliseconds from the navigation's start: when the browser
 *  presented the Inbox's first screen (the instrument's `inbox` stamp), null while it has not. */
export function inboxPaint(record: Instrumented): number | null {
  const painted = record.inbox?.painted;
  return painted === undefined ? null : painted - record.start;
}

/** One read of the app's API a page made, from its resource timings (paint.ts's bootOf): its path,
 *  and when its request began and its response ended, in milliseconds from the navigation. */
export interface ApiRead {
  name: string;
  at: number;
  end: number;
}

/** The reads of `api` whose request began before `until`, in milliseconds from the navigation, as
 *  the boot line lists them (`api_before_subscribe`, `api_before_paint`):
 *  `[<path>@<began>-<ended> …]` in the order the page made them. */
export function apiReadsBefore(api: readonly ApiRead[], until: number): string {
  return `[${api
    .filter((one) => one.at < until)
    .map((one) => `${one.name}@${ms(one.at)}-${ms(one.end)}`)
    .join(" ")}]`;
}

/** How long the page's long tasks ran within [from, to), milliseconds since the epoch: the main
 *  thread's time busy in tasks of 50 ms or more, which no frame's handler could run beside. */
export function busyWithin(record: Instrumented, from: number, to: number): number {
  let busy = 0;
  for (const task of record.longTasks)
    busy += Math.max(0, Math.min(to, task.at + task.ms) - Math.max(from, task.at));
  return busy;
}

// ---------------------------------------------------------------------------------------------
// The page's main thread, from Chromium's trace

/** The category of V8's events, among them each compile of a script and the code cache it
 *  consumed (codeCacheOf): every timed load's trace holds it (the ruling of 2026-11-29: the proof
 *  that the timed load is hot). */
const V8_CATEGORY = "v8";

/** What every load traces, in a plain run and a split run alike: every task each thread runs
 *  (`toplevel`), which mainThreadTasks and busyIn read; the user timing marks, among them the
 *  navigation's start; V8's events (V8_CATEGORY), which codeCacheOf reads; and what each task ran,
 *  as DevTools' Performance panel draws it, which partsWithin splits a task's time by (PART_OF).
 *  `devtools.timeline` holds the events of script (EventDispatch, FunctionCall, EvaluateScript,
 *  the timers' and animation frames' callbacks), of style and layout (UpdateLayoutTree, Layout), of
 *  paint (PrePaint, Paint, Layerize) and of the parse (ParseHTML, ParseAuthorStyleSheet); V8's
 *  `devtools.timeline,v8` holds the garbage collections (MinorGC, MajorGC) and its
 *  `v8,devtools.timeline` the compiles. Only `disabled-by-default-devtools.timeline` holds cc's
 *  main-thread Commit, which takes in the update of the layers (UpdateLayer, cc/base's
 *  devtools_instrumentation.h, ProxyMain::BeginMainFrame) and counts as paint: without it that time
 *  is `other`. So the main thread's time is split by part in every load (busyIn's parts), not in a
 *  split run alone, and the trace holds each call's detail: every load of a case pays that cost
 *  alike, and its judged time holds it. The DevTools `Performance` domain's task durations would
 *  cost less, but they are a running total read when asked, which cannot tell the time before a
 *  moment from the time after it. */
export const TRACE_CATEGORIES: readonly string[] = [
  "toplevel",
  "devtools.timeline",
  "disabled-by-default-devtools.timeline",
  "blink.user_timing",
  V8_CATEGORY,
];

/** What a task of the main thread spent its time on: the page's script (event handlers, timers,
 *  animation frame callbacks, microtasks, compiles), style and layout, paint (pre-paint, paint,
 *  layerize and the commit to the compositor), garbage collection, the parse of HTML and CSS, and
 *  whatever else it ran. */
export type TaskPart = "script" | "style_layout" | "paint" | "gc" | "parse" | "other";

const TASK_PARTS: readonly TaskPart[] = ["script", "style_layout", "paint", "gc", "parse", "other"];

/** The part each trace event's time is, by its name; an event of no part named here counts toward
 *  the event of a part it runs inside, or `other` inside none. */
const PART_OF: Readonly<Record<string, TaskPart>> = {
  EventDispatch: "script",
  EvaluateScript: "script",
  FireAnimationFrame: "script",
  FireIdleCallback: "script",
  FunctionCall: "script",
  RunMicrotasks: "script",
  TimerFire: "script",
  "v8.compile": "script",
  "v8.compileModule": "script",
  "v8.evaluateModule": "script",
  XHRReadyStateChange: "script",
  HitTest: "style_layout",
  Layout: "style_layout",
  RecalculateStyles: "style_layout",
  UpdateLayoutTree: "style_layout",
  Commit: "paint",
  CompositeLayers: "paint",
  Layerize: "paint",
  Paint: "paint",
  PrePaint: "paint",
  UpdateLayer: "paint",
  MajorGC: "gc",
  MinorGC: "gc",
  ParseAuthorStyleSheet: "parse",
  ParseHTML: "parse",
};

/** The names Chromium gives a task a thread runs. */
const TASK_NAMES: Readonly<Record<string, true>> = {
  RunTask: true,
  "ThreadControllerImpl::RunTask": true,
};

/** One task of the page's main thread: when it began, in milliseconds from the navigation, how
 *  long it ran, its self time by part, and what started it: `timer`, `message` (a message event,
 *  a socket's frame or a MessagePort's, React's scheduler's among them), `animation-frame`,
 *  `render` (style, layout or paint and no script), else its largest part. */
export interface Task {
  at: number;
  ms: number;
  parts: Record<TaskPart, number>;
  started: string;
}

/** One event of a trace, as Chromium writes it in JSON. */
interface TraceEvent {
  name: string;
  ph: string;
  ts: number;
  dur?: number;
  pid: number;
  tid: number;
  args?: { data?: Record<string, unknown> } & Record<string, unknown>;
}

/** One span of one thread: a complete event, or a begin and its end. */
interface Span {
  name: string;
  ts: number;
  end: number;
  data: Record<string, unknown>;
}

function noParts(): Record<TaskPart, number> {
  return { script: 0, style_layout: 0, paint: 0, gc: 0, parse: 0, other: 0 };
}

/** The events of a trace in Chromium's JSON form: an array of them, or `{traceEvents: [...]}`. */
function traceEvents(trace: unknown): TraceEvent[] {
  const events = Array.isArray(trace) ? trace : asRecord(trace).traceEvents;
  return Array.isArray(events)
    ? events.filter(
        (event): event is TraceEvent =>
          typeof event === "object" &&
          event !== null &&
          typeof event.name === "string" &&
          typeof event.ts === "number"
      )
    : [];
}

/** The spans of one thread's events, in order of their start, the longer first of two that start
 *  together: each complete event (`X`), and each begin (`B`) with the end (`E`) that closes it. */
function spansOf(events: readonly TraceEvent[]): Span[] {
  const spans: Span[] = [];
  const open: TraceEvent[] = [];
  for (const event of [...events].sort((a, b) => a.ts - b.ts)) {
    if (event.ph === "X") {
      spans.push({
        name: event.name,
        ts: event.ts,
        end: event.ts + (event.dur ?? 0),
        data: event.args?.data ?? {},
      });
    } else if (event.ph === "B") {
      open.push(event);
    } else if (event.ph === "E") {
      const at = open.findLastIndex((begun) => event.name === "" || begun.name === event.name);
      const begun = at < 0 ? undefined : open.splice(at, 1)[0];
      if (begun !== undefined)
        spans.push({ name: begun.name, ts: begun.ts, end: event.ts, data: begun.args?.data ?? {} });
    }
  }
  return spans.sort((a, b) => a.ts - b.ts || b.end - a.end);
}

/** The self time of each part within one task (`inside`, the spans that start in it, in spansOf's
 *  order), in microseconds: each span of a part less the spans of a part inside it, and the task's
 *  time outside every span of a part as `other`. */
function partsWithin(task: Span, inside: readonly Span[]): Record<TaskPart, number> {
  const parts = noParts();
  const stack: { end: number; part: TaskPart; self: number }[] = [];
  let covered = 0;
  const close = (until: number) => {
    for (let top = stack.at(-1); top !== undefined && top.end <= until; top = stack.at(-1)) {
      stack.pop();
      parts[top.part] += Math.max(0, top.self);
    }
  };
  for (const span of inside) {
    const part = PART_OF[span.name];
    if (part === undefined) continue;
    close(span.ts);
    const end = Math.min(span.end, task.end);
    const top = stack.at(-1);
    if (top === undefined) covered += end - span.ts;
    else top.self -= Math.min(end, top.end) - span.ts;
    stack.push({ end, part, self: end - span.ts });
  }
  close(Number.POSITIVE_INFINITY);
  parts.other += Math.max(0, task.end - task.ts - covered);
  return parts;
}

/** What started a task, from the spans inside it and its parts (Task). */
function startedBy(inside: readonly Span[], parts: Record<TaskPart, number>): string {
  if (inside.some((span) => span.name === "TimerFire")) return "timer";
  if (inside.some((span) => span.name === "EventDispatch" && span.data.type === "message"))
    return "message";
  if (inside.some((span) => span.name === "FireAnimationFrame")) return "animation-frame";
  if (parts.script === 0 && parts.style_layout + parts.paint > 0) return "render";
  return TASK_PARTS.reduce((most, part) => (parts[part] > parts[most] ? part : most), "other");
}

/** The mark of the navigation's start (`navigationStart`) of the last document of a trace's
 *  events whose address holds `path`: its thread is the page's main thread, its process the
 *  page's renderer, and its moment the page's `performance.timeOrigin`. */
function navigationOf(events: readonly TraceEvent[], path: string): TraceEvent | undefined {
  return events
    .filter(
      (event) =>
        event.name === "navigationStart" &&
        String(event.args?.data?.documentLoaderURL ?? "").includes(path)
    )
    .sort((a, b) => a.ts - b.ts)
    .at(-1);
}

/** A trace's events and the mark of the navigation's start (navigationOf) whose address holds a
 *  path: what mainThreadTasks and codeCacheOf read, read once for both by traceOf. */
interface Navigated {
  events: TraceEvent[];
  origin: TraceEvent;
}

/** The Navigated of `trace` and `path`, null where the trace marks no such navigation. */
function navigated(trace: unknown, path: string): Navigated | null {
  const events = traceEvents(trace);
  const origin = navigationOf(events, path);
  return origin === undefined ? null : { events, origin };
}

/** A load's main thread from its trace (mainThreadTasks): how many events the trace holds, when
 *  the navigation started in the trace's clock (`origin`, in microseconds: the clock V8 stamps a
 *  CPU profile of the page with, profileOf's window), and each task the thread ran from then on. */
export interface MainThread {
  events: number;
  origin: number;
  tasks: Task[];
}

/** A load's main thread (mainThreadTasks) and its compiles (codeCacheOf) from one reading of its
 *  trace, each null where the trace marks no navigation of `path`. */
export function traceOf(
  trace: unknown,
  path: string
): { main: MainThread | null; cache: CodeCache | null } {
  const read = navigated(trace, path);
  return read === null
    ? { main: null, cache: null }
    : { main: tasksOf(read), cache: compilesOf(read) };
}

/**
 * Every task of the page's main thread from the navigation to the trace's end, from a trace of
 * TRACE_CATEGORIES: the main thread is the one that marked the navigation's start
 * (navigationOf), and each task is one the thread ran from then on, outside any other (Chromium
 * nests a task in a task where one runs another), each time in milliseconds from that start,
 * which is the page's `performance.timeOrigin`. Null where the trace marks no such navigation.
 * `events` counts the trace's events, and `origin` is the navigation's start in the trace's clock.
 */
export function mainThreadTasks(trace: unknown, path: string): MainThread | null {
  const read = navigated(trace, path);
  return read === null ? null : tasksOf(read);
}

/** mainThreadTasks of a trace already read. */
function tasksOf({ events, origin }: Navigated): MainThread {
  const spans = spansOf(
    events.filter((event) => event.pid === origin.pid && event.tid === origin.tid)
  );
  const tasks: Task[] = [];
  let next = 0;
  let open: Span | undefined;
  for (const span of spans) {
    if (TASK_NAMES[span.name] !== true || span.ts < origin.ts) continue;
    if (open !== undefined && span.ts < open.end) continue;
    open = span;
    while (next < spans.length && (spans[next]?.ts ?? 0) < span.ts) next++;
    const inside: Span[] = [];
    for (let at = next; at < spans.length; at++) {
      const candidate = spans[at];
      if (candidate === undefined || candidate.ts >= span.end) break;
      if (TASK_NAMES[candidate.name] !== true) inside.push(candidate);
    }
    const parts = partsWithin(span, inside);
    tasks.push({
      at: (span.ts - origin.ts) / 1000,
      ms: (span.end - span.ts) / 1000,
      parts: Object.fromEntries(TASK_PARTS.map((part) => [part, parts[part] / 1000])) as Record<
        TaskPart,
        number
      >,
      started: startedBy(inside, parts),
    });
  }
  return { events: events.length, origin: origin.ts, tasks };
}

/** How long `tasks` ran within [from, to), milliseconds from the navigation, and that time by
 *  part: each task's parts in the share of the task the span holds. */
export function busyIn(
  tasks: readonly Task[],
  from: number,
  to: number
): { ms: number; parts: Record<TaskPart, number> } {
  const parts = noParts();
  let busy = 0;
  for (const task of tasks) {
    const held = Math.max(0, Math.min(to, task.at + task.ms) - Math.max(from, task.at));
    if (held === 0) continue;
    busy += held;
    const share = task.ms === 0 ? 0 : held / task.ms;
    for (const part of TASK_PARTS) parts[part] += task.parts[part] * share;
  }
  return { ms: busy, parts };
}

/** A split of the main thread's time by part on a RESULT line (busyIn's parts), each in
 *  milliseconds in TASK_PARTS' order (`script:12.0,style_layout:3.5,…,other:1.0`), or `none` where
 *  it was not read. */
export function partsText(parts: Record<TaskPart, number> | null): string {
  return parts === null ? "none" : TASK_PARTS.map((part) => `${part}:${ms(parts[part])}`).join(",");
}

/** The names Chromium gives the compile of a script in its `v8` category, by the kind of script:
 *  a classic script's and a module script's, the app's own scripts being modules
 *  (third_party/blink/renderer/bindings/core/v8/v8_script_runner.cc, CompileScript and
 *  CompileModule). The compile's end carries its data, which holds the code cache it consumed
 *  where it consumed one (`consumedCacheSize`, and `cacheRejected` where V8 refused it,
 *  inspector_compile_script_event::Data in core/inspector/inspector_trace_events.cc). */
const COMPILES: Readonly<Record<string, "classic" | "module">> = {
  "v8.compile": "classic",
  "v8.compileModule": "module",
};

/** A load's compiles of scripts, from its trace (V8_CATEGORY): how many the page's renderer made
 *  from its navigation on (`compiles`), how many of those ran on code V8 had stored for the script
 *  (`hot`: a consumedCacheSize above 0 that V8 did not reject), how many of the hot were classic
 *  scripts' (`v8.compile`) and how many modules' (`v8.compileModule`), the bytes of stored code they
 *  consumed, and how many found stored code that V8 rejected. */
export interface CodeCache {
  compiles: number;
  hot: number;
  hotClassic: number;
  hotModule: number;
  consumedBytes: number;
  rejected: number;
}

/** The compiles of the page whose navigation `path` names (CodeCache), from a trace of
 *  V8_CATEGORY: each compile event of the process that marked that navigation's start
 *  (navigationOf), from then on, that carries its data. Null where the trace marks no such
 *  navigation. A load is hot where `hot` is above 0. */
export function codeCacheOf(trace: unknown, path: string): CodeCache | null {
  const read = navigated(trace, path);
  return read === null ? null : compilesOf(read);
}

/** codeCacheOf of a trace already read. */
function compilesOf({ events, origin }: Navigated): CodeCache {
  const out: CodeCache = {
    compiles: 0,
    hot: 0,
    hotClassic: 0,
    hotModule: 0,
    consumedBytes: 0,
    rejected: 0,
  };
  for (const event of events) {
    const kind = COMPILES[event.name];
    const data = event.args?.data;
    if (kind === undefined || data === undefined || event.pid !== origin.pid) continue;
    if (event.ts < origin.ts) continue;
    out.compiles++;
    const size = typeof data.consumedCacheSize === "number" ? data.consumedCacheSize : 0;
    if (data.cacheRejected === true) out.rejected++;
    else if (size > 0) {
      out.hot++;
      if (kind === "module") out.hotModule++;
      else out.hotClassic++;
      out.consumedBytes += size;
    }
  }
  return out;
}

/** The options of a reader's context: pages of the reader's viewport (VIEWPORT, at device scale
 *  1) on the server at `base`. */
function readerOptions(base: string): Record<string, unknown> {
  return {
    baseURL: base,
    viewport: { width: VIEWPORT.width, height: VIEWPORT.height },
    deviceScaleFactor: 1,
  };
}

/** Makes `context` a reader's: the instrument on every page it opens, a split run's where `split`,
 *  and the session cookie of the server's dev sign-in (signIn), so no page loads before the tab. */
async function readerSetup(
  context: BrowserContext,
  base: string,
  login: string,
  split: boolean
): Promise<void> {
  await context.addInitScript({ content: instrument(split) });
  await signIn(context, base, login);
}

/** A signed-in reader's browser context in `browser`, held in memory (readerOptions,
 *  readerSetup). */
export async function readerContext(
  browser: Browser,
  base: string,
  login: string,
  split: boolean
): Promise<BrowserContext> {
  const context = await browser.newContext(readerOptions(base));
  await readerSetup(context, base, login, split);
  return context;
}

/** Signs `login` in to the server at `base` in `context`: the session cookie of its dev sign-in
 *  (DISPATCH_DEV_SIGNIN=1), read through the context's own request client. A restarted server is
 *  signed in to again, since the cookie its last process signed need not be one it reads. */
export async function signIn(context: BrowserContext, base: string, login: string): Promise<void> {
  const answer = await context.request.get(
    `${base}/auth/_dev/signin?login=${encodeURIComponent(login)}`,
    {
      maxRedirects: 0,
    }
  );
  if (answer.status() !== 302 && answer.status() !== 303) {
    throw new Error(
      `the dev sign-in answered ${answer.status()}, not a redirect with the session cookie`
    );
  }
}

// ---------------------------------------------------------------------------------------------
// The first paint's CPU profile (a split run's)

/** How often V8's CPU profiler samples the page's main thread in a split run's timed load, in
 *  microseconds (paint.ts's header): Profiler.setSamplingInterval's `interval`. */
export const PROFILE_INTERVAL_US = 100;

/** How many functions and how many source files a profile's lines name, those of most self time
 *  first, and how many of the app's own functions, those of most total time first (profileLines);
 *  and how many source files and app functions each span of the first paint names
 *  (profileSpanLines). */
const PROFILE_FUNCTIONS = 40;
const PROFILE_FILES = 30;
const PROFILE_APP_FUNCTIONS = 30;
const SPAN_FILES = 8;
const SPAN_APP_FUNCTIONS = 8;

/** Where the app's own source files lie, as sourceFileName names them (appFunctions). */
export const APP_SOURCE = "packages/dispatch/web/src/";

/** One frame of a V8 CPU profile, the DevTools protocol's Runtime.CallFrame: the function's name
 *  (empty for an anonymous one), its script's id ("0" for a function of no script) and address
 *  (empty for a script that has none), and where the function starts in the script, its line and
 *  column from 0 (-1 for a function of no script). V8 places a function after its name, at its
 *  parameters: the `(` of `function s(e)`, the `e` of `s=e=>…`. */
export interface CallFrame {
  functionName: string;
  scriptId: string;
  url: string;
  lineNumber: number;
  columnNumber: number;
}

/** A V8 CPU profile as the DevTools protocol's Profiler.stop answers it (Profiler.Profile): its
 *  nodes, each a frame with the ids of the nodes it called; when it started and ended, in
 *  microseconds of the clock Chromium stamps a trace's events with (MainThread's `origin`); and its
 *  samples, each the id of the node the thread was in, with the time since the sample before it
 *  (the first's since the start). */
export interface CpuProfile {
  nodes: { id: number; callFrame: CallFrame; children?: number[] }[];
  startTime: number;
  endTime: number;
  samples?: number[];
  timeDeltas?: number[];
}

/** The frames V8's profiler records outside the page's script, a function of no script each, by
 *  the part of the profile's total they count toward (ProfileWindow): Chromium's own work on the
 *  thread, the thread idle, and V8's garbage collection; `(root)`, every stack's bottom, toward
 *  none of them. */
const PROFILE_STATES: Readonly<Record<string, "programMs" | "idleMs" | "gcMs" | null>> = {
  "(program)": "programMs",
  "(idle)": "idleMs",
  "(garbage collector)": "gcMs",
  "(root)": null,
};

/** Starts V8's CPU profile of `page`'s main thread through a DevTools session of `context`,
 *  sampled every PROFILE_INTERVAL_US: a split run's timed load alone, before its navigation
 *  (paint.ts's header). The session holds the profile until stopProfile reads it; null where
 *  Chromium refused it. */
export async function startProfile(
  context: BrowserContext,
  page: Page
): Promise<CDPSession | null> {
  try {
    const session = await context.newCDPSession(page);
    await session.send("Profiler.enable");
    await session.send("Profiler.setSamplingInterval", { interval: PROFILE_INTERVAL_US });
    await session.send("Profiler.start");
    return session;
  } catch (error) {
    mark(`V8's CPU profile was refused: ${String(error).slice(0, 200)}`);
    return null;
  }
}

/** Stops the profile startProfile began in `session` and answers it; null where Chromium answered
 *  none. */
export async function stopProfile(session: CDPSession): Promise<CpuProfile | null> {
  try {
    const { profile } = (await session.send("Profiler.stop")) as { profile: CpuProfile };
    await session.send("Profiler.disable");
    return profile;
  } catch (error) {
    mark(`V8's CPU profile was not read: ${String(error).slice(0, 200)}`);
    return null;
  }
}

/** Where a frame of the app's scripts lies in its sources (SourceLookup): the source file
 *  (sourceFileName), the line its function starts on, from 1, and the function's name there
 *  where the build renamed it (sourceMapLookup), null where it did not. */
export interface SourcePlace {
  file: string;
  line: number;
  name: string | null;
}

/** What maps a profile's frame to the app's sources, null where no source map covers it. */
export type SourceLookup = (frame: CallFrame) => SourcePlace | null;

/** The name a profile's lines give the source file at `path`, as a source map resolves it: a
 *  package's file from the package's name on, after the path's last `node_modules/`
 *  (`react-dom/cjs/react-dom-client.production.js`), so React's own frames count under React's
 *  files; any other relative to `root`, the repository's root, where it lies below it
 *  (`packages/dispatch/web/src/…`); else the path as it is. */
export function sourceFileName(path: string, root: string): string {
  const packages = path.lastIndexOf("/node_modules/");
  if (packages >= 0) return path.slice(packages + "/node_modules/".length);
  const below = relative(root, path);
  return below === "" || below.startsWith("..") || isAbsolute(below) ? path : below;
}

/** Each base64 digit's value in a source map's mappings (the Source Map Revision 3 Proposal's
 *  Base64 VLQ), by its character's code; -1 for a character that is none. */
const BASE64_DIGITS = (() => {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
  const digits = new Int8Array(128).fill(-1);
  for (let place = 0; place < alphabet.length; place++) digits[alphabet.charCodeAt(place)] = place;
  return digits;
})();

/** What ends a segment of a source map's mappings, and what ends a line of the generated script. */
const SEGMENT_END = ",".charCodeAt(0);
const LINE_END = ";".charCodeAt(0);

/** How many numbers segmentsOf stores for each segment: its generated column, and its source,
 *  the source's line and column and its name, each from 0, -1 where the segment holds none. */
const SEGMENT = 5;

/** The segments of a source map's `mappings`, decoded (the Revision 3 Proposal's Base64 VLQ): for
 *  each line of the generated script, from 0, its segments in the order written, which is their
 *  columns', SEGMENT numbers each. */
function segmentsOf(mappings: string): number[][] {
  let line: number[] = [];
  const lines = [line];
  let column = 0;
  let source = 0;
  let sourceLine = 0;
  let sourceColumn = 0;
  let name = 0;
  /** The fields of the segment read so far, each its change from the segment before's. */
  const fields: number[] = [];
  let value = 0;
  let shift = 0;
  const close = () => {
    if (fields.length === 0) return;
    const [columnBy = 0, sourceBy = 0, lineBy = 0, sourceColumnBy = 0, nameBy = 0] = fields;
    const mapped = fields.length >= 4;
    const named = fields.length >= 5;
    column += columnBy;
    if (mapped) {
      source += sourceBy;
      sourceLine += lineBy;
      sourceColumn += sourceColumnBy;
    }
    if (named) name += nameBy;
    line.push(
      column,
      mapped ? source : -1,
      mapped ? sourceLine : -1,
      mapped ? sourceColumn : -1,
      named ? name : -1
    );
    fields.length = 0;
  };
  for (let at = 0; at < mappings.length; at++) {
    const code = mappings.charCodeAt(at);
    if (code === SEGMENT_END) {
      close();
      continue;
    }
    if (code === LINE_END) {
      close();
      line = [];
      lines.push(line);
      column = 0;
      continue;
    }
    const digit = BASE64_DIGITS[code] ?? -1;
    if (digit < 0)
      throw new Error(
        `a source map's mappings hold ${JSON.stringify(mappings[at])}, which is no base64 digit`
      );
    value += (digit & 31) * 2 ** shift;
    if ((digit & 32) !== 0) {
      shift += 5;
      continue;
    }
    // The lowest bit is the sign.
    fields.push(value % 2 === 1 ? -(value - 1) / 2 : value / 2);
    value = 0;
    shift = 0;
  }
  close();
  return lines;
}

/** How far before a function's place on its line the name the build gave it may start: V8 places
 *  a function after its name (CallFrame), as in `function s(e)`, `s=e=>` and `s=async function(e)`. */
const NAME_REACH = 64;

/** The lookup of one chunk's source map (`map`, the JSON a build writes beside the chunk) over the
 *  chunk's text (`code`): a frame of the chunk lies where the last segment at or before its
 *  function's place on its line points, in the segment's source (named by `nameOf`) at the
 *  segment's line; null where no segment there names a source. Its name is the one the map gives
 *  the segment, at or up to NAME_REACH characters before that place on the line, where the chunk's
 *  text holds V8's name for the function (`s` in `function s(`, which the map names
 *  `renderWithHooks`): none for an anonymous function, none where the map gives that segment none
 *  (a function the build did not rename, which keeps V8's name), and never another segment's, as
 *  the parameter `e` of `s=e=>`, where V8 places the function. */
export function sourceMapLookup(
  map: unknown,
  code: string,
  nameOf: (source: string) => string
): (frame: CallFrame) => SourcePlace | null {
  const read = asRecord(map);
  const sources = Array.isArray(read.sources) ? read.sources.map((one) => nameOf(String(one))) : [];
  const names = Array.isArray(read.names) ? read.names.map((one) => String(one)) : [];
  const lines = segmentsOf(typeof read.mappings === "string" ? read.mappings : "");
  /** Where each line of the chunk's text starts. */
  const starts = [0];
  for (let at = code.indexOf("\n"); at >= 0; at = code.indexOf("\n", at + 1)) starts.push(at + 1);
  return (frame) => {
    const line = lines[frame.lineNumber];
    if (line === undefined || frame.columnNumber < 0) return null;
    // The last segment at or before the function's column.
    let low = 0;
    let high = line.length / SEGMENT;
    while (low < high) {
      const middle = (low + high) >>> 1;
      if ((line[middle * SEGMENT] ?? 0) <= frame.columnNumber) low = middle + 1;
      else high = middle;
    }
    const found = low - 1;
    const source = found < 0 ? undefined : sources[line[found * SEGMENT + 1] ?? -1];
    if (source === undefined) return null;
    let name: string | null = null;
    const given = frame.functionName;
    if (/^[\w$]+$/.test(given)) {
      const start = starts[frame.lineNumber] ?? 0;
      for (let at = found; at >= 0; at--) {
        const column = line[at * SEGMENT] ?? 0;
        if (column < frame.columnNumber - NAME_REACH) break;
        if (
          code.startsWith(given, start + column) &&
          !/[\w$]/.test(code.charAt(start + column + given.length))
        ) {
          name = names[line[at * SEGMENT + 4] ?? -1] ?? null;
          break;
        }
      }
    }
    return { file: source, line: (line[found * SEGMENT + 2] ?? 0) + 1, name };
  };
}

/** The path of a script's address where the page loaded it over HTTP, null for any other. */
function servedPath(url: string): string | null {
  try {
    const parsed = new URL(url);
    return parsed.protocol === "http:" || parsed.protocol === "https:" ? parsed.pathname : null;
  } catch {
    return null;
  }
}

/** The SourceLookup of the app a split run's server serves (paint.ts's header): a frame of a
 *  script the page loaded from the server is looked up, by its address's path, in that chunk's
 *  source map over the chunk's text in `dist`, the built app the server serves (sourceMapLookup).
 *  The map lies at the chunk's path in `maps`, where job.sh moves a split run's maps out of what
 *  the server serves, and each source it names is resolved from the chunk's directory in `dist`
 *  and named below `root` (sourceFileName). Each chunk is read once, at its first frame; a frame of
 *  a script with no map there, or of no script the page loaded over HTTP, is unmapped. */
export function sourceMapsOf(dist: string, maps: string, root: string): SourceLookup {
  const chunks = new Map<string, ((frame: CallFrame) => SourcePlace | null) | null>();
  const chunkOf = (path: string) => {
    try {
      let text: string;
      try {
        text = readFileSync(join(maps, `${path}.map`), "utf8");
      } catch (error) {
        // A chunk with no map is unmapped quietly; any other failure to read one is marked below.
        const code = (error as NodeJS.ErrnoException).code;
        if (code === "ENOENT" || code === "ENOTDIR") return null;
        throw error;
      }
      const map: unknown = JSON.parse(text);
      const sourceRoot = asRecord(map).sourceRoot;
      const from = resolve(
        join(dist, dirname(path)),
        typeof sourceRoot === "string" ? sourceRoot : ""
      );
      return sourceMapLookup(map, readFileSync(join(dist, path), "utf8"), (source) =>
        sourceFileName(resolve(from, source), root)
      );
    } catch (error) {
      mark(
        `the source map of ${path} was not read, so its frames are unmapped: ${String(error).slice(0, 200)}`
      );
      return null;
    }
  };
  return (frame) => {
    const path = servedPath(frame.url);
    if (path === null) return null;
    let chunk = chunks.get(path);
    if (chunk === undefined) {
      chunk = chunkOf(path);
      chunks.set(path, chunk);
    }
    return chunk === null ? null : chunk(frame);
  };
}

/** A function's or a source file's time in a profile's window (profileOf), in milliseconds: its
 *  self time, of the samples taken in it, and its total time, of the samples with it anywhere on
 *  their stack, each sample counted once however often the function recurs in it. */
export interface ProfileShare {
  selfMs: number;
  totalMs: number;
}

/** A function of a profile's window: its name (as its source names it where the build renamed
 *  it, else V8's, `(anonymous)` for none), its place (`<file>:<line>` in its source; where no
 *  source map covers it, `<script>:<line>:<column>` in its script (scriptOf), each from 1, or the
 *  script alone for a function of no script), and its file (the source file, else the script). */
export interface ProfileFunction extends ProfileShare {
  fn: string;
  src: string;
  file: string;
}

/** A source file of a profile's window, the time of its functions; each sample counts once
 *  toward its total however many of its functions the sample's stack holds. */
export interface ProfileFile extends ProfileShare {
  file: string;
}

/** A CPU profile's samples within a window (profileOf): how many, the time sampled, and of it the
 *  thread idle, Chromium's own work outside script (`program`), garbage collection and the self
 *  time of functions no source map covers (`unmapped`); when the profile started and ended, from
 *  the window's start; and each function and each source file, the most self time first. */
export interface ProfileWindow {
  samples: number;
  sampledMs: number;
  idleMs: number;
  programMs: number;
  gcMs: number;
  unmappedMs: number;
  startMs: number;
  endMs: number;
  functions: ProfileFunction[];
  files: ProfileFile[];
}

/** The script a frame no source map covers is placed in (ProfileFunction): the path of its
 *  address without its leading `/` (`assets/index-<hash>.js`, or the document's own path for a
 *  script the document holds), the address as it is where the page did not load it over HTTP,
 *  `(native)` for a function of no script and `(no-url)` for a script of no address. */
function scriptOf(frame: CallFrame): string {
  if (frame.url === "") return frame.scriptId === "0" ? "(native)" : "(no-url)";
  return servedPath(frame.url)?.slice(1) ?? frame.url;
}

/** The order of two texts, for ties the times leave. */
function compareText(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

/** A CPU profile's samples within the window from `from` to `to`, in the profile's microseconds
 *  (ProfileWindow). A sample is taken at the profile's start plus the time deltas up to it, and
 *  holds the thread from then to the next sample (the profile's end, for the last), as DevTools'
 *  Performance panel counts it: a sample taken within the window counts that time, cut at `to`,
 *  and a sample taken before `from` or from `to` on counts none. Each frame is placed through
 *  `lookup`, and the frames of PROFILE_STATES count toward the window's total alone. */
export function profileOf(
  profile: CpuProfile,
  from: number,
  to: number,
  lookup: SourceLookup
): ProfileWindow {
  const out: ProfileWindow = {
    samples: 0,
    sampledMs: 0,
    idleMs: 0,
    programMs: 0,
    gcMs: 0,
    unmappedMs: 0,
    startMs: (profile.startTime - from) / 1000,
    endMs: (profile.endTime - from) / 1000,
    functions: [],
    files: [],
  };
  const nodes = new Map(profile.nodes.map((node) => [node.id, node]));
  const parents = new Map<number, number>();
  for (const node of profile.nodes)
    for (const child of node.children ?? []) parents.set(child, node.id);
  const functions = new Map<string, ProfileFunction>();
  const unmapped = new Set<ProfileFunction>();
  const files = new Map<string, ProfileFile>();
  const fileOf = (file: string): ProfileFile => {
    const held = files.get(file) ?? { file, selfMs: 0, totalMs: 0 };
    files.set(file, held);
    return held;
  };
  /** Each node's function, null for a frame of PROFILE_STATES or a node the profile lacks. */
  const own = new Map<number, ProfileFunction | null>();
  const functionOf = (id: number): ProfileFunction | null => {
    const held = own.get(id);
    if (held !== undefined) return held;
    const frame = nodes.get(id)?.callFrame;
    let one: ProfileFunction | null = null;
    if (
      frame !== undefined &&
      !(frame.url === "" && Object.hasOwn(PROFILE_STATES, frame.functionName))
    ) {
      const place = lookup(frame);
      const script = scriptOf(frame);
      const fn = place?.name ?? (frame.functionName === "" ? "(anonymous)" : frame.functionName);
      const src =
        place !== null
          ? `${place.file}:${place.line}`
          : frame.lineNumber < 0
            ? script
            : `${script}:${frame.lineNumber + 1}:${frame.columnNumber + 1}`;
      const key = `${fn}\n${src}`;
      one = functions.get(key) ?? { fn, src, file: place?.file ?? script, selfMs: 0, totalMs: 0 };
      functions.set(key, one);
      if (place === null) unmapped.add(one);
    }
    own.set(id, one);
    return one;
  };
  /** The distinct functions of each sampled node's stack, from the node to the root, and the
   *  distinct files they lie in, each read once a node. */
  const stacks = new Map<number, { functions: ProfileFunction[]; files: ProfileFile[] }>();
  const stackOf = (id: number) => {
    const held = stacks.get(id);
    if (held !== undefined) return held;
    const stack = new Set<ProfileFunction>();
    // A node's parents number fewer than the profile's nodes: the bound stops a malformed one.
    let at: number | undefined = id;
    for (let steps = 0; at !== undefined && steps < nodes.size; steps++) {
      const one = functionOf(at);
      if (one !== null) stack.add(one);
      at = parents.get(at);
    }
    const stackFunctions = [...stack];
    const read = {
      functions: stackFunctions,
      files: [...new Set(stackFunctions.map((each) => fileOf(each.file)))],
    };
    stacks.set(id, read);
    return read;
  };
  const samples = profile.samples ?? [];
  const deltas = profile.timeDeltas ?? [];
  const taken: { at: number; id: number }[] = [];
  let at = profile.startTime;
  for (let place = 0; place < Math.min(samples.length, deltas.length); place++) {
    at += deltas[place] ?? 0;
    taken.push({ at, id: samples[place] ?? 0 });
  }
  taken.sort((a, b) => a.at - b.at);
  taken.forEach((sample, place) => {
    if (sample.at < from || sample.at >= to) return;
    const held = (Math.min(taken[place + 1]?.at ?? profile.endTime, to) - sample.at) / 1000;
    out.samples++;
    out.sampledMs += held;
    const frame = nodes.get(sample.id)?.callFrame;
    const state =
      frame?.url === "" && Object.hasOwn(PROFILE_STATES, frame.functionName)
        ? PROFILE_STATES[frame.functionName]
        : undefined;
    if (state !== undefined) {
      if (state !== null) out[state] += held;
      return;
    }
    const one = functionOf(sample.id);
    if (one === null) return;
    one.selfMs += held;
    fileOf(one.file).selfMs += held;
    if (unmapped.has(one)) out.unmappedMs += held;
    const stack = stackOf(sample.id);
    for (const each of stack.functions) each.totalMs += held;
    for (const file of stack.files) file.totalMs += held;
  });
  out.functions = [...functions.values()]
    .filter((one) => one.totalMs > 0)
    .sort(
      (a, b) =>
        b.selfMs - a.selfMs ||
        b.totalMs - a.totalMs ||
        compareText(a.src, b.src) ||
        compareText(a.fn, b.fn)
    );
  out.files = [...files.values()]
    .filter((one) => one.totalMs > 0)
    .sort((a, b) => b.selfMs - a.selfMs || b.totalMs - a.totalMs || compareText(a.file, b.file));
  return out;
}

/** The functions of a profile window whose source is the app's own (APP_SOURCE), the most total
 *  time first, then the most self time, then by place and name: a component's function with the
 *  work of its hooks and of what it renders beneath it. */
export function appFunctions(window: ProfileWindow): ProfileFunction[] {
  return window.functions
    .filter((one) => one.file.startsWith(APP_SOURCE))
    .sort(
      (a, b) =>
        b.totalMs - a.totalMs ||
        b.selfMs - a.selfMs ||
        compareText(a.src, b.src) ||
        compareText(a.fn, b.fn)
    );
}

/** A profile window's lines (profileOf), each `tab paint profile` and then `head` (the case and
 *  the rate): a `kind=fn` line for each of the PROFILE_FUNCTIONS functions of most self time, by
 *  rank from 1, with its self and total time, its name (`fn`, a JSON string) and its place
 *  (`src`); a `kind=file` line for each of the PROFILE_FILES source files of most self time, the
 *  same way (`file`); a `kind=app_total` line for each of the PROFILE_APP_FUNCTIONS functions of
 *  the app's own of most total time (appFunctions), with its total and self time, its name and
 *  its place; and a `kind=total` line: the time sampled and of it idle, Chromium's own work
 *  outside script (`program_ms`) and garbage collection, the samples, the sampling interval, the
 *  window's end from the navigation (`until_ms`, the main line's), when the profile started and
 *  ended from the navigation (it covers the window where `profile_from_ms` is at most 0 and
 *  `profile_to_ms` at least `until_ms`), and the self time no source map covers. Where no window
 *  was read (`window` null), the total line alone, its times none. */
export function profileLines(
  head: string,
  window: ProfileWindow | null,
  untilMs: number | null
): string[] {
  const lines: string[] = [];
  for (const [place, one] of (window?.functions ?? []).slice(0, PROFILE_FUNCTIONS).entries())
    lines.push(
      `tab paint profile ${head} kind=fn rank=${place + 1} self_ms=${ms(one.selfMs)} total_ms=${ms(one.totalMs)} ` +
        `fn=${JSON.stringify(one.fn)} src=${one.src}`
    );
  for (const [place, one] of (window?.files ?? []).slice(0, PROFILE_FILES).entries())
    lines.push(
      `tab paint profile ${head} kind=file rank=${place + 1} self_ms=${ms(one.selfMs)} total_ms=${ms(one.totalMs)} file=${one.file}`
    );
  const app = window === null ? [] : appFunctions(window);
  for (const [place, one] of app.slice(0, PROFILE_APP_FUNCTIONS).entries())
    lines.push(
      `tab paint profile ${head} kind=app_total rank=${place + 1} total_ms=${ms(one.totalMs)} self_ms=${ms(one.selfMs)} ` +
        `fn=${JSON.stringify(one.fn)} src=${one.src}`
    );
  lines.push(
    `tab paint profile ${head} kind=total sampled_ms=${ms(window?.sampledMs)} idle_ms=${ms(window?.idleMs)} ` +
      `program_ms=${ms(window?.programMs)} gc_ms=${ms(window?.gcMs)} samples=${window?.samples ?? "none"} ` +
      `interval_us=${PROFILE_INTERVAL_US} until_ms=${ms(untilMs)} profile_from_ms=${ms(window?.startMs)} ` +
      `profile_to_ms=${ms(window?.endMs)} unmapped_ms=${ms(window?.unmappedMs)}`
  );
  return lines;
}

/** A frame of the first payload by its view's name in the split (`evals.delivery`,
 *  `items.median`, `legion-read`) and when it arrived at the page, in milliseconds from the
 *  navigation: a cut of the first paint's profile (profileSpans). */
export interface Arrival {
  view: string;
  at: number;
}

/** One span of the first paint's profile (profileSpans): what it follows (`boot`, the
 *  navigation, or the view whose frame arrived at its start), its start and end in milliseconds
 *  from the navigation, and its samples (profileOf). */
export interface ProfileSpan {
  after: string;
  fromMs: number;
  toMs: number;
  window: ProfileWindow;
}

/** The first paint's profile cut at each frame's arrival, in the order they arrived: `boot`, from
 *  the navigation to the first arrival, then a span after each frame, from its arrival to the
 *  next one's, the last to `untilMs`, the first paint; an arrival outside [0, untilMs) cuts
 *  nothing. `origin` is the navigation's start in the profile's microseconds (MainThread's). Each
 *  span counts as profileOf counts a window: a sample counts in the span it was taken in, cut at
 *  the span's end, so the spans' times sum to the first paint's but for the part of a sample past
 *  a cut, a sampling interval or an idle stretch at most. */
export function profileSpans(
  profile: CpuProfile,
  origin: number,
  untilMs: number,
  arrivals: readonly Arrival[],
  lookup: SourceLookup
): ProfileSpan[] {
  const starts = [
    { after: "boot", at: 0 },
    ...arrivals
      .filter((one) => one.at >= 0 && one.at < untilMs)
      .toSorted((a, b) => a.at - b.at)
      .map((one) => ({ after: one.view, at: one.at })),
  ];
  return starts.map((start, place) => {
    const toMs = starts[place + 1]?.at ?? untilMs;
    return {
      after: start.after,
      fromMs: start.at,
      toMs,
      window: profileOf(profile, origin + start.at * 1000, origin + toMs * 1000, lookup),
    };
  });
}

/** The lines of the first paint's spans (profileSpans), each `tab paint profile` and then `head`,
 *  for each span in order: a `kind=window` line, what it follows (`after`), its start and end and
 *  its time sampled, idle, Chromium's own work outside script and garbage collection; a
 *  `kind=window_file` line for each of the SPAN_FILES source files of most self time in it, of
 *  any; and a `kind=window_app` line for each of the SPAN_APP_FUNCTIONS app functions of most
 *  total time in it (appFunctions), with its total and self time, its name and its place. */
export function profileSpanLines(head: string, spans: readonly ProfileSpan[]): string[] {
  const lines: string[] = [];
  const at = `tab paint profile ${head}`;
  for (const span of spans) {
    const after = `after=${span.after}`;
    const { window } = span;
    lines.push(
      `${at} kind=window ${after} from_ms=${ms(span.fromMs)} to_ms=${ms(span.toMs)} sampled_ms=${ms(window.sampledMs)} ` +
        `idle_ms=${ms(window.idleMs)} program_ms=${ms(window.programMs)} gc_ms=${ms(window.gcMs)}`
    );
    for (const [place, file] of window.files
      .filter((one) => one.selfMs > 0)
      .slice(0, SPAN_FILES)
      .entries())
      lines.push(
        `${at} kind=window_file ${after} rank=${place + 1} self_ms=${ms(file.selfMs)} file=${file.file}`
      );
    for (const [place, app] of appFunctions(window).slice(0, SPAN_APP_FUNCTIONS).entries())
      lines.push(
        `${at} kind=window_app ${after} rank=${place + 1} total_ms=${ms(app.totalMs)} self_ms=${ms(app.selfMs)} ` +
          `fn=${JSON.stringify(app.fn)} src=${app.src}`
      );
  }
  return lines;
}

// ---------------------------------------------------------------------------------------------
// The page's live frames

/** A view a page subscribed, as its subscribe frame named it. */
export interface View {
  kind: string;
  [field: string]: unknown;
}

/** One frame of a page's live socket, as the page received it. */
export interface Frame {
  socket: number;
  index: number;
  /** When the bench's process heard it, milliseconds since the epoch. */
  heard: number;
  text: string;
  parsed: Record<string, unknown> | null;
}

/** Everything a page's live socket carried: the views it subscribed, by sub, when the bench's
 *  process heard the page send each one's first subscribe (milliseconds since the epoch, as a
 *  frame's `heard`, both through the browser's own record of its socket, which costs the page
 *  nothing), and, where `keep`, each frame it received, in order (a long drive keeps none, since
 *  its frames run to gigabytes). `onFrame` sees each frame as it is heard. */
export class LiveLog {
  readonly views = new Map<string, View>();
  /** Active subscription IDs and their sockets. `views` also keeps departed views for the trace. */
  readonly activeSubs = new Map<string, number>();
  readonly subscribed = new Map<string, number>();
  readonly frames: Frame[] = [];
  onFrame: ((frame: Frame) => void) | null = null;
  private sockets = 0;

  constructor(private readonly keep: boolean) {}

  /** Starts listening to the page's sockets; call before its first navigation. */
  listen(page: Page): void {
    page.on("websocket", (socket) => {
      if (!socket.url().includes("/ws/live")) return;
      const number = ++this.sockets;
      let index = 0;
      socket.on("framesent", ({ payload }) => {
        const frame = parse(String(payload));
        if (frame === null || typeof frame.sub !== "string") return;
        if (frame.type === "subscribe" && typeof frame.view === "object" && frame.view !== null) {
          this.views.set(frame.sub, frame.view as View);
          this.activeSubs.set(frame.sub, number);
          if (!this.subscribed.has(frame.sub)) this.subscribed.set(frame.sub, Date.now());
        } else if (frame.type === "unsubscribe" && this.activeSubs.get(frame.sub) === number) {
          this.activeSubs.delete(frame.sub);
        }
      });
      socket.on("close", () => {
        for (const [sub, owner] of this.activeSubs)
          if (owner === number) this.activeSubs.delete(sub);
      });
      socket.on("framereceived", ({ payload }) => {
        const text = String(payload);
        const frame: Frame = {
          socket: number,
          index: index++,
          heard: Date.now(),
          text,
          parsed: parse(text),
        };
        if (this.keep) this.frames.push(frame);
        this.onFrame?.(frame);
      });
    });
  }
}

function parse(text: string): Record<string, unknown> | null {
  try {
    const value: unknown = JSON.parse(text);
    return typeof value === "object" && value !== null ? (value as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

/** The key a frame's socket and place give it, which the instrument's frames carry too. */
export function frameKey(socket: number, index: number): string {
  return `${socket}:${index}`;
}

// ---------------------------------------------------------------------------------------------
// The first payload's views

/** The facets that narrow an evals view: a view whose query sets one is `narrowed`. */
const FACET_KEYS = [
  "parent_agent",
  "session",
  "issue",
  "priority",
  "component",
  "author",
  "rework",
  "deployed",
  "q",
];

/** The class of a view a page subscribed, by which paint.ts counts its first snapshot
 *  (`payload_frames`): `evals`, an evals view of no facet; `narrowed`, one that a facet narrows;
 *  `evals-layout`, a layout view, the small answer of one evals view that the boxes are sized from
 *  while the large evals view is held (dispatch://INFRA-2918); `items` and `other-items`, an items
 *  view of pr-ci's job lists and any other; `legion-read`; and `other`. */
export function classOf(view: View): string {
  const viewQuery = queryOf(view);
  if (view.kind === "evals")
    return FACET_KEYS.some((key) => viewQuery.has(key)) ? "narrowed" : "evals";
  if (view.kind === "evals-layout") return "evals-layout";
  if (view.kind === "items") return view.slug === "pr-ci" ? "items" : "other-items";
  if (view.kind === "legion-read") return "legion-read";
  return "other";
}

/** The classes whose first snapshots the first payload's bytes on the wire count against its
 *  budget (`payload_wire_bytes`): the evals views', the layout views', which are sent with them
 *  before the first paint, the CI job lists' items views' and the header's legion-read view's. The
 *  narrowed evals view and every other view the page hears by then are counted beside them. */
export const BUDGETED: readonly string[] = ["evals", "evals-layout", "items", "legion-read"];

/** `<class>.<eval kind>` of an evals or layout view with the query `viewQuery`, `all` where it
 *  names no kind, and `@<offset>` after it for a page past the first. */
function evalsNameOf(kind: string, viewQuery: URLSearchParams): string {
  const offset = viewQuery.get("offset");
  return `${kind}.${viewQuery.get("kind") ?? "all"}${offset === null ? "" : `@${offset}`}`;
}

/** A view's name in paint.ts's split (`evals.<kind>`, `narrowed.<kind>`, `items.<sort>`,
 *  `legion-read`, an evals view of a page past the first with `@<offset>` after it), none for any
 *  other view, a layout view included (`payloadViewOf` names that one for the payload split): the
 *  split's timings and its profile's cuts stay those of the evals, items and legion-read views. */
export function nameOf(view: View): string | null {
  const kind = classOf(view);
  const viewQuery = queryOf(view);
  if (kind === "evals" || kind === "narrowed") return evalsNameOf(kind, viewQuery);
  if (kind === "items") return `items.${viewQuery.get("sort") ?? "rows"}`;
  return kind === "legion-read" ? kind : null;
}

/** The name a frame of the first payload goes by in the payload split (PayloadFrame's `view`):
 *  its name in the split (`nameOf`); for a layout view `evals-layout.<eval kind>`, as an evals
 *  view's is by its eval kind; else its class. */
export function payloadViewOf(view: View): string {
  const named = nameOf(view);
  if (named !== null) return named;
  const kind = classOf(view);
  return kind === "evals-layout" ? evalsNameOf(kind, queryOf(view)) : kind;
}

// ---------------------------------------------------------------------------------------------
// The first payload's split

/** One frame of the first payload: its kind (`classOf`: `evals`, `evals-layout`, `items`,
 *  `legion-read`), the view it answers by its name in the payload split (`payloadViewOf`:
 *  `evals.<eval kind>`, `evals-layout.<eval kind>`, `items.<sort>`, `legion-read`), its sub, and
 *  its text as the page received it, the text the payload line counts. */
export interface PayloadFrame {
  kind: string;
  view: string;
  sub: string;
  text: string;
}

/** One member of an evals frame's list items, summed over the frame's items: a top-level key of an
 *  item, or inside each item's series `series.<key>` for each of SERIES_MEMBERS and `series.rest`
 *  for every other key of a series; `role`, for a member of ROLE_MEMBERS, the series role it is
 *  counted in alone (null: every series); and `rest`, the frame's text with it dropped from every
 *  item (each key, its value and the comma beside it), the rest of the text as it was. */
export interface PayloadMember {
  member: string;
  role: string | null;
  rest: string;
}

/** One frame of the first payload, split: for an evals frame, each eval item by its slug with its
 *  text, and its list items' members (PayloadMember); none for any other frame. */
export interface FrameSplit extends PayloadFrame {
  items: { slug: string; text: string }[];
  members: PayloadMember[];
}

/** The members of a list item's series the split counts each alone, as evals.SeriesValues names
 *  them: the per-day arrays of the window and of the compare range, and the statistics over the
 *  window, over the compare range and the change between them. Every other key of a series is
 *  `series.rest`. */
const SERIES_MEMBERS: readonly string[] = ["days", "compare_days", "window", "compare", "change"];

/** The members of a series the split also counts by the role the series carries (`headline`,
 *  `control`). A series a chart draws by role alone carries no mark of it (evals' Series.byRole
 *  has no JSON field): it counts under its role, and its eval's item line holds its bytes. */
const ROLE_MEMBERS: readonly string[] = ["days", "compare_days"];

/** The first payload's frames split (FrameSplit), each from the text the page received: the texts
 *  whose bytes on the wire the split's lines give (payloadTexts, payloadSplitLines). */
export function splitPayload(frames: readonly PayloadFrame[]): FrameSplit[] {
  return frames.map((frame): FrameSplit => {
    const items = frame.kind === "evals" ? listItems(frame.text) : [];
    return {
      ...frame,
      items: items.map((item) => ({
        slug:
          stringAt(frame.text, entryOf(entryOf(item, "definition"), "slug")) ??
          stringAt(frame.text, entryOf(item, "id")) ??
          "none",
        text: frame.text.slice(item.start, item.end),
      })),
      members: membersOf(frame.text, items),
    };
  });
}

/** Every text the split's lines count: each frame's, each eval item's alone and each member's
 *  rest, so one call measures them all (wireOf). */
export function payloadTexts(split: readonly FrameSplit[]): string[] {
  return split.flatMap((frame) => [
    frame.text,
    ...frame.items.map((item) => item.text),
    ...frame.members.map((one) => one.rest),
  ]);
}

/** The split's lines, each `tab payload split <part>` and then `head` (the case and the rate),
 *  every size the bytes `bytesOf` gives a text (wireOf): its UTF-8 bytes (`raw_bytes`), its
 *  bytes on the wire at the socket's level 1 (`wire_l1_bytes`) and at level 6
 *  (`deflate_l6_bytes`). For each frame in order, a `frame` line (its place, kind, view and sub,
 *  its bytes and its eval items' count), an `item` line for each eval item of it, compressed alone,
 *  and a `member` line for each member of its list items (`role=all` where it is counted in every
 *  series), with the bytes its entries take raw, the frame's bytes on the wire, with the member
 *  dropped, and the difference, what dropping it saves on the wire; then a `total` line, the
 *  frames summed, whose raw and wire bytes are paint.ts's payload_raw_bytes and
 *  payload_wire_bytes. */
export function payloadSplitLines(
  head: string,
  split: readonly FrameSplit[],
  bytesOf: (text: string) => WireBytes
): string[] {
  const bytes = (one: WireBytes) =>
    `raw_bytes=${one.raw} wire_l1_bytes=${one.wire} deflate_l6_bytes=${one.deflate6}`;
  const total: WireBytes = { raw: 0, wire: 0, deflate6: 0 };
  const lines: string[] = [];
  split.forEach((frame, place) => {
    const whole = bytesOf(frame.text);
    total.raw += whole.raw;
    total.wire += whole.wire;
    total.deflate6 += whole.deflate6;
    const at = `frame=${place + 1} kind=${frame.kind} view=${frame.view} sub=${frame.sub}`;
    lines.push(`tab payload split frame ${head} ${at} ${bytes(whole)} items=${frame.items.length}`);
    for (const item of frame.items)
      lines.push(
        `tab payload split item ${head} ${at} slug=${item.slug} ${bytes(bytesOf(item.text))}`
      );
    for (const one of frame.members) {
      const rest = bytesOf(one.rest);
      lines.push(
        `tab payload split member ${head} ${at} member=${one.member} role=${one.role ?? "all"} ` +
          `raw_bytes=${whole.raw - rest.raw} wire_l1_bytes=${whole.wire} wire_l1_bytes_without=${rest.wire} ` +
          `wire_l1_bytes_saved=${whole.wire - rest.wire}`
      );
    }
  });
  lines.push(`tab payload split total ${head} frames=${split.length} ${bytes(total)}`);
  return lines;
}

/** Where one JSON value lies in a text, from `start` to `end`: an object's entries and an array's
 *  elements, each null for any other value. */
interface JsonSpan {
  start: number;
  end: number;
  entries: JsonEntry[] | null;
  elements: JsonSpan[] | null;
}

/** One entry of a JSON object: its key, where its key's quote starts, and its value. */
interface JsonEntry {
  key: string;
  start: number;
  value: JsonSpan;
}

/** A part of a text, from its first offset to the one after it. */
type Cut = readonly [number, number];

/** JSON's white space. */
const SPACE: Readonly<Record<string, true>> = { " ": true, "\t": true, "\n": true, "\r": true };

/** What ends a JSON number, true, false or null: a separator, or white space. */
const VALUE_END: Readonly<Record<string, true>> = { ...SPACE, ",": true, "}": true, "]": true };

/** The JsonSpan of the JSON text `text`, every value's place in it, so a member can be cut from
 *  the text and the rest left byte for byte as the server wrote it. */
function spanOf(text: string): JsonSpan {
  let at = 0;
  const skip = () => {
    while (SPACE[text.charAt(at)]) at++;
  };
  const take = (char: string) => {
    skip();
    if (text.charAt(at) !== char) throw new Error(`the frame's JSON holds no ${char} at ${at}`);
    at++;
  };
  const string = () => {
    for (at++; at < text.length; at++) {
      const code = text.charCodeAt(at);
      if (code === 0x5c) at++;
      else if (code === 0x22) {
        at++;
        return;
      }
    }
    throw new Error("the frame's JSON holds an unclosed string");
  };
  const value = (): JsonSpan => {
    skip();
    const start = at;
    const char = text.charAt(at);
    if (char === "{" || char === "[") {
      const object = char === "{";
      const close = object ? "}" : "]";
      const entries: JsonEntry[] = [];
      const elements: JsonSpan[] = [];
      at++;
      skip();
      if (text.charAt(at) === close) at++;
      else
        for (;;) {
          if (object) {
            skip();
            const keyStart = at;
            if (text.charAt(at) !== '"') throw new Error(`the frame's JSON holds no key at ${at}`);
            string();
            const key = JSON.parse(text.slice(keyStart, at)) as string;
            take(":");
            entries.push({ key, start: keyStart, value: value() });
          } else elements.push(value());
          skip();
          if (text.charAt(at) !== ",") {
            take(close);
            break;
          }
          at++;
        }
      return {
        start,
        end: at,
        entries: object ? entries : null,
        elements: object ? null : elements,
      };
    }
    if (char === '"') string();
    else while (at < text.length && !VALUE_END[text.charAt(at)]) at++;
    if (at === start) throw new Error(`the frame's JSON holds no value at ${start}`);
    return { start, end: at, entries: null, elements: null };
  };
  const root = value();
  skip();
  if (at !== text.length) throw new Error(`the frame's JSON holds more after its value, at ${at}`);
  return root;
}

/** The value of an object's entry `key`, undefined where it holds none. */
function entryOf(span: JsonSpan | undefined, key: string): JsonSpan | undefined {
  return span?.entries?.find((entry) => entry.key === key)?.value;
}

/** The string a value is, null where it is another value or none. */
function stringAt(text: string, span: JsonSpan | undefined): string | null {
  if (span === undefined || text.charCodeAt(span.start) !== 0x22) return null;
  return JSON.parse(text.slice(span.start, span.end)) as string;
}

/** The list items of an evals frame: each object of its body's `items`. */
function listItems(text: string): JsonSpan[] {
  const items = entryOf(entryOf(spanOf(text), "body"), "items")?.elements ?? [];
  return items.filter((item) => item.entries !== null);
}

/** The parts of an object's text that dropping its entries `drop` takes away, in the text's order:
 *  each run of dropped entries with the comma after it, or before it where the run ends the
 *  object, so the rest is the object's JSON without them. */
function cutsOf(object: JsonSpan, drop: (entry: JsonEntry) => boolean): Cut[] {
  const entries = object.entries ?? [];
  const dropped = entries.map(drop);
  const cuts: Cut[] = [];
  entries.forEach((opening, first) => {
    if (!dropped[first] || dropped[first - 1]) return;
    let last = first;
    while (dropped[last + 1]) last++;
    const closing = entries[last] ?? opening;
    const after = entries[last + 1];
    const before = entries[first - 1];
    cuts.push(
      after !== undefined
        ? [opening.start, after.start]
        : before !== undefined
          ? [before.value.end, closing.value.end]
          : [opening.start, closing.value.end]
    );
  });
  return cuts;
}

/** `text` with `cuts` taken out; the cuts are in the text's order and do not overlap. */
function without(text: string, cuts: readonly Cut[]): string {
  const parts: string[] = [];
  let from = 0;
  for (const [start, end] of cuts) {
    parts.push(text.slice(from, start));
    from = end;
  }
  parts.push(text.slice(from));
  return parts.join("");
}

/** The members of an evals frame's list items (PayloadMember), in the order the split prints
 *  them: each top-level key of an item as the items first hold it, each of SERIES_MEMBERS, the
 *  rest of the series, then each of ROLE_MEMBERS by each role the series carry; a member no item
 *  holds is left out. */
function membersOf(text: string, items: readonly JsonSpan[]): PayloadMember[] {
  const series = items.flatMap((item) =>
    (entryOf(item, "series")?.elements ?? [])
      .filter((one) => one.entries !== null)
      .map((one) => ({ span: one, role: stringAt(text, entryOf(one, "role")) }))
  );
  const keys = new Set(items.flatMap((item) => (item.entries ?? []).map((entry) => entry.key)));
  const roles = new Set(series.flatMap((one) => (one.role === null ? [] : [one.role])));
  const inSeries = (drop: (entry: JsonEntry) => boolean, role: string | null = null) =>
    series.flatMap((one) => (role === null || one.role === role ? cutsOf(one.span, drop) : []));
  const counted: [string, string | null, Cut[]][] = [
    ...[...keys].map((key): [string, null, Cut[]] => [
      key,
      null,
      items.flatMap((item) => cutsOf(item, (entry) => entry.key === key)),
    ]),
    ...SERIES_MEMBERS.map((key): [string, null, Cut[]] => [
      `series.${key}`,
      null,
      inSeries((entry) => entry.key === key),
    ]),
    ["series.rest", null, inSeries((entry) => !SERIES_MEMBERS.includes(entry.key))],
    ...ROLE_MEMBERS.flatMap((key) =>
      [...roles].map((role): [string, string, Cut[]] => [
        `series.${key}`,
        role,
        inSeries((entry) => entry.key === key, role),
      ])
    ),
  ];
  return counted.flatMap(([member, role, cuts]) =>
    cuts.length === 0 ? [] : [{ member, role, rest: without(text, cuts) }]
  );
}

// ---------------------------------------------------------------------------------------------
// Replaying a view's frames

/** What one view of a page holds: its body's members, each list as its items by id. */
export type ViewState = Map<string, unknown>;

/** An item's id as the hub keys a list item: a string id as it is, any other in decimal. */
function itemId(item: unknown): string {
  if (typeof item === "object" && item !== null && "id" in item) {
    return typeof item.id === "string" ? item.id : JSON.stringify(item.id);
  }
  return JSON.stringify(item);
}

/** A list member of a view's body: every array whose items carry an id. */
function isList(value: unknown): value is unknown[] {
  return (
    Array.isArray(value) &&
    value.every((item) => typeof item === "object" && item !== null && "id" in item)
  );
}

/** The state a snapshot's body is. */
export function stateOf(body: Record<string, unknown>): ViewState {
  const state: ViewState = new Map();
  for (const [name, value] of Object.entries(body)) {
    state.set(name, isList(value) ? new Map(value.map((item) => [itemId(item), item])) : value);
  }
  return state;
}

/** Applies a delta to a view's state (the hub's deliveryLiveDelta: whole fields set, list items
 *  upserted and removed by id, map entries and counts set, null removing), and answers the names
 *  of the members it set: a leaf under any other member reads as it did. */
function applyDelta(state: ViewState, delta: Record<string, unknown>): Set<string> {
  const members = new Set<string>();
  for (const [name, value] of Object.entries(asRecord(delta.set))) {
    const held = state.get(name);
    state.set(
      name,
      held instanceof Map && isList(value)
        ? new Map(value.map((item) => [itemId(item), item]))
        : value
    );
    members.add(name);
  }
  for (const [name, change] of Object.entries(asRecord(delta.items))) {
    const held = state.get(name);
    const items = held instanceof Map ? held : new Map<unknown, unknown>();
    state.set(name, items);
    members.add(name);
    const { upsert, remove } = asRecord(change);
    for (const id of Array.isArray(remove) ? remove : [])
      items.delete(typeof id === "string" ? id : JSON.stringify(id));
    for (const item of Array.isArray(upsert) ? upsert : []) items.set(itemId(item), item);
  }
  for (const member of ["maps", "counts"]) {
    for (const [name, change] of Object.entries(asRecord(delta[member]))) {
      const held = asRecord(state.get(name));
      const next: Record<string, unknown> = { ...held };
      for (const [key, value] of Object.entries(asRecord(change))) {
        if (member === "counts") {
          const facet: Record<string, unknown> = { ...asRecord(next[key]) };
          for (const [entry, count] of Object.entries(asRecord(value))) {
            if (count === null) delete facet[entry];
            else facet[entry] = count;
          }
          next[key] = facet;
        } else if (value === null) delete next[key];
        else next[key] = value;
      }
      state.set(name, next);
      members.add(name);
    }
  }
  return members;
}

function asRecord(value: unknown): Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

/** One step of a leaf's path: a member of an object (`f`), a list item by id (`k`), a series by
 *  its name (`s`), a day by its date (`d`), or an array element by place (`i`). */
export type Step = readonly ["f" | "k" | "s" | "d" | "i", string];

/** What separates the steps of a path's text: a character no id, series, day or member name
 *  holds, where an eval's id ("INFRA/pr-ci") and a job's ("build / unit") hold a slash. */
const SEPARATOR = "\u001f";

/** A leaf's path as text, which keys a map of leaves. */
export function pathText(path: readonly Step[]): string {
  return path.map(([kind, name]) => `${kind}:${name}`).join(SEPARATOR);
}

/** The path a pathText names. */
export function pathOf(text: string): Step[] {
  return text.split(SEPARATOR).map((step) => {
    const colon = step.indexOf(":");
    const kind = step.slice(0, colon);
    if (kind !== "f" && kind !== "k" && kind !== "s" && kind !== "d" && kind !== "i") {
      throw new Error(`a path step is f, k, s, d or i, not ${JSON.stringify(step)}`);
    }
    return [kind, step.slice(colon + 1)] as const;
  });
}

/** A path's text as a log line shows it. */
export function shown(text: string): string {
  return text.replaceAll(SEPARATOR, " / ");
}

export const isNumber = (value: unknown): value is number =>
  typeof value === "number" && Number.isFinite(value);

/** Equality for the scalar leaves, with the same roundoff allowance as calibration. */
export function sameLeafValue(a: unknown, b: unknown): boolean {
  return isNumber(a) && isNumber(b) ? Math.abs(a - b) < 1e-9 : a === b;
}

/** The write id and, for a job, its run id and the job's key within that run. */
export type DroppedWrite = { id: string; run_id?: string; job_id?: string; deploy_id?: string };
export type RouteEnd = { value: unknown } | { error: string };

export function droppedLeafVerdict(
  pageEnd: unknown,
  routeEnd: RouteEnd | null,
  expected: number,
  writes: readonly DroppedWrite[],
  heldAtEnd: boolean
): "page-left-view" | "stale-view" | "stored-differs" | "steps-differ" | "inconclusive" {
  if (!heldAtEnd) return "page-left-view";
  if (routeEnd === null || "error" in routeEnd || sameLeafValue(pageEnd, expected))
    return "inconclusive";
  if (sameLeafValue(routeEnd.value, expected)) return "stale-view";
  if (!sameLeafValue(routeEnd.value, pageEnd)) return "inconclusive";
  const runs = new Set<string>();
  const deploys = new Set<string>();
  for (const write of writes) {
    if (write.run_id !== undefined) {
      if (runs.has(write.run_id)) return "steps-differ";
      runs.add(write.run_id);
    }
    if (write.deploy_id !== undefined) {
      if (deploys.has(write.deploy_id)) return "steps-differ";
      deploys.add(write.deploy_id);
    }
  }
  return "stored-differs";
}

export interface DroppedLeaf {
  view: string;
  leaf: string;
  start: number;
  pageEnd: unknown;
  step: number;
  writes: readonly DroppedWrite[];
  dayWrites: readonly DroppedWrite[];
}

/** The dropped-leaf RESULT body, before result adds its prefix and any pair tag. */
export function droppedLeafLine(
  phase: string,
  page: string,
  { view, leaf, start, pageEnd, step, writes, dayWrites }: DroppedLeaf,
  routeEnd: RouteEnd | null,
  heldAtEnd: boolean
): string {
  const expected = start + writes.length * step;
  const verdict = droppedLeafVerdict(pageEnd, routeEnd, expected, writes, heldAtEnd);
  const pageValue = JSON.stringify(pageEnd) ?? "missing";
  const routeValue =
    routeEnd !== null && "value" in routeEnd
      ? (JSON.stringify(routeEnd.value) ?? "missing")
      : "unread";
  return (
    `tab recompute dropped phase=${phase} page=${page} view=${JSON.stringify(view)} leaf=${JSON.stringify(shown(leaf))} ` +
    `start=${start} page_end=${pageValue} route_end=${routeValue} ` +
    `writes=${writes.length} step=${step} expected=${expected} verdict=${verdict} write_ids=${JSON.stringify(dayWrites)}` +
    (routeEnd !== null && "error" in routeEnd
      ? ` route_error=${JSON.stringify(routeEnd.error)}`
      : "")
  );
}

/** The step an array element of `parent` takes: a series by its name, a day by its date, an item
 *  by its id, else its place. */
function elementStep(element: unknown, place: number): Step {
  const record = asRecord(element);
  if (typeof record.series === "string") return ["s", record.series];
  if (typeof record.day === "string") return ["d", record.day];
  if ("id" in record) return ["k", itemId(record)];
  return ["i", String(place)];
}

/** Every leaf of a view's state, by its path's text, with its value. */
export function flatten(state: ViewState): Map<string, unknown> {
  const out = new Map<string, unknown>();
  const walk = (value: unknown, path: Step[]) => {
    if (value instanceof Map) {
      for (const [id, item] of value) walk(item, [...path, ["k", id]]);
    } else if (Array.isArray(value)) {
      for (const [place, element] of value.entries())
        walk(element, [...path, elementStep(element, place)]);
    } else if (typeof value === "object" && value !== null) {
      for (const [name, member] of Object.entries(value)) walk(member, [...path, ["f", name]]);
    } else out.set(pathText(path), value);
  };
  for (const [name, value] of state) walk(value, [["f", name]]);
  return out;
}

/** The value at path in a view's state, undefined where it holds none. */
export function leafAt(state: ViewState, path: readonly Step[]): unknown {
  let value: unknown = state;
  for (const [kind, name] of path) {
    if (value instanceof Map) value = value.get(name);
    else if (Array.isArray(value)) {
      value =
        kind === "i"
          ? value[Number(name)]
          : value.find((element, place) => {
              const [k, n] = elementStep(element, place);
              return k === kind && n === name;
            });
    } else if (typeof value === "object" && value !== null) {
      value = asRecord(value)[name];
    } else return undefined;
    if (value === undefined) return undefined;
  }
  return value;
}

/** Every view of one page as its frames left it, kept current as each frame is heard. */
export class Replay {
  readonly states = new Map<string, ViewState>();

  constructor(private readonly log: LiveLog) {}

  /** Applies one frame; answers the sub it moved and the members it set (applyDelta; "all" for a
   *  snapshot), null for a frame that moved no view (a heartbeat, a freshness frame, an events
   *  frame). */
  apply(frame: Frame): { sub: string; members: ReadonlySet<string> | "all" } | null {
    const parsed = frame.parsed;
    if (parsed === null || typeof parsed.sub !== "string") return null;
    if (!this.log.views.has(parsed.sub)) return null;
    if (parsed.type === "snapshot") {
      this.states.set(parsed.sub, stateOf(asRecord(parsed.body)));
      return { sub: parsed.sub, members: "all" };
    }
    if (parsed.type === "delta") {
      const state = this.states.get(parsed.sub);
      if (state === undefined) return null;
      return { sub: parsed.sub, members: applyDelta(state, parsed) };
    }
    return null;
  }
}

// ---------------------------------------------------------------------------------------------
// The server's log lines

/** The messages of the server's lines the steps read (cmd/dispatch/README.md, Logging). At info, in
 *  every run: a page of the eval day-row refresher that read changes and ended 100 ms or more
 *  after its pass began (evals' logPage; its slowPass), the parts of a refresher pass of 100 ms or
 *  more (evals' refreshed.logSlow: the same slowPass, a constant no setting of the server's moves,
 *  so a faster pass logs no parts), the parts of each settings rewrite the refresher ran (evals'
 *  rewriteTimes.log), and a recompute of the live hub that ended 100 ms or more past its due
 *  moment (api's slowRecompute, fixed as well). At debug, in a split run, every other page, a
 *  read of the change log by the live hub, every other recompute of the hub, and a snapshot or
 *  delta a live socket wrote. */
export const LOGGED = {
  page: "dispatch: the eval day-row refresher read a page of changes",
  changes: "dispatch: delivery live hub read changes",
  recompute: "dispatch: delivery live hub timed a recompute",
  frame: "dispatch: live socket wrote a frame",
  slowPass: "dispatch: the eval day-row refresher's pass took 100 ms or more",
  rewrote: "dispatch: the eval day-row refresher rewrote what a delivery settings change moved",
} as const;

/** One of slog's attributes in a line of its text form, `key=value` or `key="quoted value"`. */
const ATTRIBUTE = /(?:^|\s)([A-Za-z_][\w.]*)=("(?:[^"\\]|\\.)*"|\S*)/g;

/** One line of the server's log in slog's text form (`time=… level=… msg="…" key=value …`): its
 *  message and its attributes, a quoted value unquoted. */
export class Logged {
  constructor(
    readonly msg: string,
    private readonly attrs: ReadonlyMap<string, string>
  ) {}

  /** The attribute `key` as text, "" where the line holds none. */
  text(key: string): string {
    return this.attrs.get(key) ?? "";
  }

  /** The attribute `key` as a number, null where the line holds none or no number. */
  number(key: string): number | null {
    const value = this.attrs.get(key);
    if (value === undefined || value === "") return null;
    const parsed = Number(value);
    return Number.isFinite(parsed) ? parsed : null;
  }

  /** The moment the attribute `key` states in Unix microseconds, in milliseconds since the epoch
   *  as the page's and the database's times are, null where it states none (0). */
  at(key: string): number | null {
    const micros = this.number(key);
    return micros === null || micros === 0 ? null : micros / 1000;
  }

  /** The line's attributes' keys, in the order the line holds them. */
  keys(): string[] {
    return [...this.attrs.keys()];
  }

  /** When the server logged the line (slog's `time`, to the millisecond), in milliseconds since
   *  the epoch, null where the line states no moment. */
  loggedAt(): number | null {
    const at = Date.parse(this.text("time"));
    return Number.isFinite(at) ? at : null;
  }
}

/** How far a slow pass's beginning, read off its line (slowPassOf), may stand from the beginning a
 *  page line states and still be that pass's: the line's moment and its total_ms are each cut to
 *  the millisecond, and the pass logs its parts a few microseconds after its last part ends. A pass
 *  that logs its parts runs 100 ms or more, so two such passes' beginnings stand that far apart. */
const PASS_MATCH_MS = 25;

/** The parts line (LOGGED.slowPass) of the refresher pass that began at `began`, milliseconds
 *  since the epoch (a page line's pass_began_unix_us), null where `began` is unread or the server
 *  logged none for it: a pass under 100 ms logs no parts. The pass logs the line as it ends, so its
 *  moment less its `total_ms` is its beginning; the line whose beginning so read is nearest
 *  `began`, within PASS_MATCH_MS, is the pass's. */
export function slowPassOf(lines: readonly Logged[], began: number | null): Logged | null {
  if (began === null) return null;
  let best: Logged | null = null;
  let bestGap = PASS_MATCH_MS;
  for (const line of lines) {
    const logged = line.msg === LOGGED.slowPass ? line.loggedAt() : null;
    const total = line.number("total_ms");
    if (logged === null || total === null) continue;
    const gap = Math.abs(logged - total - began);
    if (gap <= bestGap) {
      best = line;
      bestGap = gap;
    }
  }
  return best;
}

/** A slow pass's parts on a trace line: each part its line states (`<part>_ms`, total_ms aside)
 *  that took more than 0 ms, in the line's order, `[<part>:<ms>,…]`; `none` where no line was
 *  matched (slowPassOf). */
export function passPartsText(line: Logged | null): string {
  if (line === null) return "none";
  const parts = line
    .keys()
    .filter((key) => key.endsWith("_ms") && key !== "total_ms" && (line.number(key) ?? 0) > 0)
    .map((key) => `${key.slice(0, -"_ms".length)}:${line.number(key)}`);
  return `[${parts.join(",")}]`;
}

/** A page line's settings rewrites on a trace line (the page ran them in its read of the changes,
 *  evals' logPage): the rewrite's parts each as `<part>:<ms>`, in the line's order, for each
 *  `rewrite_<part>_ms` that took more than 0 ms, total among them, `[<part>:<ms>,…]`; `none` where
 *  no page line was matched or the page ran no rewrite (`rewrites` 0). */
export function rewriteText(line: Logged | null): string {
  if (line === null || (line.number("rewrites") ?? 0) === 0) return "none";
  const parts = line
    .keys()
    .filter(
      (key) => key.startsWith("rewrite_") && key.endsWith("_ms") && (line.number(key) ?? 0) > 0
    )
    .map((key) => `${key.slice("rewrite_".length, -"_ms".length)}:${line.number(key)}`);
  return `[${parts.join(",")}]`;
}

/** How many bytes the server's log at path holds now, 0 where it does not exist yet: where a read
 *  of what the server logs from now on starts (serverLines). */
export function logSize(path: string): number {
  try {
    return statSync(path).size;
  } catch {
    return 0;
  }
}

/** Every line of the server's log at path from byte `from` on whose message is one of LOGGED's,
 *  in the order the server logged them; none where the log cannot be read. Only the bytes from
 *  `from` on are read. */
export async function serverLines(path: string, from: number): Promise<Logged[]> {
  let text: string;
  try {
    text = await Bun.file(path).slice(from).text();
  } catch {
    return [];
  }
  const wanted = Object.values(LOGGED).map((msg) => [msg, `msg=${JSON.stringify(msg)}`] as const);
  const out: Logged[] = [];
  for (const line of text.split("\n")) {
    const msg = wanted.find(([, quoted]) => line.includes(quoted))?.[0];
    if (msg === undefined) continue;
    out.push(loggedOf(line, msg));
  }
  return out;
}

function loggedOf(line: string, msg: string): Logged {
  const attrs = new Map<string, string>();
  for (const [, key, value] of line.matchAll(ATTRIBUTE)) {
    if (key === undefined || value === undefined) continue;
    attrs.set(key, value.startsWith('"') ? unquote(value) : value);
  }
  return new Logged(msg, attrs);
}

/** A value slog quoted (strconv.Quote), unquoted. */
function unquote(value: string): string {
  try {
    return String(JSON.parse(value));
  } catch {
    return value.slice(1, -1);
  }
}

/** The most lines of the server's warnings and errors a step prints (serverWarningLines): a cut is
 *  stated by the count line after them. */
export const SERVER_WARNINGS_MAX = 200;

/** A line of the server's log at WARN or ERROR, in slog's text form, which the log holds as the
 *  server wrote it (`time=… level=WARN msg=…`, a level above or below a name as `WARN+2`): the
 *  level is the attribute after the line's first, whatever a later attribute's text holds. */
const WARNED = /^time=\S+ level=(?:WARN|ERROR)(?:[+-]\d+)?(?:\s|$)/;

/** Every line of the server's log at path from byte `from` on that the server wrote at WARN or
 *  ERROR, whole and in the order logged. A log that cannot be read throws, since a step that
 *  printed none would read as a server that warned of nothing. */
export async function serverWarnings(path: string, from: number): Promise<string[]> {
  const text = await Bun.file(path).slice(from).text();
  return text.split("\n").filter((line) => WARNED.test(line));
}

/** What a step prints of the warnings and errors its span wrote (serverWarnings): `SERVER <step>
 *  <the line>` for each of the first SERVER_WARNINGS_MAX, then `SERVER <step> lines=<n>
 *  printed=<m>`, how many there were and how many are printed above it, so a cut is never silent. */
export function serverWarningLines(step: string, warned: readonly string[]): string[] {
  const printed = warned.slice(0, SERVER_WARNINGS_MAX);
  return [
    ...printed.map((line) => `SERVER ${step} ${line}`),
    `SERVER ${step} lines=${warned.length} printed=${printed.length}`,
  ];
}

/** Prints, at the end of a step that ran a server, the warnings and errors its log at `path`
 *  (`--server-log`) holds from byte `from` on, which is the span the step ran in (serverWarningLines);
 *  nothing where the step names no log, a FAIL line where the log cannot be read. */
export async function printServerWarnings(
  step: string,
  path: string | undefined,
  from: number
): Promise<void> {
  if (path === undefined) return;
  let warned: string[];
  try {
    warned = await serverWarnings(path, from);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    fail(`tab server warnings step=${step}: the server log ${path} cannot be read: ${why}`);
    return;
  }
  for (const line of serverWarningLines(step, warned)) console.log(line);
}

/** The query of a view a page subscribed, as URL parameters: none where it names none. */
export function queryOf(view: View | undefined): URLSearchParams {
  return new URLSearchParams(typeof view?.query === "string" ? view.query : "");
}

/** The GET that mirrors an Evals tab view, with a preset ending at the sample time. */
export function viewGetPath(view: View, at: Date): string {
  if (typeof view.project !== "string") throw new Error("the view has no project");
  const root = `/api/v1/projects/${encodeURIComponent(view.project)}`;
  let path: string;
  switch (view.kind) {
    case "evals":
    case "evals-layout":
      path = `${root}/${view.kind}`;
      break;
    case "items":
      if (typeof view.slug !== "string") throw new Error("the items view has no slug");
      path = `${root}/evals/${encodeURIComponent(view.slug)}/items`;
      break;
    case "project-timeline":
      path = `${root}/timeline`;
      break;
    case "legion-read":
      return `${root}/legion/read`;
    default:
      throw new Error(`no GET for view kind ${view.kind}`);
  }
  const query = queryOf(view);
  const { preset, from, to } = asRecord(view.window);
  if (isNumber(preset)) {
    query.set("from", new Date(at.getTime() - preset * 86_400_000).toISOString());
    query.set("to", at.toISOString());
  } else if (typeof from === "string" && typeof to === "string") {
    query.set("from", from);
    query.set("to", to);
  } else {
    throw new Error("the view has no window");
  }
  return `${path}?${query}`;
}

/** Whether a recompute's line (LOGGED.recompute) is one of view's, a view a page subscribed that
 *  `narrowed` says whether a facet narrows: the line's view kind, kind of eval, page offset,
 *  narrowing, eval and order are the view's. */
export function recomputes(line: Logged, view: View, narrowed: boolean): boolean {
  const viewQuery = queryOf(view);
  return (
    line.msg === LOGGED.recompute &&
    line.text("view") === view.kind &&
    line.text("evals_kind") === (viewQuery.get("kind") ?? "") &&
    line.text("offset") === (viewQuery.get("offset") ?? "") &&
    line.text("narrowed") === String(narrowed) &&
    line.text("slug") === (typeof view.slug === "string" ? view.slug : "") &&
    line.text("sort") === (viewQuery.get("sort") ?? "")
  );
}

/** The recompute lines (LOGGED.recompute) among `lines` whose recompute began within [from, to],
 *  milliseconds since the epoch (`began_unix_us`), in the order the server logged them. */
export function recomputesWithin(lines: readonly Logged[], from: number, to: number): Logged[] {
  return lines.filter((line) => {
    const began = line.msg === LOGGED.recompute ? line.at("began_unix_us") : null;
    return began !== null && began >= from && began <= to;
  });
}

/** What the recomputes of one view did (recomputedOf): how many, their causes in the order the
 *  server logged them, and the frames they sent and the time their reads took, each summed. */
export interface Recomputed {
  count: number;
  causes: string[];
  sent: number;
  readMs: number;
}

/** The Recomputed of `view` among recompute lines (recomputesWithin): the lines recomputes says
 *  are the view's, `narrowed` whether a facet narrows it. */
export function recomputedOf(lines: readonly Logged[], view: View, narrowed: boolean): Recomputed {
  const out: Recomputed = { count: 0, causes: [], sent: 0, readMs: 0 };
  for (const line of lines) {
    if (!recomputes(line, view, narrowed)) continue;
    out.count++;
    out.causes.push(line.text("cause"));
    out.sent += line.number("sent") ?? 0;
    out.readMs += line.number("read_ms") ?? 0;
  }
  return out;
}

/** Each recompute line of `lines` that recomputes none of `views`, each a view and whether a
 *  facet narrows it, as paint.ts's recomputes line lists it, in the order logged:
 *  `<view>:<evals_kind>:<cause>:<read_ms>:<began_ms>`, its moment in milliseconds from `start`
 *  (the navigation), `-` for an empty attribute, and `:narrowed` after it where a facet narrows
 *  the view. */
export function otherRecomputes(
  lines: readonly Logged[],
  views: readonly { view: View; narrowed: boolean }[],
  start: number
): string[] {
  return lines
    .filter((line) => !views.some((one) => recomputes(line, one.view, one.narrowed)))
    .map((line) => {
      const began = line.at("began_unix_us");
      return (
        [line.text("view"), line.text("evals_kind"), line.text("cause")]
          .map((text) => (text === "" ? "-" : text))
          .join(":") +
        `:${ms(line.number("read_ms"))}:${ms(began === null ? null : began - start)}` +
        (line.text("narrowed") === "true" ? ":narrowed" : "")
      );
    });
}

// ---------------------------------------------------------------------------------------------
// The database

/** A connection to the bench's database, `max` at once. */
export function database(url: string, max = 1): SQL {
  return new SQL(url, { max });
}

/** The bench's own statements carry this, so a reading of pg_stat_statements leaves them out. */
export const OWN = "/* evalbench-tab */";

/** One statement pg_stat_statements counted since its last reset. */
export interface Counted {
  queryid: string;
  query: string;
  calls: number;
  ms: number;
}

/** Every statement the database ran since pg_stat_statements' last reset, the bench's own and
 *  pg_stat_statements' readers left out. */
export async function counted(db: SQL): Promise<Counted[]> {
  const rows = (await db.unsafe(
    `${OWN} select queryid::text as queryid, query, calls::float8 as calls, total_exec_time::float8 as ms
     from pg_stat_statements
     where dbid = (select oid from pg_database where datname = current_database())
       and calls > 0 and query not like '%pg_stat_statements%' and query not like '%evalbench-tab%'`
  )) as Counted[];
  return rows.map((row) => ({ ...row, calls: Number(row.calls), ms: Number(row.ms) }));
}

/** Empties pg_stat_statements. */
export async function resetStatements(db: SQL): Promise<void> {
  await db.unsafe(`${OWN} select pg_stat_statements_reset()`);
}

/** How many statements a set's db_top lines name, and how many characters of each one's text
 *  (dbTopLines). */
const DB_TOP = 3;
const DB_TOP_QUERY = 200;

/** The `tab paint db_top` lines of one set of statements, `rows`, whose execution times sum to
 *  `totalMs` (paint.ts's db_ms, or its narrowed_read_db_ms), each `head` (the case and the rate)
 *  and `kind` (`first_paint` or `narrowed`): a line for each of the DB_TOP statements of most
 *  execution time, fewer where the set holds fewer, by rank from 1, of more calls first where two
 *  took the same time and then by queryid; each with its time, its calls, its share of `totalMs`
 *  (three decimals; `none` where that is unread or 0), its queryid and its text, its whitespace
 *  collapsed to one space and cut at DB_TOP_QUERY characters, as a JSON string. The lines name
 *  statements of `rows` alone, so their times never sum past `totalMs`. */
export function dbTopLines(
  head: string,
  kind: string,
  rows: readonly Counted[],
  totalMs: number | null
): string[] {
  return [...rows]
    .sort((a, b) => b.ms - a.ms || b.calls - a.calls || compareText(a.queryid, b.queryid))
    .slice(0, DB_TOP)
    .map((one, place) => {
      const text = [...one.query.replace(/\s+/g, " ").trim()].slice(0, DB_TOP_QUERY).join("");
      const share = totalMs === null || totalMs === 0 ? "none" : (one.ms / totalMs).toFixed(3);
      return (
        `tab paint db_top ${head} kind=${kind} rank=${place + 1} ms=${ms(one.ms)} calls=${one.calls} ` +
        `share=${share} queryid=${one.queryid} query=${JSON.stringify(text)}`
      );
    });
}

// ---------------------------------------------------------------------------------------------
// Interleaved runs (run.sh's tab with EVALBENCH_INTERLEAVE_PAIRS)
//
// One job on one host runs, for each paint case and each pair i = 1..N, paint.ts once on the
// candidate's web build and once on a frozen one, in ABBA order (the candidate first in an odd
// pair, the frozen build first in an even one), each run with its own server start and Chromium
// profile and the same three loads as any run (cold, warm run, timed). The host's speed, which
// differs 15 to 20% between hosts of one machine type, is the same for the two runs of a pair, so
// each pair's ratio of its two timed loads' first paints (candidate ÷ frozen) cancels it, and the
// ratios' median measures a cut smaller than that spread (dispatch://INFRA-2918, the architect's
// decision of comment f3ea05f6-4eb5-4a12-aeb2-2f1cbd705913, item 2: the way tachometer and
// Chromium's Pinpoint compare two builds).

/** The q-th quantile (q from 0 to 1) of an ascending array, by linear interpolation between the two
 *  ranks it falls between: rank (n − 1) × q counting from 0, R's type 7 (the default of R, NumPy
 *  and a spreadsheet's PERCENTILE.INC). Not for an empty array. */
function quantileSorted(sorted: ArrayLike<number>, q: number): number {
  const at = (sorted.length - 1) * q;
  const below = Math.floor(at);
  const above = Math.min(sorted.length - 1, below + 1);
  return sorted[below] + (at - below) * (sorted[above] - sorted[below]);
}

/** The q-th quantile of xs (quantileSorted), null where xs holds none. */
export function quantileOf(xs: readonly number[], q: number): number | null {
  if (xs.length === 0) return null;
  const sorted = [...xs].sort((a, b) => a - b);
  return quantileSorted(sorted, q);
}

/** The median of xs: the middle value of an odd count, the mean of the two middle values of an even
 *  one; null where xs holds none. */
export function medianOf(xs: readonly number[]): number | null {
  return quantileOf(xs, 0.5);
}

/** The seed of the bootstrap's draws (INFRA-2918's number), so that the interval is a function of
 *  the ratios alone: the same lines print the same interval on every run. */
const INTERVAL_SEED = 2918;
/** How many resamples the bootstrap draws. */
const INTERVAL_RESAMPLES = 10_000;
/** What a 95% interval cuts off at each end. */
const INTERVAL_TAIL = 0.025;

/** A deterministic generator of numbers in [0, 1) from `seed` (mulberry32). */
function seededRandom(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = Math.imul(state ^ (state >>> 15), state | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

/** The 95% interval of the median of xs by the percentile bootstrap: INTERVAL_RESAMPLES samples of
 *  xs's size drawn from it with replacement, by a generator seeded with INTERVAL_SEED, each sample's
 *  median taken, and the 2.5th and 97.5th percentiles of those medians. It is a bootstrap, not a
 *  t-interval on the log ratios, because the number the run reports is the median, which a t-interval
 *  does not bound (it bounds the geometric mean), and because a first paint's noise has a heavy
 *  right tail that a bootstrap of the median does not assume away; the draws are seeded, so the same
 *  ratios always give the same interval, whatever order they come in (xs is sorted first). Null where
 *  xs holds none. */
export function bootstrapMedianCi(xs: readonly number[]): [number, number] | null {
  if (xs.length === 0) return null;
  const sorted = [...xs].sort((a, b) => a - b);
  const next = seededRandom(INTERVAL_SEED);
  const resample = new Float64Array(sorted.length);
  const medians = new Float64Array(INTERVAL_RESAMPLES);
  for (let round = 0; round < INTERVAL_RESAMPLES; round++) {
    for (let place = 0; place < sorted.length; place++)
      resample[place] = sorted[Math.floor(next() * sorted.length)];
    resample.sort();
    medians[round] = quantileSorted(resample, 0.5);
  }
  medians.sort();
  return [quantileSorted(medians, INTERVAL_TAIL), quantileSorted(medians, 1 - INTERVAL_TAIL)];
}

/** One timed load of an interleaved run, from its `RESULT tab paint case=…` line: the case, the
 *  variant and pair its tag names, and its first paint's raw and judged times (null where the line
 *  states none). */
export interface TimedLoad {
  case: string;
  variant: "candidate" | "frozen";
  pair: number;
  raw: number | null;
  judged: number | null;
}

/** The start of the line paint.ts prints for a case's timed load: `RESULT tab paint case=<case> `. */
const TIMED_LOAD_LINE = /^RESULT tab paint case=(\S+) /;

/** The value of the `name=` field of a line, after whitespace or at its start; null where it has none. */
function fieldOf(line: string, name: string): string | null {
  return new RegExp(`(?:^|\\s)${name}=(\\S+)`).exec(line)?.[1] ?? null;
}

/** The timed loads among a run's lines: the `RESULT tab paint case=` lines that carry a variant, a
 *  pair and the first paint's raw and judged times (paint.ts's line of the timed load, the only one
 *  to hold `first_paint_raw_ms`); no other line of the run, and no line of a plain run, which names
 *  no variant. */
export function timedLoads(lines: readonly string[]): TimedLoad[] {
  // A time that reads `none` is not a number: Number("none") is NaN.
  const timeOf = (text: string) => (Number.isFinite(Number(text)) ? Number(text) : null);
  const loads: TimedLoad[] = [];
  for (const line of lines) {
    const named = TIMED_LOAD_LINE.exec(line);
    const variant = fieldOf(line, "variant");
    const pair = fieldOf(line, "pair");
    const raw = fieldOf(line, "first_paint_raw_ms");
    const judged = fieldOf(line, "first_paint_judged_ms");
    if (named === null || raw === null || judged === null) continue;
    if (variant !== "candidate" && variant !== "frozen") continue;
    if (pair === null || !/^[1-9][0-9]*$/.test(pair)) continue;
    loads.push({
      case: named[1],
      variant,
      pair: Number(pair),
      raw: timeOf(raw),
      judged: timeOf(judged),
    });
  }
  return loads;
}

/** Which first paint a summary row ratios: the judged one (the larger of its scaled and raw times,
 *  paint.ts's rule) or the raw one. */
export type InterleaveMetric = "judged" | "raw";

/** What the summary says of one case and one metric: the pairs that have both variants' times
 *  (`pairs`) and those that lack one (`incomplete`, of the run's N); the median of each variant's
 *  times over the complete pairs; and, of the complete pairs' ratios candidate ÷ frozen, their
 *  median, 90th percentile and 95% interval of the median (bootstrapMedianCi). Null where no pair is
 *  complete. */
export interface InterleaveRow {
  case: string;
  metric: InterleaveMetric;
  pairs: number;
  incomplete: number;
  candidateMs: number | null;
  frozenMs: number | null;
  median: number | null;
  p90: number | null;
  ci: [number, number] | null;
}

/** The run's N (`pairs`) and the cases it ran, in the order the summary prints them. */
export interface InterleaveOptions {
  pairs: number;
  cases: readonly string[];
}

/** The summary of an interleaved run over its lines (timedLoads): for each case, in `cases` order,
 *  one row for the judged first paint and one for the raw. A pair is the two variants' timed loads
 *  of one pair number, in whatever order the run printed them; a pair of which either variant has no
 *  such time (no line, as a run that ended in an error prints none, or a time the line states
 *  `none`), a pair beyond N, and a time of 0 or less, which has no ratio, are left out of the row,
 *  and the left-out pairs counted (`incomplete`). A variant's later line for a pair replaces its
 *  earlier one. */
export function interleaveRows(
  lines: readonly string[],
  options: InterleaveOptions
): InterleaveRow[] {
  const loads = timedLoads(lines);
  const rows: InterleaveRow[] = [];
  for (const name of options.cases) {
    for (const metric of ["judged", "raw"] as const) {
      const times = new Map<number, { candidate?: number; frozen?: number }>();
      for (const load of loads) {
        const time = load[metric];
        if (load.case !== name || load.pair > options.pairs || time === null || time <= 0) continue;
        times.set(load.pair, { ...times.get(load.pair), [load.variant]: time });
      }
      const candidate: number[] = [];
      const frozen: number[] = [];
      for (const pair of [...times.keys()].sort((a, b) => a - b)) {
        const both = times.get(pair);
        if (both?.candidate === undefined || both.frozen === undefined) continue;
        candidate.push(both.candidate);
        frozen.push(both.frozen);
      }
      const ratios = candidate.map((time, place) => time / frozen[place]);
      rows.push({
        case: name,
        metric,
        pairs: ratios.length,
        incomplete: options.pairs - ratios.length,
        candidateMs: medianOf(candidate),
        frozenMs: medianOf(frozen),
        median: medianOf(ratios),
        p90: quantileOf(ratios, 0.9),
        ci: bootstrapMedianCi(ratios),
      });
    }
  }
  return rows;
}

/** A ratio for a RESULT line: three decimals, or "none". */
function ratioText(value: number | null): string {
  return value === null || !Number.isFinite(value) ? "none" : value.toFixed(3);
}

/** A summary row's line, at run rate `rate`:
 *  `tab interleave case=<c> rate=<r> metric=<judged|raw> pairs=<n> pairs_incomplete=<m>
 *  candidate_median_ms=… frozen_median_ms=… ratio_median=… ratio_p90=… ratio_ci95=[lo,hi]`. */
export function interleaveLine(row: InterleaveRow, rate: string): string {
  const ci = row.ci === null ? "[none,none]" : `[${ratioText(row.ci[0])},${ratioText(row.ci[1])}]`;
  return (
    `tab interleave case=${row.case} rate=${rate} metric=${row.metric} pairs=${row.pairs} ` +
    `pairs_incomplete=${row.incomplete} candidate_median_ms=${ms(row.candidateMs)} ` +
    `frozen_median_ms=${ms(row.frozenMs)} ratio_median=${ratioText(row.median)} ` +
    `ratio_p90=${ratioText(row.p90)} ratio_ci95=${ci}`
  );
}

/** The summary command (run.sh runs it at the end of an interleaved run):
 *  `--lines <file> --pairs <n> --rate <r> --cases <a,b,…>`. It reads the run's lines from the file
 *  and prints a RESULT line for each case's judged and raw first paint (interleaveLine), and a FAIL
 *  line for each that no pair completes, which has no ratio. Answers the exit status: MISSED_EXIT
 *  where it printed a FAIL line, else 0. */
export function interleaveCli(argv: readonly string[]): number {
  const given = flags(argv);
  const pairs = need(given, "pairs");
  if (!/^[1-9][0-9]*$/.test(pairs))
    throw new Error(`--pairs is a whole number from 1, not ${JSON.stringify(pairs)}`);
  const rate = need(given, "rate");
  const cases = need(given, "cases").split(",");
  const lines = readFileSync(need(given, "lines"), "utf8").split("\n");
  let missed = false;
  for (const row of interleaveRows(lines, { pairs: Number(pairs), cases })) {
    result(interleaveLine(row, rate));
    if (row.pairs > 0) continue;
    missed = true;
    fail(
      `tab interleave case=${row.case} rate=${rate} metric=${row.metric}: no pair has both ` +
        `variants' first paint, so the case has no ratio (${row.incomplete} pairs incomplete)`
    );
  }
  return missed ? MISSED_EXIT : 0;
}

// ---------------------------------------------------------------------------------------------
// Recompute drive I/O pressure, disk counters, Postgres jsonlog and timeline recompute summary

/** One reading of /proc/pressure/io: cumulative stall microseconds (`some` and `full`) and their
 *  10-second moving averages. */
export interface IoPressure {
  someTotalUs: number;
  fullTotalUs: number;
  someAvg10: number;
  fullAvg10: number;
}

export type IoPressureReading = { ok: true; value: IoPressure } | { ok: false; reason: string };

/** One device's counters from /proc/diskstats (Documentation/admin-guide/iostats.rst): fields 4,
 *  8, 13 and 14 (reads completed, writes completed, ms doing I/O, weighted ms doing I/O). */
export interface DiskStats {
  dev: string;
  readIos: number;
  writeIos: number;
  ioMs: number;
  weightedIoMs: number;
}

export type DiskStatsReading = { ok: true; value: DiskStats } | { ok: false; reason: string };
export type MountDeviceReading = { ok: true; dev: string } | { ok: false; reason: string };

interface PhaseDiskStats {
  boot: DiskStatsReading;
  postgres?: DiskStatsReading;
}

/** Parses one line of /proc/pressure/io (`<kind> avg10=<x> ... total=<n>`). */
function parsePsiLine(line: string): { avg10: number; total: number } | null {
  const avgMatch = /\bavg10=([0-9]+(?:\.[0-9]+)?)\b/.exec(line);
  const totalMatch = /\btotal=([0-9]+)\b/.exec(line);
  if (avgMatch?.[1] === undefined || totalMatch?.[1] === undefined) return null;
  const avg10 = Number(avgMatch[1]);
  const total = Number(totalMatch[1]);
  if (!Number.isFinite(avg10) || !Number.isFinite(total)) return null;
  return { avg10, total };
}

/** Parses Linux's /proc/pressure/io text into some/full totals and avg10. */
export function ioPressureOf(text: string): IoPressureReading {
  if (text.trim() === "") return { ok: false, reason: "empty_psi" };
  let some: { avg10: number; total: number } | null = null;
  let full: { avg10: number; total: number } | null = null;
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (line.startsWith("some ")) some = parsePsiLine(line);
    else if (line.startsWith("full ")) full = parsePsiLine(line);
  }
  if (some === null || full === null) return { ok: false, reason: "malformed_psi" };
  return {
    ok: true,
    value: {
      someTotalUs: some.total,
      fullTotalUs: full.total,
      someAvg10: some.avg10,
      fullAvg10: full.avg10,
    },
  };
}

/** Trims trailing slashes from an absolute path while keeping `"/"` intact. */
function trimTrailingSlash(path: string): string {
  let end = path.length;
  while (end > 1 && path[end - 1] === "/") end -= 1;
  return path.slice(0, end);
}

/** Finds the `<major>:<minor>` device of the mount holding `targetPath` in /proc/self/mountinfo:
 *  longest mount-point prefix wins, and later lines win ties (stacked mounts). */
export function mountDeviceOf(mountinfo: string, targetPath: string): MountDeviceReading {
  if (targetPath === "") return { ok: false, reason: "no_pgdata" };
  const target = trimTrailingSlash(targetPath);
  let bestLen = -1;
  let bestDev: string | null = null;
  for (const raw of mountinfo.split("\n")) {
    const line = raw.trim();
    if (line === "") continue;
    const parts = line.split(/\s+/);
    const dev = parts[2];
    const rawMount = parts[4];
    if (dev === undefined || rawMount === undefined || !/^\d+:\d+$/.test(dev)) continue;
    const unescaped = rawMount.replace(/\\([0-7]{3})/g, (_, oct: string) =>
      String.fromCharCode(Number.parseInt(oct, 8))
    );
    const mountPoint = trimTrailingSlash(unescaped);
    const matches =
      mountPoint === "/"
        ? target.startsWith("/")
        : target === mountPoint || target.startsWith(`${mountPoint}/`);
    if (matches && mountPoint.length >= bestLen) {
      bestLen = mountPoint.length;
      bestDev = dev;
    }
  }
  if (bestDev === null) return { ok: false, reason: "no_mount" };
  return { ok: true, dev: bestDev };
}

/** Reads the counters of `<major>:<minor>` device `dev` from /proc/diskstats text. */
export function diskStatsOf(diskstats: string, dev: string): DiskStatsReading {
  for (const raw of diskstats.split("\n")) {
    const line = raw.trim();
    if (line === "") continue;
    const parts = line.split(/\s+/);
    if (parts.length < 14) continue;
    if (`${parts[0]}:${parts[1]}` !== dev) continue;
    const readIos = Number(parts[3]);
    const writeIos = Number(parts[7]);
    const ioMs = Number(parts[12]);
    const weightedIoMs = Number(parts[13]);
    if (
      !Number.isFinite(readIos) ||
      !Number.isFinite(writeIos) ||
      !Number.isFinite(ioMs) ||
      !Number.isFinite(weightedIoMs)
    ) {
      return { ok: false, reason: `malformed_diskstats:${dev}` };
    }
    return { ok: true, value: { dev, readIos, writeIos, ioMs, weightedIoMs } };
  }
  return { ok: false, reason: `not_in_diskstats:${dev}` };
}

/** Short token for an error thrown by node:fs reads (its errno code where present). */
function errorCodeOf(err: unknown): string {
  if (err !== null && typeof err === "object" && "code" in err) {
    const { code } = err;
    if (typeof code === "string" && code !== "") return code;
  }
  if (err instanceof Error && err.message !== "") return err.message;
  return "read_error";
}

/** Reads /proc/pressure/io on this host; never throws. */
export function readIoPressure(path = "/proc/pressure/io"): IoPressureReading {
  try {
    return ioPressureOf(readFileSync(path, "utf8"));
  } catch (err) {
    return { ok: false, reason: errorCodeOf(err) };
  }
}

/** Reads the scratch device and, in a Job, the separate PGDATA device. The two device readings
 *  share a /proc/diskstats snapshot, but PGDATA's mount entry comes from the Postgres container. */
export function readDiskStats(
  pgdata: string | undefined,
  {
    mountinfoPath = "/proc/self/mountinfo",
    diskstatsPath = "/proc/diskstats",
    postgresMountinfoPath = process.env.EVALBENCH_PG_MOUNTINFO,
    scratchPath = process.env.EVALBENCH_WORK,
  }: {
    mountinfoPath?: string;
    diskstatsPath?: string;
    postgresMountinfoPath?: string;
    scratchPath?: string;
  } = {}
): PhaseDiskStats {
  let counters: { ok: true; text: string } | { ok: false; reason: string } | undefined;
  function readDevice(path: string | undefined, mountinfo: string): DiskStatsReading {
    const device = readMountDevice(path, mountinfo);
    if (!device.ok) return device;
    if (counters === undefined) {
      try {
        counters = { ok: true, text: readFileSync(diskstatsPath, "utf8") };
      } catch (err) {
        counters = { ok: false, reason: `diskstats:${errorCodeOf(err)}` };
      }
    }
    return counters.ok ? diskStatsOf(counters.text, device.dev) : counters;
  }
  if (!postgresMountinfoPath) return { boot: readDevice(pgdata, mountinfoPath) };
  return {
    boot: readDevice(scratchPath, mountinfoPath),
    postgres: readDevice(pgdata, postgresMountinfoPath),
  };
}

function readMountDevice(
  targetPath: string | undefined,
  mountinfoPath: string
): MountDeviceReading {
  if (targetPath === undefined || targetPath === "") return { ok: false, reason: "no_pgdata" };
  let resolved: string;
  try {
    resolved = realpathSync(targetPath);
  } catch {
    resolved = resolve(targetPath);
  }
  let mountinfo: string;
  try {
    mountinfo = readFileSync(mountinfoPath, "utf8");
  } catch (err) {
    return { ok: false, reason: `mountinfo:${errorCodeOf(err)}` };
  }
  return mountDeviceOf(mountinfo, resolved);
}

/** Formats a reason token on a RESULT line: one bare word, or JSON-quoted if it holds whitespace or
 *  quotes. */
function reasonWord(reason: string): string {
  return reason === "" ? "unknown" : /[\s"\\]/.test(reason) ? JSON.stringify(reason) : reason;
}

function diskFields(disk: DiskStatsReading, prefix = ""): string {
  if (!disk.ok) return `${prefix}dev=unread ${prefix}dev_reason=${reasonWord(disk.reason)}`;
  const { dev, readIos, writeIos, ioMs, weightedIoMs } = disk.value;
  return (
    `${prefix}dev=${dev} ${prefix}read_ios=${readIos} ${prefix}write_ios=${writeIos} ` +
    `${prefix}io_ms=${ioMs} ${prefix}weighted_io_ms=${weightedIoMs}`
  );
}

/** Formats the `tab io` RESULT body for a recompute phase boundary (`start` or `end`). */
export function ioLine(
  phase: string,
  rate: string,
  at: "start" | "end",
  psi: IoPressureReading,
  disks: PhaseDiskStats
): string {
  const psiFields = psi.ok
    ? `psi_some_total_us=${psi.value.someTotalUs} psi_full_total_us=${psi.value.fullTotalUs} ` +
      `psi_some_avg10=${psi.value.someAvg10.toFixed(2)} psi_full_avg10=${psi.value.fullAvg10.toFixed(2)}`
    : `psi=unread psi_reason=${reasonWord(psi.reason)}`;
  const postgresFields =
    disks.postgres === undefined ? "" : ` ${diskFields(disks.postgres, "pg_")}`;
  return `tab io phase=${phase} rate=${rate} at=${at} ${psiFields} ${diskFields(disks.boot)}${postgresFields}`;
}

/** Matched Postgres jsonlog lock-wait and checkpoint lines and their counts (pglogSummary). */
export interface PglogSummary {
  lines: string[];
  lockWaits: number;
  checkpoints: number;
}

/** Keeps every Postgres jsonlog line whose JSON `message` is a lock wait (`still waiting for`,
 *  `acquired`) or a checkpoint (`checkpoint starting`, `checkpoint complete`), whole and in log
 *  order, and counts each kind. */
export function pglogSummary(rawLines: readonly string[]): PglogSummary {
  const lines: string[] = [];
  let lockWaits = 0;
  let checkpoints = 0;
  for (const raw of rawLines) {
    const trimmed = raw.trim();
    if (trimmed === "") continue;
    let parsed: unknown;
    try {
      parsed = JSON.parse(trimmed);
    } catch {
      continue;
    }
    if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) continue;
    if (!("message" in parsed) || typeof parsed.message !== "string") continue;
    const { message } = parsed;
    const isLockWait = message.includes("still waiting for") || message.includes("acquired");
    const isCheckpoint =
      message.includes("checkpoint starting") || message.includes("checkpoint complete");
    if (isLockWait) lockWaits += 1;
    if (isCheckpoint) checkpoints += 1;
    if (isLockWait || isCheckpoint) lines.push(trimmed);
  }
  return { lines, lockWaits, checkpoints };
}

/** Lines printed at the end of the recompute drive for Postgres jsonlog: each matched line behind
 *  `PGLOG `, then `RESULT tab recompute pglog lock_waits=<n> checkpoints=<n>`. */
export function pglogOutputLines(rawLines: readonly string[]): string[] {
  const summary = pglogSummary(rawLines);
  return [
    ...summary.lines.map((line) => `PGLOG ${line}`),
    `RESULT tab recompute pglog lock_waits=${summary.lockWaits} checkpoints=${summary.checkpoints}`,
  ];
}

/** CLI subcommand `bun lib.ts pglog --file <path>`: filters Postgres jsonlog lock waits and
 *  checkpoints and prints each behind `PGLOG ` followed by the summary RESULT line. */
export function pglogCli(argv: readonly string[]): number {
  const given = flags(argv);
  const rawLines = readFileSync(need(given, "file"), "utf8").split("\n");
  for (const line of pglogOutputLines(rawLines)) console.log(line);
  return 0;
}

/** Summary of one read kind (`patched` or `full`) of the project-timeline live view's recomputes. */
export interface TimelineReadStats {
  read: "patched" | "full";
  count: number;
  medianMs: number | null;
  p90Ms: number | null;
  maxMs: number | null;
}

/** Project-timeline recompute counts and read_ms distributions by read kind, plus full-read
 *  fallback counts. */
export interface TimelineRecomputeSummary {
  reads: readonly [TimelineReadStats, TimelineReadStats];
  fallbacks: ReadonlyMap<string, number>;
}

const TIMELINE_RECOMPUTE_MARKER = "dispatch: delivery live recompute view=project-timeline ";
const TIMELINE_READ_MS = /\bread_ms=([0-9]+(?:\.[0-9]+)?)(?=[\s"]|$)/;
const TIMELINE_READ_KIND = /\bread=(patched|full)(?=[\s"]|$)/;
const TIMELINE_FALLBACK = /\bfallback=([A-Za-z0-9_-]+)(?=[\s"]|$)/;

/** Counts project-timeline recompute lines (`api/delivery_live_hub_worker.go`, finishRecompute)
 *  apart by `read=<patched|full>` with `read_ms` median, p90 and max, and counts full reads by
 *  `fallback=<case>` (a full read naming no fallback counts as `none`). */
export function timelineRecomputeSummary(lines: readonly string[]): TimelineRecomputeSummary {
  const patchedMs: number[] = [];
  const fullMs: number[] = [];
  const fallbacks = new Map<string, number>();
  for (const line of lines) {
    if (!line.includes(TIMELINE_RECOMPUTE_MARKER)) continue;
    const readMatch = TIMELINE_READ_KIND.exec(line);
    const readMsMatch = TIMELINE_READ_MS.exec(line);
    if (readMatch?.[1] === undefined || readMsMatch?.[1] === undefined) continue;
    const readMs = Number(readMsMatch[1]);
    if (!Number.isFinite(readMs)) continue;
    if (readMatch[1] === "patched") {
      patchedMs.push(readMs);
    } else {
      fullMs.push(readMs);
      const fallback = TIMELINE_FALLBACK.exec(line)?.[1] ?? "none";
      fallbacks.set(fallback, (fallbacks.get(fallback) ?? 0) + 1);
    }
  }
  const statsOf = (read: "patched" | "full", xs: readonly number[]): TimelineReadStats =>
    xs.length === 0
      ? { read, count: 0, medianMs: null, p90Ms: null, maxMs: null }
      : {
          read,
          count: xs.length,
          medianMs: quantileOf(xs, 0.5),
          p90Ms: quantileOf(xs, 0.9),
          maxMs: Math.max(...xs),
        };
  return {
    reads: [statsOf("patched", patchedMs), statsOf("full", fullMs)],
    fallbacks,
  };
}

/** Formats the `RESULT tab recompute timeline` lines for `patched`, `full`, and each fallback case
 *  (sorted by case name). */
export function timelineRecomputeLines(lines: readonly string[]): string[] {
  const summary = timelineRecomputeSummary(lines);
  const out: string[] = [];
  for (const stat of summary.reads) {
    out.push(
      `RESULT tab recompute timeline read=${stat.read} count=${stat.count} ` +
        `read_ms_median=${ms(stat.medianMs)} read_ms_p90=${ms(stat.p90Ms)} read_ms_max=${ms(stat.maxMs)}`
    );
  }
  for (const [fallback, count] of [...summary.fallbacks.entries()].sort(([a], [b]) =>
    a < b ? -1 : a > b ? 1 : 0
  )) {
    out.push(`RESULT tab recompute timeline fallback=${fallback} count=${count}`);
  }
  return out;
}

/** CLI subcommand `bun lib.ts timeline --serverlog <path>`: prints the project-timeline recompute
 *  read-kind and fallback summary RESULT lines. */
export function timelineCli(argv: readonly string[]): number {
  const given = flags(argv);
  const lines = readFileSync(need(given, "serverlog"), "utf8").split("\n");
  for (const line of timelineRecomputeLines(lines)) console.log(line);
  return 0;
}

/** Summarizes the logged refresher pages during phase C, before its undo. */
export function daysReadLine(server: readonly string[], drive: readonly string[]): string | null {
  const boundary = (key: "began" | "ended"): number | null => {
    const marker = new RegExp(`^MARK phase C ${key}_unix_us=(\\d+)$`);
    for (const line of drive) {
      const match = marker.exec(line);
      if (match?.[1] !== undefined) return Number(match[1]);
    }
    return null;
  };
  const began = boundary("began");
  const ended = boundary("ended");
  if (began === null || ended === null || ended < began) return null;
  const reads = { kept: [] as number[], full: [] as number[] };
  const fallbacks = new Map<string, number>();
  let bytes = 0;
  for (const line of server) {
    if (!line.includes(`msg=${JSON.stringify(LOGGED.page)}`)) continue;
    const page = loggedOf(line, LOGGED.page);
    const at = page.number("read_unix_us") || page.number("pass_began_unix_us");
    const naming = page.number("naming_ms");
    const kind = page.text("day_reads");
    if (at === null || at < began || at >= ended || naming === null) continue;
    if (kind !== "kept" && kind !== "full") continue;
    reads[kind].push(naming);
    bytes = Math.max(bytes, page.number("kept_bytes") ?? 0);
    if (kind === "full") {
      const fallback = page.text("fallback") || "none";
      fallbacks.set(fallback, (fallbacks.get(fallback) ?? 0) + 1);
    }
  }
  const timing = (kind: "kept" | "full"): string => {
    const values = reads[kind];
    return (
      `${kind}=${values.length} ${kind}_naming_ms_median=${ms(quantileOf(values, 0.5))} ` +
      `${kind}_naming_ms_p90=${ms(quantileOf(values, 0.9))} ` +
      `${kind}_naming_ms_max=${ms(values.length === 0 ? null : Math.max(...values))}`
    );
  };
  const cases = [...fallbacks.keys()].sort().map((key) => `${key}:${fallbacks.get(key)}`);
  return `RESULT tab recompute daysread phase=C ${timing("kept")} ${timing("full")} fallbacks=[${cases.join(",")}] max_kept_bytes=${bytes}`;
}

function daysReadCli(argv: readonly string[]): number {
  const given = flags(argv);
  const read = (name: string) => readFileSync(need(given, name), "utf8").split("\n");
  const summary = daysReadLine(read("serverlog"), read("drive-log"));
  if (summary !== null) console.log(summary);
  return 0;
}

/** Entry point for the recompute summaries, `pglog`, or the interleaved summary. */
export function libCli(argv: readonly string[]): number {
  const [sub, ...rest] = argv;
  if (sub === "timeline") return timelineCli(rest);
  if (sub === "daysread") return daysReadCli(rest);
  if (sub === "pglog") return pglogCli(rest);
  return interleaveCli(argv);
}

if (import.meta.main) process.exit(libCli(process.argv.slice(2)));
