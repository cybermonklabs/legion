// The Evals tab's first paint in a browser that has opened the tab twice before, against a server
// just restarted (dispatch://INFRA-2918, T27, checks k4 and k19 of the Verification document's
// v28, measured as INFRA-979's ruling on the first screen and the machine says,
// dispatch://INFRA-2918/comment/75af800e-9db9-47d9-9c4d-427b0cff36c0, as its rulings of 2026-11-29
// amend it, dispatch://INFRA-2918/comment/1d5d8c4f-0ea7-40ec-9f90-65715eabf0e6 and
// dispatch://INFRA-2918/comment/28ffdd9c-b789-44a7-b9dc-8d5d8054f35c): run by evalbench/run.sh's
// `tab` command, once per case.
//
// The loads. A signed-in reader's Chromium keeps one profile on disk (lib.ts's launchReader, under
// --profile), every page 1440×900 at device scale 1 and never scrolled, and opens the tab three
// times in a new page, each the first reader of a server just started (the handshake below), each
// after a wait of --quiet seconds for the server's start to settle: the cold load, while the
// profile is still empty; the warm run, after that one load; and the timed load, after those two.
// V8 compiles a script on its first run, compiles it again and stores the code beside the cached
// script on its second (a warm run), and runs that stored code on the third (a hot run:
// https://v8.dev/blog/code-caching-for-devs), so the timed load is a hot run, the one a reader who
// has opened the tab twice since a deploy gets. The case judges the timed load alone. The cold
// load and the warm run are each judged the same way and bound by nothing: each prints a `RECORD
// tab paint load=cold|warm-run` line, and its first paint goes on the case's line beside the
// timed one. The cold load also loads the app's JavaScript into the profile: its line gives the
// bundle's size and its load time.
//
// The machine. Before the loads the script measures the host's Lighthouse BenchmarkIndex in the
// reader's Chromium (lib.ts's benchmarkIndex) and reads the node's CPU model and logical CPUs from
// /proc/cpuinfo (lib.ts's readCpu). Every load runs with no CPU throttling, whatever the index,
// and is traced from just before its navigation until every section, and in the author case the
// narrowed cards, have been drawn (lib.ts's TRACE_CATEGORIES, in a plain run and a split run
// alike); each of its times is judged as the larger of its scaled time, its waits plus its
// main-thread time × index ÷ 1500, and its raw time (lib.ts's judge), the main-thread time the
// trace's busy time before the moment (lib.ts's mainThreadTasks, busyIn). A judged time that does
// not follow that rule fails (lib.ts's judgedByRule). A load run under CPU throttling has no judged
// time, so a timed load run so fails the case. Each load's line also splits the main thread's time
// before its first paint by part (`first_paint_busy_parts`: script, style and layout, paint,
// garbage collection, parse, other; lib.ts's busyIn and partsText).
//
// The driver's CPU limit. The pod holds the driver's container, bun and Chromium, to its CPU limit,
// and the kernel throttles it there, which ruling 75af800e forbids during a judged load (its point
// B, dispatch://INFRA-2918/comment/69b1a80f-80bd-4093-a76f-038979a1c726). So right before each
// load's navigation and right after its last moment (every section drawn and, in the author case,
// the narrowed cards) the step reads the driver's cgroup v2 cpu.stat (lib.ts's readCpuStat,
// cpuSpan), and each load's line states the periods the kernel throttled the driver in and how
// long (`throttled_periods`, `throttled_ms`, `unread` where the file cannot be read). A load whose
// count moved is not judged (lib.ts's cpuThrottled): its judged times are none, and a `THROTTLED
// tab paint` line names it; a case whose every timed load was throttled fails by name, so a
// throttled run never passes. A load whose throttling is unread is judged as
// before. Each load also prints a `RESULT tab driver cpu step=paint_load:<case>:<load>` line, the
// driver's CPU time over the load, its wall time and the cores it kept busy on average
// (lib.ts's driverCpuLine); run.sh and job.sh print the same line for each case, the recompute
// drive and the web app's build.
//
// The proof that the timed load is hot: its trace holds at least one compile of a script that ran
// on code V8 had stored for it (lib.ts's codeCacheOf): `hot_compiles`, of which `hot_v8_compile`
// are classic scripts' v8.compile events and `hot_v8_compile_module` module scripts'
// v8.compileModule events (the app's own scripts are modules), with the stored code's bytes
// (`cache_consumed_bytes`), each compile whose stored code V8 rejected (`cache_rejected`) and every
// compile of the page (`compiles`). A timed load with none fails. Every load's line carries the
// same fields. With --fresh-profile 1 (run.sh's EVALBENCH_FRESH_PROFILE=1), the checks' negative
// control, each load runs in a Chromium of its own on a fresh profile, so no load has stored code
// to run and the timed load's FAIL line shows.
//
// In an interleaved run (run.sh's tab with EVALBENCH_INTERLEAVE_PAIRS: a frozen web build and the
// candidate alternate in one job, on one host, so a cut smaller than the spread between hosts can
// be measured) run.sh runs this step once per case, variant and pair, each time on a server that
// serves that variant's web build and in a profile of its own, with --variant <candidate|frozen>
// and --pair <i>. It runs the same three loads and prints the same lines, and every RESULT,
// RECORD, FAIL and THROTTLED line it prints carries `variant=… pair=…` after its `rate=` (lib.ts's
// tagLines); the timed load's line holds its raw, scaled and judged first paint as in any run,
// which lib.ts's interleaved summary ratios across the pairs. The two flags are named together.
//
// A split run's `RESULT tab paint dom` line counts the timed load's DOM at its first paint: the
// split's instrument counts the page's elements, its SVG elements and each section's at each
// presentation of a section's mark or a CI job list, once a frame, and the line takes the count of
// the presentation that ended the first paint (lib.ts's instrument, domAt): its moment from the
// navigation (`at_ms`), the elements, the SVG elements, and each section in the document's order,
// `<id>:<elements>/<svg>:<drawn|box>` as it stood at the first paint, a section outside the case's
// (the merge timeline) by its `data-state` (lib.ts's domLine). The counts read the document's
// elements a few times over at each presentation, work inside the page that a plain run's judged
// numbers must not carry: a plain run's instrument counts nothing, and no dom line prints.
//
// The both-ways run (--both-ways 1, run.sh's EVALBENCH_BOTH_WAYS=1), which judges nothing: after
// the timed load, once more the first reader of a restarted server, a fourth load runs with its CPU
// throttled at index ÷ 1500 (lib.ts's throttle) and each time taken as measured, and a `RECORD tab
// paint both-ways` line sets its times beside the timed load's scaled and judged times. On a host
// whose index is at or below 1500, which no throttling slows to the reference, that line says so
// and no fourth load runs. A plain run makes no fourth load.
//
// Each case's `RESULT tab paint machine` line, and every line that states a judged time, carries
// the index and the scale (index ÷ 1500), each in full, the node (--node), its
// node.kubernetes.io/instance-type (--instance-type, `unread` where the run read none: its reader
// records the type from outside), and its CPU model (`cpu_model`, a JSON string in double quotes,
// `unread` where /proc/cpuinfo names none), its family, model number, stepping and microcode
// (`cpu_family`, `cpu_model_number`, `cpu_stepping`, `cpu_microcode`, which tell apart two CPUs
// whose model names read alike) and logical CPUs (`logical_cpus`): heads are compared
// only between runs on one CPU model. Each moment is stated as `<moment>_raw_ms`,
// `<moment>_scaled_ms` and `<moment>_judged_ms` side by side, then the two parts it is scaled from,
// `<moment>_waits_ms` and `<moment>_main_ms`, each rounded to 0.1 ms; each load's line states the
// CPU throttling it ran under (`cpu_throttle_rate`, none for every load but the both-ways run's
// fourth).
//
// A split run (`--split 1`, run.sh's EVALBENCH_SPLIT=1) explains the numbers a plain run judges,
// and runs instruments that cost the page and the server time of their own (lib.ts's instrument,
// the server's debug lines): its numbers compare one part with another, never with a bound. Every
// run's boot line lists each read of the app's API that began before the first subscribe
// (`api_before_subscribe`) and each that began before the first paint ended (`api_before_paint`),
// each `<path>@<began>-<ended>` (lib.ts's apiReadsBefore). A split run's boot line adds when the
// page made its live socket and when the socket opened, when it sent its first subscribe and its
// first evals view's, and how long the page's long tasks ran before that subscribe. Its `RESULT tab
// paint split` line (item 1 of the architect's ruling on T33's misses,
// dispatch://INFRA-2918/comment/0d0aa027-83af-4a1b-9042-69f5d161ec32) gives, for each view of the
// first payload (`evals.<kind>`, `items.<sort>`, `legion-read`), each time from the navigation,
// when the page sent its subscribe, when the server's recompute of it began and ended and how long
// its steps took (the change position, the read, within it an evals view's snapshot of reads,
// their fold and the delivery freshness, and the encode of the body), how long the socket took to
// encode its snapshot frame and to compress and write it and when the write ended, when the frame
// arrived at the page's handler and when its parse ended, how long the page's long tasks ran
// between the frame's write and that arrival (`busy_before_arrival_ms`), its size, and of the
// server's recomputes of its view that began from the navigation to the first paint, how many
// (`recomputes`), their causes in the order logged (`causes`), the frames they sent and their
// reads' time, each summed (`sent`, `read_ms_all`; lib.ts's recomputesWithin, recomputedOf), so a
// view read twice within the paint shows; when the tab's column first mounted (`tab_mounted_ms`,
// the commit EvalsTab.tsx marks, lib.ts's TAB_MOUNTED_MARK), which the first paint's profile also
// cuts at (`after=tab_mounted`); for each section and CI job list, when its drawing committed and
// when the browser presented it, and for each section when its box was presented; and every long
// task of the page from the navigation to the paint, its start and its length. The server's times
// are its debug lines (lib.ts's LOGGED), which only a split run's server writes, in the log
// --server-log names. Beside it a
// `RESULT tab paint recomputes` line lists every recompute in that window of a view the lines
// above do not time, the narrowed view's and a layout view's among them, each
// `<view>:<evals_kind>:<cause>:<read_ms>:<began_ms>`, with `:narrowed` where a facet narrows it
// (lib.ts's otherRecomputes).
//
// A split run's `RESULT tab paint main` line splits the page's main thread from the navigation to
// the first paint, every task of it however short, where the long tasks show none under 50 ms; it
// tests whether the page's handling and drawing of each frame, each under 50 ms, holds the next
// frame's message event back (T33): how long the thread was busy and how long idle, by part
// (script, style and layout, paint, garbage collection, parse, other);
// every React commit's moment; for each frame of the first payload, in the order they arrived, how
// long the page's own handlers of it ran, how long the thread was busy, by part, between its write
// and its arrival, and, from its arrival to the next frame's (the paint's, for the last), the time
// busy by part and the commits; and every task of 2 ms or more, its start, its length and what it
// was (`frame:<view>`, the task whose handler read that frame; `react`, one that ended a commit;
// else what started it, lib.ts's mainThreadTasks).
//
// A split run's `RESULT tab paint profile` lines name the code that runs the first paint's script:
// V8's CPU profile of the timed load's main thread through the DevTools protocol, sampled every
// 100 µs (lib.ts's startProfile), started before its navigation and stopped once every section has
// drawn and the paint's statements are read, of which only the samples from the navigation to the
// first paint count (the main line's `until_ms`, set in the clock of the load's trace, which the
// profile's samples share; lib.ts's profileOf). Each sampled function is mapped to its source file
// and line through the source maps job.sh builds a split run's web app with (Vite's `--sourcemap
// hidden`, which leaves each script the page runs as a plain build makes it, with no comment that
// names its map) and moves out of what the server serves: --web-dist names the built app and
// --source-maps the directory of its maps, laid out as the app is (lib.ts's sourceMapsOf). The
// lines are a `kind=fn` line for each of the 40 functions of most self time, with its total time,
// each sample counted once however often the function recurs in it, its name as its source names
// it (`fn`, a JSON string) and its place (`src=<file>:<line>`); a `kind=file` line for each of the 30
// source files of most self time, a package's named from the package on, so React's own frames
// count under React's files (`react-dom/cjs/…`); a `kind=app_total` line for each of the 30
// functions of the app's own sources (`packages/dispatch/web/src/`) of most total time, so a
// component shows with its hooks' work and what it renders, its self time beside it; and a
// `kind=total` line: the time sampled and of it idle, Chromium's own work outside script and
// garbage collection, and the self time no map covers (lib.ts's profileLines). Then the same
// samples are cut at each first-payload frame's arrival the main line states, in time order
// (lib.ts's profileSpans): for `after=boot`, from the navigation to the first arrival, and for
// `after=<view>`, from that frame's arrival to the next one's or the first paint, a `kind=window`
// line (its span, its time sampled and of it idle, Chromium's own work and garbage collection),
// a `kind=window_file` line for each of its 8 source files of most self time, and a
// `kind=window_app` line for each of its 8 app functions of most total time (lib.ts's
// profileSpanLines). A sample counts in the span it was taken in, so the spans' sampled times sum
// to the paint's but for the part of a sample past a cut. A function no map covers keeps V8's name
// and is placed in its script (`src=<chunk>:<line>:<column>`): a run that names no maps places
// every function so. The profile costs the timed load time of its own, as the split's other
// instruments do; a plain run records none.
//
// The first payload is counted in the bytes the server's live socket sends. Each frame is one
// message of gorilla/websocket's permessage-deflate, compressed alone (no context takeover) at its
// default level, flate.BestSpeed, and sent without the flush's last four bytes (api/live_socket.go,
// gorilla's compression.go). measure's `deflate` (--measure; measure/deflate.go) counts each text
// so, and the same at level 6, flate's default, and its UTF-8 bytes: one run of it for every text a
// case counts (lib.ts's deflateWire and wireOf). A gzip of the text counts neither: zlib's level 1,
// as Bun runs it, is another encoder than Go's BestSpeed and sends about a quarter more bytes (on
// packages/contracts' OpenAPI document, 235 KB against 186 KB). The headers of the WebSocket frames
// a message is sent in are not counted. The budgeted frames are the first snapshot of each of the
// classes lib.ts's BUDGETED lists: the unnarrowed evals views (`evals`), the layout views
// (`evals-layout`: the small answers the boxes are sized from while the large evals views of their
// kinds are held, which Dispatch sends with those views before the first paint), the CI section's
// two items views (`items`) and the header's legion-read view (`legion-read`). The payload line
// gives their bytes on the wire (`payload_wire_bytes`, which the 300 KB budget judges) and raw
// (`payload_raw_bytes`), and each class's frames and bytes on the wire (`payload_frames`,
// `<class>:<frames>:<bytes>`), with the classes of the views counted beside them, outside the
// budget (`narrowed`, `other-items`, `other`). The timings above are of the views lib.ts's nameOf
// names, which a layout view is not: its frame is counted here and named in the payload split.
//
// Each case's `RESULT tab payload split` lines split the first payload its payload line counts,
// from the same frames' text (plan D25 step 1, lib.ts's splitPayload), on the wire at level 1
// (`wire_l1_bytes`) and at level 6 (`deflate_l6_bytes`), what a higher level would send, beside
// the UTF-8 bytes (`raw_bytes`): a `frame` line for each frame (its kind, its view, an evals or a
// layout view's by its eval kind, and its sub); an `item` line for each eval item of an evals
// frame, by its slug, compressed alone; a `member` line for each member of an evals frame's list
// items, summed over its items (each top-level key of an item; in its series `days`,
// `compare_days`, `window`, `compare`, `change` and the rest; and `days` and `compare_days` by the
// series' role), the bytes its entries take raw and the frame's bytes on the wire without it, so
// the difference is what dropping it saves on the wire; and a `total` line, the frames summed,
// whose raw and wire bytes are the payload line's. A layout frame has its `frame` line alone.
//
// At its end the step prints the server's warnings and errors its span wrote, in every run: the
// log --server-log names (run.sh names it in every run, one file for every server process of the
// case, restarts included) from this step's start to its end, each line as
// `SERVER paint:<case> <the line>`, at most 200, then `SERVER paint:<case> lines=<n>
// printed=<m>` (lib.ts's printServerWarnings).
//
//   bun paint.ts --url <server> --database <url> --project INFRA --case <84d-compare|28d|84d-author|inbox> \
//     --profile <dir> --measure <the built measure command> [--restarts <dir>] [--fresh-profile 1] \
//     [--both-ways 1] [--server-log <file>] [--split 1 [--web-dist <dir> --source-maps <dir>]] \
//     [--rate stated|ten] \
//     [--node <node>] [--instance-type <machine type>] \
//     [--quiet 30] [--catalog 65] [--timeout 120] [--author <login>] \
//     [--sections cards,legion,ci,deploys,logged] [--login alice]
//
// --profile names the directory the reader's profile is kept in, empty before the case: one
// profile for every load (`reader` beneath it), or with --fresh-profile 1 one a load (its name
// beneath it). The handshake: with --restarts, before each load but the first the step writes
// `restart-<n>` in that directory, for the n-th restart, and waits for `restarted-<n>`, which
// run.sh writes once the restarted server serves, then signs in to it again; with none, every
// load runs on the same server.
//
// The cases: 84d-compare, 84 days with the compare range the header defaults to (the 84 days
// before); 28d, the default 28 days with the compare range off; 84d-author, 84 days with a compare
// range from an address that sets the author facet, whose first paint is the unnarrowed one
// (plan D7a), the page subscribing the narrowed delivery view only once the unnarrowed one has
// landed (D25 step 2), so its narrowed cards draw after the paint under a loading mark, the delay
// this case records beside the paint with the database time the narrowed read adds. Its database
// line splits db_ms into the first paint's reads and the narrowed read's (the ruling's item 4),
// statement by statement: the narrowed read's statements are those a read of it alone runs, read
// again through the list route, which answers the narrowed view's body through the same read
// (readProjectEvalList), once the narrowed cards have drawn; where the narrowed read ran within
// the paint's reading, wholly or in part (`narrowed_read_in_paint`, from when the page sent its
// subscribe and when its snapshot reached the browser), each statement of the paint's reading
// gives up as many of its calls as the read alone made of it, at that statement's own time a call
// in the paint, and the first paint's reads are what is left (`first_paint_reads_db_ms`), which
// the case's 150 ms judges (the ruling's item 4). Where only part of the narrowed read ran within
// the paint, a statement it had not reached yet gives up calls the paint's own reads made, so the
// paint's part is at least what that line states. A split run's narrowed line also gives, from the
// navigation, when the page subscribed the narrowed view (and how long after the unnarrowed
// delivery view's snapshot arrived and was parsed), the server's time for its read and its
// snapshot's (its statements and the server's own work between them, from the snapshot's begin to
// its commit), and when its snapshot arrived and was parsed (the ruling's item 3).
// Beside every case's database line, plain and split alike, its `RESULT tab paint db_top
// kind=first_paint` lines name the three statements of most execution time among those its db_ms
// sums (the catalogue's set aside, the same reading), each with its calls, its share of db_ms, its
// queryid and its text (lib.ts's dbTopLines); in the author case, where the narrowed read ran
// within the paint's reading, wholly or in part, `kind=narrowed` lines name the three of the
// narrowed read alone, each with its share of narrowed_read_db_ms.
//
// The inbox case (the architect's Option A,
// dispatch://INFRA-2918/comment/3b27ef90-8e40-469b-973c-59af810c339b): the Inbox's first paint at
// `/`, with the tab's cases' warm-up, loads, lines and judging. Its first paint ends when the
// browser presents the commit in which the Inbox first draws its rows, its empty state or its
// refusal in place of its skeleton (the mark `dispatch:inbox`, Inbox.tsx through useDrawnMark.ts;
// lib.ts's INBOX_DRAWN_MARK, inboxPaint), which the 400 ms judges as the tab's. It reads no
// project and draws no section, so its lines state no section, no job list and no timeline, it
// prints no boxes and no payload line, and nothing judges every section's drawing, the boxes, the
// first payload or the merge timeline; its database line states the paint's statements and
// judges none. Its boot line's route chunk is the Inbox's (`Inbox-*.js`), none at a build whose
// entry holds the Inbox. It reads nothing else of the app, so it runs at any build whose Inbox
// sets that mark, with or without the Inbox's own chunk.
//
// Budgets (spec R4, R17; k4 and k19), each time the timed load's judged one: the first paint
// within 400 ms of the navigation; every section drawn within 2 s of it, with no scroll; the
// narrowed cards drawn within 2 s of it; no section's box a size other than the one it was first
// shown at by the time its section is drawn; the first payload at most 300 KB on the wire; and, at
// the stated rate, at most 150 ms of database time at 84 days with a compare range and 60 ms at 28
// days with none, as measured. At ten times the stated rate (--rate ten) the database time counts
// inside the judged 0.4 s and has no bound of its own: over 150 or 60 ms it prints a RECORD line,
// which fails nothing. A case fails besides when it has no index, a moment of its timed load has
// no judged time (a timed load run under CPU throttling among them) or a judged time that does not
// follow its rule, its timed load's trace holds no compile that ran stored code, the cold load or
// the warm run did not draw, or the page was not 1440×900 at device scale 1 at its top; an unread
// machine type or CPU model fails nothing. A bundle load alone over 400 ms fails nothing: its line
// goes to the architect with its numbers (ledger item 62). Each line is a RESULT, each missed budget
// a FAIL, and the step exits 3 (lib.ts's MISSED_EXIT) when any FAIL was printed; the boot's, the
// split's, the payload split's, the narrowed read's, the db_top, the recomputes, the dom and the
// RECORD lines' fields judge nothing.
import { existsSync, mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import {
  apiReadsBefore,
  type Browser,
  type BrowserContext,
  BUDGETED,
  benchmarkIndex,
  boxChange,
  busyIn,
  busyWithin,
  type CodeCache,
  type Counted,
  type CpuProfile,
  type CpuSpan,
  chromiumAtLeast,
  classOf,
  counted,
  cpuSpan,
  cpuThrottled,
  database,
  dbTopLines,
  deflateWire,
  domAt,
  domLine,
  driverCpuLine,
  exitStatus,
  type Frame,
  fail,
  firstMark,
  flags,
  frameKey,
  type Instrumented,
  inboxDrawn,
  inboxPaint,
  inFirstScreen,
  type Judged,
  judge,
  judgedByRule,
  judgedFields,
  LiveLog,
  LOGGED,
  type Logged,
  latest,
  launchReader,
  lineTagOf,
  logSize,
  type MainThread,
  MODULE_CACHE_CHROMIUM,
  mark,
  ms,
  nameOf,
  need,
  numberOf,
  OWN,
  otherRecomputes,
  type Page,
  partsText,
  payloadSplitLines,
  payloadTexts,
  payloadViewOf,
  printServerWarnings,
  profileLines,
  profileOf,
  profileSpanLines,
  profileSpans,
  queryOf,
  REFERENCE_INDEX,
  REPO_ROOT,
  type Rect,
  readCpu,
  readCpuStat,
  readInstrument,
  recomputedOf,
  recomputes,
  recomputesWithin,
  recordLine,
  resetStatements,
  result,
  type SectionPaint,
  type Size,
  type SourceLookup,
  screenPaint,
  sectionsDrawn,
  serverLines,
  signIn,
  sourceMapsOf,
  speedFields,
  speedOf,
  splitOf,
  splitPayload,
  startProfile,
  stopProfile,
  switchOf,
  TAB_MOUNTED_MARK,
  type Task,
  type TaskPart,
  TRACE_CATEGORIES,
  tagLines,
  throttle,
  throttledLine,
  throttleFields,
  traceOf,
  VIEWPORT,
  type View,
  wireOf,
} from "./lib";

const given = flags(process.argv.slice(2));
const base = need(given, "url").replace(/\/$/, "");
const project = given.get("project") ?? "INFRA";
const which = need(given, "case");
const rate = given.get("rate") ?? "stated";
const quietMs = numberOf(given, "quiet", 30) * 1000;
const catalogMs = numberOf(given, "catalog", 65) * 1000;
const timeoutMs = numberOf(given, "timeout", 120) * 1000;
const sections = (given.get("sections") ?? "cards,legion,ci,deploys,logged").split(",");
const login = given.get("login") ?? "alice";
const profileDir = need(given, "profile");
const restartsDir = given.get("restarts");
const freshProfile = switchOf(given, "fresh-profile");
const bothWays = switchOf(given, "both-ways");
const split = splitOf(given);
// An interleaved run's tag (the header): every RESULT, RECORD, FAIL and THROTTLED line carries it.
const lineTag = lineTagOf(given);
tagLines(lineTag);
// The server's log, which every run names (the header), and where the step's span in it begins.
const serverLog = given.get("server-log");
const serverFrom = serverLog === undefined ? 0 : logSize(serverLog);
/** A split run's source maps (the header): the built app the server serves (--web-dist) and the
 *  directory its maps lie in (--source-maps), named together; where neither is named, each
 *  function of the first paint's CPU profile is placed in its script. A plain run names neither. */
const webDist = given.get("web-dist");
const sourceMaps = given.get("source-maps");
if ((webDist === undefined) !== (sourceMaps === undefined))
  throw new Error("--web-dist and --source-maps are named together or not at all");
if (webDist !== undefined && !split)
  throw new Error(
    "--web-dist and --source-maps are read by a split run alone (--split 1), which records the first paint's CPU profile"
  );
// Each source file is named below the repository's root, the checkout this step is in.
const sourceLookup: SourceLookup =
  webDist === undefined || sourceMaps === undefined
    ? () => null
    : sourceMapsOf(webDist, sourceMaps, REPO_ROOT);
const node = given.get("node") ?? "";
const instanceType = given.get("instance-type") ?? "";
/** The measure command, whose `deflate` counts the first payload's bytes on the wire (the header). */
const measureCommand = need(given, "measure");
/** How each load's line names the profile it ran in: one kept on disk, or a fresh one a load. */
const profileKind = freshProfile ? "fresh" : "kept";

const BUDGET_PAINT_MS = 400;
const BUDGET_EVERY_SECTION_MS = 2000;
/** The first payload's budget, in bytes on the wire (the header). */
const BUDGET_WIRE = 300 * 1000;
const BUDGET_NARROWED_MS = 2000;
/** How long the step waits for run.sh to restart the server: its start_server waits up to 900 s. */
const RESTART_WAIT_MS = 960 * 1000;
/** Each case: the page it opens (`tab`, the Evals tab, at `query`, or `inbox`, `/`), its budget of
 *  database time at the stated rate (none for the inbox, whose reads nothing bounds), and whether
 *  it sets the author facet (the header). */
const cases: Record<
  string,
  { page: "tab" | "inbox"; query: string; budgetDbMs: number | null; narrowed: boolean }
> = {
  "84d-compare": { page: "tab", query: "window=84d", budgetDbMs: 150, narrowed: false },
  "28d": { page: "tab", query: "compare=off", budgetDbMs: 60, narrowed: false },
  "84d-author": { page: "tab", query: "window=84d", budgetDbMs: 150, narrowed: true },
  inbox: { page: "inbox", query: "", budgetDbMs: null, narrowed: false },
};
const chosen = cases[which];
if (chosen === undefined)
  throw new Error(`--case is one of ${Object.keys(cases).join(", ")}, not ${which}`);
/** Whether the case opens the Evals tab, whose sections, boxes, payload and timeline it reads. */
const onTab = chosen.page === "tab";

const db = database(need(given, "database"), 2);
await db.unsafe(`${OWN} create extension if not exists pg_stat_statements`);
let query = chosen.query;
if (chosen.narrowed) {
  // The author with the most pull requests merged in the window, unless one is named.
  const named = given.get("author");
  const rows = (await db.unsafe(
    `${OWN} select author from delivery_pull_requests where merged_at >= now() - interval '84 days'
     group by author order by count(*) desc, author limit 1`
  )) as { author: string }[];
  const author = named ?? rows[0]?.author;
  if (author === undefined)
    throw new Error("the window holds no pull request, so no author facet can be set");
  query += `&author=${encodeURIComponent(author)}`;
}
const path = onTab ? `/projects/${encodeURIComponent(project)}/evals?${query}` : "/";

/** The page's viewport, device scale and scroll, and where each section lies in the viewport,
 *  read once every section is drawn, after the moments the case judges, so the read costs them
 *  nothing. */
interface Screen {
  width: number;
  height: number;
  scale: number;
  scrollX: number;
  scrollY: number;
  rects: Record<string, Rect>;
}

function screenOf(page: Page): Promise<Screen> {
  return page.evaluate<Screen>(
    `(() => ({ width: innerWidth, height: innerHeight, scale: devicePixelRatio, scrollX, scrollY,
       rects: Object.fromEntries([...document.querySelectorAll("[data-section]")].map((element) => {
         const r = element.getBoundingClientRect();
         return [element.getAttribute("data-section"), { top: r.top, bottom: r.bottom, left: r.left, right: r.right }];
       })) }))()`
  );
}

/** A reader of a moment of `record`'s page as the time from the navigation's start (its `start`),
 *  null for a moment not yet read. */
function sinceStart(record: Instrumented): (at: number | null | undefined) => number | null {
  return (at) => (at === null || at === undefined ? null : at - record.start);
}

/** The times of a page's paint, each from the navigation's start (performance.timeOrigin) to its
 *  presentation: each section's box and drawing, its CI job lists' drawing counted in its own, and
 *  whether it lies in the first screen (`perSection`); each CI job list's (`listTimes`); and the
 *  first paint and the moment every section was drawn (lib.ts's screenPaint), null while one of
 *  them has not been presented. */
function paintTimes(record: Instrumented, screen: Screen | null) {
  const since = sinceStart(record);
  const listTimes = Object.entries(record.jobLists).map(
    ([id, one]) => [id, since(one.painted), one.failed] as const
  );
  const perSection: SectionPaint[] = sections.map((id) => {
    const one = record.sections[id];
    const lists = Object.values(record.jobLists)
      .filter((list) => list.section === id)
      .map((list) => since(list.painted));
    const drawn = latest([since(one?.drawn?.painted), ...lists]);
    const rect = screen?.rects[id];
    return {
      id,
      shown: since(one?.box?.painted),
      drawn,
      inView: rect !== undefined && inFirstScreen(rect),
    };
  });
  return { listTimes, perSection, since, ...screenPaint(perSection) };
}

/** The inbox case's times, as paintTimes gives the tab's: its first paint, when the browser
 *  presented the Inbox's first screen (lib.ts's inboxPaint), and no section, job list or moment
 *  of every section's drawing, since `/` draws none. */
function inboxTimes(record: Instrumented): ReturnType<typeof paintTimes> {
  const since = sinceStart(record);
  return {
    listTimes: [],
    perSection: [],
    since,
    firstPaint: inboxPaint(record),
    everySection: null,
  };
}

/** The app's JavaScript a page loaded, from its resource timings: how many files, their bytes
 *  decoded, as sent (encoded) and as transferred (0 for a file the browser's cache answered), and
 *  when the last of them had loaded, in milliseconds from the navigation's start. */
interface Bundle {
  files: number;
  decoded: number;
  encoded: number;
  transfer: number;
  loadedMs: number | null;
}

function bundleOf(page: Page): Promise<Bundle> {
  return page.evaluate<Bundle>(
    `(() => { const scripts = performance.getEntriesByType("resource").filter((entry) =>
       entry.initiatorType === "script" || entry.name.split("?")[0].endsWith(".js"));
     const sum = (field) => scripts.reduce((n, entry) => n + (entry[field] || 0), 0);
     return { files: scripts.length, decoded: sum("decodedBodySize"), encoded: sum("encodedBodySize"),
       transfer: sum("transferSize"),
       loadedMs: scripts.length === 0 ? null : Math.max(...scripts.map((entry) => entry.responseEnd)) }; })()`
  );
}

/** The page's boot from its own timings, each in milliseconds from the navigation's start: when
 *  the document's response ended, when it was interactive and when its DOMContentLoaded handlers
 *  had run; each script it loaded with when its request began and its response ended; and each
 *  request of the app's API (`/api/`) with the same two moments. */
interface Boot {
  document: number | null;
  interactive: number | null;
  loaded: number | null;
  scripts: { name: string; at: number; end: number }[];
  api: { name: string; at: number; end: number }[];
}

function bootOf(page: Page): Promise<Boot> {
  return page.evaluate<Boot>(
    `(() => { const [nav] = performance.getEntriesByType("navigation");
     const resources = performance.getEntriesByType("resource");
     const one = (entry) => ({ name: new URL(entry.name).pathname, at: entry.startTime, end: entry.responseEnd });
     return { document: nav ? nav.responseEnd : null, interactive: nav ? nav.domInteractive : null,
       loaded: nav ? nav.domContentLoadedEventEnd : null,
       scripts: resources.filter((entry) => entry.initiatorType === "script" || entry.name.split("?")[0].endsWith(".js")).map(one),
       api: resources.filter((entry) => new URL(entry.name).pathname.startsWith("/api/")).map(one) }; })()`
  );
}

/** A reader's Chromium and its one context, which keeps its profile on disk (lib.ts's
 *  launchReader). */
interface Reader {
  browser: Browser;
  context: BrowserContext;
}
// Declared wide, so the step's end reads the reader readerFor left, not the null it starts as.
let reader = null as Reader | null;

/** The reader a load runs in, signed in to the server that runs now: the case's one Chromium on
 *  its one profile (`reader` beneath --profile), launched for the first load; or, with
 *  --fresh-profile 1, a Chromium of the load's own on a fresh profile (the load's name beneath
 *  --profile), the last load's closed first. A profile that holds anything before its first load
 *  is refused, since that load would not be cold. */
async function readerFor(load: string): Promise<Reader> {
  if (reader !== null && !freshProfile) {
    await signIn(reader.context, base, login);
    return reader;
  }
  await reader?.context.close();
  const profile = join(profileDir, freshProfile ? load : "reader");
  mkdirSync(profile, { recursive: true });
  if (readdirSync(profile).length > 0)
    throw new Error(`the profile ${profile} holds files before its first load, which is not cold`);
  reader = await launchReader(profile, base, login, split);
  return reader;
}

let restarts = 0;

/** The handshake (the header): asks run.sh to restart the server, waits until the new process
 *  serves, and answers once it does; with no --restarts the next load runs on the same server. */
async function restartServer(): Promise<void> {
  if (restartsDir === undefined) return;
  restarts++;
  writeFileSync(join(restartsDir, `restart-${restarts}`), `${new Date().toISOString()}\n`);
  const restarted = join(restartsDir, `restarted-${restarts}`);
  const deadline = Date.now() + RESTART_WAIT_MS;
  while (!existsSync(restarted)) {
    if (Date.now() > deadline)
      throw new Error(`run.sh wrote no ${restarted} within ${RESTART_WAIT_MS} ms`);
    await Bun.sleep(200);
  }
}

const first = await readerFor("cold");
// The host's speed, measured in the reader's Chromium before the loads (the ruling's B4), which
// sets how every time of the case is judged (the header).
const speed = speedOf(await benchmarkIndex(first.browser));
const machine = speedFields(speed, node, instanceType, readCpu());
mark(
  `paint case=${which}: Chromium ${first.browser.version()}, ${base}${path}${split ? " (a split run)" : ""}, ${machine}, ` +
    `${freshProfile ? "a fresh profile for each load (the negative control)" : "one profile kept on disk"}${bothWays ? ", both ways" : ""}` +
    `${lineTag === null ? "" : `, ${lineTag}`}`
);
result(
  `tab paint machine case=${which} rate=${rate} ${machine} cpu=unthrottled ` +
    `trace=${TRACE_CATEGORIES.join(",")} ` +
    `profile=${profileKind} both_ways=${bothWays} ` +
    `chromium_version=${first.browser.version()} chromium_channel=${process.env.EVALBENCH_CHROME_CHANNEL || "named"}`
);
// k4 and k19 run on a Chromium that holds the fix for issue 547300514 (Verification v27): an older
// one never consumes a module script's code cache, so its timed load cannot be hot.
if (!chromiumAtLeast(first.browser.version(), MODULE_CACHE_CHROMIUM))
  fail(
    `tab paint case=${which} rate=${rate}: Chromium ${first.browser.version()} is older than ${MODULE_CACHE_CHROMIUM}, the first build whose module scripts consume their code cache`
  );
if (speed === null)
  fail(
    `tab paint case=${which} rate=${rate}: the host's BenchmarkIndex was not measured, so no time of the case is judged`
  );

/** What one load's navigation read: when the step called it and when it saw every section drawn
 *  (0 where they did not all draw), for the timed load the database's statements then and once
 *  the narrowed cards drew (none for another load, which reads no database), the instrument's
 *  record and the screen, from the load's trace its main thread and its compiles, with the CPU
 *  throttling the page ran under (`throttled`, null where it ran with none), where it was profiled
 *  V8's CPU profile of its main thread (`cpuProfile`, null where it was not or Chromium answered
 *  none), and the driver's CPU and the kernel's throttling of it from just before the navigation
 *  to just after the load's last moment (`cpu`, lib.ts's cpuSpan). */
interface Navigation {
  called: number;
  paintedAt: number;
  paintReadAt: number;
  atPaint: Counted[];
  atNarrowed: Counted[] | null;
  record: Instrumented;
  screen: Screen;
  main: MainThread | null;
  cache: CodeCache | null;
  throttled: number | null;
  cpuProfile: CpuProfile | null;
  cpu: CpuSpan;
}

/** Navigates `page` of `one` to the tab, traced (lib.ts's TRACE_CATEGORIES) from just before its
 *  navigation until every section is drawn and, in the author case, the narrowed cards; where
 *  `timedLoad` in a split run (the header), with V8's CPU profile of its main thread from before
 *  its tracing began until every section is drawn and the paint's statements are read.
 *  `whose` names the load in what `missed` prints where a wait ran out. */
async function navigate(
  one: Reader,
  page: Page,
  whose: string,
  missed: (line: string) => void,
  timedLoad: boolean,
  throttled: number | null
): Promise<Navigation> {
  const profiler = timedLoad && split ? await startProfile(one.context, page) : null;
  await one.browser.startTracing(page, { categories: TRACE_CATEGORIES, screenshots: false });
  // The driver's cpu.stat right before the load starts and right after its last moment (the
  // header): whether the kernel throttled the driver during it.
  const cpuBefore = readCpuStat();
  const called = Date.now();
  await page.goto(`${base}${path}`, { waitUntil: "commit", timeout: timeoutMs });
  // When the step saw every section drawn (the inbox case: the Inbox's first screen): the first
  // payload and the paint's database time are cut there.
  let paintedAt = 0;
  try {
    // Every section drawn or refused, with the CI section's two job lists (lib.ts's sectionsDrawn),
    // the sections handed to the page as a value; or the Inbox's first screen presented (lib.ts's
    // inboxDrawn).
    if (onTab)
      await page.waitForFunction(sectionsDrawn, sections, { polling: 25, timeout: timeoutMs });
    else await page.waitForFunction(inboxDrawn, undefined, { polling: 25, timeout: timeoutMs });
    paintedAt = Date.now();
  } catch (error) {
    missed(
      `tab paint case=${which} rate=${rate}: ${whose} ${onTab ? "sections did not all draw" : "Inbox did not draw its first screen"} within ${timeoutMs} ms: ${String(error).slice(0, 200)}`
    );
  }
  const paintReadAt = Date.now();
  const atPaint = timedLoad ? await counted(db) : [];
  // Stopped after that reading, which it does not delay; the first paint's samples alone count
  // (lib.ts's profileOf).
  const cpuProfile = profiler === null ? null : await stopProfile(profiler);
  const screen = await screenOf(page);
  let atNarrowed: Counted[] | null = null;
  if (chosen.narrowed && paintedAt > 0) {
    try {
      await page.waitForFunction(
        "(() => { const n = window.__evalbench.narrowing; return n.narrowed !== undefined && n.narrowed.painted !== undefined; })()",
        undefined,
        { polling: 25, timeout: timeoutMs }
      );
      atNarrowed = timedLoad ? await counted(db) : [];
    } catch (error) {
      missed(
        `tab paint case=${which} rate=${rate}: ${whose} narrowed cards did not draw within ${timeoutMs} ms of every section's drawing: ${String(error).slice(0, 200)}`
      );
    }
  }
  const cpu = cpuSpan(cpuBefore, readCpuStat());
  const trace: unknown = JSON.parse((await one.browser.stopTracing()).toString("utf8"));
  const record = await readInstrument(page);
  const { main, cache } = traceOf(trace, path);
  return {
    called,
    paintedAt,
    paintReadAt,
    atPaint,
    atNarrowed,
    record,
    screen,
    main,
    cache,
    throttled,
    cpuProfile,
    cpu,
  };
}

/** A load's moments from its navigation (paintTimes), in the author case the narrowed cards' too,
 *  each judged (lib.ts's judge): its main-thread time is the trace's busy time before it; none
 *  judged where the kernel throttled the driver during the load (lib.ts's cpuThrottled). Also the
 *  main thread's time before the first paint by part (`firstPaintBusy`, lib.ts's busyIn), null
 *  where the first paint or the trace's main thread is unread. */
function momentsOf(navigation: Navigation) {
  const times = onTab
    ? paintTimes(navigation.record, navigation.screen)
    : inboxTimes(navigation.record);
  const narrowedAt = chosen.narrowed
    ? times.since(navigation.record.narrowing.narrowed?.painted)
    : null;
  const { main } = navigation;
  const busyBefore = (moment: number | null) =>
    moment === null || main === null ? null : busyIn(main.tasks, 0, moment);
  const unthrottled = cpuThrottled(navigation.cpu) !== true;
  const judgedAt = (moment: number | null, busy: { ms: number } | null) =>
    unthrottled ? judge(moment, busy?.ms ?? null, speed, navigation.throttled) : null;
  const firstPaintBusy = busyBefore(times.firstPaint);
  return {
    ...times,
    narrowedAt,
    firstPaintJudged: judgedAt(times.firstPaint, firstPaintBusy),
    everySectionJudged: judgedAt(times.everySection, busyBefore(times.everySection)),
    narrowedJudged: judgedAt(narrowedAt, busyBefore(narrowedAt)),
    firstPaintBusy: firstPaintBusy?.parts ?? null,
  };
}

/** A load's compiles on its line (lib.ts's codeCacheOf), each `none` where its trace marks no
 *  navigation of the tab. */
function cacheFields(cache: CodeCache | null): string {
  return (
    `hot_compiles=${cache?.hot ?? "none"} hot_v8_compile=${cache?.hotClassic ?? "none"} ` +
    `hot_v8_compile_module=${cache?.hotModule ?? "none"} cache_consumed_bytes=${cache?.consumedBytes ?? "none"} ` +
    `cache_rejected=${cache?.rejected ?? "none"} compiles=${cache?.compiles ?? "none"}`
  );
}

/** A load recorded beside the timed one (the header): its navigation, the bundle its page loaded,
 *  its moments, raw and judged, and its main thread's time before its first paint by part
 *  (momentsOf). */
interface RecordedLoad {
  navigation: Navigation;
  bundle: Bundle;
  firstPaint: number | null;
  firstPaintJudged: Judged | null;
  everySection: number | null;
  everySectionJudged: Judged | null;
  narrowedAt: number | null;
  narrowedJudged: Judged | null;
  firstPaintBusy: Record<TaskPart, number> | null;
}

/** Runs the load `name` in a new page of `one`, its CPU throttled at `throttled` where that is
 *  not null (the both-ways run's fourth load, whose caller holds the throttling), after the quiet
 *  wait for the server's start to settle; `missed` prints a wait that ran out. */
async function recordLoad(
  name: string,
  one: Reader,
  page: Page,
  throttled: number | null,
  missed: (line: string) => void
): Promise<RecordedLoad> {
  await Bun.sleep(quietMs);
  const navigation = await navigate(one, page, `the ${name} load's`, missed, false, throttled);
  const bundle = await bundleOf(page);
  await page.close();
  const moments = momentsOf(navigation);
  return {
    navigation,
    bundle,
    firstPaint: moments.firstPaint,
    firstPaintJudged: moments.firstPaintJudged,
    everySection: moments.everySection,
    everySectionJudged: moments.everySectionJudged,
    narrowedAt: moments.narrowedAt,
    narrowedJudged: moments.narrowedJudged,
    firstPaintBusy: moments.firstPaintBusy,
  };
}

/** Prints a recorded load's RECORD line (the header): its judged moments, its main thread's time
 *  before its first paint by part, its compiles, its CPU throttling and the kernel's throttling of
 *  the driver, after `before` loads in its profile; then its lines of the driver's CPU
 *  (loadCpuLines). */
function recordLoadLine(name: string, before: number, load: RecordedLoad): void {
  recordLine(
    `tab paint load=${name} case=${which} rate=${rate} loads_before=${before} profile=${profileKind} ` +
      `${judgedFields("first_paint", load.firstPaint, load.firstPaintJudged)} ` +
      `first_paint_busy_parts=[${partsText(load.firstPaintBusy)}] ` +
      `${judgedFields("every_section", load.everySection, load.everySectionJudged)} ` +
      `${chosen.narrowed ? `${judgedFields("narrowed_cards", load.narrowedAt, load.narrowedJudged)} ` : ""}` +
      `${cacheFields(load.navigation.cache)} cpu_throttle_rate=${load.navigation.throttled ?? "none"} ` +
      `${throttleFields(load.navigation.cpu)} ${machine}`
  );
  loadCpuLines(name, before, load.navigation.cpu, load.firstPaint, load.everySection);
}

/** A load's lines of the driver's CPU (the header): a THROTTLED line where the kernel throttled
 *  the driver during the load, which is therefore not judged, and the load's `tab driver cpu`
 *  line, the cores the driver kept busy over it. */
function loadCpuLines(
  name: string,
  before: number,
  cpu: CpuSpan,
  firstPaint: number | null,
  everySection: number | null
): void {
  if (cpuThrottled(cpu) === true)
    throttledLine(
      `tab paint case=${which} rate=${rate} load=${name} loads_before=${before} ${throttleFields(cpu)} ` +
        `first_paint_raw_ms=${ms(firstPaint)} every_section_raw_ms=${ms(everySection)}: the kernel ` +
        "throttled the driver at its CPU limit during the load, so the load is not judged"
    );
  result(driverCpuLine(`paint_load:${which}:${name}`, cpu));
}

// The cold load: the tab opened in the profile while it is empty, which loads the app's
// JavaScript into it; its times, the bundle's size and its load time (ledger item 62).
const coldLoad = await recordLoad("cold", first, await first.context.newPage(), null, fail);
const coldBundle = coldLoad.bundle;
const bundleOver = coldBundle.loadedMs !== null && coldBundle.loadedMs > BUDGET_PAINT_MS;
result(
  `tab paint case=${which} rate=${rate} cold_first_paint_raw_ms=${ms(coldLoad.firstPaint)} ` +
    `cold_every_section_raw_ms=${ms(coldLoad.everySection)} bundle_files=${coldBundle.files} ` +
    `bundle_bytes=${coldBundle.decoded} bundle_encoded_bytes=${coldBundle.encoded} bundle_transfer_bytes=${coldBundle.transfer} ` +
    `bundle_load_ms=${ms(coldBundle.loadedMs)} bundle_load_over_${BUDGET_PAINT_MS}_ms=${bundleOver} server_restarted_after=${restartsDir !== undefined} ${machine}`
);
recordLoadLine("cold", 0, coldLoad);
if (bundleOver)
  mark(
    `paint case=${which}: the bundle alone loads in ${ms(coldBundle.loadedMs)} ms, over ${BUDGET_PAINT_MS} ms: this goes to the architect with its numbers (ledger item 62)`
  );

// The warm run: the first reader of a restarted server after one load in the profile.
await restartServer();
const warmReader = await readerFor("warm-run");
const warmLoad = await recordLoad(
  "warm-run",
  warmReader,
  await warmReader.context.newPage(),
  null,
  fail
);
recordLoadLine("warm-run", 1, warmLoad);

// The timed load: the first reader of a restarted server after two loads in the profile, the
// one the case judges.
await restartServer();
const hot = await readerFor("hot");
const page = await hot.context.newPage();
const live = new LiveLog(true);
live.listen(page);
const requests: { url: string; at: number }[] = [];
page.on("request", (request) => requests.push({ url: request.url(), at: Date.now() }));

// The catalogue: every statement the database ran in a window with no request in flight, after a
// quiet spell for the server's start to settle.
await Bun.sleep(quietMs);
await resetStatements(db);
await Bun.sleep(catalogMs);
const background = await counted(db);
const catalog = new Set(background.map((one) => one.queryid));
result(
  `tab paint case=${which} rate=${rate} catalog_statements=${catalog.size} catalog_calls=${background.reduce((n, one) => n + one.calls, 0)} catalog_db_ms=${ms(background.reduce((n, one) => n + one.ms, 0))}`
);

// The paint: pg_stat_statements reset, the timed navigation, every section drawn, and
// pg_stat_statements read then; a split run reads the server's debug lines from here on
// (navigate) and profiles the load (the header).
const logFrom = serverLog === undefined ? 0 : logSize(serverLog);
await resetStatements(db);
const timed = await navigate(hot, page, "the", fail, true, null);
const { called, paintedAt, paintReadAt, atPaint, atNarrowed, record, screen, main } = timed;
const hotBundle = await bundleOf(page);
const boot = await bootOf(page);
const timelineState = await page.evaluate<string | null>(
  `(() => { const e = document.querySelector('[data-section="timeline"]'); return e ? e.getAttribute("data-state") : null; })()`
);

const {
  firstPaint,
  everySection,
  listTimes,
  perSection,
  since,
  narrowedAt,
  firstPaintJudged,
  everySectionJudged,
  narrowedJudged,
  firstPaintBusy,
} = momentsOf(timed);
// Each section's box, from when it was first shown (its drawing, where the app set no box mark)
// to when its section was drawn, in the page's own moments (lib.ts's boxChange).
const boxes = perSection.map((one) => {
  const marked = record.sections[one.id];
  return {
    id: one.id,
    marked: marked?.box !== undefined,
    ...boxChange(
      marked?.sizes ?? [],
      marked?.box?.painted ?? marked?.drawn?.painted,
      one.drawn === null ? undefined : record.start + one.drawn
    ),
  };
});
const failedSections = Object.entries(record.sections)
  .filter(([, one]) => one.state === "failed")
  .map(([id]) => id);

// The first payload: the first snapshot of each of the tab's unnarrowed evals views, of its layout
// views (`evals-layout`, which Dispatch sends with the evals view each follows), of the CI
// section's two items views (pr-ci's job lists) and of the header's legion-read view (plan D23),
// heard before every section was drawn (lib.ts's BUDGETED). A snapshot of another view heard by
// then (the narrowed delivery view, a declared eval's items view) is counted beside it, outside
// the budget.
/** The first snapshot of each view the page heard by the paint, in the order heard, each with its
 *  kind (classOf). */
const heardFirst: { kind: string; sub: string; view: View; text: string }[] = [];
const firstSnapshot = new Set<string>();
for (const frame of live.frames) {
  if (paintedAt === 0 || frame.heard > paintedAt) break;
  const parsed = frame.parsed;
  if (parsed === null || parsed.type !== "snapshot" || typeof parsed.sub !== "string") continue;
  const view = live.views.get(parsed.sub);
  if (view === undefined || firstSnapshot.has(parsed.sub)) continue;
  firstSnapshot.add(parsed.sub);
  heardFirst.push({ kind: classOf(view), sub: parsed.sub, view, text: frame.text });
}
// A project with a Legion daemon, whose Legion section the paint waits for, opens its header's
// legion-read view with the evals views.
const daemonRead = sections.includes("legion");

const own = (rows: Counted[]) => rows.filter((one) => !catalog.has(one.queryid));
const total = (rows: Counted[]) => rows.reduce((n, one) => n + one.ms, 0);
const dbMs = total(own(atPaint));

// The split's views: the first snapshot the page heard of each subscription it holds, with the view
// it answers and its name in the split (lib.ts's nameOf), none for any other view; and the
// server's debug lines since the navigation.
type Snapshot = { name: string; sub: string; view: View; frame: Frame };
const snapshots: Snapshot[] = [];
for (const frame of live.frames) {
  const parsed = frame.parsed;
  if (parsed === null || parsed.type !== "snapshot" || typeof parsed.sub !== "string") continue;
  const view = live.views.get(parsed.sub);
  const name = view === undefined ? null : nameOf(view);
  if (view === undefined || name === null || snapshots.some((one) => one.sub === parsed.sub))
    continue;
  snapshots.push({ name, sub: parsed.sub, view, frame });
}
const logged = split && serverLog !== undefined ? await serverLines(serverLog, logFrom) : [];

// The bytes on the wire (the header): every text the case counts, measured in one run of measure
// deflate: each first snapshot heard by the paint, the payload split's texts (the budgeted frames,
// their eval items and each member's rest), and in a split run each snapshot of the split's views.
const payloadSplit = splitPayload(
  heardFirst
    .filter((one) => BUDGETED.includes(one.kind))
    .map((one) => ({
      kind: one.kind,
      view: payloadViewOf(one.view),
      sub: one.sub,
      text: one.text,
    }))
);
const wireBytes = wireOf(deflateWire(measureCommand), [
  ...heardFirst.map((one) => one.text),
  ...payloadTexts(payloadSplit),
  ...(split ? snapshots.map((one) => one.frame.text) : []),
]);
const payload: Record<string, { frames: number; wire: number; raw: number }> = {};
for (const one of heardFirst) {
  const bytes = wireBytes(one.text);
  const ofKind = payload[one.kind] ?? { frames: 0, wire: 0, raw: 0 };
  payload[one.kind] = ofKind;
  ofKind.frames++;
  ofKind.wire += bytes.wire;
  ofKind.raw += bytes.raw;
}
const budgeted = BUDGETED.map((kind) => payload[kind]);
const wire = budgeted.reduce((n, one) => n + (one?.wire ?? 0), 0);
const raw = budgeted.reduce((n, one) => n + (one?.raw ?? 0), 0);

const arrivals = new Map(record.frames.map((one) => [frameKey(one.socket, one.index), one.at]));
/** The server's recompute of a view for its first subscriber (LOGGED.recompute, cause
 *  subscribe). */
const recomputeOf = (view: View): Logged | undefined =>
  logged.find(
    (line) =>
      line.text("cause") === "subscribe" && recomputes(line, view, classOf(view) === "narrowed")
  );
/** Each time of a snapshot's way to the page, from the navigation, and each of the server's steps
 *  in milliseconds, by its name in the split. */
const timesOf = (one: Snapshot): [string, number | null][] => {
  const recompute = recomputeOf(one.view);
  const wrote = logged.find(
    (line) =>
      line.msg === LOGGED.frame && line.text("type") === "snapshot" && line.text("sub") === one.sub
  );
  const sent = record.sends.find(
    (send) => send.socket === one.frame.socket && send.sub === one.sub
  );
  return [
    ["subscribed_ms", since(sent?.at)],
    ["server_began_ms", since(recompute?.at("began_unix_us"))],
    ["head_ms", recompute?.number("head_ms") ?? null],
    ["read_ms", recompute?.number("read_ms") ?? null],
    ["snapshot_ms", recompute?.number("snapshot_ms") ?? null],
    ["fold_ms", recompute?.number("fold_ms") ?? null],
    ["freshness_ms", recompute?.number("freshness_ms") ?? null],
    ["encode_ms", recompute?.number("encode_ms") ?? null],
    ["server_ended_ms", since(recompute?.at("ended_unix_us"))],
    ["frame_encode_ms", wrote?.number("encode_ms") ?? null],
    ["frame_write_ms", wrote?.number("write_ms") ?? null],
    ["written_ms", since(wrote?.at("wrote_unix_us"))],
    ["arrived_ms", since(arrivals.get(frameKey(one.frame.socket, one.frame.index)))],
    ["parsed_ms", since(firstMark(record, `dispatch:live-snapshot:${one.sub}`))],
  ];
};
const timesByName = new Map(snapshots.map((one) => [one.name, new Map(timesOf(one))]));
const timeOf = (name: string, key: string) => timesByName.get(name)?.get(key) ?? null;

// The narrowed read alone (the ruling's item 4), once the narrowed cards have drawn: the list
// route's read of the narrowed delivery view's query and window, which answers the view's body
// through the same read (readProjectEvalList), with pg_stat_statements reset before it, so the
// statements it counts are the read's own. Whether the narrowed read ran within the paint's
// reading of pg_stat_statements (none, whole or part of it): the page's subscribe and the view's
// snapshot as the browser's record of its socket heard them, against the moment of that reading.
// The paint's reading then gives up, statement by statement, as many calls as the read alone
// made of that statement, at the statement's own time a call in the paint (the header).
const narrowed = snapshots.find((one) => one.name === "narrowed.delivery");
let alone: Counted[] | null = null;
let narrowedInPaint = "none";
if (chosen.narrowed) {
  const narrowedView =
    narrowed?.view ?? [...live.views.values()].find((one) => classOf(one) === "narrowed");
  if (narrowedView !== undefined && atNarrowed !== null) {
    const range = (narrowedView.window ?? {}) as { preset?: number; from?: string; to?: string };
    const to = range.to ?? new Date().toISOString();
    const from =
      range.from ?? new Date(Date.parse(to) - (range.preset ?? 84) * 86_400_000).toISOString();
    const routeQuery = queryOf(narrowedView);
    routeQuery.set("from", from);
    routeQuery.set("to", to);
    await resetStatements(db);
    const answer = await hot.context.request.get(
      `${base}/api/v1/projects/${encodeURIComponent(project)}/evals?${routeQuery}`,
      {}
    );
    const read = await counted(db);
    if (answer.status() === 200) alone = own(read);
    else
      mark(
        `paint case=${which}: the narrowed read again answered ${answer.status()}, so its database time is none`
      );
  }
  const sub =
    narrowed?.sub ?? [...live.views].find(([, view]) => classOf(view) === "narrowed")?.[0];
  const sentAt = sub === undefined ? undefined : live.subscribed.get(sub);
  narrowedInPaint =
    paintedAt === 0
      ? "unknown"
      : sentAt === undefined || sentAt >= paintReadAt
        ? "none"
        : narrowed !== undefined && narrowed.frame.heard <= paintReadAt
          ? "whole"
          : "part";
}
const narrowedReadDbMs = alone === null ? null : total(alone);
let narrowedInPaintDbMs: number | null = 0;
if (chosen.narrowed && narrowedInPaint !== "none") {
  const aloneCalls = new Map((alone ?? []).map((one) => [one.queryid, one.calls]));
  narrowedInPaintDbMs = alone === null || narrowedInPaint === "unknown" ? null : 0;
  for (const one of own(atPaint)) {
    const calls = Math.min(one.calls, aloneCalls.get(one.queryid) ?? 0);
    if (narrowedInPaintDbMs !== null && calls > 0)
      narrowedInPaintDbMs += (one.ms * calls) / one.calls;
  }
}
const firstPaintReadsDbMs = narrowedInPaintDbMs === null ? null : dbMs - narrowedInPaintDbMs;

const apiRequests = requests.filter(
  (one) => paintedAt > 0 && one.at <= paintedAt && new URL(one.url).pathname.startsWith("/api/")
);
const detailPrefix = `/api/v1/projects/${project}/evals/`;
const detailReads = apiRequests.filter((one) => {
  const p = new URL(one.url).pathname;
  return (
    p.startsWith(detailPrefix) &&
    p.length > detailPrefix.length &&
    !p.slice(detailPrefix.length).includes("/")
  );
});
const sizeText = (size: Size | null) => (size === null ? "none" : `${size.width}x${size.height}`);
result(
  `tab paint case=${which} rate=${rate} path=${path} ${judgedFields("first_paint", firstPaint, firstPaintJudged)} ` +
    `budget_ms=${BUDGET_PAINT_MS} first_paint_busy_parts=[${partsText(firstPaintBusy)}] ` +
    `${judgedFields("every_section", everySection, everySectionJudged)} ` +
    `budget_every_section_ms=${BUDGET_EVERY_SECTION_MS} ${machine} ` +
    `first_screen=[${perSection
      .filter((one) => one.inView)
      .map((one) => one.id)
      .join(" ")}] viewport=${screen.width}x${screen.height} device_scale=${screen.scale} ` +
    `scroll=${screen.scrollX},${screen.scrollY} navigation_called_before_start_ms=${ms(record.start - called)} ` +
    `sections=[${perSection.map((one) => `${one.id}=${ms(one.shown)}/${ms(one.drawn)}${one.inView ? "(first screen)" : ""}`).join(" ")}] ` +
    `job_lists=[${listTimes.map(([id, at, bad]) => `${id}=${ms(at)}${bad ? "(failed)" : ""}`).join(" ")}] timeline=${timelineState} ` +
    `hot_bundle_transfer_bytes=${hotBundle.transfer} hot_bundle_load_ms=${ms(hotBundle.loadedMs)} ` +
    `${cacheFields(timed.cache)} cpu_throttle_rate=${timed.throttled ?? "none"} ${throttleFields(timed.cpu)} ` +
    `loads_before=2 profile=${profileKind} ` +
    `cold_first_paint_raw_ms=${ms(coldLoad.firstPaint)} cold_first_paint_scaled_ms=${ms(coldLoad.firstPaintJudged?.scaled)} ` +
    `cold_first_paint_judged_ms=${ms(coldLoad.firstPaintJudged?.judged)} cold_every_section_raw_ms=${ms(coldLoad.everySection)} ` +
    `warm_run_first_paint_raw_ms=${ms(warmLoad.firstPaint)} warm_run_first_paint_scaled_ms=${ms(warmLoad.firstPaintJudged?.scaled)} ` +
    `warm_run_first_paint_judged_ms=${ms(warmLoad.firstPaintJudged?.judged)}`
);
loadCpuLines("timed", 2, timed.cpu, firstPaint, everySection);
// The boxes and the first payload are the tab's sections' and views', which `/` has none of.
if (onTab)
  result(
    `tab paint boxes case=${which} rate=${rate} box_marks=${boxes.filter((one) => one.marked).length} ` +
      `resized=${boxes.filter((one) => one.changed === true).length} unread=${boxes.filter((one) => one.changed === null).length} ` +
      `sections=[${boxes.map((one) => `${one.id}:${sizeText(one.shown)}->${sizeText(one.drawn)}${one.marked ? "" : "(no box mark)"}`).join(" ")}]`
  );
// The DOM the first paint drew, a split run's alone (the header): each section drawn or showing
// its box by then.
if (split)
  result(
    domLine(
      `case=${which} rate=${rate}`,
      firstPaint === null ? null : domAt(record.doms, record.start + firstPaint),
      record.start,
      (id) => {
        const one = perSection.find((each) => each.id === id);
        if (firstPaint === null || one === undefined) return null;
        if (one.drawn !== null && one.drawn <= firstPaint) return "drawn";
        return one.shown !== null && one.shown <= firstPaint ? "box" : null;
      }
    )
  );
if (onTab) {
  result(
    `tab paint case=${which} rate=${rate} payload_wire_bytes=${wire} payload_raw_bytes=${raw} budget_wire_bytes=${BUDGET_WIRE} ` +
      `payload_frames=[${Object.entries(payload)
        .map(([kind, one]) => `${kind}:${one.frames}:${one.wire}`)
        .join(" ")}] ` +
      `live_frames_before_paint=${live.frames.filter((frame) => paintedAt > 0 && frame.heard <= paintedAt).length}`
  );
  for (const line of payloadSplitLines(`case=${which} rate=${rate}`, payloadSplit, wireBytes))
    result(line);
}
result(
  `tab paint case=${which} rate=${rate} db_ms=${ms(dbMs)} budget_db_ms=${chosen.budgetDbMs ?? "none"} db_ms_everything_in_flight=${ms(total(atPaint))} ` +
    `first_paint_reads_db_ms=${ms(firstPaintReadsDbMs)} narrowed_read_db_ms_in_paint=${ms(narrowedInPaintDbMs)} ` +
    `narrowed_read_db_ms=${ms(narrowedReadDbMs)} narrowed_read_in_paint=${narrowedInPaint} ` +
    `statements=${own(atPaint).length} catalogued_statements_set_aside=${atPaint.length - own(atPaint).length} ` +
    `api_requests=${apiRequests.length} eval_detail_reads=${detailReads.length}`
);
// The statements of most database time in the paint (the header): db_ms's own, and in the author
// case, where the narrowed read ran within the paint's reading, the narrowed read alone's.
for (const line of dbTopLines(`case=${which} rate=${rate}`, "first_paint", own(atPaint), dbMs))
  result(line);
if (chosen.narrowed && (narrowedInPaint === "whole" || narrowedInPaint === "part"))
  for (const line of dbTopLines(
    `case=${which} rate=${rate}`,
    "narrowed",
    alone ?? [],
    narrowedReadDbMs
  ))
    result(line);
for (const one of own(atPaint)
  .sort((a, b) => b.ms - a.ms)
  .slice(0, 12)) {
  mark(
    `paint case=${which} statement ms=${ms(one.ms)} calls=${one.calls} ${one.query.replace(/\s+/g, " ").slice(0, 220)}`
  );
}

// The boot (the architect's point A of the ruling on the split): the page's navigation and
// resource timings, and in a split run its socket's and its subscribes' moments and its long tasks
// before the first subscribe; each from the navigation.
const firstOf = (times: Iterable<number>) => {
  let first: number | null = null;
  for (const at of times) if (first === null || at < first) first = at;
  return first;
};
// The route's own chunk: ProjectPage's for the tab, the Inbox's for `/` (none where the entry
// holds the Inbox).
const routeChunk = boot.scripts.find((one) =>
  onTab ? one.name.includes("ProjectPage") : /\/Inbox-[^/]*\.js$/.test(one.name)
);
const subscribeHeard = firstOf(live.subscribed.values());
const firstSend = firstOf(record.sends.map((one) => one.at));
const evalsSend = firstOf(
  record.sends.filter((one) => live.views.get(one.sub)?.kind === "evals").map((one) => one.at)
);
const bootEnd = subscribeHeard ?? (paintedAt > 0 ? paintedAt : Number.POSITIVE_INFINITY);
result(
  `tab paint boot case=${which} rate=${rate} split=${split} document_ms=${ms(boot.document)} interactive_ms=${ms(boot.interactive)} ` +
    `dom_content_loaded_ms=${ms(boot.loaded)} scripts=${boot.scripts.length} ` +
    `scripts_loaded_ms=${ms(boot.scripts.length === 0 ? null : Math.max(...boot.scripts.map((one) => one.end)))} ` +
    `route_chunk=${routeChunk?.name ?? "none"} route_chunk_requested_ms=${ms(routeChunk?.at)} route_chunk_loaded_ms=${ms(routeChunk?.end)} ` +
    `api_before_subscribe=${apiReadsBefore(boot.api, bootEnd - record.start)} ` +
    `api_before_paint=${firstPaint === null ? "none" : apiReadsBefore(boot.api, firstPaint)} ` +
    `subscribe_heard_ms=${ms(since(subscribeHeard))} socket_made_ms=${ms(since(record.opened[0]?.made))} ` +
    `socket_open_ms=${ms(since(record.opened[0]?.open))} first_subscribe_ms=${ms(since(firstSend))} ` +
    `evals_subscribe_ms=${ms(since(evalsSend))} ` +
    `busy_before_subscribe_ms=${split && firstSend !== null ? ms(busyWithin(record, record.start, firstSend)) : "none"}`
);

// The split (the ruling's item 1), a split run's alone: each view of the first payload, then each
// section and CI job list, then the page's long tasks to the paint.
if (split) {
  const fields = [
    `first_paint_raw_ms=${ms(firstPaint)}`,
    `every_section_raw_ms=${ms(everySection)}`,
    `server_log=${serverLog !== undefined}`,
    `server_lines=${logged.length}`,
  ];
  // The server's recomputes that began from the navigation to the first paint (the header), none
  // where the server's log or the first paint is unread.
  const inPaint =
    serverLog === undefined || firstPaint === null
      ? null
      : recomputesWithin(logged, record.start, record.start + firstPaint);
  const firstPayload = snapshots.filter((one) => !one.name.startsWith("narrowed."));
  for (const one of firstPayload) {
    for (const [key, value] of timesByName.get(one.name) ?? [])
      fields.push(`${one.name}.${key}=${ms(value)}`);
    const written = timeOf(one.name, "written_ms");
    const arrived = timeOf(one.name, "arrived_ms");
    const recomputed = inPaint === null ? null : recomputedOf(inPaint, one.view, false);
    fields.push(
      `${one.name}.busy_before_arrival_ms=${written === null || arrived === null ? "none" : ms(busyWithin(record, record.start + written, record.start + arrived))}`,
      `${one.name}.raw_bytes=${wireBytes(one.frame.text).raw}`,
      `${one.name}.wire_l1_bytes=${wireBytes(one.frame.text).wire}`,
      `${one.name}.recomputes=${recomputed?.count ?? "none"}`,
      `${one.name}.causes=${recomputed === null || recomputed.count === 0 ? "none" : recomputed.causes.join(",")}`,
      `${one.name}.sent=${recomputed?.sent ?? "none"}`,
      `${one.name}.read_ms_all=${ms(recomputed?.readMs)}`
    );
  }
  // When the tab's column first mounted (the header).
  const tabMounted = since(firstMark(record, TAB_MOUNTED_MARK));
  fields.push(`tab_mounted_ms=${ms(tabMounted)}`);
  for (const one of perSection) {
    const committed = since(firstMark(record, `dispatch:evals-section:${one.id}`));
    fields.push(
      `section.${one.id}.committed_ms=${ms(committed)}`,
      `section.${one.id}.box_presented_ms=${ms(one.shown)}`,
      `section.${one.id}.presented_ms=${ms(one.drawn)}`
    );
  }
  for (const [id, presented] of listTimes) {
    const committed = since(firstMark(record, `dispatch:evals-job-list:${id}`));
    fields.push(
      `job_list.${id}.committed_ms=${ms(committed)}`,
      `job_list.${id}.presented_ms=${ms(presented)}`
    );
  }
  const tasks = record.longTasks.filter((task) => paintedAt === 0 || task.at <= paintedAt);
  fields.push(
    `long_tasks_ms=${ms(tasks.reduce((n, task) => n + task.ms, 0))}`,
    `long_tasks=[${tasks.map((task) => `${ms(since(task.at))}+${ms(task.ms)}`).join(" ")}]`
  );
  result(`tab paint split case=${which} rate=${rate} ${fields.join(" ")}`);
  // Every recompute in the same window of a view no frame of the first payload answers (the
  // header).
  const others =
    inPaint === null
      ? null
      : otherRecomputes(
          inPaint,
          firstPayload.map((one) => ({ view: one.view, narrowed: false })),
          record.start
        );
  result(
    `tab paint recomputes case=${which} rate=${rate} window_to_ms=${ms(firstPaint)} ` +
      `in_window=${inPaint?.length ?? "none"} others=${others?.length ?? "none"} ` +
      `other_recomputes=[${(others ?? []).join(" ")}]`
  );

  // Each frame of the first payload, in the order it arrived: what the main line and the first
  // paint's profile split the paint at.
  const frames = firstPayload.flatMap((one) => {
    const arrived = timeOf(one.name, "arrived_ms");
    if (arrived === null) return [];
    const entry = record.frames.find(
      (frame) => frame.socket === one.frame.socket && frame.index === one.frame.index
    );
    return [
      {
        arrived,
        handled: entry?.handled ?? null,
        name: one.name,
        written: timeOf(one.name, "written_ms"),
      },
    ];
  });
  frames.sort((a, b) => a.arrived - b.arrived);

  // The page's main thread to the first paint, from the trace (the header): each frame of the
  // first payload in the order it arrived, then every task of 2 ms or more, named by the frame whose
  // handler it ran or the commit it ended, else by what started it.
  const mainFields = [
    `trace_events=${main?.events ?? 0}`,
    `main_thread=${main === null ? "none" : "found"}`,
  ];
  if (main !== null && firstPaint !== null) {
    const tasks = main.tasks.filter((task) => task.at < firstPaint);
    const commits = record.commits.map((at) => at - record.start).filter((at) => at <= firstPaint);
    const kindOf = (task: Task) => {
      const end = task.at + task.ms;
      const frame = frames.find((one) => one.arrived >= task.at && one.arrived < end);
      if (frame !== undefined) return `frame:${frame.name}`;
      return commits.some((at) => at >= task.at && at <= end) ? "react" : task.started;
    };
    const whole = busyIn(tasks, 0, firstPaint);
    mainFields.push(
      `until_ms=${ms(firstPaint)}`,
      `busy_ms=${ms(whole.ms)}`,
      `idle_ms=${ms(firstPaint - whole.ms)}`,
      `busy_parts=[${partsText(whole.parts)}]`,
      `tasks=${tasks.length}`,
      `tasks_over_50_ms=${tasks.filter((task) => task.ms >= 50).length}`,
      `commits=[${commits.map((at) => ms(at)).join(" ")}]`
    );
    frames.forEach((one, place) => {
      const next = frames[place + 1]?.arrived ?? firstPaint;
      const before = one.written === null ? null : busyIn(tasks, one.written, one.arrived);
      const after = busyIn(tasks, one.arrived, next);
      mainFields.push(
        `${one.name}.arrived_ms=${ms(one.arrived)}`,
        `${one.name}.handler_ms=${ms(one.handled)}`,
        `${one.name}.busy_before_arrival_ms=${ms(before?.ms)}`,
        `${one.name}.busy_before_arrival_parts=[${partsText(before?.parts ?? null)}]`,
        `${one.name}.until_next_ms=${ms(next - one.arrived)}`,
        `${one.name}.until_next_busy_ms=${ms(after.ms)}`,
        `${one.name}.until_next_parts=[${partsText(after.parts)}]`,
        `${one.name}.until_next_commits=${commits.filter((at) => at >= one.arrived && at < next).length}`
      );
    });
    mainFields.push(
      `task_list=[${tasks
        .filter((task) => task.ms >= 2)
        .map((task) => `${ms(task.at)}+${ms(task.ms)}:${kindOf(task)}`)
        .join(" ")}]`
    );
  }
  result(`tab paint main case=${which} rate=${rate} ${mainFields.join(" ")}`);

  // The first paint's CPU profile (the header): its samples from the navigation to the first
  // paint, the main line's until_ms, in the clock of the trace's navigation start.
  const { cpuProfile } = timed;
  const firstPaintProfile =
    cpuProfile === null || main === null || firstPaint === null
      ? null
      : profileOf(cpuProfile, main.origin, main.origin + firstPaint * 1000, sourceLookup);
  if (firstPaintProfile === null)
    mark(
      `paint case=${which}: the first paint's CPU profile ${cpuProfile === null ? "was not recorded" : "has no window, since the first paint or the trace's navigation is unread"}`
    );
  else if (webDist === undefined)
    mark(
      `paint case=${which}: no source maps were named (--web-dist, --source-maps), so each function of the first paint's CPU profile is placed in its script`
    );
  for (const line of profileLines(`case=${which} rate=${rate}`, firstPaintProfile, firstPaint))
    result(line);
  // The same samples in each span between the first payload's frames (the header).
  if (cpuProfile !== null && main !== null && firstPaint !== null) {
    const spans = profileSpans(
      cpuProfile,
      main.origin,
      firstPaint,
      // Each frame's arrival, and the tab's mount, which the windows are named after.
      [
        ...frames.map((one) => ({ view: one.name, at: one.arrived })),
        ...(tabMounted === null ? [] : [{ view: "tab_mounted", at: tabMounted }]),
      ],
      sourceLookup
    );
    for (const line of profileSpanLines(`case=${which} rate=${rate}`, spans)) result(line);
  }
}

if (chosen.narrowed) {
  const cardsAt = since(record.sections.cards?.drawn?.painted);
  const minus = (a: number | null, b: number | null) => (a === null || b === null ? null : a - b);
  const throughNarrowed = atNarrowed === null ? null : total(own(atNarrowed));
  const judged =
    `tab paint case=${which} rate=${rate} ${judgedFields("narrowed_cards", narrowedAt, narrowedJudged)} ` +
    `budget_narrowed_ms=${BUDGET_NARROWED_MS} ${machine} ` +
    `narrowed_after_first_paint_ms=${ms(minus(narrowedAt, firstPaint))} narrowed_after_cards_painted_ms=${ms(minus(narrowedAt, cardsAt))} ` +
    `loading_mark_seen=${record.narrowing.loading !== undefined} db_ms_through_narrowed=${ms(throughNarrowed)} ` +
    `db_ms_after_first_paint_through_narrowed=${ms(throughNarrowed === null ? null : throughNarrowed - dbMs)} ` +
    `narrowed_read_db_ms=${ms(narrowedReadDbMs)} narrowed_read_in_paint=${narrowedInPaint}`;
  // A negative delay is a narrowed view that landed before that paint: the cards then drew their
  // narrowed values before the last section of the first paint. The server's snapshot of the
  // narrowed read is its statements and the server's own work between them, from the snapshot's
  // begin to its commit; narrowed_read_db_ms is the statements' execution alone.
  const name = "narrowed.delivery";
  const subscribed = timeOf(name, "subscribed_ms");
  const serverSnapshot = ["head_ms", "snapshot_ms", "freshness_ms"]
    .map((key) => timeOf(name, key))
    .reduce<number | null>((sum, one) => (sum === null || one === null ? null : sum + one), 0);
  result(
    !split
      ? judged
      : `${judged} narrowed_subscribed_ms=${ms(subscribed)} ` +
          `narrowed_subscribed_after_delivery_arrived_ms=${ms(minus(subscribed, timeOf("evals.delivery", "arrived_ms")))} ` +
          `narrowed_subscribed_after_delivery_parsed_ms=${ms(minus(subscribed, timeOf("evals.delivery", "parsed_ms")))} ` +
          `narrowed_server_began_ms=${ms(timeOf(name, "server_began_ms"))} ` +
          `narrowed_server_ms=${ms(minus(timeOf(name, "server_ended_ms"), timeOf(name, "server_began_ms")))} ` +
          `narrowed_server_snapshot_ms=${ms(serverSnapshot)} narrowed_fold_ms=${ms(timeOf(name, "fold_ms"))} ` +
          `narrowed_encode_ms=${ms(timeOf(name, "encode_ms"))} narrowed_arrived_ms=${ms(timeOf(name, "arrived_ms"))} ` +
          `narrowed_parsed_ms=${ms(timeOf(name, "parsed_ms"))}`
  );
}

/** Fails a judged moment that is unread, judged by another rule than the larger of its scaled and
 *  its raw time (lib.ts's judgedByRule), or over its budget. */
function judgedBound(what: string, raw: number | null, moment: Judged | null, budget: number) {
  if (moment === null)
    fail(
      `tab paint case=${which} rate=${rate}: ${what} has no judged time (raw ${ms(raw)} ms; ${machine})`
    );
  else if (speed !== null && !judgedByRule(moment, speed))
    fail(
      `tab paint case=${which} rate=${rate}: ${what} was judged ${ms(moment.judged)} ms, not the larger of its scaled ${ms(moment.scaled)} ms (${ms(moment.waits)} ms waits + ${ms(moment.main)} ms main × ${speed.index} ÷ ${REFERENCE_INDEX}) and its raw ${ms(moment.raw)} ms`
    );
  else if (moment.judged > budget)
    fail(
      `tab paint case=${which} rate=${rate}: ${what} took ${ms(moment.judged)} ms judged (${ms(moment.raw)} ms raw, ${ms(moment.scaled)} ms scaled), over its ${budget} ms`
    );
}
// The case's timed load, judged unless the kernel throttled the driver during it (the header,
// lib.ts's cpuThrottled): a case whose every timed load was throttled has no judged time, and
// fails by name, so a throttled run never passes.
if (cpuThrottled(timed.cpu) === true)
  fail(
    `tab paint case=${which} rate=${rate}: every timed load ran while the kernel throttled the driver at its CPU limit ` +
      `(${throttleFields(timed.cpu)}), so no time of the case is judged (ruling 75af800e, point B)`
  );
else {
  judgedBound("the first paint", firstPaint, firstPaintJudged, BUDGET_PAINT_MS);
  if (onTab)
    judgedBound(
      "every section's drawing",
      everySection,
      everySectionJudged,
      BUDGET_EVERY_SECTION_MS
    );
  if (chosen.narrowed)
    judgedBound("the narrowed cards' drawing", narrowedAt, narrowedJudged, BUDGET_NARROWED_MS);
}
// The proof that the timed load is hot (the header): a compile in its trace that ran on code V8
// had stored for the script.
if (timed.cache === null || timed.cache.hot === 0)
  fail(
    `tab paint case=${which} rate=${rate}: the timed load's trace holds no v8.compile or v8.compileModule event that consumed V8's code cache (${cacheFields(timed.cache)}; profile=${profileKind}), so the timed load was not a hot run`
  );
for (const one of boxes) {
  if (one.changed === null)
    fail(
      `tab paint case=${which} rate=${rate}: the box of section ${one.id} has no size read when it was first shown and when its section was drawn`
    );
  else if (one.changed)
    fail(
      `tab paint case=${which} rate=${rate}: the box of section ${one.id} changed its size when its section drew (${sizeText(one.shown)} shown, ${sizeText(one.drawn)} drawn, or another between)`
    );
}
if (
  screen.width !== VIEWPORT.width ||
  screen.height !== VIEWPORT.height ||
  screen.scale !== 1 ||
  screen.scrollX !== 0 ||
  screen.scrollY !== 0
)
  fail(
    `tab paint case=${which} rate=${rate}: the page was ${screen.width}x${screen.height} at device scale ${screen.scale}, scrolled to ${screen.scrollX},${screen.scrollY}, not ${VIEWPORT.width}x${VIEWPORT.height} at device scale 1 at its top`
  );
// What follows is the tab's own: its first payload, its database time's budget (the inbox case
// has none), its sections and its merge timeline.
if (onTab && (wire > BUDGET_WIRE || wire === 0)) {
  fail(
    `tab paint case=${which} rate=${rate}: the first payload is ${wire} bytes on the wire, over its ${BUDGET_WIRE} (or none was heard)`
  );
}
// The author case's 150 ms judges the first paint's own reads, the narrowed read's set apart (the
// ruling's item 4); every other case's, every statement of the paint. The bound holds at the stated
// rate; at ten times the database time counts inside the judged 0.4 s, and a time over 150 or 60 ms
// is a RECORD line.
const judgedDbMs = chosen.narrowed ? firstPaintReadsDbMs : dbMs;
if (chosen.budgetDbMs !== null && (judgedDbMs === null || judgedDbMs > chosen.budgetDbMs)) {
  (rate === "ten" ? recordLine : fail)(
    `tab paint case=${which} rate=${rate}: the first paint's reads took ${ms(judgedDbMs)} ms of database time, over its ${chosen.budgetDbMs} ms`
  );
}
if (
  onTab &&
  ((payload.evals?.frames ?? 0) < 4 ||
    (payload.items?.frames ?? 0) < 2 ||
    (daemonRead && (payload["legion-read"]?.frames ?? 0) < 1))
) {
  fail(
    `tab paint case=${which} rate=${rate}: the first payload holds ${payload.evals?.frames ?? 0} evals, ${payload.items?.frames ?? 0} items ` +
      `and ${payload["legion-read"]?.frames ?? 0} legion-read snapshots, not the four, the two and ${daemonRead ? "the one" : "none"}`
  );
}
if (failedSections.length > 0)
  fail(`tab paint case=${which} rate=${rate}: sections refused: ${failedSections.join(", ")}`);
if (onTab && timelineState !== "closed")
  fail(
    `tab paint case=${which} rate=${rate}: the merge timeline is ${timelineState}, not closed, on the first paint`
  );

// The both-ways run (the header), which judges nothing: a fourth load, the first reader of a
// restarted server after the timed one, its CPU throttled at index ÷ 1500 and each time taken as
// measured, set beside the timed load's scaled judged times.
if (bothWays) {
  if (speed === null || speed.scale <= 1)
    recordLine(
      `tab paint both-ways case=${which} rate=${rate} ${machine} throttle_rate=none: the host's index is ${speed === null ? "unread" : `at or below ${REFERENCE_INDEX}`}, so no throttling slows its page to the reference, and no throttled load ran`
    );
  else {
    await page.close();
    await restartServer();
    const one = await readerFor("throttled");
    const throttledPage = await one.context.newPage();
    // The DevTools session that holds the page's CPU throttling, kept until the page closes.
    const session = await throttle(one.context, throttledPage, speed.scale);
    if (session === null) {
      await throttledPage.close();
      recordLine(
        `tab paint both-ways case=${which} rate=${rate} ${machine} throttle_rate=refused: Chromium refused the CPU throttling rate ${speed.scale}, so no throttled load ran`
      );
    } else {
      const throttled = await recordLoad("throttled", one, throttledPage, speed.scale, recordLine);
      recordLoadLine("throttled", 3, throttled);
      // Each moment of the timed load, scaled and judged (the larger of the scaled and the raw),
      // beside the throttled load's, which is taken as measured.
      const side = (name: string, moment: Judged | null, measured: number | null) =>
        `${name}_scaled_ms=${ms(moment?.scaled)} ${name}_judged_ms=${ms(moment?.judged)} ${name}_throttled_ms=${ms(measured)}`;
      recordLine(
        `tab paint both-ways case=${which} rate=${rate} ${machine} throttle_rate=${speed.scale} ` +
          `${side("first_paint", firstPaintJudged, throttled.firstPaint)} ` +
          side("every_section", everySectionJudged, throttled.everySection) +
          (chosen.narrowed
            ? ` ${side("narrowed_cards", narrowedJudged, throttled.narrowedAt)}`
            : "")
      );
    }
  }
}

await printServerWarnings(`paint:${which}`, serverLog, serverFrom);

await reader?.context.close();
await db.close();
process.exit(exitStatus());
