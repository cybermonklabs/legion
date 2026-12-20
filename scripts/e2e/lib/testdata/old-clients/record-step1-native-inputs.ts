// Writes step1-native-inputs.json beside this file from the evidence directory of one
// c-old-clients step 1 run (`live-conversation.ts --main-web`), whose two views read one set of
// sessions: the phase "Oh My Pi native inputs" as main's view (baseline-main-trace.zip) and the
// head's (baseline-trace.zip) drew it live and after the reload, and the Pi journal rows of the
// cases the test judges.
//
//   bun scripts/e2e/lib/testdata/old-clients/record-step1-native-inputs.ts EVIDENCE
//
// Each observation's rows are read from the last snapshot of its page's DOM in the trace, before
// the phase's reload for the live observation and after it for the reload's, that draws the rows
// the run's report of the page recorded of that observation (`rows of the page`), as
// `ConversationPage.rows` reads a row. Its frames are those its page's socket carried before that
// snapshot: live frames, or the reload's replay. The run checks each row against the report's
// record of it, then keeps the words and frames of the cases' own rows and the Send rows alone:
// every other row keeps its id, style and source heading, with no words, in both views, and each
// page keeps its first rows and the rows the cases take.
import { execFileSync } from "node:child_process";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Row, Wire } from "../../live-conversation-browser";
import { pageRecord } from "../../live-conversation-check";
import { PAGE_ROWS, type PageRecord } from "../../live-conversation-reference";
import { blocks, type Fields, fields, text } from "../../live-conversation-runtime";

const phase = "Oh My Pi native inputs";
/** The cases the test judges, whose rows keep their words and frames. */
const caseKinds = ["hidden Envoy card", "Dispatch Send"];

const evidence = process.argv[2];
if (evidence === undefined) {
  throw new Error("Name the evidence directory of a c-old-clients step 1 run");
}
const fixture = join(import.meta.dir, "step1-native-inputs.json");

type Node = string | [string, Record<string, string>, ...unknown[]] | [[number, number]];
type Element = { name: string; attrs: Record<string, string>; children: (Element | string)[] };
type SocketMessage = { type: string; time: number; data: string };
/** A trace of one view: each snapshot of its page, with its rows, its time on the trace's clock
 *  (`at`) and on the wall's (`wallTime`), the trace's time of each reload, and the messages of
 *  each socket its page opened, by wall time, in the order it opened them. */
type Trace = {
  pages: { at: number; wallTime: number; rows: Row[] }[];
  reloads: number[];
  sockets: SocketMessage[][];
};
type Reading = { rows: Row[]; frames: Wire[] };

const isReference = (node: unknown): node is [[number, number]] =>
  Array.isArray(node) && Array.isArray(node[0]);
const textOf = (node: Element | string): string =>
  typeof node === "string" ? node : node.children.map(textOf).join("");
const all = (node: Element | string, keep: (element: Element) => boolean): Element[] =>
  typeof node === "string"
    ? []
    : [...(keep(node) ? [node] : []), ...node.children.flatMap((child) => all(child, keep))];
const byTestId = (node: Element, id: string) =>
  all(node, (element) => element.attrs["data-testid"] === id)[0];

/** A row as `ConversationPage.rows` reads it, from a snapshot's element of the row. */
function rowOf(node: Element): Row {
  const prose = all(node, (element) =>
    (element.attrs.class ?? "").split(" ").includes("dispatch-markdown")
  );
  const source = byTestId(node, "agent-event-source");
  const body = byTestId(node, "agent-event-body");
  const model = byTestId(node, "agent-message-model");
  return {
    dispatchTurn: node.attrs["data-dispatch-turn"] ?? null,
    event: {
      source: source ? textOf(source) : null,
      body: body ? textOf(body) : null,
      expanded: byTestId(node, "agent-event-toggle")?.attrs["aria-expanded"] ?? null,
    },
    id: node.attrs["data-message-id"] ?? "",
    model: model ? textOf(model) : "",
    pending:
      all(node, (element) => element.attrs["data-markdown-pending"] !== undefined).length > 0,
    pictures: [],
    reasoning: [],
    testId: node.attrs["data-testid"] ?? "",
    text: prose.map(textOf),
    tools: [],
  };
}

function readTrace(zip: string): Trace {
  const unzip = (member: string) =>
    execFileSync("unzip", ["-p", zip, member], { maxBuffer: 1 << 30 }).toString("utf8");
  const lines = (member: string) =>
    unzip(member)
      .split("\n")
      .filter((line) => line.startsWith("{"))
      .map((line) => JSON.parse(line));
  const events = lines("trace.trace");
  const snapshots = events
    .filter((event) => event.type === "frame-snapshot")
    .map((event) => event.snapshot);
  // A snapshot's node is an element, a text, or the node of an earlier snapshot of the frame, by
  // how many snapshots ago and its index among that snapshot's nodes in post-order.
  const nodes = new Map<number, Node[]>();
  const nodesOf = (at: number): Node[] => {
    const known = nodes.get(at);
    if (known) return known;
    const list: Node[] = [];
    const visit = (node: Node) => {
      if (typeof node === "string") list.push(node);
      else if (!isReference(node)) {
        for (const child of node.slice(2) as Node[]) visit(child);
        list.push(node);
      }
    };
    visit(snapshots[at].html as Node);
    nodes.set(at, list);
    return list;
  };
  const resolve = (node: Node, at: number): Element | string => {
    if (typeof node === "string") return node;
    if (isReference(node)) {
      const from = at - node[0][0];
      return resolve(nodesOf(from)[node[0][1]] as Node, from);
    }
    const [name, attrs, ...children] = node;
    return {
      name,
      attrs: attrs ?? {},
      children: (children as Node[]).map((child) => resolve(child, at)),
    };
  };
  const sockets = execFileSync("unzip", ["-Z1", zip])
    .toString("utf8")
    .split("\n")
    .filter((member) => /^resources\/[0-9a-f]+\.jsonl$/.test(member))
    .map((member) => lines(member) as SocketMessage[])
    .sort((a, b) => (a[0]?.time ?? 0) - (b[0]?.time ?? 0));
  return {
    pages: snapshots.map((snapshot, at) => ({
      at: Number(snapshot.timestamp),
      wallTime: Number(snapshot.wallTime),
      rows: all(
        resolve(snapshot.html as Node, at),
        (element) => element.attrs["data-message-id"] !== undefined
      ).map(rowOf),
    })),
    reloads: events
      .filter((event) => event.type === "before" && event.method === "reload")
      .map((event) => Number(event.startTime)),
    sockets,
  };
}

/** Whether a page draws the rows `recorded` holds, in its order. */
function drawsRecorded(recorded: PageRecord, rows: readonly Row[]): boolean {
  const drawn = pageRecord(rows, new Map());
  const ids = (page: PageRecord) =>
    JSON.stringify([page.rows, page.sends].map((list) => list.map(({ id }) => id)));
  return ids(drawn) === ids(recorded);
}

/**
 * One observation of a view: the last snapshot of `trace`, on the side of the phase's reload
 * (`reload`) `after` names, that draws the rows `recorded` holds, and the frames of `ids` its
 * page's socket carried before it, live frames or the reload's replay.
 */
function observation(
  trace: Trace,
  reload: number,
  recorded: PageRecord,
  after: boolean,
  ids: ReadonlySet<string>
): Reading {
  const page = trace.pages.findLast(
    (shown) =>
      (after ? shown.at > reload : shown.at < reload) && drawsRecorded(recorded, shown.rows)
  );
  if (page === undefined) throw new Error(`No snapshot draws ${phase}'s recorded rows`);
  const socket = trace.sockets.findLast(
    (messages) => (messages[0]?.time ?? Infinity) < page.wallTime
  );
  const latest = new Map<string, Fields>();
  for (const { type, time, data } of socket ?? []) {
    if (type !== "receive" || time > page.wallTime) continue;
    const message = fields(JSON.parse(data));
    if (message.type !== "agent" || message.event !== (after ? "replay" : "frame")) continue;
    const carried = after ? blocks(fields(message.data).frames) : [fields(message.data)];
    for (const frame of carried) {
      const id = text(fields(frame.message).id);
      if (frame.kind !== "message" || !ids.has(id)) continue;
      const before = latest.get(id);
      if (before === undefined || Number(frame.seq) >= Number(before.seq)) latest.set(id, frame);
    }
  }
  const mode = after ? "replay" : "frame";
  return { rows: page.rows, frames: [...latest.values()].map((frame) => ({ frame, mode })) };
}

const read = (name: string) => blocks(JSON.parse(readFileSync(join(evidence, name), "utf8")).cases);
const views = {
  main: {
    trace: readTrace(join(evidence, "baseline-main-trace.zip")),
    cases: read("main-view.json"),
  },
  head: { trace: readTrace(join(evidence, "baseline-trace.zip")), cases: read("report.json") },
};
const ofPhase = (cases: Fields[], kind: string) =>
  cases.filter((item) => item.phase === phase && item.kind === kind);
const observations = [
  ["live", "beforeReload"],
  ["reload", "afterReload"],
] as const;

/** The frames the cases' rows are read against. */
const caseFrames = new Set(
  Object.values(views).flatMap(({ cases }) =>
    caseKinds.flatMap((kind) =>
      ofPhase(cases, kind).flatMap((item) =>
        observations.flatMap(([, key]) =>
          blocks(fields(item[key]).rows).map((drawn) => text(drawn.frameId))
        )
      )
    )
  )
);
/** The rows that keep their words: the cases' own and every Send row. */
const caseRows = new Set<string>();

const readings = Object.fromEntries(
  Object.entries(views).map(([name, { trace, cases }]) => {
    const recordedPage = fields(ofPhase(cases, PAGE_ROWS)[0]?.page);
    // The phase's reload: the first after a snapshot of its live rows.
    const live = recordedPage.beforeReload as PageRecord;
    const reload = trace.reloads.find((time) =>
      trace.pages.some((page) => page.at < time && drawsRecorded(live, page.rows))
    );
    if (reload === undefined) throw new Error(`${name}: no reload after a snapshot of ${phase}`);
    return [
      name,
      Object.fromEntries(
        observations.map(([when, key]) => {
          const recorded = recordedPage[key] as PageRecord;
          const seen = observation(trace, reload, recorded, when === "reload", caseFrames);
          const messages = new Map(
            seen.frames.map(({ frame }) => [text(fields(frame.message).id), frame])
          );
          // Each row as the report of the page recorded it, by its id, style and heading, and a
          // case's own row and a Send row by its words and its frame's words too.
          const drawn = pageRecord(seen.rows, messages);
          for (const [mine, theirs] of [
            [drawn.rows, recorded.rows],
            [drawn.sends, recorded.sends],
          ] as const) {
            for (const [at, row] of theirs.entries()) {
              const got = mine[at];
              const kept = caseFrames.has(row.id) || theirs === recorded.sends;
              if (kept) caseRows.add(row.id);
              if (
                got?.id !== row.id ||
                got.style !== row.style ||
                got.source !== row.source ||
                (kept && JSON.stringify(got.words) !== JSON.stringify(row.words))
              ) {
                throw new Error(
                  `${name}, ${when}: ${row.id} is not drawn as the report recorded it`
                );
              }
            }
          }
          for (const item of caseKinds.flatMap((kind) => ofPhase(cases, kind))) {
            for (const row of blocks(fields(item[key]).rows)) {
              if (!messages.has(text(row.frameId))) {
                throw new Error(
                  `${name}, ${when}: no frame ${text(row.frameId)} of ${text(item.kind)}`
                );
              }
            }
          }
          return [when, seen];
        })
      ),
    ];
  })
) as Record<"main" | "head", Record<"live" | "reload", Reading>>;

/** How many of a page's first rows the fixture keeps, beside the rows the cases take: the
 *  hidden Envoy card's two are among them, at 5 and 10. */
const keptRows = 12;

/** A row no case takes: its id, style and heading alone. */
const withoutWords = (row: Row): Row =>
  caseRows.has(row.id)
    ? row
    : {
        ...row,
        event: { ...row.event, body: row.event.body === null ? null : "" },
        model: "",
        text: [],
      };

// The journal rows the cases select: the hidden Envoy card's, and the Dispatch Send's own row,
// which carries the Send's stored message as its tag.
const sessions = join(evidence, "stack", "sessions", "pi", "sessions");
const journal = readdirSync(sessions)
  .sort()
  .flatMap((name) => readFileSync(join(sessions, name), "utf8").split("\n"))
  .filter((line) => line.startsWith("{"))
  .map((line) => JSON.parse(line) as Fields)
  .filter((row) => {
    const message = fields(row.message);
    return (
      (row.customType === "envoy-message" &&
        row.display === false &&
        text(row.content).includes("CONVERSATION-CTX-ENVOY-HIDDEN")) ||
      (message.role === "user" &&
        typeof message.tag === "string" &&
        JSON.stringify(message.content).includes("CONVERSATION-PI-DISPATCH"))
    );
  });
if (journal.length !== caseKinds.length) {
  throw new Error(`Found ${journal.length} journal rows of the cases, not ${caseKinds.length}`);
}

writeFileSync(
  fixture,
  `${JSON.stringify(
    {
      phase,
      journal,
      ...Object.fromEntries(
        Object.entries(readings).map(([name, both]) => [
          name,
          Object.fromEntries(
            Object.entries(both).map(([when, { rows, frames }]) => [
              when,
              {
                rows: rows
                  .filter((row, at) => at < keptRows || caseRows.has(row.id))
                  .map(withoutWords),
                frames,
              },
            ])
          ),
        ])
      ),
    },
    null,
    2
  )}\n`
);
execFileSync("bunx", ["biome", "format", "--write", fixture], { stdio: "inherit" });
