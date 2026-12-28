import { afterEach, expect, test } from "bun:test";
import { mkdir, readFile, symlink } from "node:fs/promises";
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
import { shellQuote } from "@legion/pi-shared/test/test-paths";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until as waitUntil } from "@legion/test-fixtures/wait";

const ompNats = ompNatsGuard();
const namedTmux = process.env.LEGION_TEST_TMUX;
const tmuxBinary = namedTmux ? path.resolve(Bun.which(namedTmux) ?? namedTmux) : null;
const skip = ompNats.skip || (tmuxBinary === null && !ompNats.onActions);

function setup(): { readonly binary: string; readonly nats: string; readonly tmux: string } {
  const run = ompNats.setup();
  if (tmuxBinary === null) throw new Error("LEGION_TEST_TMUX names no tmux on GitHub Actions");
  return { ...run, tmux: tmuxBinary };
}

const HEARTBEAT_MS = 3_000;
const PLACE_CACHE_MS = 500;

const SESSION_NAME = "tmux-place-case";
const WINDOW_NAME = "the-window";
const WINDOW_INDEX = 4;
const PANE_INDEX = 1;

const TMUX_PREFIX = "tmux-place-sock";
const tmuxDirectory = temporaryDirectories(TMUX_PREFIX, {
  root: socketRoot("tmux-place-omp.test.ts's tmux server", (parent) =>
    socketPathRefusal(path.join(parent, `${TMUX_PREFIX}-XXXXXX`, "tmux.sock"))
  ),
});

const cleanup: Cleanup = [];
afterEach(async () => {
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length === 1) throw failures[0];
  if (failures.length > 1) {
    throw new AggregateError(failures, `${failures.length} cleanup steps failed`, {
      cause: failures[0],
    });
  }
});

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

function paneEnvironment(home: string, linkDirectory: string): Record<string, string> {
  const named = process.env.LD_LIBRARY_PATH;
  return {
    ...bunCacheOff,
    HOME: home,
    SHELL: "/bin/sh",
    PATH: [linkDirectory, "/usr/local/bin", "/usr/bin", "/bin"].join(":"),
    ...(named === undefined ? {} : { LD_LIBRARY_PATH: named }),
  };
}

async function tmuxDirectoryFor(root: string, binary: string): Promise<string> {
  const directory = path.join(root, "tmux-bin");
  await mkdir(directory);
  await symlink(binary, path.join(directory, "tmux"));
  return directory;
}

async function versionLine(binary: string): Promise<string> {
  const child = Bun.spawn([binary, "-V"], { stdout: "pipe", stderr: "pipe" });
  const [out, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  if (code !== 0) throw new Error(`${binary} -V failed (${code})`);
  return out.trim();
}

function writesJsonLayout(version: string): boolean {
  const [, major = "0", minor = "0"] = /(\d+)\.(\d+)/.exec(version) ?? [];
  return Number(major) > 3 || (Number(major) === 3 && Number(minor) >= 8);
}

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
    `printf '%s\\n%s\\n' "$TMUX" "$TMUX_PANE" > ${shellQuote(options.environmentFile)}`,
    "&& exec env",
    ...Object.entries(sessionEnvironment(options.listener, options.nats)).map(
      ([name, value]) => `${name}=${shellQuote(value)}`
    ),
    ...[options.binary, ...flags].map(shellQuote),
    `> ${shellQuote(options.log)} 2>&1`,
  ].join(" ");
}

function sessionEnvironment(listener: string, nats: string): Record<string, string> {
  return {
    ENVOY_URL: listener,
    ENVOY_NATS_URL: nats,
    ENVOY_HEARTBEAT_MS: String(HEARTBEAT_MS),
    ENVOY_TMUX_PLACE_CACHE_MS: String(PLACE_CACHE_MS),
  };
}

async function standin(
  home: string,
  workspace: string
): Promise<{ readonly requests: Request[]; readonly base: string }> {
  const { requests, base } = serveStandin(cleanup, (url, body) => {
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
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

function registrations(requests: readonly Request[]): Record<string, unknown>[] {
  return requests
    .filter((request) => request.path === "/v1/interests/subscribe")
    .map((request) => request.body);
}

function placeOf(body: Record<string, unknown>): Record<string, unknown> {
  const place = body.tmux_place;
  if (typeof place !== "object" || place === null) {
    throw new Error(`the registration carries no tmux_place: ${JSON.stringify(body)}`);
  }
  return place as Record<string, unknown>;
}

function layoutOf(body: Record<string, unknown>): string {
  const layout = placeOf(body).layout;
  if (typeof layout !== "string") {
    throw new Error(`the place names no layout: ${JSON.stringify(placeOf(body))}`);
  }
  return layout;
}

function layoutIfAny(body: Record<string, unknown>): string | undefined {
  const place = body.tmux_place;
  if (typeof place !== "object" || place === null) return undefined;
  const layout = (place as Record<string, unknown>).layout;
  return typeof layout === "string" ? layout : undefined;
}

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

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "a session in a tmux pane registers the pane it sits in, and the split that follows it",
  async () => {
    const { binary, nats, tmux } = setup();
    const { root, home, workspace, sessions } = await ompRoot(binary, "tmux-place-omp-", cleanup);
    const { requests, base } = await standin(home, workspace);

    const socket = path.join(tmuxDirectory(), "tmux.sock");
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
      const version = await run(["display-message", "-p", "#{version}"]);
      expect(await versionLine(tmux)).toBe(`tmux ${version}`);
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
      expect({ jsonForm: layoutOf(first).startsWith("{"), version }).toEqual({
        jsonForm: writesJsonLayout(version),
        version,
      });
      expect(layoutPanes(layoutOf(first))).toEqual(
        (await run(["list-panes", "-t", window, "-F", "#{pane_id}"])).split("\n")
      );
      expect(layoutPanes(layoutOf(first))).toHaveLength(3);

      await run(["split-window", "-d", "-h", "-t", `${window}.2`, "sleep 600"]);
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
      expect(placeOf(next).pane_id).toBe(paneVariable);
      expect(placeOf(next).pane_index).toBe(PANE_INDEX);
    } finally {
      await tmuxCommand(tmux, socket, ["kill-server"], environment).catch(() => undefined);
    }
  }
);

// If this test fails because it is brittle, delete it.
test.skipIf(ompNats.skip)("a session outside tmux registers no place at all", async () => {
  const { binary, nats } = ompNats.setup();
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
