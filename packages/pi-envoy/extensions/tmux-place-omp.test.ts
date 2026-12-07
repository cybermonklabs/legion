import { afterEach, expect, test } from "bun:test";
import { mkdir, readFile, readlink, symlink } from "node:fs/promises";
import * as path from "node:path";
import {
  type Cleanup,
  deliveryFor,
  ompNatsGuard,
  ompRoot,
  type Request,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until as waitUntil } from "@legion/test-fixtures/wait";

// Where a session sits in tmux, as the real Oh My Pi reports it (envoy-client's `readTmuxPlace`,
// the cached reading extensions/envoy.ts takes a registration's place from without waiting on it,
// and the `tmux_place` transport.ts puts in the subscribe body): a case starts a tmux server of
// its own, opens a window of three panes and runs the binary in one of them, then reads the place
// off the registration bodies the binary sends the stand-in listener. Nothing short of that
// proves it: the reading takes `TMUX` and `TMUX_PANE` from the environment but accepts the
// answer only from the server `TMUX` names, and only for a pane whose own process is one of this
// process's ancestors, so a set of variables with no pane behind it is refused.
// LEGION_TEST_OMP names the binary and LEGION_TEST_NATS_URL the NATS server, as in
// card-delivery-omp.test.ts (`ompNatsGuard`); LEGION_TEST_TMUX names the tmux, the third thing
// this file needs, and it is guarded the same way. A run without all three skips the rows that run
// the binary, except on GitHub Actions, where the pi-envoy job supplies them; the rows over
// `fixtures/tmux/` need none of the three.
// The case runs that one tmux binary for every command it sends, and the session in the pane
// finds it as `tmux`, through a directory holding only a link to it, first on the pane's PATH.
// Only the explicit LEGION_TEST_TMUX selection is resolved on the caller's PATH (or against its
// working directory for a relative path), before the case changes HOME or PATH. No implicit tmux
// is selected: a wrapper can run another version, and tmux 3.8 writes a window's layout in another
// form than tmux 3.7c and earlier. The version the case holds is the case's server's own.
// This file imports no `nats`: the session's NATS connection is the binary's own, in a process of
// its own, which no mock in a test process reaches.
const ompNats = ompNatsGuard();
const namedTmux = process.env.LEGION_TEST_TMUX;
const tmuxBinary = namedTmux ? path.resolve(Bun.which(namedTmux) ?? namedTmux) : null;
const resolutionDirectory = temporaryDirectories("tmux-path-resolution");
const skip = ompNats.skip || (tmuxBinary === null && !ompNats.onActions);

/** The binary, NATS server and tmux a case runs against; throws on GitHub Actions without them. */
function setup(): { readonly binary: string; readonly nats: string; readonly tmux: string } {
  const run = ompNats.setup();
  if (tmuxBinary === null) throw new Error("LEGION_TEST_TMUX names no tmux on GitHub Actions");
  return { ...run, tmux: tmuxBinary };
}

/** The heartbeat the session re-registers on, each registration carrying whatever the cache
 *  holds as it is built. Three times the bound the reading holds its one tmux call to, so a
 *  loaded server still answers inside it, and short enough that a case waits seconds rather than
 *  the default half-minute. */
const HEARTBEAT_MS = 3_000;
/** How long one reading stands here, which is also the period the cache's own timer reads tmux
 *  on. It is short against `HEARTBEAT_MS`, so the window is read again within a fraction of a
 *  heartbeat after a split, and the registration after that reading carries the split window. */
const PLACE_CACHE_MS = 500;

/** What the case gives tmux, and holds the reported place to. The window is not the session's
 *  first and the pane is not the window's first, so an index reported from the wrong end of
 *  either shows up. */
const SESSION_NAME = "tmux-place-case";
const WINDOW_NAME = "the-window";
const WINDOW_INDEX = 4;
const PANE_INDEX = 1;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

/** `value` as one word of the shell tmux runs a pane's command through. */
function quote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

/**
 * Runs one tmux command on the case's server, resolving with its stdout and failing on its
 * stderr. `environment` is what the first call's server runs under, and a pane inherits the
 * server's: this pod's own Envoy, profile and session variables must not reach the binary under
 * test. `-f /dev/null` keeps a tmux.conf on the machine out of the window's layout.
 */
async function tmuxCommand(
  binary: string,
  socket: string,
  args: readonly string[],
  environment: Record<string, string>
): Promise<string> {
  const child = Bun.spawn([binary, "-u", "-S", socket, "-f", "/dev/null", ...args], {
    env: environment,
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, error, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`tmux ${args.join(" ")} failed (${code}): ${error.trim()}`);
  return out.replace(/\n$/, "");
}

/** The environment the case's tmux server, and with it every pane, runs under: the harness's own
 *  HOME, and a PATH whose first directory holds `tmux` alone, a link to the case's tmux binary,
 *  since the reading runs `tmux` from inside the pane, and Bun's transpiler cache off, as the
 *  harness's own `ompEnv` has it, since that cache would live under the case's HOME
 *  (`@legion/test-fixtures/bun-child-environment`). `LD_LIBRARY_PATH` goes with it, as a tmux
 *  outside the system directories needs its libraries named the way its caller named them. */
function paneEnvironment(home: string, tmuxDirectory: string): Record<string, string> {
  const named = process.env.LD_LIBRARY_PATH;
  return {
    ...bunCacheOff,
    HOME: home,
    PATH: [tmuxDirectory, "/usr/local/bin", "/usr/bin", "/bin"].join(":"),
    ...(named === undefined ? {} : { LD_LIBRARY_PATH: named }),
  };
}

/** A directory under `root` holding one entry, `tmux`, a link to `binary`. */
async function tmuxDirectoryFor(root: string, binary: string): Promise<string> {
  const directory = path.join(root, "tmux-bin");
  await mkdir(directory);
  await symlink(binary, path.join(directory, "tmux"));
  return directory;
}

/** What `binary -V` prints to its caller, in the caller's own environment: a binary that is
 *  itself a wrapper may run another tmux there than in the case's. */
async function versionLine(binary: string): Promise<string> {
  const child = Bun.spawn([binary, "-V"], { stdout: "pipe", stderr: "pipe" });
  const [out, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  if (code !== 0) throw new Error(`${binary} -V failed (${code})`);
  return out.trim();
}

/** Whether a tmux of `version` (`#{version}`: `3.4`, `3.7c`, `3.8`) writes `window_layout` in
 *  the JSON form, which tmux 3.8 and later do (tmux's CHANGES for 3.8). */
function writesJsonLayout(version: string): boolean {
  const [, major = "0", minor = "0"] = /(\d+)\.(\d+)/.exec(version) ?? [];
  return Number(major) > 3 || (Number(major) === 3 && Number(minor) >= 8);
}

/**
 * What the pane runs: the pane's own `TMUX` and `TMUX_PANE` written out, so the case reads what
 * tmux told the session before the session reports it, and then the binary with only envoy.ts
 * loaded, the harness's flags (`spawnRpc`'s, which this pane stands in for) and its output in a
 * file a failure can show. `exec` leaves the binary as the pane's own first process, which is what
 * the reading accepts the pane as this session's by. RPC mode keeps the session sitting there with
 * its stdin on the pane's terminal: the case drives nothing, it only heartbeats.
 */
function paneCommand(options: {
  readonly binary: string;
  readonly extension: string;
  readonly workspace: string;
  readonly sessions: string;
  readonly listener: string;
  readonly nats: string;
  readonly environmentFile: string;
  readonly log: string;
}): string {
  const flags = [
    "--mode",
    "rpc",
    "--no-extensions",
    "-e",
    options.extension,
    "--no-skills",
    "--no-rules",
    "--no-lsp",
    "--no-title",
    "--session-dir",
    options.sessions,
    "--cwd",
    options.workspace,
  ];
  return [
    `printf '%s\\n%s\\n' "$TMUX" "$TMUX_PANE" > ${quote(options.environmentFile)}`,
    "&& exec env",
    ...Object.entries(sessionEnvironment(options.listener, options.nats)).map(
      ([name, value]) => `${name}=${quote(value)}`
    ),
    ...[options.binary, ...flags].map(quote),
    `> ${quote(options.log)} 2>&1`,
  ].join(" ");
}

/** What a case's session is told about Envoy, in the pane and outside it alike. */
function sessionEnvironment(listener: string, nats: string): Record<string, string> {
  return {
    ENVOY_URL: listener,
    ENVOY_NATS_URL: nats,
    ENVOY_HEARTBEAT_MS: String(HEARTBEAT_MS),
    ENVOY_TMUX_PLACE_CACHE_MS: String(PLACE_CACHE_MS),
  };
}

/**
 * One stand-in that is the model gateway, Dispatch and the Envoy listener, and a profile whose
 * every model role is on it. No case here prompts, so the registration route is the only one a
 * healthy run reaches; the others answer so that a session which does reach them is not held.
 */
async function standin(
  home: string,
  workspace: string
): Promise<{ readonly requests: Request[]; readonly base: string }> {
  const { requests, base } = serveStandin(cleanup, (url, body) => {
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    // The Envoy listener: a registration is answered the consumer the listener gave the session
    // (`deliveryFor`), as every stand-in listener of this repository answers one: the client
    // refuses a registration answered no delivery, and these cases read the places the
    // registrations carry.
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "tmux-place-machine",
      dir: workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, id),
    });
  });
  await writeStandinProfile(home, base);
  return { requests, base };
}

/** The registration bodies the stand-in has taken, in the order it took them. */
function registrations(requests: readonly Request[]): Record<string, unknown>[] {
  return requests
    .filter((request) => request.path === "/v1/interests/subscribe")
    .map((request) => request.body);
}

/** The place a registration carries, which a body without one fails on by name. */
function placeOf(body: Record<string, unknown>): Record<string, unknown> {
  const place = body.tmux_place;
  if (typeof place !== "object" || place === null) {
    throw new Error(`the registration carries no tmux_place: ${JSON.stringify(body)}`);
  }
  return place as Record<string, unknown>;
}

/** The layout a registration's place draws, which a place without one fails on by name. */
function layoutOf(body: Record<string, unknown>): string {
  const layout = placeOf(body).layout;
  if (typeof layout !== "string") {
    throw new Error(`the place names no layout: ${JSON.stringify(placeOf(body))}`);
  }
  return layout;
}

/** The layout a registration draws, where it carries a place at all: what a case waits on while
 *  registrations the session sent before a reading answered are still arriving. */
function layoutIfAny(body: Record<string, unknown>): string | undefined {
  const place = body.tmux_place;
  if (typeof place !== "object" || place === null) return undefined;
  const layout = (place as Record<string, unknown>).layout;
  return typeof layout === "string" ? layout : undefined;
}

/** The panes a `window_layout` string names, in its own order, in either form tmux writes it:
 *  the case reports whatever its tmux wrote, and CI's tmux (3.4) and a later one (3.8) write
 *  different forms. tmux 3.7c and earlier write version 1, where every leaf cell is
 *  `<width>x<height>,<x>,<y>,<pane id>`, the id written without its `%`, while a cell holding
 *  other cells ends in `{` or `[` instead and names no pane. tmux 3.8 writes version 2, the JSON
 *  object `{"V":2,"L":<root cell>}`, where a pane's cell has `"t":"p"` and its id, with its `%`,
 *  as `I`, and a split's cells are its array `c`, at any depth. */
function layoutPanes(layout: string): string[] {
  if (!layout.startsWith("{")) {
    return [...layout.matchAll(/\d+x\d+,\d+,\d+,(\d+)/g)].map(([, id]) => `%${id}`);
  }
  const panes: string[] = [];
  const visit = (cell: unknown): void => {
    if (typeof cell !== "object" || cell === null) return;
    if ("t" in cell && cell.t === "p" && "I" in cell && typeof cell.I === "string") {
      panes.push(cell.I);
    }
    if ("c" in cell && Array.isArray(cell.c)) for (const child of cell.c) visit(child);
  };
  const parsed: unknown = JSON.parse(layout);
  if (typeof parsed === "object" && parsed !== null && "L" in parsed) visit(parsed.L);
  return panes;
}

/** What one tmux wrote for a window split once with `split-window -h`: a file of
 *  `fixtures/tmux/`, which holds the commands that made the window and read it, and each read's
 *  stdout whole. */
interface LayoutCapture {
  readonly version: { readonly stdout: string };
  readonly layout: { readonly stdout: string };
  readonly panes: { readonly stdout: string };
}

/** Polls `probe` until it returns a value, failing on `what` at the row's deadline with what
 *  `diagnose` has to say about the session that owed it. A request reaching the stand-in has no
 *  event the case can await, so it is polled. */
async function until<T>(
  what: string,
  probe: () => T | undefined,
  diagnose: () => Promise<string>
): Promise<T> {
  try {
    const { value } = await waitUntil(what, () => {
      const read = probe();
      return read === undefined ? undefined : { value: read };
    });
    return value;
  } catch (error) {
    throw new Error(
      `${error instanceof Error ? error.message : String(error)}: ${await diagnose()}`,
      {
        cause: error,
      }
    );
  }
}

// The whole of what a pane's session reports: every member of the place against what the case gave
// tmux, and the layout against the window the case built. A member read from the wrong field of
// the tmux answer, or dropped on the way to the wire, shows here and nowhere else — `window_id`
// and `zoomed` are reported by nothing else at all. The split then proves the place is read afresh
// rather than worked out once: the window the session sits in grows a pane, split beside the last
// one so that it sits below the root's own cells, and a later registration draws four. Which
// registration carries a place is not fixed: a registration takes whatever the cache holds when it
// is built and waits on no tmux call, so the session's first goes out before its first reading has
// answered and a heartbeat behind it carries the answer.
test.skipIf(skip)(
  "a session in a tmux pane registers the pane it sits in, and the split that follows it",
  async () => {
    const { binary, nats, tmux } = setup();
    const { root, home, workspace, sessions } = await ompRoot(binary, "tmux-place-omp-", cleanup);
    const { requests, base } = await standin(home, workspace);

    const socket = path.join(root, "tmux.sock");
    const environmentFile = path.join(root, "pane-environment");
    const log = path.join(root, "omp.log");
    const environment = paneEnvironment(home, await tmuxDirectoryFor(root, tmux));
    const run = (args: readonly string[]): Promise<string> =>
      tmuxCommand(tmux, socket, args, environment);
    const window = `${SESSION_NAME}:${WINDOW_INDEX}`;
    const said = async (): Promise<string> =>
      `omp said ${JSON.stringify(await readFile(log, "utf8").catch(() => "nothing"))}`;

    await run(["new-session", "-d", "-s", SESSION_NAME, "-x", "200", "-y", "60"]);
    try {
      // The server is the binary the case was given, whatever wrapper that name may be: the
      // version the binary gives its caller is the version of the server it started for the case.
      const version = await run(["display-message", "-p", "#{version}"]);
      expect(await versionLine(tmux)).toBe(`tmux ${version}`);
      // The window the case holds the place to, and its three panes: the binary in the middle one,
      // so neither the window's nor the pane's index is the first tmux would report for anything.
      await run(["new-window", "-d", "-t", window, "-n", WINDOW_NAME, "sleep 600"]);
      await run([
        "split-window",
        "-d",
        "-t",
        `${window}.0`,
        paneCommand({
          binary,
          extension: path.join(import.meta.dir, "envoy.ts"),
          workspace,
          sessions,
          listener: base,
          nats,
          environmentFile,
          log,
        }),
      ]);
      await run(["split-window", "-d", "-t", `${window}.${PANE_INDEX}`, "sleep 600"]);

      const first = await until(
        "a registration carrying the session's place",
        () => registrations(requests).find((body) => body.tmux_place !== undefined),
        said
      );
      // What tmux told the pane, as the pane itself saw it: `TMUX` is
      // `<socket>,<server pid>,<session>`, and a socket path may hold a comma of its own.
      const [tmuxVariable = "", paneVariable = ""] = (
        await readFile(environmentFile, "utf8")
      ).split("\n");
      const serverPid = tmuxVariable.split(",").at(-2);
      const windowId = await run(["display-message", "-p", "-t", window, "#{window_id}"]);
      const threePanes = await run(["display-message", "-p", "-t", window, "#{window_layout}"]);
      expect(placeOf(first)).toEqual({
        socket,
        server_pid: serverPid,
        session_name: SESSION_NAME,
        window_id: windowId,
        window_index: WINDOW_INDEX,
        window_name: WINDOW_NAME,
        pane_id: paneVariable,
        pane_index: PANE_INDEX,
        layout: threePanes,
        zoomed: false,
      });
      // The form is the one this server's version writes, so the reader below reads the branch
      // of `layoutPanes` that version needs, and a tmux other than the case's would show here.
      expect({ jsonForm: layoutOf(first).startsWith("{"), version }).toEqual({
        jsonForm: writesJsonLayout(version),
        version,
      });
      expect(layoutPanes(layoutOf(first))).toEqual(
        (await run(["list-panes", "-t", window, "-F", "#{pane_id}"])).split("\n")
      );
      expect(layoutPanes(layoutOf(first))).toHaveLength(3);

      // Split beside the last pane: the new pane and that one are a split of their own inside the
      // root's, so a reader that does not go below the root's cells misses both.
      await run(["split-window", "-d", "-h", "-t", `${window}.2`, "sleep 600"]);
      // The registrations from here on carry the window after the split once the cache has read
      // it again, which it does on its own timer within `PLACE_CACHE_MS`; a registration that
      // overtakes that reading carries the three panes, so `until` waits for the first one that
      // carries any other layout.
      const taken = registrations(requests).length;
      const next = await until(
        "a registration carrying the window the split left",
        () =>
          registrations(requests)
            .slice(taken)
            .find((body) => {
              const layout = layoutIfAny(body);
              return layout !== undefined && layout !== threePanes;
            }),
        said
      );
      expect(layoutPanes(layoutOf(next))).toEqual(
        (await run(["list-panes", "-t", window, "-F", "#{pane_id}"])).split("\n")
      );
      expect(layoutPanes(layoutOf(next))).toHaveLength(4);
      // The pane the session sits in is the same one, under a layout that has moved around it.
      expect(placeOf(next).pane_id).toBe(paneVariable);
      expect(placeOf(next).pane_index).toBe(PANE_INDEX);
    } finally {
      await tmuxCommand(tmux, socket, ["kill-server"], environment).catch(() => undefined);
    }
  }
);

// The same binary, started the way every other case of this package starts it: no pane, no `TMUX`,
// nothing to report. The place is left off the body rather than sent empty: the listener builds
// its entry fresh from each registration, so a body carrying no place leaves the session with
// none, which is what a session outside tmux is.
test.skipIf(skip)("a session outside tmux registers no place at all", async () => {
  const { binary, nats } = setup();
  const { home, workspace, sessions } = await ompRoot(binary, "tmux-place-outside-omp-", cleanup);
  const { requests, base } = await standin(home, workspace);

  const closed: { error?: unknown } = {};
  const rpc = spawnRpc(
    binary,
    {
      extensions: [path.join(import.meta.dir, "envoy.ts")],
      home,
      workspace,
      sessions,
      env: sessionEnvironment(base, nats),
      onFrame: () => undefined,
    },
    cleanup
  );
  rpc.closed.catch((error: unknown) => {
    closed.error = error;
  });

  const first = await until(
    "the session's first registration with the listener",
    () => registrations(requests)[0],
    async () => String(closed.error ?? "omp is still running")
  );
  expect("tmux_place" in first).toBe(false);
  await rpc.end();
});

// The reader against what tmux itself wrote, one capture in each form: a window split once with
// `split-window -h`, so its layout names two panes inside the root's cell, as tmux 3.5a writes it
// (the first form) and as tmux 3.8 writes it (the JSON form). Each file of `fixtures/tmux/` holds
// the commands that made the window and read it, with each read's stdout whole. Each capture's
// form is the one `writesJsonLayout` gives the version that capture's server reported, as the
// case above holds its own server's layout to. These rows run no Oh My Pi, NATS server or tmux,
// so no run skips them.
test.each([
  ["tmux 3.5a", "tmux-3.5a-layout.json"],
  ["tmux 3.8", "tmux-3.8-layout.json"],
])("the panes of a window %s split once are read off the layout it wrote", async (_, file) => {
  const capture: LayoutCapture = JSON.parse(
    await readFile(path.join(import.meta.dir, "fixtures", "tmux", file), "utf8")
  );
  // A read's stdout ends in the newline tmux printed, which `tmuxCommand` drops.
  const answer = (read: { readonly stdout: string }): string => read.stdout.replace(/\n$/, "");
  const layout = answer(capture.layout);
  expect({ jsonForm: layout.startsWith("{"), panes: layoutPanes(layout) }).toEqual({
    jsonForm: writesJsonLayout(answer(capture.version)),
    panes: answer(capture.panes).split("\n"),
  });
  expect(layoutPanes(layout)).toHaveLength(2);
});

// Run this row alone with an explicit tmux (a throwaway executable suffices) to check selection
// and the pane's PATH link without starting Oh My Pi, NATS, or a tmux server. It runs only the
// tmux LEGION_TEST_TMUX names, never one it finds itself: without it the row skips outside CI,
// and under GitHub Actions, where the pi-envoy job names one, it fails by name (hostGate).
const explicitTmux = hostGate({
  reason: tmuxBinary === null ? "LEGION_TEST_TMUX names no tmux." : "",
});

explicitTmux.test(
  "the explicitly selected tmux stays executable through the pane's PATH link",
  async () => {
    if (tmuxBinary === null) throw new Error("LEGION_TEST_TMUX names no executable");
    const directory = await tmuxDirectoryFor(resolutionDirectory(), tmuxBinary);
    const link = path.join(directory, "tmux");
    const target = await readlink(link);
    expect(path.isAbsolute(target)).toBe(true);
    expect(target).toBe(tmuxBinary);
    expect(await versionLine(link)).toBe(await versionLine(tmuxBinary));
  }
);
