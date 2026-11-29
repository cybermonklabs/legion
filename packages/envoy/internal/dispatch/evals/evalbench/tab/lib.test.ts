// Every load's reading of Chromium's trace (lib.ts's mainThreadTasks and busyIn), over a trace
// written by hand in Chromium's JSON form, and its split by part on a line (partsText); the
// compiles of a load and the code cache they consumed (codeCacheOf); the node's CPU (cpuOf,
// speedFields); and the rule each time is judged by (INFRA-979's ruling,
// dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0, as its rulings of 2026-11-29
// amend it, dispatch://INFRA-2918/comment/1d5d8c4f-0ea7-40ec-9f90-65715eabf0e6 and
// dispatch://INFRA-2918/comment/28ffdd9c-b789-44a7-b9dc-8d5d8054f35c): the host's speed and each
// moment's judged time (speedOf, judge, judgedByRule), the first screen (inFirstScreen,
// screenPaint) and a section box's size (boxChange); and the first payload's split by frame, eval
// item and member (splitPayload), every text of it measured on the wire in one call (payloadTexts,
// wireOf), and its lines at sizes an injected measure gives (payloadSplitLines).
import { describe, expect, test } from "bun:test";

import {
  boxChange,
  busyIn,
  chromiumAtLeast,
  codeCacheOf,
  cpuOf,
  inFirstScreen,
  judge,
  judgedByRule,
  type MeasureWire,
  MODULE_CACHE_CHROMIUM,
  mainThreadTasks,
  type PayloadFrame,
  partsText,
  payloadSplitLines,
  payloadTexts,
  type SectionPaint,
  screenPaint,
  speedFields,
  speedOf,
  splitPayload,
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
    "model name\t: AMD EPYC 7B13",
    "flags\t\t: fpu vme",
    "",
    "processor\t: 1",
    "vendor_id\t: AuthenticAMD",
    "model name\t: AMD EPYC 7B13 (a later line is not read)",
    "",
  ].join("\n");

  test("the first model name and every logical CPU", () => {
    expect(cpuOf(x86)).toEqual({ model: "AMD EPYC 7B13", logical: 2 });
    // An Arm node's cpuinfo names no model; an empty or unread one names nothing.
    expect(
      cpuOf("processor\t: 0\nCPU part\t: 0xd0c\n\nprocessor\t: 1\nCPU part\t: 0xd0c\n")
    ).toEqual({
      model: null,
      logical: 2,
    });
    expect(cpuOf("")).toEqual({ model: null, logical: 0 });
    expect(cpuOf("processor\t: 0\nmodel name\t:   \n")).toEqual({ model: null, logical: 1 });
  });

  test("the CPU model a JSON string beside the index and the machine type, or unread", () => {
    const fields = speedFields(speedOf(2400), "node-a", "e2-standard-32", {
      model: 'Intel(R) Xeon(R) CPU @ 2.20GHz "B"',
      logical: 32,
    });
    expect(fields).toBe(
      "index=2400 reference_index=1500 scale=1.6 node=node-a instance_type=e2-standard-32 " +
        'cpu_model="Intel(R) Xeon(R) CPU @ 2.20GHz \\"B\\"" logical_cpus=32'
    );
    expect(speedFields(null, "", "", { model: null, logical: 0 })).toBe(
      "index=none reference_index=1500 scale=none node=unnamed instance_type=unread " +
        "cpu_model=unread logical_cpus=unread"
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
