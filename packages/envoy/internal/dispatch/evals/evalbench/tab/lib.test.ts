// Every load's reading of Chromium's trace (lib.ts's mainThreadTasks and busyIn), over a trace
// written by hand in Chromium's JSON form, and its split by part on a line (partsText); the
// compiles of a load and the code cache they consumed (codeCacheOf); the node's CPU (cpuOf,
// speedFields); and the rule each time is judged by (INFRA-979's ruling,
// dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0, as its rulings of 2026-11-29
// amend it, dispatch://INFRA-2918/comment/1d5d8c4f-0ea7-40ec-9f90-65715eabf0e6 and
// dispatch://INFRA-2918/comment/28ffdd9c-b789-44a7-b9dc-8d5d8054f35c): the host's speed and each
// moment's judged time (speedOf, judge, judgedByRule), the first screen (inFirstScreen,
// screenPaint) and a section box's size (boxChange); the first payload's split by frame, eval
// item and member (splitPayload), every text of it measured on the wire in one call (payloadTexts,
// wireOf), and its lines at sizes an injected measure gives (payloadSplitLines); and a split run's
// CPU profile of the first paint, recorded through the DevTools protocol (startProfile,
// stopProfile), each frame placed in its source through a source map (sourceMapLookup,
// sourceFileName, sourceMapsOf), its samples within the window summed by function and by source
// file (profileOf), and its lines (profileLines), over a profile written by hand; the statements
// of most database time in a paint's reading (dbTopLines); and the server's log lines, which every
// run keeps (serverLines, slowPassOf, rewriteText) and whose warnings and errors every step
// prints (serverWarnings, serverWarningLines, printServerWarnings).
// The interleaved run's tag on every line paint.ts prints (taggedLine, lineTagOf, tagLines) and its
// summary over the timed loads' lines (timedLoads, interleaveRows, interleaveLine, interleaveCli):
// the pairs a run's ABBA order makes, a pair that lacks a variant, the median and the 90th
// percentile of an even and an odd count (medianOf, quantileOf) and the bootstrap interval's bounds
// on a known input (bootstrapMedianCi).
// The recompute drive's I/O pressure and disk counters (ioPressureOf, mountDeviceOf, diskStatsOf,
// ioLine, readIoPressure, readDiskStats), Postgres jsonlog filter (pglogSummary, pglogOutputLines,
// pglogCli), and project-timeline recompute summary (timelineRecomputeSummary,
// timelineRecomputeLines, timelineCli).
import { describe, expect, spyOn, test } from "bun:test";
import { EventEmitter } from "node:events";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import {
  APP_SOURCE,
  apiReadsBefore,
  appFunctions,
  type BrowserContext,
  BUDGETED,
  bootstrapMedianCi,
  boxChange,
  busyIn,
  type CallFrame,
  type CDPSession,
  type Counted,
  type CpuProfile,
  chromiumAtLeast,
  classOf,
  codeCacheOf,
  cpuOf,
  cpuSpan,
  cpuStatOf,
  cpuThrottled,
  type DomCount,
  type DroppedLeaf,
  type DroppedWrite,
  daysReadLine,
  dbTopLines,
  diskStatsOf,
  domAt,
  domLine,
  driverCpuLine,
  droppedLeafLine,
  droppedLeafVerdict,
  exitStatus,
  fail,
  framesIn,
  INBOX_DRAWN_MARK,
  type Instrumented,
  inboxDrawn,
  inboxPaint,
  inFirstScreen,
  instrument,
  interleaveCli,
  interleaveLine,
  interleaveRows,
  ioLine,
  ioPressureOf,
  type Judged,
  judge,
  judgedByRule,
  judgedFields,
  LiveLog,
  LOGGED,
  type Logged,
  leafAt,
  lineTagOf,
  type MeasureWire,
  MODULE_CACHE_CHROMIUM,
  mainThreadTasks,
  medianOf,
  mountDeviceOf,
  nameOf,
  otherRecomputes,
  type Page,
  type PayloadFrame,
  PROFILE_INTERVAL_US,
  partsText,
  passPartsText,
  pathOf,
  pathText,
  payloadSplitLines,
  payloadTexts,
  payloadViewOf,
  pglogCli,
  pglogOutputLines,
  pglogSummary,
  phaseBudgetMs,
  phaseMidnightWaitMs,
  printServerWarnings,
  profileLines,
  profileOf,
  profileSpanLines,
  profileSpans,
  quantileOf,
  Replay,
  readDiskStats,
  readFrames,
  readIoPressure,
  recomputedOf,
  recomputesWithin,
  recordLine,
  result,
  rewriteText,
  SERVER_WARNINGS_MAX,
  type SectionPaint,
  type SourceLookup,
  type SourcePlace,
  screenPaint,
  sectionsDrawn,
  sectionsPainted,
  serverLines,
  serverWarningLines,
  serverWarnings,
  slowPassOf,
  sourceFileName,
  sourceMapLookup,
  sourceMapsOf,
  speedFields,
  speedOf,
  splitPayload,
  startProfile,
  stateOf,
  stopProfile,
  taggedLine,
  tagLines,
  throttledLine,
  throttleFields,
  timedLoads,
  timelineCli,
  timelineRecomputeLines,
  timelineRecomputeSummary,
  type View,
  viewGetPath,
  type WireBytes,
  wireOf,
} from "./lib";

const PATH = "/projects/INFRA/evals?window=84d";

/** A complete event of the page's main thread (pid 7, tid 1), times in microseconds. */
function span(name: string, ts: number, dur: number, data: Record<string, unknown> = {}) {
  return { name, ph: "X", ts, dur, pid: 7, tid: 1, args: { data } };
}

const trace = {
  traceEvents: [
    { name: "thread_name", ph: "M", ts: 0, pid: 7, tid: 1, args: { name: "CrRendererMain" } },
    // An earlier document of the same tab, and another process's navigation: neither is the page.
    {
      name: "navigationStart",
      ph: "R",
      ts: 400_000,
      pid: 7,
      tid: 1,
      args: { data: { documentLoaderURL: "http://127.0.0.1:58111/" } },
    },
    {
      name: "navigationStart",
      ph: "R",
      ts: 1_000_000,
      pid: 7,
      tid: 1,
      args: { data: { documentLoaderURL: `http://127.0.0.1:58111${PATH}` } },
    },
    span("RunTask", 900_000, 50_000),
    // A frame's message: its handler's script, a layout the script forces (a begin and an end), and
    // a garbage collection inside the script.
    span("RunTask", 1_010_000, 30_000),
    span("EventDispatch", 1_010_100, 20_000, { type: "message" }),
    span("FunctionCall", 1_010_200, 19_000),
    { name: "Layout", ph: "B", ts: 1_015_000, pid: 7, tid: 1, args: {} },
    { name: "Layout", ph: "E", ts: 1_019_000, pid: 7, tid: 1, args: {} },
    span("MinorGC", 1_025_000, 2_000),
    // A frame's drawing, with a task Chromium runs inside it.
    span("ThreadControllerImpl::RunTask", 1_050_000, 10_000),
    span("RunTask", 1_050_050, 100),
    span("UpdateLayoutTree", 1_050_200, 3_000),
    span("Paint", 1_053_200, 4_000),
    // A timer's task: what started it.
    span("RunTask", 1_070_000, 5_000),
    span("TimerFire", 1_070_100, 4_000),
    // Another thread's task is not the page's.
    { name: "RunTask", ph: "X", ts: 1_020_000, dur: 90_000, pid: 7, tid: 2, args: {} },
  ],
};

describe("mainThreadTasks", () => {
  test("every task of the page's main thread from its navigation, each by part and by what started it", () => {
    const read = mainThreadTasks(trace, PATH);
    expect(read?.events).toBe(trace.traceEvents.length);
    // The navigation's start in the trace's clock, which a CPU profile's window is set in.
    expect(read?.origin).toBe(1_000_000);
    expect(read?.tasks).toEqual([
      {
        at: 10,
        ms: 30,
        parts: { script: 14, style_layout: 4, paint: 0, gc: 2, parse: 0, other: 10 },
        started: "message",
      },
      {
        at: 50,
        ms: 10,
        parts: { script: 0, style_layout: 3, paint: 4, gc: 0, parse: 0, other: 3 },
        started: "render",
      },
      {
        at: 70,
        ms: 5,
        parts: { script: 4, style_layout: 0, paint: 0, gc: 0, parse: 0, other: 1 },
        started: "timer",
      },
    ]);
  });

  test("a trace that marks no navigation of the page answers none", () => {
    expect(mainThreadTasks(trace, "/projects/OTHER/evals")).toBeNull();
    expect(mainThreadTasks({}, PATH)).toBeNull();
  });
});

describe("busyIn", () => {
  test("the tasks' time within a span, each task's parts in the share of it the span holds", () => {
    const tasks = mainThreadTasks(trace, PATH)?.tasks ?? [];
    expect(busyIn(tasks, 0, 55)).toEqual({
      ms: 35,
      parts: { script: 14, style_layout: 5.5, paint: 2, gc: 2, parse: 0, other: 11.5 },
    });
    expect(busyIn(tasks, 41, 49).ms).toBe(0);
  });
});

describe("codeCacheOf", () => {
  /** A compile's end in the page's renderer (pid 7) or another (pid 8), times in microseconds, with
   *  the data Chromium writes there. */
  const compile = (name: string, ts: number, data: Record<string, unknown>, pid = 7) => ({
    name,
    ph: "E",
    ts,
    pid,
    tid: 1,
    args: { data: { url: "http://127.0.0.1:58111/assets/index.js", ...data } },
  });
  const loaded = {
    traceEvents: [
      ...trace.traceEvents,
      // A compile's begin carries no data, so it is not counted twice.
      {
        name: "v8.compileModule",
        ph: "B",
        ts: 1_001_000,
        pid: 7,
        tid: 1,
        args: { fileName: "index.js" },
      },
      // A module that ran on stored code, a classic script that did, one that found none, and one
      // whose stored code V8 rejected.
      compile("v8.compileModule", 1_002_000, { consumedCacheSize: 120_000, cacheRejected: false }),
      compile("v8.compile", 1_003_000, { consumedCacheSize: 4_000, cacheRejected: false }),
      compile("v8.compileModule", 1_004_000, {}),
      compile("v8.compileModule", 1_005_000, { consumedCacheSize: 9_000, cacheRejected: true }),
      // Before the page's navigation, and in another process: neither is the page's.
      compile("v8.compileModule", 900_000, { consumedCacheSize: 50_000, cacheRejected: false }),
      compile(
        "v8.compileModule",
        1_006_000,
        { consumedCacheSize: 50_000, cacheRejected: false },
        8
      ),
    ],
  };

  test("the page's compiles from its navigation, and those that ran on stored code", () => {
    expect(codeCacheOf(loaded, PATH)).toEqual({
      compiles: 4,
      hot: 2,
      hotClassic: 1,
      hotModule: 1,
      consumedBytes: 124_000,
      rejected: 1,
    });
  });

  test("a load with no stored code to run is not hot, the negative control", () => {
    const cold = {
      traceEvents: [...trace.traceEvents, compile("v8.compileModule", 1_002_000, {})],
    };
    expect(codeCacheOf(cold, PATH)?.hot).toBe(0);
    expect(codeCacheOf(trace, PATH)).toEqual({
      compiles: 0,
      hot: 0,
      hotClassic: 0,
      hotModule: 0,
      consumedBytes: 0,
      rejected: 0,
    });
  });

  test("a trace that marks no navigation of the page answers none", () => {
    expect(codeCacheOf(loaded, "/projects/OTHER/evals")).toBeNull();
  });
});

describe("chromiumAtLeast", () => {
  test("a build at or past the module-cache fix passes, an older one or a malformed one does not", () => {
    expect(chromiumAtLeast("159.0.8154.33", MODULE_CACHE_CHROMIUM)).toBe(true);
    expect(chromiumAtLeast("159.0.8148.0", MODULE_CACHE_CHROMIUM)).toBe(true);
    expect(chromiumAtLeast("160.0.8000.0", MODULE_CACHE_CHROMIUM)).toBe(true);
    expect(chromiumAtLeast("159.0.8147.99", MODULE_CACHE_CHROMIUM)).toBe(false);
    expect(chromiumAtLeast("156.0.8078.4", MODULE_CACHE_CHROMIUM)).toBe(false);
    expect(chromiumAtLeast("158.0.8127.88", MODULE_CACHE_CHROMIUM)).toBe(false);
    expect(chromiumAtLeast("159.0", MODULE_CACHE_CHROMIUM)).toBe(false);
    expect(chromiumAtLeast("HeadlessChrome/159.0.8154.33", MODULE_CACHE_CHROMIUM)).toBe(false);
  });
});

describe("speedOf and judge", () => {
  test("a host above 1500 is judged at its scaled time, which is larger than its raw time", () => {
    const fast = speedOf(2400);
    expect(fast).toEqual({ index: 2400, scale: 1.6 });
    if (fast === null) throw new Error("no speed");
    // 200 ms of waits + 300 ms of main thread × 2400 ÷ 1500.
    const judged = judge(500, 300, fast, null);
    expect(judged).toEqual({ raw: 500, scaled: 680, judged: 680, waits: 200, main: 300 });
    if (judged === null) throw new Error("not judged");
    expect(judgedByRule(judged, fast)).toBe(true);
  });

  test("a host below 1500 is judged at its raw time, given no credit for a slower CPU", () => {
    const slow = speedOf(1200);
    expect(slow).toEqual({ index: 1200, scale: 0.8 });
    if (slow === null) throw new Error("no speed");
    const judged = judge(500, 300, slow, null);
    expect(judged).toEqual({ raw: 500, scaled: 440, judged: 500, waits: 200, main: 300 });
    if (judged === null) throw new Error("not judged");
    expect(judgedByRule(judged, slow)).toBe(true);
    // The reference: scaled, raw and judged are one time.
    expect(speedOf(1500)).toEqual({ index: 1500, scale: 1 });
    expect(judge(500, 300, speedOf(1500), null)).toEqual({
      raw: 500,
      scaled: 500,
      judged: 500,
      waits: 200,
      main: 300,
    });
  });

  test("the checks' controls: a run judged by another rule fails the check", () => {
    const slow = speedOf(1200);
    const fast = speedOf(2400);
    if (slow === null || fast === null) throw new Error("no speed");
    const below = judge(500, 300, slow, null);
    if (below === null) throw new Error("not judged");
    // Below 1500, judged by the scaled time alone: 440, not the larger 500.
    expect(judgedByRule({ ...below, judged: below.scaled }, slow)).toBe(false);
    // Scaled by 1500 ÷ index: 200 + 375 below 1500, 200 + 187.5 above it.
    expect(judgedByRule({ ...below, scaled: 575, judged: 575 }, slow)).toBe(false);
    const above = judge(500, 300, fast, null);
    if (above === null) throw new Error("not judged");
    expect(judgedByRule({ ...above, scaled: 387.5, judged: 500 }, fast)).toBe(false);
    // Parts that do not add up to the raw time.
    expect(judgedByRule({ ...above, waits: 150 }, fast)).toBe(false);
  });

  test("a page run under CPU throttling has no judged time", () => {
    expect(judge(500, 300, speedOf(2400), 1.6)).toBeNull();
    expect(judge(500, 300, speedOf(1200), 1)).toBeNull();
  });

  test("a moment's main-thread time is the trace's busy time before it", () => {
    const tasks = mainThreadTasks(trace, PATH)?.tasks ?? [];
    // 35 ms busy of the first 55 (busyIn above), at index 750: scaled 20 + 35 × 0.5, judged the
    // raw 55.
    expect(judge(55, busyIn(tasks, 0, 55).ms, speedOf(750), null)).toEqual({
      raw: 55,
      scaled: 37.5,
      judged: 55,
      waits: 20,
      main: 35,
    });
  });

  test("no index, no moment, or no main-thread time: no judged time", () => {
    expect(speedOf(null)).toBeNull();
    expect(speedOf(0)).toBeNull();
    expect(speedOf(Number.NaN)).toBeNull();
    expect(judge(500, 300, null, null)).toBeNull();
    expect(judge(null, 300, speedOf(1200), null)).toBeNull();
    expect(judge(500, null, speedOf(1200), null)).toBeNull();
    expect(judge(500, null, speedOf(2400), null)).toBeNull();
  });
});

describe("partsText", () => {
  test("the main thread's time by part, in order, or none", () => {
    const tasks = mainThreadTasks(trace, PATH)?.tasks ?? [];
    expect(partsText(busyIn(tasks, 0, 55).parts)).toBe(
      "script:14.0,style_layout:5.5,paint:2.0,gc:2.0,parse:0.0,other:11.5"
    );
    expect(partsText(null)).toBe("none");
  });
});

describe("cpuOf and the machine's fields", () => {
  const x86 = [
    "processor\t: 0",
    "vendor_id\t: AuthenticAMD",
    "cpu family\t: 23",
    "model\t\t: 49",
    "model name\t: AMD EPYC 7B13",
    "stepping\t: 0",
    "microcode\t: 0x830107a",
    "flags\t\t: fpu vme",
    "",
    "processor\t: 1",
    "vendor_id\t: AuthenticAMD",
    "cpu family\t: 24",
    "model name\t: AMD EPYC 7B13 (a later line is not read)",
    "",
  ].join("\n");
  const none = { family: null, modelNumber: null, stepping: null, microcode: null };

  test("the first model name, family, model, stepping and microcode, and every logical CPU", () => {
    expect(cpuOf(x86)).toEqual({
      model: "AMD EPYC 7B13",
      family: "23",
      modelNumber: "49",
      stepping: "0",
      microcode: "0x830107a",
      logical: 2,
    });
    // An Arm node's cpuinfo names no model; an empty or unread one names nothing.
    expect(
      cpuOf("processor\t: 0\nCPU part\t: 0xd0c\n\nprocessor\t: 1\nCPU part\t: 0xd0c\n")
    ).toEqual({ model: null, ...none, logical: 2 });
    expect(cpuOf("")).toEqual({ model: null, ...none, logical: 0 });
    expect(cpuOf("processor\t: 0\nmodel name\t:   \n")).toEqual({
      model: null,
      ...none,
      logical: 1,
    });
  });

  test("the CPU model a JSON string beside the index and the machine type, or unread", () => {
    const fields = speedFields(speedOf(2400), "node-a", "e2-standard-32", {
      model: 'Intel(R) Xeon(R) CPU @ 2.20GHz "B"',
      family: "6",
      modelNumber: "85",
      stepping: "7",
      microcode: "0xffffffff",
      logical: 32,
    });
    expect(fields).toBe(
      "index=2400 reference_index=1500 scale=1.6 node=node-a instance_type=e2-standard-32 " +
        'cpu_model="Intel(R) Xeon(R) CPU @ 2.20GHz \\"B\\"" cpu_family=6 cpu_model_number=85 ' +
        "cpu_stepping=7 cpu_microcode=0xffffffff logical_cpus=32"
    );
    expect(speedFields(null, "", "", { model: null, ...none, logical: 0 })).toBe(
      "index=none reference_index=1500 scale=none node=unnamed instance_type=unread " +
        "cpu_model=unread cpu_family=unread cpu_model_number=unread cpu_stepping=unread " +
        "cpu_microcode=unread logical_cpus=unread"
    );
  });
});

describe("the first screen", () => {
  test("a section with any part in 1440×900 at the top of the page lies in it", () => {
    expect(inFirstScreen({ top: 0, bottom: 300, left: 0, right: 1440 })).toBe(true);
    expect(inFirstScreen({ top: 899, bottom: 1300, left: 16, right: 1424 })).toBe(true);
    expect(inFirstScreen({ top: 900, bottom: 1300, left: 16, right: 1424 })).toBe(false);
    expect(inFirstScreen({ top: 400, bottom: 400, left: 16, right: 1424 })).toBe(false);
  });

  test("the first paint ends once each section in it is drawn and each other shows its box", () => {
    const sections: SectionPaint[] = [
      { id: "cards", shown: 120, drawn: 120, inView: true },
      { id: "legion", shown: 150, drawn: 310, inView: true },
      { id: "ci", shown: 160, drawn: 1500, inView: false },
      { id: "deploys", shown: 170, drawn: 1200, inView: false },
    ];
    expect(screenPaint(sections)).toEqual({ firstPaint: 310, everySection: 1500 });
    // A section below the first screen that set no box mark counts at its drawing.
    expect(
      screenPaint([...sections, { id: "logged", shown: null, drawn: 900, inView: false }])
    ).toEqual({ firstPaint: 900, everySection: 1500 });
  });

  test("a section not drawn yet, or none at all, ends neither", () => {
    expect(
      screenPaint([
        { id: "cards", shown: 120, drawn: null, inView: true },
        { id: "ci", shown: 160, drawn: 1500, inView: false },
      ])
    ).toEqual({ firstPaint: null, everySection: null });
    expect(
      screenPaint([
        { id: "cards", shown: 120, drawn: 120, inView: true },
        { id: "ci", shown: 160, drawn: null, inView: false },
      ])
    ).toEqual({ firstPaint: 160, everySection: null });
    expect(screenPaint([])).toEqual({ firstPaint: null, everySection: null });
  });
});

describe("boxChange", () => {
  const loading = { at: 100, width: 1408, height: 40 };
  const box = { at: 150, width: 1408, height: 320 };

  test("a box drawn at the size it was first shown at has not changed", () => {
    expect(boxChange([loading, box], 170, 420)).toEqual({ shown: box, drawn: box, changed: false });
    // A section drawn at once, with no box before: the loading line's size is no box's.
    expect(boxChange([loading, box], 170, 170)).toEqual({ shown: box, drawn: box, changed: false });
  });

  test("a box that grows or shrinks when its section draws has changed", () => {
    const grown = { at: 410, width: 1408, height: 480 };
    expect(boxChange([loading, box, grown], 170, 420)).toEqual({
      shown: box,
      drawn: grown,
      changed: true,
    });
    // Back at its size by the drawing, it still moved in between.
    const wider = { at: 300, width: 1424, height: 320 };
    expect(boxChange([loading, box, wider, { ...box, at: 350 }], 170, 420).changed).toBe(true);
    // A change after the drawing is not the drawing's.
    expect(boxChange([loading, box, { ...grown, at: 500 }], 170, 420).changed).toBe(false);
  });

  test("a moment or a size not read leaves the change unread", () => {
    expect(boxChange([loading, box], undefined, 420)).toEqual({
      shown: null,
      drawn: box,
      changed: null,
    });
    expect(boxChange([box], 120, 420).changed).toBeNull();
    expect(boxChange([], 170, 420).changed).toBeNull();
  });
});

describe("splitPayload", () => {
  const day = (place: number) => ({
    day: `2026-11-${String(place).padStart(2, "0")}`,
    statistics: { median: place, n: 2, p90: place * 3 },
  });
  const days = Array.from({ length: 28 }, (_, place) => day(place + 1));
  const series = (name: string, role: string, window: unknown[], compare: unknown[]) => ({
    eval_id: "ACME/x",
    series: name,
    role,
    unit: "hours",
    links: [],
    window: { median: 3, n: 4 },
    compare: { median: 2, n: 3 },
    change: { median: 1, n: 1 },
    data_since: "2026-10-01",
    days: window,
    compare_days: compare,
    narrowed: null,
  });
  // An evals view's snapshot as the server writes it (compact JSON): a by-role eval whose series
  // answer no days, and an eval with a headline series of 28 days and a control series.
  const snapshot = {
    type: "snapshot",
    sub: "evals-1",
    seq: "12",
    body: {
      items: [
        {
          id: "ACME/legion-phase-time",
          declared_charts: 0,
          definition: { slug: "legion-phase-time", answer: "Most hours go to implementing." },
          series: [
            series("implementer", "headline", [], []),
            series("planner", "headline", [], []),
          ],
          verdict: null,
        },
        {
          id: "ACME/pr-size",
          declared_charts: 1,
          definition: { slug: "pr-size", answer: "" },
          series: [series("lines", "headline", days, days), series("files", "control", [], [])],
          verdict: { met: true },
        },
      ],
      total: 2,
      limit: 50,
      offset: 0,
    },
  };
  const frames: PayloadFrame[] = [
    {
      kind: "legion-read",
      view: "legion-read",
      sub: "legion-read-1",
      text: JSON.stringify({ type: "snapshot", sub: "legion-read-1", body: { read_at: null } }),
    },
    { kind: "evals", view: "evals.experiment", sub: "evals-1", text: JSON.stringify(snapshot) },
    {
      kind: "items",
      view: "items.rows",
      sub: "items-1",
      text: JSON.stringify({
        type: "snapshot",
        sub: "items-1",
        body: { items: [{ id: "build" }] },
      }),
    },
  ];
  const head = "case=84d-compare rate=stated";

  test("each frame, and each eval item of an evals frame by its slug with its text", () => {
    const split = splitPayload(frames);
    expect(split.map(({ kind, view, sub, text }) => ({ kind, view, sub, text }))).toEqual(frames);
    expect(split[1]?.items).toEqual(
      snapshot.body.items.map((item) => ({
        slug: item.definition.slug,
        text: JSON.stringify(item),
      }))
    );
    // Only an evals frame is split by item and member.
    for (const place of [0, 2]) {
      expect(split[place]?.items).toEqual([]);
      expect(split[place]?.members).toEqual([]);
    }
  });

  test("each member's rest is the frame with the member dropped from every item", () => {
    type Fields = Record<string, unknown>;
    const without = (drop: (item: Fields) => void) => {
      const copy = structuredClone(snapshot) as unknown as { body: { items: Fields[] } };
      for (const item of copy.body.items) drop(item);
      return JSON.stringify(copy);
    };
    const inSeries = (drop: (one: Fields) => void) =>
      without((item) => {
        for (const one of item.series as Fields[]) drop(one);
      });
    const named = ["days", "compare_days", "window", "compare", "change"];
    const expected: [string, string | null, string][] = [
      ...["id", "declared_charts", "definition", "series", "verdict"].map(
        (key): [string, null, string] => [
          key,
          null,
          without((item) => {
            delete item[key];
          }),
        ]
      ),
      ...named.map((key): [string, null, string] => [
        `series.${key}`,
        null,
        inSeries((one) => {
          delete one[key];
        }),
      ]),
      [
        "series.rest",
        null,
        inSeries((one) => {
          for (const key of Object.keys(one)) if (!named.includes(key)) delete one[key];
        }),
      ],
      ...["days", "compare_days"].flatMap((key) =>
        ["headline", "control"].map((role): [string, string, string] => [
          `series.${key}`,
          role,
          inSeries((one) => {
            if (one.role === role) delete one[key];
          }),
        ])
      ),
    ];
    expect(splitPayload(frames)[1]?.members).toEqual(
      expected.map(([member, role, rest]) => ({ member, role, rest }))
    );
  });

  test("one call measures every text the split counts, each distinct text once", () => {
    const split = splitPayload(frames);
    const [read = "", evals = "", items = ""] = frames.map((one) => one.text);
    const texts = payloadTexts(split);
    expect(texts).toEqual([
      read,
      evals,
      ...(split[1]?.items ?? []).map((item) => item.text),
      ...(split[1]?.members ?? []).map((one) => one.rest),
      items,
    ]);
    const calls: string[][] = [];
    const measure: MeasureWire = (asked) => {
      calls.push([...asked]);
      return asked.map((text, place) => ({
        raw: Buffer.byteLength(text),
        wire: place + 1,
        deflate6: place,
      }));
    };
    // paint.ts measures each frame it heard beside the split's texts, so a frame's text is given
    // twice and measured once.
    const bytesOf = wireOf(measure, [read, evals, items, ...texts]);
    expect(calls).toHaveLength(1);
    const [asked = []] = calls;
    expect(new Set(asked).size).toBe(asked.length);
    expect(asked.toSorted()).toEqual([...new Set(texts)].toSorted());
    expect(bytesOf(evals)).toEqual({
      raw: Buffer.byteLength(evals),
      wire: asked.indexOf(evals) + 1,
      deflate6: asked.indexOf(evals),
    });
    expect(() => bytesOf("{}")).toThrow("was not measured on the wire");
  });

  test("one line for each frame, eval item and member, then the total, at the sizes measured", () => {
    const split = splitPayload(frames);
    const [read, evals, items] = split;
    const pr = evals?.items[1];
    const headlineDays = evals?.members.find(
      (one) => one.member === "series.days" && one.role === "headline"
    );
    // Fixed sizes, as an injected measure answers them: the frames', the pr-size item's and the
    // frame's without its headline series' days by hand, every other text's 1 byte.
    const fixed = new Map<string, WireBytes>([
      [read?.text ?? "", { raw: 66, wire: 60, deflate6: 59 }],
      [evals?.text ?? "", { raw: 4200, wire: 900, deflate6: 700 }],
      [items?.text ?? "", { raw: 61, wire: 55, deflate6: 54 }],
      [pr?.text ?? "", { raw: 3000, wire: 640, deflate6: 500 }],
      [headlineDays?.rest ?? "", { raw: 2600, wire: 520, deflate6: 400 }],
    ]);
    const lines = payloadSplitLines(
      head,
      split,
      (text) => fixed.get(text) ?? { raw: 1, wire: 1, deflate6: 1 }
    );
    expect(lines).toHaveLength(3 + 2 + 15 + 1);
    expect(lines[0]).toBe(
      `tab payload split frame ${head} frame=1 kind=legion-read view=legion-read sub=legion-read-1 ` +
        "raw_bytes=66 wire_l1_bytes=60 deflate_l6_bytes=59 items=0"
    );
    expect(lines).toContain(
      `tab payload split item ${head} frame=2 kind=evals view=evals.experiment sub=evals-1 ` +
        "slug=pr-size raw_bytes=3000 wire_l1_bytes=640 deflate_l6_bytes=500"
    );
    expect(lines).toContain(
      `tab payload split member ${head} frame=2 kind=evals view=evals.experiment sub=evals-1 ` +
        "member=series.days role=headline raw_bytes=1600 wire_l1_bytes=900 " +
        "wire_l1_bytes_without=520 wire_l1_bytes_saved=380"
    );
    expect(lines.at(-1)).toBe(
      `tab payload split total ${head} frames=3 raw_bytes=4327 wire_l1_bytes=1015 deflate_l6_bytes=813`
    );
  });
});

describe("the first payload's views", () => {
  const layout = (query: string): View => ({ kind: "evals-layout", query });

  test("a view is of the class its kind and its query give it", () => {
    const cases: [View, string][] = [
      [{ kind: "evals", query: "kind=delivery&limit=200" }, "evals"],
      [{ kind: "evals", query: "kind=delivery&author=alice" }, "narrowed"],
      [{ kind: "evals-layout", query: "kind=legion&limit=200" }, "evals-layout"],
      [{ kind: "items", slug: "pr-ci", query: "sort=median" }, "items"],
      [{ kind: "items", slug: "pr-size" }, "other-items"],
      [{ kind: "legion-read" }, "legion-read"],
      [{ kind: "inbox" }, "other"],
    ];
    expect(cases.map(([view]) => classOf(view))).toEqual(cases.map(([, kind]) => kind));
  });

  test("a layout view's snapshot counts in the first payload's budget, beside the evals views'", () => {
    expect(BUDGETED).toEqual(["evals", "evals-layout", "items", "legion-read"]);
    // A narrowed evals view, and the views no class names, stay outside it.
    expect(BUDGETED).not.toContain("narrowed");
    expect(BUDGETED).not.toContain("other-items");
    expect(BUDGETED).not.toContain("other");
  });

  test("a view is named in the split by its class and its eval kind, none for a layout view's", () => {
    expect(nameOf({ kind: "evals", query: "kind=experiment&offset=200" })).toBe(
      "evals.experiment@200"
    );
    expect(nameOf({ kind: "evals", query: "author=alice" })).toBe("narrowed.all");
    expect(nameOf({ kind: "items", slug: "pr-ci", query: "sort=median" })).toBe("items.median");
    expect(nameOf({ kind: "legion-read" })).toBe("legion-read");
    // The split's timings are the evals views' alone: a layout view is named in the payload
    // split only (payloadViewOf).
    expect(nameOf(layout("kind=legion"))).toBeNull();
  });

  test("a frame of the payload goes by its view's name, a layout view's by its eval kind", () => {
    expect(payloadViewOf({ kind: "evals", query: "kind=ci" })).toBe("evals.ci");
    expect(payloadViewOf({ kind: "items", slug: "pr-ci", query: "sort=rows" })).toBe("items.rows");
    expect(payloadViewOf({ kind: "legion-read" })).toBe("legion-read");
    expect(payloadViewOf(layout("kind=legion&limit=200&card=legion-work-time"))).toBe(
      "evals-layout.legion"
    );
    expect(payloadViewOf(layout("kind=experiment&limit=200"))).toBe("evals-layout.experiment");
    expect(payloadViewOf(layout("kind=experiment&limit=200&offset=200"))).toBe(
      "evals-layout.experiment@200"
    );
    expect(payloadViewOf(layout("limit=200"))).toBe("evals-layout.all");
  });

  test("a layout frame's frame line names its eval kind, as an evals frame's does", () => {
    const views: [string, View][] = [
      ["evals-1", { kind: "evals", query: "kind=legion&limit=200" }],
      ["layout-1", layout("kind=legion&limit=200&card=legion-work-time")],
      ["layout-2", layout("kind=experiment&limit=200")],
    ];
    const text = (sub: string) =>
      JSON.stringify({
        type: "snapshot",
        sub,
        body: { items: [], total: 0, limit: 200, offset: 0 },
      });
    const frames: PayloadFrame[] = views.map(([sub, view]) => ({
      kind: classOf(view),
      view: payloadViewOf(view),
      sub,
      text: text(sub),
    }));
    expect(frames.map((frame) => frame.kind)).toEqual(["evals", "evals-layout", "evals-layout"]);
    const lines = payloadSplitLines(
      "case=84d-compare rate=stated",
      splitPayload(frames),
      (one) => ({ raw: Buffer.byteLength(one), wire: 7, deflate6: 6 })
    );
    const frameLines = lines.filter((line) => line.startsWith("tab payload split frame "));
    expect(frameLines.map((line) => line.split(" ").slice(6, 10).join(" "))).toEqual([
      "frame=1 kind=evals view=evals.legion sub=evals-1",
      "frame=2 kind=evals-layout view=evals-layout.legion sub=layout-1",
      "frame=3 kind=evals-layout view=evals-layout.experiment sub=layout-2",
    ]);
    // A layout frame is split by frame alone: no item and no member line.
    expect(
      lines.filter((line) => line.includes("kind=evals-layout") && !line.includes(" frame "))
    ).toEqual([]);
    expect(lines.at(-1)).toContain("frames=3 ");
  });
});

/** A source map's mappings from each line's segments, each [generated column, source, line,
 *  column, name] from 0 (the generated column alone for a segment of no source), in the Source Map
 *  Revision 3 Proposal's Base64 VLQ: each field the change from the segment before's, the
 *  generated column's from the line's start. */
function mappingsOf(lines: readonly (readonly (readonly number[])[])[]): string {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
  const vlq = (field: number) => {
    let value = field < 0 ? -field * 2 + 1 : field * 2;
    let out = "";
    do {
      const digit = value % 32;
      value = Math.floor(value / 32);
      out += alphabet[value > 0 ? digit + 32 : digit];
    } while (value > 0);
    return out;
  };
  const before = [0, 0, 0, 0, 0];
  return lines
    .map((segments) => {
      before[0] = 0;
      return segments
        .map((segment) =>
          segment
            .map((field, place) => {
              const change = field - (before[place] ?? 0);
              before[place] = field;
              return vlq(change);
            })
            .join("")
        )
        .join(",");
    })
    .join(";");
}

describe("the first paint's CPU profile", () => {
  const SCRIPT = "http://127.0.0.1:58111/assets/index-abc.js";
  /** A frame of a chunk where V8 places a function, at `column` on its first line. */
  const frameAt = (functionName: string, column: number, url = SCRIPT): CallFrame => ({
    functionName,
    scriptId: "12",
    url,
    lineNumber: 0,
    columnNumber: column,
  });
  /** A frame of no script: one of V8's states, or a function of Chromium's own. */
  const noScript = (functionName: string): CallFrame => ({
    functionName,
    scriptId: "0",
    url: "",
    lineNumber: -1,
    columnNumber: -1,
  });

  test("V8's profile through the DevTools protocol, sampled every 100 µs, read once stopped", async () => {
    const sent: [string, unknown][] = [];
    const profile: CpuProfile = { nodes: [], startTime: 0, endTime: 0 };
    const session: CDPSession = {
      send: async (method, params) => {
        sent.push([method, params]);
        return method === "Profiler.stop" ? { profile } : {};
      },
    };
    const context = { newCDPSession: async () => session } as unknown as BrowserContext;
    expect(await startProfile(context, {} as Page)).toBe(session);
    expect(await stopProfile(session)).toBe(profile);
    expect(PROFILE_INTERVAL_US).toBe(100);
    expect(sent).toEqual([
      ["Profiler.enable", undefined],
      ["Profiler.setSamplingInterval", { interval: 100 }],
      ["Profiler.start", undefined],
      ["Profiler.stop", undefined],
      ["Profiler.disable", undefined],
    ]);
    const refused = {
      newCDPSession: async () => {
        throw new Error("Target closed");
      },
    } as unknown as BrowserContext;
    expect(await startProfile(refused, {} as Page)).toBeNull();
  });

  // A chunk as a build minifies it: renderWithHooks, recursive, renamed `s`; useEvalsView, an arrow
  // function, renamed `l`; a class renamed `u` whose method the build did not rename; and an
  // anonymous arrow function. Its map points each segment into one of two sources.
  const code =
    "function s(e){return e>0?s(e-1):0}var l=e=>{return e},u=class{foldDays(r){return[1].map(n=>n+r)}};";
  const at = (text: string) => code.indexOf(text);
  const map = {
    version: 3,
    sources: ["src/hooks.ts", "src/folder.ts"],
    names: ["renderWithHooks", "useEvalsView", "n", "Folder", "k"],
    mappings: mappingsOf([
      [
        [0, 0, 0, 7],
        [at("s(e)"), 0, 0, 16, 0],
        [at("s(e-1)"), 0, 2, 20, 0],
        [at("var"), 0, 5, 0],
        [at("l="), 0, 5, 6, 1],
        // The parameter, which the map names too.
        [at("e=>"), 0, 5, 22, 2],
        [at("u="), 1, 0, 6, 3],
        [at("foldDays"), 1, 1, 2],
        [at("n=>"), 1, 2, 26, 4],
        // The last `;`, which points into no source.
        [code.length - 1],
      ],
    ]),
  };

  test("a map's mappings are the Base64 VLQ the Revision 3 Proposal writes", () => {
    // As @jridgewell/sourcemap-codec's encode writes the same segments.
    expect(map.mappings).toBe("AAAO,SAASA,gBAEIA,SAGpB,IAAMC,EAAgBC,cCLhBC,QACJ,0BACwBC,S");
  });

  test("a frame lies at its function's line in its source, named as its source names it where the build renamed it", () => {
    const lookup = sourceMapLookup(map, code, (source) => `named:${source}`);
    // V8 places a function declaration at its `(`, after the name the map gives the source's.
    expect(lookup(frameAt("s", at("(e){")))).toEqual({
      file: "named:src/hooks.ts",
      line: 1,
      name: "renderWithHooks",
    });
    // And an arrow function at its parameter, whose own name in the map is not the function's.
    expect(lookup(frameAt("l", at("e=>")))).toEqual({
      file: "named:src/hooks.ts",
      line: 6,
      name: "useEvalsView",
    });
    // A method the build did not rename keeps V8's name, and an anonymous function has none.
    expect(lookup(frameAt("foldDays", at("(r)")))).toEqual({
      file: "named:src/folder.ts",
      line: 2,
      name: null,
    });
    expect(lookup(frameAt("", at("n=>")))).toEqual({
      file: "named:src/folder.ts",
      line: 3,
      name: null,
    });
    // A segment of no source, a line the map has none of and a function of no script are unmapped.
    expect(lookup(frameAt("", code.length - 1))).toBeNull();
    expect(lookup({ ...frameAt("s", at("(e){")), lineNumber: 1 })).toBeNull();
    expect(lookup(noScript("(program)"))).toBeNull();
  });

  test("a source file is named from its package on, else below the repository's root", () => {
    expect(
      sourceFileName(
        "/repo/node_modules/.bun/react-dom@19.2.8+0f58469d5b3bd39f/node_modules/react-dom/cjs/react-dom-client.production.js",
        "/repo"
      )
    ).toBe("react-dom/cjs/react-dom-client.production.js");
    expect(sourceFileName("/repo/packages/dispatch/web/src/features/evals/Tab.tsx", "/repo")).toBe(
      "packages/dispatch/web/src/features/evals/Tab.tsx"
    );
    expect(sourceFileName("/elsewhere/src/one.ts", "/repo")).toBe("/elsewhere/src/one.ts");
  });

  test("the served app's maps, moved beside it, place a chunk's frames in its sources", () => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-maps-"));
    try {
      const root = join(dir, "repo");
      const dist = join(root, "packages/dispatch/web/dist");
      const maps = join(dir, "maps");
      mkdirSync(join(dist, "assets"), { recursive: true });
      mkdirSync(join(maps, "assets"), { recursive: true });
      writeFileSync(join(dist, "assets/index-abc.js"), code);
      // The sources as the build writes them, from the chunk's directory in the dist.
      writeFileSync(
        join(maps, "assets/index-abc.js.map"),
        JSON.stringify({
          ...map,
          sources: [
            "../../src/hooks.ts",
            "../../../../../node_modules/.bun/folder@1.0.0/node_modules/folder/index.js",
          ],
        })
      );
      const lookup = sourceMapsOf(dist, maps, root);
      expect(lookup(frameAt("s", at("(e){")))).toEqual({
        file: "packages/dispatch/web/src/hooks.ts",
        line: 1,
        name: "renderWithHooks",
      });
      expect(lookup(frameAt("", at("n=>")))).toEqual({
        file: "folder/index.js",
        line: 3,
        name: null,
      });
      // A chunk with no map, a script not loaded over HTTP and a function of no script.
      expect(lookup(frameAt("s", 10, "http://127.0.0.1:58111/assets/other.js"))).toBeNull();
      expect(lookup(frameAt("s", 10, "__playwright_evaluation_script__"))).toBeNull();
      expect(lookup(noScript("parse"))).toBeNull();
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  // The page's chunk: a component (renamed `Ek`) under which React's renderWithHooks (renamed `s`)
  // recurs once and calls beginWork, which the build did not rename; a function no map covers; and
  // V8's states. Times are in microseconds of the profile's clock.
  const places = new Map<number, SourcePlace>([
    [100, { file: "packages/dispatch/web/src/features/evals/Tab.tsx", line: 12, name: "EvalsTab" }],
    [
      200,
      { file: "react-dom/cjs/react-dom-client.production.js", line: 4000, name: "renderWithHooks" },
    ],
    [300, { file: "react-dom/cjs/react-dom-client.production.js", line: 5000, name: null }],
  ]);
  const lookup: SourceLookup = (frame) =>
    frame.url === SCRIPT ? (places.get(frame.columnNumber) ?? null) : null;
  const profile: CpuProfile = {
    nodes: [
      { id: 1, callFrame: noScript("(root)"), children: [2, 3, 4, 5, 9] },
      { id: 2, callFrame: noScript("(program)") },
      { id: 3, callFrame: noScript("(idle)") },
      { id: 4, callFrame: noScript("(garbage collector)") },
      { id: 5, callFrame: frameAt("Ek", 100), children: [6] },
      { id: 6, callFrame: frameAt("s", 200), children: [7] },
      { id: 7, callFrame: frameAt("s", 200), children: [8] },
      { id: 8, callFrame: frameAt("beginWork", 300) },
      { id: 9, callFrame: frameAt("x", 999) },
    ],
    startTime: 1_000_000,
    endTime: 1_012_000,
    // Taken at 1_000_100 (before the window), 1_000_500 (at its start), 1_001_500, 1_003_500,
    // 1_004_000, 1_005_500, 1_006_500, 1_009_000 (held past its end) and 1_011_000 (after it).
    samples: [2, 8, 7, 5, 9, 4, 3, 2, 8],
    timeDeltas: [100, 400, 1000, 2000, 500, 1500, 1000, 2500, 2000],
  };
  const FROM = 1_000_500;
  const TO = 1_010_500;
  const REACT = "react-dom/cjs/react-dom-client.production.js";
  const TAB = "packages/dispatch/web/src/features/evals/Tab.tsx";

  test("the window's samples by function and by file: self time, total time with a recursion counted once, and an unmapped function", () => {
    expect(profileOf(profile, FROM, TO, lookup)).toEqual({
      // Seven samples within the window, each held to the next; the last cut at the window's end.
      samples: 7,
      sampledMs: 10,
      idleMs: 2.5,
      programMs: 1.5,
      gcMs: 1,
      unmappedMs: 1.5,
      startMs: -0.5,
      endMs: 11.5,
      functions: [
        // Its own 2 ms, and beginWork's 1 ms beneath it once, though it is twice on that stack.
        { fn: "renderWithHooks", src: `${REACT}:4000`, file: REACT, selfMs: 2, totalMs: 3 },
        {
          fn: "x",
          src: "assets/index-abc.js:1:1000",
          file: "assets/index-abc.js",
          selfMs: 1.5,
          totalMs: 1.5,
        },
        { fn: "beginWork", src: `${REACT}:5000`, file: REACT, selfMs: 1, totalMs: 1 },
        { fn: "EvalsTab", src: `${TAB}:12`, file: TAB, selfMs: 0.5, totalMs: 3.5 },
      ],
      files: [
        { file: REACT, selfMs: 3, totalMs: 3 },
        { file: "assets/index-abc.js", selfMs: 1.5, totalMs: 1.5 },
        { file: TAB, selfMs: 0.5, totalMs: 3.5 },
      ],
    });
  });

  test("the lines: each function, each file, each app function, and the total", () => {
    const head = "case=84d-compare rate=stated";
    expect(profileLines(head, profileOf(profile, FROM, TO, lookup), 10)).toEqual([
      `tab paint profile ${head} kind=fn rank=1 self_ms=2.0 total_ms=3.0 fn="renderWithHooks" src=${REACT}:4000`,
      `tab paint profile ${head} kind=fn rank=2 self_ms=1.5 total_ms=1.5 fn="x" src=assets/index-abc.js:1:1000`,
      `tab paint profile ${head} kind=fn rank=3 self_ms=1.0 total_ms=1.0 fn="beginWork" src=${REACT}:5000`,
      `tab paint profile ${head} kind=fn rank=4 self_ms=0.5 total_ms=3.5 fn="EvalsTab" src=${TAB}:12`,
      `tab paint profile ${head} kind=file rank=1 self_ms=3.0 total_ms=3.0 file=${REACT}`,
      `tab paint profile ${head} kind=file rank=2 self_ms=1.5 total_ms=1.5 file=assets/index-abc.js`,
      `tab paint profile ${head} kind=file rank=3 self_ms=0.5 total_ms=3.5 file=${TAB}`,
      // The app's own function alone, with the time of React's work beneath it.
      `tab paint profile ${head} kind=app_total rank=1 total_ms=3.5 self_ms=0.5 fn="EvalsTab" src=${TAB}:12`,
      `tab paint profile ${head} kind=total sampled_ms=10.0 idle_ms=2.5 program_ms=1.5 gc_ms=1.0 samples=7 ` +
        "interval_us=100 until_ms=10.0 profile_from_ms=-0.5 profile_to_ms=11.5 unmapped_ms=1.5",
    ]);
    expect(profileLines(head, null, null)).toEqual([
      `tab paint profile ${head} kind=total sampled_ms=none idle_ms=none program_ms=none gc_ms=none samples=none ` +
        "interval_us=100 until_ms=none profile_from_ms=none profile_to_ms=none unmapped_ms=none",
    ]);
  });

  test("the lines name the 40 functions and the 30 files of most self time", () => {
    // 45 functions, each in a chunk of its own, each sampled once for 1 ms.
    const many: CpuProfile = {
      nodes: [
        { id: 1, callFrame: noScript("(root)"), children: [...Array(45).keys()].map((n) => n + 2) },
        ...[...Array(45).keys()].map((n) => ({
          id: n + 2,
          callFrame: frameAt(`f${n}`, 0, `http://127.0.0.1:58111/assets/c${n}.js`),
        })),
      ],
      startTime: 0,
      endTime: 45_000,
      samples: [...Array(45).keys()].map((n) => n + 2),
      timeDeltas: [...Array(45).keys()].map((n) => (n === 0 ? 0 : 1000)),
    };
    const lines = profileLines(
      "case=28d rate=stated",
      profileOf(many, 0, 45_000, () => null),
      45
    );
    expect(lines.filter((line) => line.includes(" kind=fn "))).toHaveLength(40);
    expect(lines.filter((line) => line.includes(" kind=file "))).toHaveLength(30);
    expect(lines.at(-1)).toContain(" sampled_ms=45.0 ");
  });

  // The first paint of a page whose navigation started at 2_000_000 in the profile's clock and
  // painted 10 ms later: the app's component EvalsTab, under which React's renderWithHooks calls
  // the app's hook useEvalsViews, which calls another package's parse; a function no map covers;
  // and V8's states.
  const PAINT_ORIGIN = 2_000_000;
  const HOOK = "packages/dispatch/web/src/features/evals/useEvalsViews.ts";
  const OTHER = "packages/proof-editor/src/lib.ts";
  const paintPlaces = new Map<number, SourcePlace>([
    [100, { file: TAB, line: 12, name: "EvalsTab" }],
    [200, { file: REACT, line: 4000, name: "renderWithHooks" }],
    [300, { file: HOOK, line: 40, name: "useEvalsViews" }],
    [400, { file: OTHER, line: 7, name: "parse" }],
  ]);
  const paintLookup: SourceLookup = (frame) =>
    frame.url === SCRIPT ? (paintPlaces.get(frame.columnNumber) ?? null) : null;
  const paint: CpuProfile = {
    nodes: [
      { id: 1, callFrame: noScript("(root)"), children: [2, 3, 4, 5, 9] },
      { id: 2, callFrame: noScript("(program)") },
      { id: 3, callFrame: noScript("(idle)") },
      { id: 4, callFrame: noScript("(garbage collector)") },
      { id: 5, callFrame: frameAt("Ek", 100), children: [6] },
      { id: 6, callFrame: frameAt("s", 200), children: [7] },
      { id: 7, callFrame: frameAt("Wv", 300), children: [8] },
      { id: 8, callFrame: frameAt("p", 400) },
      { id: 9, callFrame: frameAt("x", 999) },
    ],
    startTime: PAINT_ORIGIN,
    endTime: 2_012_000,
    // Taken at 0, 1, 2 (idle, held to 3.5, past the first cut), 3.5, 5, 6, 7, 8, 9 (held past the
    // paint at 10) and 11 ms (after it).
    samples: [2, 7, 3, 8, 5, 6, 9, 4, 7, 2],
    timeDeltas: [0, 1000, 1000, 1500, 1500, 1000, 1000, 1000, 1000, 2000],
  };
  // Given out of order, and one frame arriving after the paint, which cuts nothing.
  const arrivals = [
    { view: "evals.delivery", at: 6 },
    { view: "legion-read", at: 3 },
    { view: "evals.legion", at: 12 },
  ];

  test("the app's own functions, the most total time first, with their self time", () => {
    expect(APP_SOURCE).toBe("packages/dispatch/web/src/");
    const whole = profileOf(paint, PAINT_ORIGIN, PAINT_ORIGIN + 10_000, paintLookup);
    // React's function, another package's and one no map covers are not the app's.
    expect(appFunctions(whole)).toEqual([
      { fn: "EvalsTab", src: `${TAB}:12`, file: TAB, selfMs: 1, totalMs: 5.5 },
      { fn: "useEvalsViews", src: `${HOOK}:40`, file: HOOK, selfMs: 2, totalMs: 3.5 },
    ]);
    // The window's own order, by self time, is left as it was.
    expect(whole.functions.map((one) => one.fn)).toEqual([
      "useEvalsViews",
      "parse",
      "EvalsTab",
      "renderWithHooks",
      "x",
    ]);
  });

  test("the first paint cut at each frame's arrival: boot, then after each frame to the next or the paint", () => {
    const spans = profileSpans(paint, PAINT_ORIGIN, 10, arrivals, paintLookup);
    expect(
      spans.map((one) => [
        one.after,
        one.fromMs,
        one.toMs,
        one.window.sampledMs,
        one.window.samples,
      ])
    ).toEqual([
      // The idle sample at 2 ms counts to the cut at 3 alone.
      ["boot", 0, 3, 3, 3],
      ["legion-read", 3, 6, 2.5, 2],
      // The sample at 9 ms counts to the paint at 10 alone.
      ["evals.delivery", 6, 10, 4, 4],
    ]);
    // The spans sum to the paint's samples but for the idle sample's part past the cut.
    const whole = profileOf(paint, PAINT_ORIGIN, PAINT_ORIGIN + 10_000, paintLookup);
    expect(whole.sampledMs).toBe(10);
    expect(spans.reduce((n, one) => n + one.window.sampledMs, 0)).toBe(9.5);
    expect(spans.reduce((n, one) => n + one.window.samples, 0)).toBe(whole.samples);
    // With no arrival before the paint, one span from the navigation to the paint.
    expect(
      profileSpans(paint, PAINT_ORIGIN, 10, [{ view: "evals.ci", at: 10 }], paintLookup).map(
        (one) => [one.after, one.fromMs, one.toMs, one.window.sampledMs]
      )
    ).toEqual([["boot", 0, 10, 10]]);
  });

  test("the tab's mount cuts the first paint too, its span named after it", () => {
    // The tab's column mounted at 5 ms, between the legion-read frame's arrival and the delivery
    // view's (paint.ts's split).
    const spans = profileSpans(
      paint,
      PAINT_ORIGIN,
      10,
      [...arrivals, { view: "tab_mounted", at: 5 }],
      paintLookup
    );
    expect(spans.map((one) => [one.after, one.fromMs, one.toMs])).toEqual([
      ["boot", 0, 3],
      ["legion-read", 3, 5],
      ["tab_mounted", 5, 6],
      ["evals.delivery", 6, 10],
    ]);
    expect(profileSpanLines("case=28d rate=stated", spans)).toContain(
      "tab paint profile case=28d rate=stated kind=window after=tab_mounted from_ms=5.0 to_ms=6.0 " +
        "sampled_ms=1.0 idle_ms=0.0 program_ms=0.0 gc_ms=0.0"
    );
  });

  test("each span's line, its files of most self time and its app functions of most total time", () => {
    const head = "case=84d-compare rate=stated";
    const at = `tab paint profile ${head}`;
    expect(
      profileSpanLines(head, profileSpans(paint, PAINT_ORIGIN, 10, arrivals, paintLookup))
    ).toEqual([
      `${at} kind=window after=boot from_ms=0.0 to_ms=3.0 sampled_ms=3.0 idle_ms=1.0 program_ms=1.0 gc_ms=0.0`,
      // A file with no self time in the span is left out.
      `${at} kind=window_file after=boot rank=1 self_ms=1.0 file=${HOOK}`,
      // Of equal total time, the more self time first.
      `${at} kind=window_app after=boot rank=1 total_ms=1.0 self_ms=1.0 fn="useEvalsViews" src=${HOOK}:40`,
      `${at} kind=window_app after=boot rank=2 total_ms=1.0 self_ms=0.0 fn="EvalsTab" src=${TAB}:12`,
      `${at} kind=window after=legion-read from_ms=3.0 to_ms=6.0 sampled_ms=2.5 idle_ms=0.0 program_ms=0.0 gc_ms=0.0`,
      `${at} kind=window_file after=legion-read rank=1 self_ms=1.5 file=${OTHER}`,
      `${at} kind=window_file after=legion-read rank=2 self_ms=1.0 file=${TAB}`,
      `${at} kind=window_app after=legion-read rank=1 total_ms=2.5 self_ms=1.0 fn="EvalsTab" src=${TAB}:12`,
      `${at} kind=window_app after=legion-read rank=2 total_ms=1.5 self_ms=0.0 fn="useEvalsViews" src=${HOOK}:40`,
      `${at} kind=window after=evals.delivery from_ms=6.0 to_ms=10.0 sampled_ms=4.0 idle_ms=0.0 program_ms=0.0 gc_ms=1.0`,
      `${at} kind=window_file after=evals.delivery rank=1 self_ms=1.0 file=${REACT}`,
      `${at} kind=window_file after=evals.delivery rank=2 self_ms=1.0 file=assets/index-abc.js`,
      `${at} kind=window_file after=evals.delivery rank=3 self_ms=1.0 file=${HOOK}`,
      `${at} kind=window_app after=evals.delivery rank=1 total_ms=2.0 self_ms=0.0 fn="EvalsTab" src=${TAB}:12`,
      `${at} kind=window_app after=evals.delivery rank=2 total_ms=1.0 self_ms=1.0 fn="useEvalsViews" src=${HOOK}:40`,
    ]);
  });

  test("the lines name the 30 app functions of most total time, and each span its 8 files and 8 app functions", () => {
    // 45 of the app's functions, each in a file of its own, each sampled once for 1 ms.
    const many: CpuProfile = {
      nodes: [
        { id: 1, callFrame: noScript("(root)"), children: [...Array(45).keys()].map((n) => n + 2) },
        ...[...Array(45).keys()].map((n) => ({ id: n + 2, callFrame: frameAt(`f${n}`, n) })),
      ],
      startTime: 0,
      endTime: 45_000,
      samples: [...Array(45).keys()].map((n) => n + 2),
      timeDeltas: [...Array(45).keys()].map((n) => (n === 0 ? 0 : 1000)),
    };
    const app: SourceLookup = (frame) => ({
      file: `${APP_SOURCE}f${frame.columnNumber}.ts`,
      line: 1,
      name: null,
    });
    const lines = profileLines("case=28d rate=stated", profileOf(many, 0, 45_000, app), 45);
    expect(lines.filter((line) => line.includes(" kind=app_total "))).toHaveLength(30);
    const spanLines = profileSpanLines(
      "case=28d rate=stated",
      profileSpans(many, 0, 45, [{ view: "legion-read", at: 40 }], app)
    );
    expect(spanLines.filter((line) => line.includes(" kind=window "))).toHaveLength(2);
    expect(spanLines.filter((line) => line.includes(" kind=window_file after=boot "))).toHaveLength(
      8
    );
    expect(spanLines.filter((line) => line.includes(" kind=window_app after=boot "))).toHaveLength(
      8
    );
    expect(
      spanLines.filter((line) => line.includes(" kind=window_app after=legion-read "))
    ).toHaveLength(5);
  });
});

describe("dbTopLines", () => {
  const head = "case=84d-author rate=stated";
  const statement = (queryid: string, ms: number, calls: number, query = `select ${queryid}`) => ({
    queryid,
    query,
    calls,
    ms,
  });

  test("the three statements of most time, ties by more calls and then by queryid, each with its share", () => {
    const rows: Counted[] = [
      statement("1", 20, 1),
      statement("7", 20, 5),
      statement("-5", 30, 2),
      statement("3", 20, 5),
    ];
    const total = rows.reduce((n, one) => n + one.ms, 0);
    const lines = dbTopLines(head, "first_paint", rows, total);
    expect(lines).toEqual([
      `tab paint db_top ${head} kind=first_paint rank=1 ms=30.0 calls=2 share=0.333 queryid=-5 query="select -5"`,
      `tab paint db_top ${head} kind=first_paint rank=2 ms=20.0 calls=5 share=0.222 queryid=3 query="select 3"`,
      `tab paint db_top ${head} kind=first_paint rank=3 ms=20.0 calls=5 share=0.222 queryid=7 query="select 7"`,
    ]);
  });

  test("fewer than three statements give as many lines, none give none, and a total unread or 0 gives no share", () => {
    expect(dbTopLines(head, "narrowed", [statement("9", 4, 1), statement("8", 6, 3)], 10)).toEqual([
      `tab paint db_top ${head} kind=narrowed rank=1 ms=6.0 calls=3 share=0.600 queryid=8 query="select 8"`,
      `tab paint db_top ${head} kind=narrowed rank=2 ms=4.0 calls=1 share=0.400 queryid=9 query="select 9"`,
    ]);
    expect(dbTopLines(head, "narrowed", [], null)).toEqual([]);
    expect(dbTopLines(head, "narrowed", [statement("9", 0, 1)], 0)).toEqual([
      `tab paint db_top ${head} kind=narrowed rank=1 ms=0.0 calls=1 share=none queryid=9 query="select 9"`,
    ]);
    expect(dbTopLines(head, "narrowed", [statement("9", 2, 1)], null)[0]).toContain(" share=none ");
  });

  test("a statement's text, its whitespace collapsed to one space, cut at 200 characters, a JSON string", () => {
    const long = `\n  select "day",\n\t\tcount(*)  from eval_days where ${"x".repeat(300)}`;
    const [line = ""] = dbTopLines(head, "first_paint", [statement("4", 1, 1, long)], 1);
    const text = `select "day", count(*) from eval_days where ${"x".repeat(300)}`.slice(0, 200);
    expect(text).toHaveLength(200);
    expect(line).toBe(
      `tab paint db_top ${head} kind=first_paint rank=1 ms=1.0 calls=1 share=1.000 queryid=4 query=${JSON.stringify(text)}`
    );
    expect(line).toContain('query="select \\"day\\", count(*) from');
  });
});

describe("the server's recomputes within the first paint", () => {
  /** The navigation's start, milliseconds since the epoch; the first paint 300 ms after it. */
  const START = 1_764_400_000_000;
  const PAINT = 300;
  /** A debug line in slog's text form, as the server writes it. */
  const logLine = (msg: string, attrs: Record<string, string | number | boolean>) =>
    `time=2026-11-29T18:00:00.000Z level=DEBUG msg=${JSON.stringify(msg)} ${Object.entries(attrs)
      .map(([key, value]) => `${key}=${value === "" ? '""' : value}`)
      .join(" ")}`;
  /** A recompute's line (delivery_live_hub_worker.go's recomputeTrace.log) of a view that began
   *  `at` ms after the navigation (null: no moment, 0 in the line). */
  const recompute = (
    view: string,
    cause: string,
    at: number | null,
    readMs: number,
    more: { kind?: string; narrowed?: boolean; slug?: string; sort?: string; sent?: number } = {}
  ) =>
    logLine(LOGGED.recompute, {
      view,
      evals_kind: more.kind ?? "",
      offset: "",
      narrowed: more.narrowed ?? false,
      slug: more.slug ?? "",
      sort: more.sort ?? "",
      preset: 84,
      lane: "evals",
      cause,
      seq: 12,
      sent: more.sent ?? 1,
      failed: false,
      began_unix_us: at === null ? 0 : (START + at) * 1000,
      head_ms: 0.5,
      read_ms: readMs,
      ended_unix_us: at === null ? 0 : (START + at + readMs) * 1000,
    });
  const delivery: View = { kind: "evals", query: "window=84d&kind=delivery" };
  const items: View = { kind: "items", slug: "pr-ci", query: "sort=median" };
  const legionRead: View = { kind: "legion-read" };
  const log = [
    // Before the navigation, and of no moment: neither is in the window.
    recompute("evals", "change", -5, 30, { kind: "delivery" }),
    recompute("evals", "subscribe", 50, 40.25, { kind: "delivery" }),
    recompute("items", "subscribe", 60, 10, { slug: "pr-ci", sort: "median" }),
    recompute("evals", "subscribe", 100, 20, { kind: "experiment" }),
    // The delivery view read again within the paint, sending one more frame.
    recompute("evals", "change", 200, 38.5, { kind: "delivery", sent: 2 }),
    logLine(LOGGED.frame, { type: "snapshot", sub: "evals-1", wrote_unix_us: (START + 90) * 1000 }),
    recompute("evals", "subscribe", 250, 12, { kind: "delivery", narrowed: true }),
    // At the first paint itself, which the window holds.
    recompute("legion-read", "subscribe", PAINT, 2),
    recompute("evals", "expiry", 400, 35, { kind: "delivery" }),
    recompute("evals", "change", null, 35, { kind: "delivery" }),
  ];
  const read = async (): Promise<Logged[]> => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-log-"));
    try {
      writeFileSync(join(dir, "server.log"), `${log.join("\n")}\n`);
      return await serverLines(join(dir, "server.log"), 0);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  };

  test("the recomputes that began from the navigation to the first paint, in the order logged", async () => {
    const lines = await read();
    expect(lines).toHaveLength(log.length);
    const within = recomputesWithin(lines, START, START + PAINT);
    expect(
      within.map((line) => [line.text("view"), line.text("evals_kind"), line.text("cause")])
    ).toEqual([
      ["evals", "delivery", "subscribe"],
      ["items", "", "subscribe"],
      ["evals", "experiment", "subscribe"],
      ["evals", "delivery", "change"],
      ["evals", "delivery", "subscribe"],
      ["legion-read", "", "subscribe"],
    ]);
    expect(recomputesWithin(lines, START + 400, START + 400)).toHaveLength(1);
    expect(recomputesWithin(lines, START + 401, START + 500)).toEqual([]);
  });

  test("each view's recomputes in the window, and every recompute of no view of the first payload", async () => {
    const within = recomputesWithin(await read(), START, START + PAINT);
    // The unnarrowed delivery view twice, its narrowed one apart.
    expect(recomputedOf(within, delivery, false)).toEqual({
      count: 2,
      causes: ["subscribe", "change"],
      sent: 3,
      readMs: 78.75,
    });
    expect(recomputedOf(within, delivery, true)).toEqual({
      count: 1,
      causes: ["subscribe"],
      sent: 1,
      readMs: 12,
    });
    expect(recomputedOf(within, items, false)).toEqual({
      count: 1,
      causes: ["subscribe"],
      sent: 1,
      readMs: 10,
    });
    expect(recomputedOf(within, legionRead, false).count).toBe(1);
    // Another order of the same eval's items is another view.
    expect(recomputedOf(within, { ...items, query: "sort=failures" }, false).count).toBe(0);
    const firstPayload = [delivery, items, legionRead].map((view) => ({ view, narrowed: false }));
    expect(otherRecomputes(within, firstPayload, START)).toEqual([
      "evals:experiment:subscribe:20.0:100.0",
      "evals:delivery:subscribe:12.0:250.0:narrowed",
    ]);
    expect(otherRecomputes(within, [], START)).toHaveLength(within.length);
  });
});

describe("the DOM at the first paint", () => {
  const START = 1_764_400_000_000;
  /** A count of the page's DOM `at` ms after the navigation. */
  const count = (at: number, elements: number, sections: DomCount["sections"]): DomCount => ({
    at: START + at,
    elements,
    svg: sections.reduce((n, one) => n + one.svg, 0),
    sections,
  });
  const doms = [
    count(120, 410, [{ id: "cards", state: "subscribed", elements: 12, svg: 0 }]),
    // The count of the presentation that ended the first paint, taken a few microseconds after
    // the moment it reads back.
    count(250.004, 2380, [
      { id: "cards", state: "painted", elements: 640, svg: 212 },
      { id: "legion", state: "subscribed", elements: 18, svg: 0 },
      { id: "timeline", state: "closed", elements: 9, svg: 0 },
      { id: "logged", state: null, elements: 3, svg: 0 },
    ]),
    count(900, 5120, []),
  ];

  test("the count of the presentation that ended the first paint, none before the first", () => {
    expect(domAt(doms, START + 250)).toBe(doms[1] ?? null);
    expect(domAt(doms, START + 899)).toBe(doms[1] ?? null);
    expect(domAt(doms, START + 120)).toBe(doms[0] ?? null);
    expect(domAt(doms, START + 119)).toBeNull();
    expect(domAt([], START + 250)).toBeNull();
  });

  test("the line: the elements, the SVG elements and each section's, drawn, its box, or its state", () => {
    const head = "case=84d-compare rate=stated";
    const states: Record<string, string> = { cards: "drawn", legion: "box" };
    expect(domLine(head, domAt(doms, START + 250), START, (id) => states[id] ?? null)).toBe(
      `tab paint dom ${head} at_ms=250.0 elements=2380 svg=212 ` +
        "sections=[cards:640/212:drawn,legion:18/0:box,timeline:9/0:closed,logged:3/0:none]"
    );
    expect(domLine(head, null, START, () => "drawn")).toBe(
      `tab paint dom ${head} at_ms=none elements=none svg=none sections=[]`
    );
  });

  test("a split run's instrument counts the DOM, a plain run's holds no count at all", () => {
    const plain = instrument(false);
    const split = instrument(true);
    // Each is a script a page can run.
    expect(() => new Function(plain)).not.toThrow();
    expect(() => new Function(split)).not.toThrow();
    for (const counting of ["countDom", "getElementsByTagName", "doms"]) {
      expect(plain).not.toContain(counting);
      expect(split).toContain(counting);
    }
  });
});

describe("the inbox case's first paint", () => {
  test("the instrument stamps the Inbox's first screen by the mark the Inbox sets", () => {
    for (const split of [false, true]) {
      const script = instrument(split);
      expect(script).toContain(`const INBOX = ${JSON.stringify(INBOX_DRAWN_MARK)};`);
      expect(script).toContain("record.inbox = stamp({}, true)");
    }
    expect(INBOX_DRAWN_MARK).toBe("dispatch:inbox");
  });

  test("the inbox case's first paint is the Inbox's first screen's presentation, from the navigation", () => {
    const page: Instrumented = {
      start: 1_000,
      sections: {},
      jobLists: {},
      narrowing: {},
      frames: [],
      opened: [],
      sends: [],
      marks: [],
      longTasks: [],
      commits: [],
      doms: [],
    };
    expect(inboxPaint(page)).toBeNull();
    expect(inboxPaint({ ...page, inbox: { at: 1_200 } })).toBeNull();
    expect(inboxPaint({ ...page, inbox: { at: 1_200, painted: 1_234.5 } })).toBe(234.5);
  });
});

describe("the functions the page runs", () => {
  /** The function `fn` rebuilt from its source text in a scope of its own, as Playwright sends it to
   *  the page: it runs only where it reads nothing outside itself but its argument and globals. */
  const inPage = <A, T>(fn: (arg: A) => T): ((arg: A) => T) =>
    new Function(`return (${String(fn)});`)() as (arg: A) => T;
  const record = (sections: Instrumented["sections"], lists: number[]): Instrumented => ({
    start: 0,
    sections,
    jobLists: Object.fromEntries(
      lists.map((painted, place) => [`job-${place}`, { painted, failed: false, section: "ci" }])
    ),
    narrowing: {},
    frames: [
      { socket: 1, index: 0, at: 10, painted: 30 },
      { socket: 1, index: 1, at: 40 },
      { socket: 2, index: 0, at: 50, painted: 70 },
    ],
    opened: [],
    sends: [],
    marks: [],
    longTasks: [],
    commits: [],
    doms: [],
  });
  const drawn = { state: "painted", sizes: [], drawn: { at: 1, painted: 5 } };
  const refused = { state: "failed", sizes: [], at: 2, painted: 6 };
  const boxed = { state: "subscribed", sizes: [], box: { at: 1, painted: 3 } };
  const painted = { state: "painted", sizes: [], at: 2, painted: 4 };
  const held = globalThis.__evalbench;
  const run = <A, T>(fn: (arg: A) => T, page: Instrumented | undefined, arg: A): T => {
    globalThis.__evalbench = page;
    try {
      return inPage(fn)(arg);
    } finally {
      globalThis.__evalbench = held;
    }
  };

  test("readFrames hands the page its keys as a value, never as code text", async () => {
    const calls: unknown[][] = [];
    const page = {
      evaluate: async (...args: unknown[]) => {
        calls.push(args);
        return [];
      },
    } as unknown as Page;
    const keys = ['1:0"]);alert(1);//', "2:0"];
    await readFrames(page, keys);
    expect(calls).toEqual([[framesIn, keys]]);
    expect(run(framesIn, record({}, []), keys)).toEqual([
      { socket: 2, index: 0, at: 50, painted: 70 },
    ]);
    expect(run(framesIn, record({}, []), ["1:0", "1:1"])).toEqual([
      { socket: 1, index: 0, at: 10, painted: 30 },
      { socket: 1, index: 1, at: 40, painted: undefined },
    ]);
    expect(run(framesIn, undefined, ["1:0"])).toEqual([]);
  });

  test("every section drawn or refused, and with CI's section two job lists drawn", () => {
    const page = record({ cards: drawn, ci: refused, legion: boxed }, [7, 8]);
    expect(run(sectionsDrawn, page, ["cards", "ci"])).toBe(true);
    // A section showing its box alone, or one never seen, is not drawn.
    expect(run(sectionsDrawn, page, ["cards", "legion"])).toBe(false);
    expect(run(sectionsDrawn, page, ["cards", "deploys"])).toBe(false);
    expect(run(sectionsDrawn, record({ ci: drawn }, [7]), ["ci"])).toBe(false);
    expect(run(sectionsDrawn, record({ cards: drawn }, []), ["cards"])).toBe(true);
    expect(run(sectionsDrawn, undefined, ["cards"])).toBe(false);
  });

  test("every section painted, and with CI's section two job lists drawn", () => {
    const page = record({ cards: painted, ci: refused, legion: drawn }, [7, 8]);
    expect(run(sectionsPainted, page, ["cards", "ci"])).toBe(true);
    // A section whose drawing is marked but whose painted state is unread is not painted.
    expect(run(sectionsPainted, page, ["cards", "legion"])).toBe(false);
    expect(run(sectionsPainted, record({ ci: painted }, [7, 8, 9]), ["ci"])).toBe(true);
    expect(run(sectionsPainted, record({ ci: painted }, [7]), ["ci"])).toBe(false);
    expect(run(sectionsPainted, undefined, ["cards"])).toBe(false);
  });

  test("the Inbox's first screen presented, and not before", () => {
    const page = record({}, []);
    expect(run(inboxDrawn, page, undefined)).toBe(false);
    expect(run(inboxDrawn, { ...page, inbox: { at: 3 } }, undefined)).toBe(false);
    expect(run(inboxDrawn, { ...page, inbox: { at: 3, painted: 9 } }, undefined)).toBe(true);
    expect(run(inboxDrawn, undefined, undefined)).toBe(false);
  });
});

describe("the refresher's slow passes", () => {
  const T = Date.UTC(2026, 10, 29, 18, 0, 0, 0);
  /** A line in slog's text form, as the server writes it, logged at `time`. */
  const logLine = (time: string, level: string, msg: string, attrs: Record<string, unknown>) =>
    `time=${time} level=${level} msg=${JSON.stringify(msg)} ${Object.entries(attrs)
      .map(([key, value]) => `${key}=${value}`)
      .join(" ")}`;
  /** A pass's parts line (evals' refreshed.logSlow), each part's ms by its name, the rest 0. */
  const slow = (time: string, total: number, parts: Record<string, number>) =>
    logLine(time, "INFO", LOGGED.slowPass, {
      total_ms: total,
      batch: "none",
      yielded: false,
      walks_left: false,
      pages: 1,
      changes: 3,
      ...Object.fromEntries(
        ["drain", "seed", "horizon", "changes", "events", "settings", "kept", "defaults", "work"]
          .concat(["commit", "owed", "walk_reads", "delivery_walk", "next"])
          .map((part) => [`${part}_ms`, parts[part] ?? 0])
      ),
    });
  const iso = (at: number) => new Date(at).toISOString();
  const log = [
    // A page of pass A, which began 0.4 ms after T: a debug line, not a parts line.
    logLine(iso(T + 120), "DEBUG", LOGGED.page, {
      after: 4,
      through: 7,
      pass_began_unix_us: T * 1000 + 400,
    }),
    // Pass A, 140.7 ms, logged as it ended: its moment and its total each cut to the millisecond.
    slow(iso(T + 141), 140, { horizon: 1, changes: 30, events: 2, work: 90, commit: 12, owed: 5 }),
    // Pass B began at once after it, 450.9 ms.
    slow(iso(T + 592), 450, { changes: 41, work: 380, commit: 29 }),
    // Pass C began at T + 700 and took under 100 ms: no line. Pass D began at T + 1000, logged in
    // another zone's offset.
    slow("2026-11-29T19:00:01.130+01:00", 120, { settings: 100, commit: 20 }),
  ];
  const read = async (): Promise<Logged[]> => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-passes-"));
    try {
      writeFileSync(join(dir, "server.log"), `${log.join("\n")}\n`);
      return await serverLines(join(dir, "server.log"), 0);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  };

  test("each pass's parts line, matched by its beginning: none for a pass under 100 ms", async () => {
    const lines = await read();
    expect(lines.map((line) => line.msg)).toEqual([
      LOGGED.page,
      LOGGED.slowPass,
      LOGGED.slowPass,
      LOGGED.slowPass,
    ]);
    const began = lines[0]?.at("pass_began_unix_us") ?? null;
    expect(slowPassOf(lines, began)).toBe(lines[1] ?? null);
    expect(slowPassOf(lines, T + 141.5)).toBe(lines[2] ?? null);
    expect(slowPassOf(lines, T + 700)).toBeNull();
    expect(slowPassOf(lines, T + 1000)).toBe(lines[3] ?? null);
    expect(slowPassOf(lines, null)).toBeNull();
  });

  test("a pass's parts above 0, in the line's order", async () => {
    const lines = await read();
    expect(passPartsText(slowPassOf(lines, T + 0.4))).toBe(
      "[horizon:1,changes:30,events:2,work:90,commit:12,owed:5]"
    );
    expect(passPartsText(slowPassOf(lines, T + 1000))).toBe("[settings:100,commit:20]");
    expect(passPartsText(null)).toBe("none");
  });
});

describe("the server's warnings and errors, and the lines every run keeps", () => {
  const T = Date.UTC(2026, 11, 1, 9, 0, 0, 0);
  /** A line in slog's text form, as the server writes it. */
  const logLine = (level: string, msg: string, attrs: Record<string, unknown> = {}) =>
    [`time=${new Date(T).toISOString()}`, `level=${level}`, `msg=${JSON.stringify(msg)}`]
      .concat(Object.entries(attrs).map(([key, value]) => `${key}=${value}`))
      .join(" ");
  /** Runs `use` on a server log holding `lines`, in a directory removed after it. */
  const withLog = async <Result>(
    lines: readonly string[],
    use: (path: string) => Promise<Result>
  ): Promise<Result> => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-warnings-"));
    try {
      writeFileSync(join(dir, "server.log"), `${lines.join("\n")}\n`);
      return await use(join(dir, "server.log"));
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  };
  const early = logLine("ERROR", "dispatch: written before the step began");
  const warn = logLine("WARN", "dispatch: delivery live recompute failed; retrying", {
    view: "timeline",
    error: '"read: timeout"',
  });
  const error = logLine("ERROR", "dispatch: the eval day-row refresher pass failed", {
    error: '"boom"',
  });
  const between = logLine("WARN+2", "dispatch: a level between warn and error");
  const log = [
    early,
    logLine("INFO", "dispatch: serving"),
    warn,
    logLine("DEBUG", LOGGED.changes, { after: 1 }),
    error,
    // A line whose text names a level, and a line that is no slog line: neither is a warning.
    logLine("INFO", "dispatch: a note", { detail: '"level=WARN time=1 level=ERROR"' }),
    "panic: unrelated level=ERROR",
    between,
  ];

  test("the lines at WARN and ERROR, whole and in the order logged, from the byte a step began at", async () => {
    await withLog(log, async (path) => {
      expect(await serverWarnings(path, 0)).toEqual([early, warn, error, between]);
      const from = Buffer.byteLength(`${early}\n`);
      expect(await serverWarnings(path, from)).toEqual([warn, error, between]);
      expect(await serverWarnings(path, Buffer.byteLength(`${log.join("\n")}\n`))).toEqual([]);
    });
  });

  test("a log that cannot be read is an error, not a server that warned of nothing", async () => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-warnings-"));
    try {
      await expect(serverWarnings(join(dir, "missing.log"), 0)).rejects.toThrow();
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("each line behind SERVER <step>, then how many there were and how many are printed", () => {
    expect(SERVER_WARNINGS_MAX).toBe(200);
    expect(serverWarningLines("recompute", [])).toEqual(["SERVER recompute lines=0 printed=0"]);
    expect(serverWarningLines("paint:28d", ["a", "b c"])).toEqual([
      "SERVER paint:28d a",
      "SERVER paint:28d b c",
      "SERVER paint:28d lines=2 printed=2",
    ]);
    // A cut is stated: the first 200 are printed and the count says how many there were.
    const many = Array.from({ length: SERVER_WARNINGS_MAX + 5 }, (_, n) => `line ${n}`);
    const printed = serverWarningLines("recompute", many);
    expect(printed).toHaveLength(SERVER_WARNINGS_MAX + 1);
    expect(printed[0]).toBe("SERVER recompute line 0");
    expect(printed.at(-2)).toBe(`SERVER recompute line ${SERVER_WARNINGS_MAX - 1}`);
    expect(printed.at(-1)).toBe("SERVER recompute lines=205 printed=200");
  });

  test("a step prints them at its end, none where it names no log, and fails on a log it cannot read", async () => {
    const printed: string[] = [];
    const spy = spyOn(console, "log").mockImplementation((...parts: unknown[]) => {
      printed.push(parts.join(" "));
    });
    try {
      await withLog(log, (path) => printServerWarnings("paint:inbox", path, 0));
      expect(printed).toEqual([
        `SERVER paint:inbox ${early}`,
        `SERVER paint:inbox ${warn}`,
        `SERVER paint:inbox ${error}`,
        `SERVER paint:inbox ${between}`,
        "SERVER paint:inbox lines=4 printed=4",
      ]);
      printed.length = 0;
      await printServerWarnings("recompute", undefined, 0);
      expect(printed).toEqual([]);
      expect(exitStatus()).toBe(0);
      await printServerWarnings("recompute", join(tmpdir(), "evalbench-no-such-dir", "x.log"), 0);
      expect(printed).toHaveLength(1);
      expect(printed[0]).toStartWith("FAIL tab server warnings step=recompute: the server log ");
      expect(exitStatus()).toBe(3);
    } finally {
      spy.mockRestore();
    }
  });

  test("the lines every run keeps: a slow recompute's and a settings rewrite's among the pass lines", async () => {
    const page = (attrs: Record<string, unknown>) =>
      logLine("DEBUG", LOGGED.page, {
        after: 4,
        through: 7,
        pass_began_unix_us: T * 1000,
        ...attrs,
      });
    const lines = await withLog(
      [
        logLine("INFO", "dispatch: serving"),
        logLine("INFO", LOGGED.recompute, {
          view: "evals",
          cause: "change",
          due_unix_us: T * 1000,
          began_unix_us: (T + 130) * 1000,
          ended_unix_us: (T + 190) * 1000,
        }),
        logLine("INFO", LOGGED.rewrote, { reads_ms: 12, total_ms: 70, days_built: 84 }),
        page({
          rewrites: 2,
          rewrite_began_unix_us: (T + 5) * 1000,
          rewrite_reads_ms: 12.5,
          rewrite_deploys_read_ms: 0,
          rewrite_containment_ms: 3.25,
          rewrite_days_ms: 0,
          rewrite_build_ms: 40,
          rewrite_publication_began_unix_us: (T + 60) * 1000,
          rewrite_publication_committed_unix_us: (T + 68) * 1000,
          rewrite_publication_ms: 8,
          rewrite_total_ms: 70.5,
          checkpoint_ms: 6.5,
          checkpoint_changes: 2,
          checkpoint_legion_began_unix_us: (T + 30) * 1000,
        }),
        page({ rewrites: 0, rewrite_began_unix_us: 0, rewrite_reads_ms: 0, rewrite_total_ms: 0 }),
        page({ rewrites: 1, rewrite_total_ms: 0 }),
      ],
      (path) => serverLines(path, 0)
    );
    expect(lines.map((line) => line.msg)).toEqual([
      LOGGED.recompute,
      LOGGED.rewrote,
      LOGGED.page,
      LOGGED.page,
      LOGGED.page,
    ]);
    expect(lines[0]?.at("due_unix_us")).toBe(T);
    expect(lines[1]?.number("total_ms")).toBe(70);
    const ran = lines[2] ?? null;
    // Each part above 0 in the line's order, the rewrite's total among them; the moments, the
    // checkpoint's changes and the line's other fields are no part.
    expect(rewriteText(ran)).toBe(
      "[reads:12.5,containment:3.25,build:40,publication:8,total:70.5]"
    );
    expect(ran?.at("rewrite_publication_committed_unix_us")).toBe(T + 68);
    expect(ran?.at("checkpoint_legion_began_unix_us")).toBe(T + 30);
    expect(ran?.at("checkpoint_delivery_began_unix_us")).toBeNull();
    expect(ran?.number("checkpoint_changes")).toBe(2);
    // A page that ran no rewrite, and none matched, read none; one that ran a rewrite no part of
    // which took time reads an empty list.
    expect(rewriteText(lines[3] ?? null)).toBe("none");
    expect(rewriteText(null)).toBe("none");
    expect(rewriteText(lines[4] ?? null)).toBe("[]");
  });
});

describe("the driver's CPU and the kernel's throttling of it", () => {
  // cgroup v2's cpu.stat, as the kernel writes it, at two moments 1.5 s apart.
  const before = cpuStatOf(
    [
      "usage_usec 81000000",
      "user_usec 70000000",
      "system_usec 11000000",
      "nr_periods 900",
      "nr_throttled 12",
      "throttled_usec 340000",
      "nr_bursts 0",
      "burst_usec 0",
      "",
    ].join("\n"),
    1000
  );
  const after = cpuStatOf(
    "usage_usec 85500000\nnr_periods 915\nnr_throttled 15\nthrottled_usec 412500\n",
    2500
  );
  const calm = cpuStatOf(
    "usage_usec 83000000\nnr_periods 915\nnr_throttled 12\nthrottled_usec 340000\n",
    2500
  );

  test("cpu.stat's fields, none where the file states none", () => {
    expect(before).toEqual({
      at: 1000,
      usageUs: 81_000_000,
      periods: 900,
      throttledPeriods: 12,
      throttledUs: 340_000,
    });
    expect(cpuStatOf("nr_periods 3\nnot a line at all\n", 0)).toEqual({
      at: 0,
      usageUs: null,
      periods: 3,
      throttledPeriods: null,
      throttledUs: null,
    });
  });

  test("a load's span: the driver's CPU, and whether and how long the kernel throttled it", () => {
    const throttled = cpuSpan(before, after);
    expect(throttled).toEqual({
      wallMs: 1500,
      cpuMs: 4500,
      throttledPeriods: 3,
      throttledMs: 72.5,
    });
    expect(cpuThrottled(throttled)).toBe(true);
    expect(throttleFields(throttled)).toBe("throttled_periods=3 throttled_ms=72.5");
    expect(driverCpuLine("paint_load:84d-compare:timed", throttled)).toBe(
      "tab driver cpu step=paint_load:84d-compare:timed cpu_ms=4500.0 wall_ms=1500.0 cores=3.00 " +
        "throttled_periods=3 throttled_ms=72.5"
    );
    const unthrottled = cpuSpan(before, calm);
    expect(cpuThrottled(unthrottled)).toBe(false);
    expect(throttleFields(unthrottled)).toBe("throttled_periods=0 throttled_ms=0.0");
    // A file that cannot be read: unread, which judges nothing either way.
    const unread = cpuSpan(null, after);
    expect(cpuThrottled(unread)).toBeNull();
    expect(throttleFields(unread)).toBe("throttled_periods=unread throttled_ms=unread");
    expect(driverCpuLine("paint_load:28d:cold", unread)).toBe(
      "tab driver cpu step=paint_load:28d:cold cpu_ms=unread wall_ms=unread cores=unread " +
        "throttled_periods=unread throttled_ms=unread"
    );
  });
});

describe("the boot line", () => {
  // The page's reads of the API: the user, the projects (which the project page waits for before
  // it mounts the tab), the daemon's setting and a read after the paint.
  const api = [
    { name: "/api/v1/me", at: 20.25, end: 41 },
    { name: "/api/v1/projects", at: 112.5, end: 260.04 },
    { name: "/api/v1/projects/INFRA/legion", at: 270, end: 281.5 },
    { name: "/api/v1/projects/INFRA/evals/pr-ci", at: 420, end: 455 },
  ];

  test("each read that began before a moment, as the boot line lists it", () => {
    // Before the first subscribe, at 105 ms: the user alone.
    expect(apiReadsBefore(api, 105)).toBe("[/api/v1/me@20.3-41.0]");
    // Before the first paint ended, at 410 ms: every read but the one after it.
    expect(apiReadsBefore(api, 410)).toBe(
      "[/api/v1/me@20.3-41.0 /api/v1/projects@112.5-260.0 /api/v1/projects/INFRA/legion@270.0-281.5]"
    );
    expect(apiReadsBefore(api, Number.POSITIVE_INFINITY)).toContain(
      "/api/v1/projects/INFRA/evals/pr-ci@420.0-455.0"
    );
    expect(apiReadsBefore(api, 0)).toBe("[]");
  });
});

describe("the interleaved run's tag", () => {
  const tag = "variant=frozen pair=2";

  test("it goes after the line's rate, before a colon that follows it, or at the end of a line with none", () => {
    expect(taggedLine("tab paint case=28d rate=stated path=/x first_paint_raw_ms=1.0", tag)).toBe(
      "tab paint case=28d rate=stated variant=frozen pair=2 path=/x first_paint_raw_ms=1.0"
    );
    expect(taggedLine("tab paint case=28d rate=ten: the first paint has no judged time", tag)).toBe(
      "tab paint case=28d rate=ten variant=frozen pair=2: the first paint has no judged time"
    );
    expect(taggedLine("tab driver cpu step=paint_load:28d:cold cpu_ms=1.0", tag)).toBe(
      "tab driver cpu step=paint_load:28d:cold cpu_ms=1.0 variant=frozen pair=2"
    );
  });

  test("a field that only ends in rate= is not the rate, and no tag leaves the line as it is", () => {
    expect(taggedLine("tab paint cpu_throttle_rate=none case=28d rate=stated hot=1", tag)).toBe(
      "tab paint cpu_throttle_rate=none case=28d rate=stated variant=frozen pair=2 hot=1"
    );
    expect(taggedLine("tab paint case=28d rate=stated hot=1", null)).toBe(
      "tab paint case=28d rate=stated hot=1"
    );
  });

  test("--variant and --pair are named together, the variant is one of two and the pair counts from 1", () => {
    const named = (...pairs: [string, string][]) => lineTagOf(new Map(pairs));
    expect(named()).toBeNull();
    expect(named(["variant", "candidate"], ["pair", "1"])).toBe("variant=candidate pair=1");
    expect(named(["variant", "frozen"], ["pair", "12"])).toBe("variant=frozen pair=12");
    expect(() => named(["variant", "frozen"])).toThrow("together");
    expect(() => named(["pair", "1"])).toThrow("together");
    expect(() => named(["variant", "base"], ["pair", "1"])).toThrow("candidate or frozen");
    expect(() => named(["variant", "frozen"], ["pair", "0"])).toThrow("whole number from 1");
    expect(() => named(["variant", "frozen"], ["pair", "1.5"])).toThrow("whole number from 1");
  });

  test("every RESULT, RECORD, FAIL and THROTTLED line a tagged step prints carries it, and none carries it after", () => {
    const printed: string[] = [];
    const spy = spyOn(console, "log").mockImplementation((...parts: unknown[]) => {
      printed.push(parts.join(" "));
    });
    try {
      tagLines("variant=candidate pair=3");
      result("tab paint case=28d rate=stated first_paint_raw_ms=1.0");
      recordLine("tab paint load=cold case=28d rate=stated loads_before=0");
      fail("tab paint case=28d rate=stated: sections refused: cards");
      throttledLine("tab paint load=timed case=28d rate=stated throttled_periods=2");
      tagLines(null);
      result("tab paint case=28d rate=stated first_paint_raw_ms=1.0");
    } finally {
      tagLines(null);
      spy.mockRestore();
    }
    expect(printed).toEqual([
      "RESULT tab paint case=28d rate=stated variant=candidate pair=3 first_paint_raw_ms=1.0",
      "RECORD tab paint load=cold case=28d rate=stated variant=candidate pair=3 loads_before=0",
      "FAIL tab paint case=28d rate=stated variant=candidate pair=3: sections refused: cards",
      "THROTTLED tab paint load=timed case=28d rate=stated variant=candidate pair=3 throttled_periods=2",
      "RESULT tab paint case=28d rate=stated first_paint_raw_ms=1.0",
    ]);
  });
});

describe("the interleaved run's summary", () => {
  const CASE = "84d-compare";
  /** A moment judged as `judged` ms (its scaled time too) of a raw time `raw`, or none. */
  const moment = (raw: number, judged: number | null): Judged | null =>
    judged === null ? null : { raw, scaled: judged, judged, waits: 1, main: 2 };
  /** The line paint.ts prints for a case's timed load: the judged fields it prints today, tagged. */
  const timed = (
    name: string,
    variant: "candidate" | "frozen",
    pair: number,
    raw: number,
    judged: number | null
  ) =>
    `RESULT tab paint case=${name} rate=stated variant=${variant} pair=${pair} path=${PATH} ` +
    `${judgedFields("first_paint", raw, moment(raw, judged))} budget_ms=400 ` +
    `first_paint_busy_parts=[script=1.0 other=0.5] ${judgedFields("every_section", 900, null)} ` +
    'cpu_model="Intel Xeon" first_screen=[cards legion] hot_compiles=3';
  /** What a run prints beside the timed loads, which the summary reads none of. */
  const noise = (name: string, variant: string, pair: number) => [
    `MARK 2026-12-01T09:00:00.000Z paint case=${name}: Chromium 159, variant ${variant}`,
    `RESULT tab paint case=${name} rate=stated variant=${variant} pair=${pair} cold_first_paint_raw_ms=800.0 cold_every_section_raw_ms=1200.0`,
    `RECORD tab paint load=warm-run case=${name} rate=stated variant=${variant} pair=${pair} first_paint_raw_ms=700.0 first_paint_judged_ms=700.0`,
    `RESULT tab paint boot case=${name} rate=stated variant=${variant} pair=${pair} first_paint_raw_ms=1.0 first_paint_judged_ms=1.0`,
    `INFO-FAIL tab paint case=${name} rate=stated variant=${variant} pair=${pair}: first_paint_judged_ms=999.0 is over its 400 ms`,
    `RESULT tab driver cpu step=paint:${name}-${variant}-${pair} cpu_ms=1.0 first_paint_raw_ms=2.0 variant=${variant} pair=${pair}`,
  ];
  /** The rows of one case's pairs, `candidate` and `frozen` times (judged = raw) in pair order. */
  const rowsOf = (candidate: number[], frozen: number[], metric: "judged" | "raw" = "judged") => {
    const lines = candidate.flatMap((time, place) => [
      timed(CASE, "candidate", place + 1, time, time),
      timed(CASE, "frozen", place + 1, frozen[place] ?? 0, frozen[place] ?? 0),
    ]);
    const rows = interleaveRows(lines, { pairs: candidate.length, cases: [CASE] });
    const row = rows.find((one) => one.metric === metric);
    if (row === undefined) throw new Error("no row");
    return row;
  };

  test("the median and the 90th percentile of an odd and an even count, null where there is none", () => {
    expect(medianOf([3, 1, 2])).toBe(2);
    expect(medianOf([4, 1, 3, 2])).toBe(2.5);
    expect(medianOf([7])).toBe(7);
    expect(medianOf([])).toBeNull();
    // The 90th percentile interpolates between the two ranks it falls between: 0.9 of the way
    // from the first rank to the last at five values is rank 3.6 (counting from 0), and at four
    // rank 2.7.
    expect(quantileOf([5, 1, 4, 2, 3], 0.9)).toBeCloseTo(4.6, 12);
    expect(quantileOf([4, 1, 3, 2], 0.9)).toBeCloseTo(3.7, 12);
    expect(quantileOf([1, 2, 3, 4, 5], 1)).toBe(5);
    expect(quantileOf([1, 2, 3, 4, 5], 0)).toBe(1);
    expect(quantileOf([9], 0.9)).toBe(9);
    expect(quantileOf([], 0.9)).toBeNull();
  });

  test("the timed loads alone are read, from lines tagged with a variant and a pair", () => {
    const lines = [
      ...noise(CASE, "candidate", 1),
      timed(CASE, "candidate", 1, 300, 310),
      ...noise(CASE, "frozen", 1),
      timed(CASE, "frozen", 1, 320, null),
      // A plain run's line names no variant: it is not a timed load of the interleaved run.
      `RESULT tab paint case=${CASE} rate=stated path=${PATH} first_paint_raw_ms=1.0 first_paint_judged_ms=1.0`,
    ];
    expect(timedLoads(lines)).toEqual([
      { case: CASE, variant: "candidate", pair: 1, raw: 300, judged: 310 },
      { case: CASE, variant: "frozen", pair: 1, raw: 320, judged: null },
    ]);
  });

  test("a pair is its two variants' lines, whatever order the ABBA order printed them in", () => {
    // Pair 1 runs the candidate first, pair 2 the frozen build first, pair 3 the candidate first.
    const lines = [
      timed(CASE, "candidate", 1, 90, 90),
      timed(CASE, "frozen", 1, 100, 100),
      timed(CASE, "frozen", 2, 100, 100),
      timed(CASE, "candidate", 2, 110, 110),
      timed(CASE, "candidate", 3, 100, 100),
      timed(CASE, "frozen", 3, 100, 100),
    ];
    for (const order of [lines, [...lines].reverse()]) {
      const rows = interleaveRows(order, { pairs: 3, cases: [CASE] });
      expect(rows.map((row) => `${row.case}:${row.metric}`)).toEqual([
        `${CASE}:judged`,
        `${CASE}:raw`,
      ]);
      for (const row of rows) {
        expect(row.pairs).toBe(3);
        expect(row.incomplete).toBe(0);
        expect(row.candidateMs).toBe(100);
        expect(row.frozenMs).toBe(100);
        // The ratios are 0.9, 1.1 and 1.0, each pair's own: the host's speed cancels in each.
        expect(row.median).toBeCloseTo(1, 12);
        expect(row.p90).toBeCloseTo(1.08, 12);
      }
    }
  });

  test("a pair that lacks a variant is left out and counted, and a case no pair completes has no ratio", () => {
    const lines = [
      timed(CASE, "candidate", 1, 90, 90),
      timed(CASE, "frozen", 1, 100, 100),
      // Pair 2 has no frozen line (its run ended in an error), pair 4 none at all.
      timed(CASE, "candidate", 2, 500, 500),
      timed(CASE, "frozen", 3, 100, 100),
      timed(CASE, "candidate", 3, 120, 120),
      // A line of another case, and one of a pair the run did not ask for, are no pair of this one.
      timed("28d", "frozen", 4, 100, 100),
      timed(CASE, "frozen", 9, 1, 1),
      timed(CASE, "candidate", 9, 1, 1),
    ];
    const rows = interleaveRows(lines, { pairs: 4, cases: [CASE, "28d", "inbox"] });
    expect(rows.map((row) => `${row.case}:${row.metric}`)).toEqual([
      `${CASE}:judged`,
      `${CASE}:raw`,
      "28d:judged",
      "28d:raw",
      "inbox:judged",
      "inbox:raw",
    ]);
    for (const row of rows.slice(0, 2)) {
      expect(row.pairs).toBe(2);
      expect(row.incomplete).toBe(2);
      // Pair 2's candidate time is in neither median: only the complete pairs' times are.
      expect(row.candidateMs).toBe(105);
      expect(row.frozenMs).toBe(100);
      expect(row.median).toBeCloseTo(1.05, 12);
    }
    for (const row of rows.slice(2)) {
      expect(row.pairs).toBe(0);
      expect(row.incomplete).toBe(4);
      expect(row.candidateMs).toBeNull();
      expect(row.median).toBeNull();
      expect(row.p90).toBeNull();
      expect(row.ci).toBeNull();
    }
  });

  test("a load with no judged time still gives its raw time: the pair is left out of the judged ratio alone", () => {
    const lines = [
      timed(CASE, "candidate", 1, 90, 90),
      timed(CASE, "frozen", 1, 100, 100),
      timed(CASE, "candidate", 2, 200, 200),
      timed(CASE, "frozen", 2, 100, null),
    ];
    const rows = interleaveRows(lines, { pairs: 2, cases: [CASE] });
    const judged = rows.find((row) => row.metric === "judged");
    const raw = rows.find((row) => row.metric === "raw");
    expect([judged?.pairs, judged?.incomplete]).toEqual([1, 1]);
    expect([raw?.pairs, raw?.incomplete]).toEqual([2, 0]);
    expect(judged?.median).toBeCloseTo(0.9, 12);
    expect(raw?.median).toBeCloseTo(1.45, 12);
  });

  test("the ratios' median and 90th percentile at an even count and at an odd one", () => {
    // Frozen 100 throughout, so each ratio is its candidate time ÷ 100.
    const even = rowsOf([100, 110, 120, 130], [100, 100, 100, 100]);
    expect(even.median).toBeCloseTo(1.15, 12);
    expect(even.p90).toBeCloseTo(1.27, 12);
    const odd = rowsOf([100, 110, 120, 130, 140], [100, 100, 100, 100, 100]);
    expect(odd.median).toBeCloseTo(1.2, 12);
    expect(odd.p90).toBeCloseTo(1.36, 12);
  });

  test("the interval of the median ratio on a known input: seven ratios, whose bootstrap bounds are its second and sixth", () => {
    // The median of seven values drawn with replacement from them is below the second smallest with
    // probability 0.0102 and above the sixth with 0.0102, each under 0.025 and each far enough
    // from it that no seed moves a bound off these ranks: the bounds are 0.92 and 1.00.
    const row = rowsOf([96, 90, 100, 94, 104, 92, 98], [100, 100, 100, 100, 100, 100, 100]);
    expect(row.median).toBeCloseTo(0.96, 12);
    expect(row.ci?.[0]).toBeCloseTo(0.92, 12);
    expect(row.ci?.[1]).toBeCloseTo(1.0, 12);
    // Five ratios and three: the interval is the whole range of them (the median of a resample is
    // the smallest with probability 0.058 for five and 0.26 for three, each over 0.025).
    const five = rowsOf([90, 95, 100, 105, 110], [100, 100, 100, 100, 100]);
    expect(five.ci?.[0]).toBeCloseTo(0.9, 12);
    expect(five.ci?.[1]).toBeCloseTo(1.1, 12);
    const three = rowsOf([80, 100, 130], [100, 100, 100]);
    expect(three.ci?.[0]).toBeCloseTo(0.8, 12);
    expect(three.ci?.[1]).toBeCloseTo(1.3, 12);
  });

  test("the interval is deterministic, holds the median, stays within the ratios, and is one point for one ratio or equal ones", () => {
    const candidate = [103, 97, 110, 95, 101, 120, 99, 104];
    const frozen = [100, 100, 98, 102, 100, 105, 97, 100];
    const first = rowsOf(candidate, frozen);
    const second = rowsOf(candidate, frozen);
    expect(second.ci).toEqual(first.ci);
    const ratios = candidate.map((time, place) => time / (frozen[place] ?? 1));
    const [lo, hi] = first.ci ?? [Number.NaN, Number.NaN];
    expect(lo).toBeGreaterThanOrEqual(Math.min(...ratios));
    expect(hi).toBeLessThanOrEqual(Math.max(...ratios));
    expect(lo).toBeLessThanOrEqual(first.median ?? Number.NaN);
    expect(hi).toBeGreaterThanOrEqual(first.median ?? Number.NaN);
    expect(rowsOf([120], [100]).ci).toEqual([1.2, 1.2]);
    expect(rowsOf([100, 100, 100], [100, 100, 100]).ci).toEqual([1, 1]);
    expect(bootstrapMedianCi([])).toBeNull();
    // The values' order is no input of it.
    expect(bootstrapMedianCi([3, 1, 2, 5, 4, 9, 7])).toEqual(
      bootstrapMedianCi([9, 7, 5, 4, 3, 2, 1])
    );
  });

  test("one line per case and time, in the form the log carries", () => {
    const row = rowsOf([96, 90, 100, 94, 104, 92, 98], [100, 100, 100, 100, 100, 100, 100]);
    expect(interleaveLine(row, "stated")).toBe(
      "tab interleave case=84d-compare rate=stated metric=judged pairs=7 pairs_incomplete=0 " +
        "candidate_median_ms=96.0 frozen_median_ms=100.0 ratio_median=0.960 ratio_p90=1.016 " +
        "ratio_ci95=[0.920,1.000]"
    );
    const none = interleaveRows([], { pairs: 2, cases: ["inbox"] })[1];
    expect(none && interleaveLine(none, "ten")).toBe(
      "tab interleave case=inbox rate=ten metric=raw pairs=0 pairs_incomplete=2 " +
        "candidate_median_ms=none frozen_median_ms=none ratio_median=none ratio_p90=none " +
        "ratio_ci95=[none,none]"
    );
  });

  test("the command reads the lines' file, prints the summary, and exits 3 for a case without a ratio", () => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-interleave-"));
    const printed: string[] = [];
    const spy = spyOn(console, "log").mockImplementation((...parts: unknown[]) => {
      printed.push(parts.join(" "));
    });
    try {
      const file = join(dir, "interleave.lines");
      writeFileSync(
        file,
        `${[
          ...noise(CASE, "candidate", 1),
          timed(CASE, "candidate", 1, 90, 90),
          timed(CASE, "frozen", 1, 100, 100),
          timed(CASE, "frozen", 2, 100, 100),
          timed(CASE, "candidate", 2, 110, 110),
        ].join("\n")}\n`
      );
      const whole = ["--lines", file, "--pairs", "2", "--rate", "stated"];
      expect(interleaveCli([...whole, "--cases", CASE])).toBe(0);
      expect(printed).toHaveLength(2);
      expect(printed[0]).toStartWith(
        `RESULT tab interleave case=${CASE} rate=stated metric=judged pairs=2 pairs_incomplete=0 `
      );
      expect(printed[1]).toStartWith(
        `RESULT tab interleave case=${CASE} rate=stated metric=raw pairs=2 pairs_incomplete=0 `
      );
      printed.length = 0;
      expect(interleaveCli([...whole, "--cases", `${CASE},inbox`])).toBe(3);
      expect(printed).toHaveLength(6);
      expect(printed.filter((line) => line.startsWith("FAIL tab interleave case=inbox "))).toEqual([
        "FAIL tab interleave case=inbox rate=stated metric=judged: no pair has both variants' first paint, so the case has no ratio (2 pairs incomplete)",
        "FAIL tab interleave case=inbox rate=stated metric=raw: no pair has both variants' first paint, so the case has no ratio (2 pairs incomplete)",
      ]);
      expect(() => interleaveCli([...whole, "--cases", CASE, "--pairs", "0"])).toThrow(
        "whole number from 1"
      );
    } finally {
      spy.mockRestore();
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
describe("the recompute drive's I/O pressure and disk counters", () => {
  const makeDir = temporaryDirectories("evalbench-diskstats");
  const samplePsi = [
    "some avg10=1.25 avg60=0.50 avg300=0.10 total=987654",
    "full avg10=0.40 avg60=0.15 avg300=0.05 total=123456",
    "",
  ].join("\n");

  const sampleMountinfo = [
    "22 1 0:44 / / rw,relatime - overlay overlay rw",
    "35 22 0:42 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw",
    "41 22 8:1 /var/lib/kubelet/pods/abc/volumes/kubernetes.io~empty-dir/scratch /scratch rw,relatime - ext4 /dev/sda1 rw",
    "42 22 259:1 /sub /scratch/with\\040space rw,relatime - ext4 /dev/nvme0n1p1 rw",
    "43 22 8:16 /upper /stacked rw,relatime - ext4 /dev/sdb rw",
    "44 43 8:32 /top /stacked rw,relatime - ext4 /dev/sdc rw",
  ].join("\n");

  const sampleDiskstats = [
    "   8       0 sda 2000 10 100000 800 5000 20 200000 1500 0 1200 2300 0 0 0 0 10 5",
    "   8       1 sda1 1234 5 56789 450 4321 15 123456 980 0 777 1888 0 0 0 0 4 2",
    " 259       1 nvme0n1p1 100 0 800 12 200 0 1600 34 0 22 46",
  ].join("\n");

  test("reads /proc/pressure/io and names a reason when unread or malformed", () => {
    expect(ioPressureOf(samplePsi)).toEqual({
      ok: true,
      value: {
        someTotalUs: 987654,
        fullTotalUs: 123456,
        someAvg10: 1.25,
        fullAvg10: 0.4,
      },
    });
    expect(ioPressureOf("")).toEqual({ ok: false, reason: "empty_psi" });
    expect(ioPressureOf("some avg10=0.00 avg60=0.00 avg300=0.00 total=10\n")).toEqual({
      ok: false,
      reason: "malformed_psi",
    });
    expect(readIoPressure("/nonexistent/evalbench-pressure-io")).toEqual({
      ok: false,
      reason: "ENOENT",
    });
  });

  test("resolves the mount holding pgdata from /proc/self/mountinfo and reads /proc/diskstats", () => {
    expect(mountDeviceOf(sampleMountinfo, "/scratch/pg")).toEqual({ ok: true, dev: "8:1" });
    expect(mountDeviceOf(sampleMountinfo, "/scratch/pg/")).toEqual({ ok: true, dev: "8:1" });
    expect(mountDeviceOf(sampleMountinfo, "/scratch/with space/pg")).toEqual({
      ok: true,
      dev: "259:1",
    });
    // Stacked mounts on one path: the later mount overlays the earlier one.
    expect(mountDeviceOf(sampleMountinfo, "/stacked/pg")).toEqual({ ok: true, dev: "8:32" });
    expect(mountDeviceOf(sampleMountinfo, "/tmp/pg")).toEqual({ ok: true, dev: "0:42" });
    expect(mountDeviceOf(sampleMountinfo, "")).toEqual({ ok: false, reason: "no_pgdata" });
    expect(mountDeviceOf("", "/scratch/pg")).toEqual({ ok: false, reason: "no_mount" });

    expect(diskStatsOf(sampleDiskstats, "8:1")).toEqual({
      ok: true,
      value: {
        dev: "8:1",
        readIos: 1234,
        writeIos: 4321,
        ioMs: 777,
        weightedIoMs: 1888,
      },
    });
    expect(diskStatsOf(sampleDiskstats, "259:1")).toEqual({
      ok: true,
      value: {
        dev: "259:1",
        readIos: 100,
        writeIos: 200,
        ioMs: 22,
        weightedIoMs: 46,
      },
    });
    expect(diskStatsOf(sampleDiskstats, "0:42")).toEqual({
      ok: false,
      reason: "not_in_diskstats:0:42",
    });
    expect(readDiskStats(undefined, { postgresMountinfoPath: "" })).toEqual({
      boot: { ok: false, reason: "no_pgdata" },
    });
    expect(
      readDiskStats("/scratch/pg", {
        mountinfoPath: "/nonexistent/evalbench-mountinfo",
        postgresMountinfoPath: "",
      })
    ).toEqual({ boot: { ok: false, reason: "mountinfo:ENOENT" } });
  });

  test("samples the boot disk and Postgres's own disk, mounted only in Postgres", () => {
    const dir = makeDir();
    const mountinfoPath = join(dir, "driver-mountinfo");
    const postgresMountinfoPath = join(dir, "postgres-mountinfo");
    const diskstatsPath = join(dir, "diskstats");
    writeFileSync(mountinfoPath, sampleMountinfo);
    writeFileSync(
      postgresMountinfoPath,
      "45 22 259:1 / /pg-volume rw,relatime - ext4 /dev/nvme0n1p1 rw\n"
    );
    writeFileSync(diskstatsPath, sampleDiskstats);
    const opts = {
      mountinfoPath,
      postgresMountinfoPath,
      diskstatsPath,
      scratchPath: "/scratch/work",
    };
    const psi = ioPressureOf(samplePsi);
    const disks = readDiskStats("/pg-volume/work", opts);
    const line = ioLine("A", "ten", "start", psi, disks);
    expect(line).toBe(
      "tab io phase=A rate=ten at=start psi_some_total_us=987654 psi_full_total_us=123456 " +
        "psi_some_avg10=1.25 psi_full_avg10=0.40 dev=8:1 read_ios=1234 write_ios=4321 io_ms=777 weighted_io_ms=1888 " +
        "pg_dev=259:1 pg_read_ios=100 pg_write_ios=200 pg_io_ms=22 pg_weighted_io_ms=46"
    );
    const missing = readDiskStats("/pg-volume/work", {
      ...opts,
      postgresMountinfoPath: join(dir, "missing"),
    });
    expect(ioLine("A", "ten", "start", psi, missing)).toBe(
      `${line.slice(0, line.indexOf(" pg_dev="))} pg_dev=unread pg_dev_reason=mountinfo:ENOENT`
    );
  });

  test("formats the tab io RESULT line with counters or unread reasons", () => {
    const psi = ioPressureOf(samplePsi);
    const disk = diskStatsOf(sampleDiskstats, "8:1");
    expect(ioLine("B", "ten", "start", psi, { boot: disk })).toBe(
      "tab io phase=B rate=ten at=start psi_some_total_us=987654 psi_full_total_us=123456 " +
        "psi_some_avg10=1.25 psi_full_avg10=0.40 dev=8:1 read_ios=1234 write_ios=4321 io_ms=777 weighted_io_ms=1888"
    );
    expect(
      ioLine(
        "A",
        "stated",
        "end",
        { ok: false, reason: "ENOENT" },
        { boot: { ok: false, reason: "not_in_diskstats:0:42" } }
      )
    ).toBe(
      "tab io phase=A rate=stated at=end psi=unread psi_reason=ENOENT dev=unread dev_reason=not_in_diskstats:0:42"
    );
  });
});

describe("Postgres jsonlog lock wait and checkpoint filtering", () => {
  const lockWait1 = JSON.stringify({
    timestamp: "2026-12-02 01:00:01.000 UTC",
    error_severity: "LOG",
    message: "process 123 still waiting for ShareLock on transaction 456 after 1000.123 ms",
  });
  const lockWait2 = JSON.stringify({
    timestamp: "2026-12-02 01:00:02.500 UTC",
    error_severity: "LOG",
    message: "process 123 acquired ShareLock on transaction 456 after 2500.456 ms",
  });
  const ckptStart = JSON.stringify({
    timestamp: "2026-12-02 01:00:03.000 UTC",
    error_severity: "LOG",
    message: "checkpoint starting: time",
  });
  const ckptEnd = JSON.stringify({
    timestamp: "2026-12-02 01:00:05.000 UTC",
    error_severity: "LOG",
    message: "checkpoint complete: wrote 42 buffers (0.3%); 0 WAL file(s) added",
  });
  const noiseJson = JSON.stringify({
    timestamp: "2026-12-02 01:00:00.000 UTC",
    error_severity: "LOG",
    message: "database system is ready to accept connections",
    query: "select 'acquired checkpoint starting'",
  });

  test("keeps only lock waits and checkpoints whole behind PGLOG and counts them", () => {
    const input = [noiseJson, "not json at all", lockWait1, ckptStart, lockWait2, ckptEnd, ""];
    expect(pglogSummary(input)).toEqual({
      lines: [lockWait1, ckptStart, lockWait2, ckptEnd],
      lockWaits: 2,
      checkpoints: 2,
    });
    expect(pglogOutputLines(input)).toEqual([
      `PGLOG ${lockWait1}`,
      `PGLOG ${ckptStart}`,
      `PGLOG ${lockWait2}`,
      `PGLOG ${ckptEnd}`,
      "RESULT tab recompute pglog lock_waits=2 checkpoints=2",
    ]);
    expect(pglogOutputLines([])).toEqual(["RESULT tab recompute pglog lock_waits=0 checkpoints=0"]);
  });

  test("pglogCli reads the file and prints the matched lines and summary", () => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-pglog-"));
    const printed: string[] = [];
    const spy = spyOn(console, "log").mockImplementation((...parts: unknown[]) => {
      printed.push(parts.join(" "));
    });
    try {
      const file = join(dir, "postgres.json");
      writeFileSync(file, `${[noiseJson, ckptStart, lockWait1].join("\n")}\n`);
      expect(pglogCli(["--file", file])).toBe(0);
      expect(printed).toEqual([
        `PGLOG ${ckptStart}`,
        `PGLOG ${lockWait1}`,
        "RESULT tab recompute pglog lock_waits=1 checkpoints=1",
      ]);
    } finally {
      spy.mockRestore();
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("the project-timeline recompute summary", () => {
  const line = (view: string, readMs: number, tail: string) =>
    `time=2026-12-02T01:00:00.000Z level=INFO msg="dispatch: delivery live recompute view=${view} cause=change elapsed_ms=10 prs=5 runs=5 subscribers=2 sent=2 read_ms=${readMs.toFixed(1)} compute_ms=0.5 encode_ms=0.1 revision_ms=0.1 diff_ms=0.1 read_cards_ms=0.0 read_priority_ms=0.0 read_facts_ms=0.0 read_grow_ms=0.0 read_open_ms=0.0 read_open_grow_ms=0.0 read_cursor_ms=0.0 read_wait_ms=0.0 read_other_ms=${readMs.toFixed(1)} marks=job:1${tail}"`;

  test("counts patched and full project-timeline reads apart with quantiles and fallback counts", () => {
    const lines = [
      line("evals", 50.0, ""),
      line("project-timeline", 10.0, " read=patched"),
      line("project-timeline", 20.0, " read=patched"),
      line("project-timeline", 30.0, " read=patched"),
      // An expiry recompute names no read= and is ignored.
      line("project-timeline", 0.0, ""),
      // Full reads: one with no fallback (counts as fallback=none), two F3, one cap.
      line("project-timeline", 100.0, " read=full"),
      line("project-timeline", 120.0, " read=full fallback=F3"),
      line("project-timeline", 200.0, " read=full fallback=F3"),
      "2026/12/02 01:00:01 dispatch: delivery live recompute view=project-timeline cause=change elapsed_ms=150 prs=5 runs=5 subscribers=2 sent=2 read_ms=140.0 marks=job:1 read=full fallback=cap",
      'time=2026-12-02T01:00:02.000Z level=INFO msg="dispatch: delivery live hub timed a recompute" view=project-timeline read_ms=999.0 read=full',
    ];
    const summary = timelineRecomputeSummary(lines);
    expect(summary.reads[0]).toEqual({
      read: "patched",
      count: 3,
      medianMs: 20,
      p90Ms: 28,
      maxMs: 30,
    });
    expect(summary.reads[1]).toEqual({
      read: "full",
      count: 4,
      medianMs: 130,
      p90Ms: 182,
      maxMs: 200,
    });
    expect(timelineRecomputeLines(lines)).toEqual([
      "RESULT tab recompute timeline read=patched count=3 read_ms_median=20.0 read_ms_p90=28.0 read_ms_max=30.0",
      "RESULT tab recompute timeline read=full count=4 read_ms_median=130.0 read_ms_p90=182.0 read_ms_max=200.0",
      "RESULT tab recompute timeline fallback=F3 count=2",
      "RESULT tab recompute timeline fallback=cap count=1",
      "RESULT tab recompute timeline fallback=none count=1",
    ]);
    expect(timelineRecomputeLines([])).toEqual([
      "RESULT tab recompute timeline read=patched count=0 read_ms_median=none read_ms_p90=none read_ms_max=none",
      "RESULT tab recompute timeline read=full count=0 read_ms_median=none read_ms_p90=none read_ms_max=none",
    ]);
  });

  test("timelineCli reads the serverlog file and prints the summary lines", () => {
    const dir = mkdtempSync(join(tmpdir(), "evalbench-timeline-"));
    const printed: string[] = [];
    const spy = spyOn(console, "log").mockImplementation((...parts: unknown[]) => {
      printed.push(parts.join(" "));
    });
    try {
      const file = join(dir, "server.serverlog");
      writeFileSync(
        file,
        `${[
          line("project-timeline", 5.5, " read=patched"),
          line("project-timeline", 80.2, " read=full fallback=F4"),
        ].join("\n")}\n`
      );
      expect(timelineCli(["--serverlog", file])).toBe(0);
      expect(printed).toEqual([
        "RESULT tab recompute timeline read=patched count=1 read_ms_median=5.5 read_ms_p90=5.5 read_ms_max=5.5",
        "RESULT tab recompute timeline read=full count=1 read_ms_median=80.2 read_ms_p90=80.2 read_ms_max=80.2",
        "RESULT tab recompute timeline fallback=F4 count=1",
      ]);
    } finally {
      spy.mockRestore();
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("phase C refresher day reads", () => {
  const drive = ["MARK phase C began_unix_us=1000", "MARK phase C ended_unix_us=2000"];
  const page = (at: number, tail: string) => `msg="${LOGGED.page}" read_unix_us=${at} ${tail}`;

  test("counts and times each kind and reports fallback counts and the largest kept size", () => {
    const lines = [
      page(999, "day_reads=kept naming_ms=999 kept_bytes=999"),
      page(1000, "day_reads=kept naming_ms=10 kept_bytes=100"),
      page(1200, "day_reads=kept naming_ms=20 kept_bytes=300"),
      page(1400, "day_reads=full fallback=K1 naming_ms=30 kept_bytes=400"),
      page(1600, "day_reads=full fallback=K1 naming_ms=50 kept_bytes=200"),
      page(1800, "day_reads=full fallback=cap naming_ms=70 kept_bytes=0"),
      page(2000, "day_reads=full fallback=K5 naming_ms=999 kept_bytes=999"),
      'msg="another step" read_unix_us=1500 day_reads=kept naming_ms=999 kept_bytes=999',
    ];
    expect(daysReadLine(lines, drive)).toBe(
      "RESULT tab recompute daysread phase=C kept=2 kept_naming_ms_median=15.0 " +
        "kept_naming_ms_p90=19.0 kept_naming_ms_max=20.0 full=3 full_naming_ms_median=50.0 " +
        "full_naming_ms_p90=66.0 full_naming_ms_max=70.0 fallbacks=[K1:2,cap:1] max_kept_bytes=400"
    );
  });

  test("does not count another phase and distinguishes missing bounds from an empty sample", () => {
    expect(daysReadLine([], ["MARK phase C began_unix_us=1000"])).toBeNull();
    expect(daysReadLine([], drive)).toContain(
      "full_naming_ms_max=none fallbacks=[] max_kept_bytes=0"
    );
  });
});

describe("the recompute drive's UTC midnight guard", () => {
  const midnight = Date.parse("2026-12-03T00:00:00Z");

  test.each([
    ["far from midnight", midnight - 60 * 60_000, 60_000, 0],
    ["ends a millisecond before midnight", midnight - 60_001, 60_000, 0],
    ["ends exactly at midnight", midnight - 60_000, 60_000, 63_000],
    ["ends past midnight", midnight - 10_000, 60_000, 13_000],
    ["starts at midnight", midnight, 60_000, 3_000],
    ["starts within the grace period", midnight + 1, 60_000, 2_999],
    ["starts at the end of the grace period", midnight + 3_000, 60_000, 0],
  ] as const)("%s", (_name, now, phaseMs, waitMs) => {
    expect(phaseMidnightWaitMs(now, phaseMs)).toBe(waitMs);
  });

  test("a phase budget that cannot fit in a day is refused", () => {
    expect(() => phaseMidnightWaitMs(midnight, 86_400_000)).toThrow("does not fit");
  });

  test("a later scheduled write can overlap earlier writes' pass waits", () => {
    expect(
      phaseBudgetMs(
        [
          { atMs: 0 },
          { waitPass: true, delayMs: 50 },
          { atMs: 4_000 },
          { waitPass: true, timeoutMs: 2_000, delayMs: 25 },
          { atMs: 8_000 },
        ],
        0,
        0
      )
    ).toBe(8_300);
  });

  test("reserves time for consecutive pass waits, both settles and I/O", () => {
    expect(
      phaseBudgetMs(
        [
          {},
          { waitPass: true, timeoutMs: 5_000, delayMs: 50 },
          { waitPass: true, timeoutMs: 5_000, delayMs: 5 },
        ],
        180_000,
        15_000
      )
    ).toBe(385_055);
  });
});

test("the live log distinguishes departed views and new subscriptions without snapshots", () => {
  const page = new EventEmitter();
  const socket = Object.assign(new EventEmitter(), { url: () => "ws://localhost/ws/live" });
  const log = new LiveLog(false);
  const replay = new Replay(log);
  log.onFrame = (frame) => replay.apply(frame);
  log.listen(page as unknown as Page);
  page.emit("websocket", socket);

  const send = (frame: object) => socket.emit("framesent", { payload: JSON.stringify(frame) });
  const receive = (frame: object) =>
    socket.emit("framereceived", { payload: JSON.stringify(frame) });
  const oldView = { kind: "evals", query: "kind=ci&compare_from=2026-06-17&compare_to=2026-09-09" };
  const newView = { kind: "evals", query: "kind=ci&compare_from=2026-06-18&compare_to=2026-09-10" };
  send({ type: "subscribe", sub: "old", view: oldView });
  receive({ type: "snapshot", sub: "old", body: {} });
  expect(log.activeSubs.has("old")).toBe(true);
  expect(replay.states.has("old")).toBe(true);

  send({ type: "unsubscribe", sub: "old" });
  send({ type: "subscribe", sub: "new", view: newView });
  expect([...log.activeSubs.keys()]).toEqual(["new"]);
  expect(log.views.get("old")).toEqual(oldView);
  expect(replay.states.has("new")).toBe(false);
  receive({ type: "snapshot", sub: "new", body: {} });
  expect(replay.states.has("new")).toBe(true);

  socket.emit("close");
  expect(log.activeSubs.size).toBe(0);
});

describe("the recompute drive's dropped leaves", () => {
  const first: DroppedWrite = { id: "job:12", run_id: "12", job_id: "release / production" };
  const second: DroppedWrite = { id: "job:13", run_id: "13", job_id: "release / production" };
  const distinct = [first, second];
  const sameRun = [first, { id: "job:12b", run_id: "12", job_id: "release / verify" }];
  const sameDeploy = [
    { ...first, deploy_id: "deploy-3" },
    { ...second, deploy_id: "deploy-3" },
  ];

  test("a view the page left is not stale even when a fresh GET matches the expectation", () => {
    expect(droppedLeafVerdict(9, { value: 8 }, 8, distinct, false)).toBe("page-left-view");
    expect(droppedLeafVerdict(9, null, 8, distinct, false)).toBe("page-left-view");
  });

  test("a fresh GET at the expectation identifies a stale view even when writes share a run", () => {
    expect(droppedLeafVerdict(9, { value: 8 + 1e-10 }, 8, sameRun, true)).toBe("stale-view");
  });

  test("the GET and page agree at the wrong value for writes on distinct runs", () => {
    expect(droppedLeafVerdict(9, { value: 9 }, 8, distinct, true)).toBe("stored-differs");
  });

  test("the GET and page agree at the wrong value for writes on the same run or deploy", () => {
    expect(droppedLeafVerdict(9, { value: 9 }, 8, sameRun, true)).toBe("steps-differ");
    expect(droppedLeafVerdict(9, { value: 9 }, 8, sameDeploy, true)).toBe("steps-differ");
  });

  test("a held view with a failed GET or three different values is inconclusive", () => {
    expect(droppedLeafVerdict(9, { value: 7 }, 8, distinct, true)).toBe("inconclusive");
    expect(droppedLeafVerdict(undefined, { error: "GET answered 503" }, 8, distinct, true)).toBe(
      "inconclusive"
    );
    expect(droppedLeafVerdict(undefined, { value: undefined }, 8, distinct, true)).toBe(
      "stored-differs"
    );
  });

  const leaf: DroppedLeaf = {
    view: 'evals  {"preset":84} kind=delivery&limit=200',
    leaf: pathText([
      ["f", "items"],
      ["k", "ACME/deploy-frequency"],
      ["f", "series"],
      ["s", "deploys"],
      ["f", "days"],
      ["d", "2026-11-16"],
      ["f", "statistics"],
      ["f", "deploys"],
    ]),
    start: 10,
    pageEnd: 9,
    step: -1,
    writes: distinct,
    dayWrites: [...distinct, { id: "facts:ACME-9" }],
  };
  const prefix =
    'tab recompute dropped phase=B page=page2 view="evals  {\\"preset\\":84} kind=delivery&limit=200" ' +
    'leaf="f:items / k:ACME/deploy-frequency / f:series / s:deploys / f:days / d:2026-11-16 / f:statistics / f:deploys"';

  test("the line includes the sampled values, expectation, and every write id on the day", () => {
    expect(droppedLeafLine("B", "page2", leaf, { value: 8 }, true)).toBe(
      `${prefix} start=10 page_end=9 route_end=8 writes=2 step=-1 expected=8 verdict=stale-view ` +
        'write_ids=[{"id":"job:12","run_id":"12","job_id":"release / production"},' +
        '{"id":"job:13","run_id":"13","job_id":"release / production"},{"id":"facts:ACME-9"}]'
    );
    expect(droppedLeafLine("B", "page2", leaf, { value: 9 }, true)).toContain(
      "route_end=9 writes=2 step=-1 expected=8 verdict=stored-differs"
    );
    expect(
      droppedLeafLine(
        "B",
        "page2",
        { ...leaf, writes: sameRun, dayWrites: sameRun },
        { value: 9 },
        true
      )
    ).toContain(
      "route_end=9 writes=2 step=-1 expected=8 verdict=steps-differ " +
        'write_ids=[{"id":"job:12","run_id":"12","job_id":"release / production"},' +
        '{"id":"job:12b","run_id":"12","job_id":"release / verify"}]'
    );
    expect(droppedLeafLine("B", "page2", leaf, { error: "GET answered 503" }, true)).toContain(
      "route_end=unread writes=2 step=-1 expected=8 verdict=inconclusive"
    );
  });

  test("the line for a departed view does not require a route read", () => {
    expect(droppedLeafLine("B", "page2", leaf, null, false)).toContain(
      "route_end=unread writes=2 step=-1 expected=8 verdict=page-left-view"
    );
  });

  test("a GET body supplies the same keyed series and day path as a live snapshot", () => {
    const state = stateOf({
      items: [
        {
          id: "ACME/deploy-frequency",
          series: [
            {
              series: "deploys",
              days: [
                { day: "2026-11-15", statistics: { deploys: 3 } },
                { day: "2026-11-16", statistics: { deploys: 8 } },
              ],
            },
          ],
        },
      ],
    });
    expect(leafAt(state, pathOf(leaf.leaf))).toBe(8);
  });
});

describe("viewGetPath", () => {
  const at = new Date("2026-11-17T18:00:00Z");

  test("the evals GET keeps the kind, compare range and limit and resolves the same preset", () => {
    const path = viewGetPath(
      {
        kind: "evals",
        project: "ACME",
        window: { preset: 84 },
        query: "kind=delivery&compare_from=2026-06-02&compare_to=2026-08-25&limit=200",
      },
      at
    );
    expect(path).toBe(
      "/api/v1/projects/ACME/evals?kind=delivery&compare_from=2026-06-02&compare_to=2026-08-25&limit=200" +
        "&from=2026-08-25T18%3A00%3A00.000Z&to=2026-11-17T18%3A00%3A00.000Z"
    );
  });

  test("the layout GET keeps both card keys and the explicit window", () => {
    const path = viewGetPath(
      {
        kind: "evals-layout",
        project: "ACME",
        window: { from: "2026-10-20T00:00:00Z", to: "2026-11-17T00:00:00Z" },
        query: "kind=legion&card=work-time&card=rework",
      },
      at
    );
    expect(path).toBe(
      "/api/v1/projects/ACME/evals-layout?kind=legion&card=work-time&card=rework" +
        "&from=2026-10-20T00%3A00%3A00Z&to=2026-11-17T00%3A00%3A00Z"
    );
  });
});
