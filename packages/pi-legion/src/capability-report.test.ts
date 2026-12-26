import {
  afterAll,
  afterEach,
  beforeAll,
  describe,
  expect,
  jest,
  mock,
  setSystemTime,
  test,
} from "bun:test";
import { existsSync, lstatSync, readFileSync, writeFileSync } from "node:fs";
import { chmod, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { LegionCapabilityReport } from "@legion/contracts/legion-api";
import { envoyToolSpecs } from "@legion/envoy-client/tool-contract";
import { turn } from "@legion/test-fixtures/fake-clock";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { settled } from "@legion/test-fixtures/wait";
import {
  CAPABILITY_CHECK_TIMEOUT_MS,
  type CapabilityHost,
  type CapabilityInput,
  type CommandResult,
  CREDENTIAL_RULES,
  cleanDetail,
  credentialRuleCharacters,
  HELD_READINGS,
  LIVE_CAPABILITIES,
  type LiveCapability,
  MAX_DETAIL_BYTES,
  measureCapabilities,
  ompCapabilityHost,
  type RunOptions,
  WEB_SEARCH_PROBE_QUERY,
} from "./capability-report";

interface RecordedRun {
  readonly command: string;
  readonly args: readonly string[];
  readonly cwd: string;
  readonly signal: AbortSignal;
  readonly env: Readonly<Record<string, string>> | undefined;
}

interface RecordedSearch {
  readonly args: { readonly query: string; readonly limit: number };
  readonly options: { readonly sessionId?: string; readonly signal: AbortSignal };
}

function fakeHost(overrides: Partial<CapabilityHost> = {}): CapabilityHost & {
  readonly runs: RecordedRun[];
  readonly searches: RecordedSearch[];
} {
  const runs: RecordedRun[] = [];
  const searches: RecordedSearch[] = [];
  return {
    runs,
    searches,
    discoverAgents: async () => ({
      agents: [{ name: "oracle" }, { name: "deep-worker" }, { name: "scout" }],
    }),
    disabledAgents: async () => [],
    runSearchQuery: async (args, options) => {
      searches.push({ args, options });
      return {
        content: [{ type: "text", text: "[1] Jujutsu—a version control system" }],
        details: { response: { provider: "parallel", sources: [] } },
      };
    },
    loadMCPConfigs: async () => ({ configs: {}, sources: {} }),
    discoverMCPServers: async () => {
      throw new Error("discoverMCPServers must not run when no server is configured");
    },
    discoverExtensionPaths: async () => [],
    loadSkills: async () => ({ skills: [] }),
    namesIn: async () => [],
    kindOf: async () => undefined,
    run: async (command, args, options) => {
      runs.push({ command, args, cwd: options.cwd, signal: options.signal, env: options.env });
      return command === "gh"
        ? { code: 0, stdout: "legion-implementer[bot]\n", stderr: "" }
        : { code: 0, stdout: "LEGION-663 · Capability report\n", stderr: "" };
    },
    ...overrides,
  };
}

let workspace: string;
const originalPath = process.env.PATH;

beforeAll(async () => {
  workspace = await mkdtemp(path.join(os.tmpdir(), "legion-capability-"));
});
afterAll(async () => {
  await rm(workspace, { recursive: true, force: true });
});
afterEach(() => {
  process.env.PATH = originalPath;
  jest.useRealTimers();
});

const CLOCK_START = 1_793_000_000_000;
const registeredTools = envoyToolSpecs.map((spec) => spec.name);

function input(overrides: Partial<CapabilityInput> = {}): CapabilityInput {
  return {
    cwd: workspace,
    sessionId: "ses_capability",
    issue: "LEGION-663",
    promptAgents: ["oracle", "deep-worker"],
    activeTools: ["read", "task", "web_search", ...registeredTools],
    agentsExposed: true,
    ...overrides,
  };
}

async function measure(
  host: CapabilityHost,
  overrides: Partial<CapabilityInput> = {}
): Promise<Record<LiveCapability, { readonly ok: boolean; readonly detail: string }>> {
  const report = await measureCapabilities(host, input(overrides));
  const rows = {} as Record<LiveCapability, { readonly ok: boolean; readonly detail: string }>;
  for (const row of report.rows)
    rows[row.name as LiveCapability] = { ok: row.ok, detail: row.detail };
  return rows;
}

function ghHost(
  gh: (options: RunOptions) => CommandResult | Promise<CommandResult>
): CapabilityHost {
  return fakeHost({
    run: async (command, _args, options) =>
      command === "gh"
        ? gh(options)
        : { code: 0, stdout: "LEGION-663 · Capability report\n", stderr: "" },
  });
}

function stepFile(options: RunOptions): string {
  const file = options.env?.LEGION_GH_STEP_FILE;
  if (file === undefined) throw new Error("the gh call names no LEGION_GH_STEP_FILE");
  return file;
}

function untilAborted(signal: AbortSignal): Promise<CommandResult> {
  const ended = Promise.withResolvers<CommandResult>();
  signal.addEventListener("abort", () => ended.resolve({ code: null, stdout: "", stderr: "" }), {
    once: true,
  });
  return ended.promise;
}

describe("the report", () => {
  test("carries the six live rows in the daemon's table order, when it started and how long it took, in the wire's shape", async () => {
    const measuredMs = 1_234;
    const answered = Promise.withResolvers<void>();
    const answers = fakeHost();
    const host = fakeHost({
      run: async (command, args, options) => {
        await answered.promise;
        return answers.run(command, args, options);
      },
    });
    jest.useFakeTimers({ now: CLOCK_START });
    const measuring = measureCapabilities(host, input());
    jest.advanceTimersByTime(measuredMs);
    answered.resolve();
    const report = await measuring;
    jest.useRealTimers();

    expect(report.rows.map((row) => row.name)).toEqual([...LIVE_CAPABILITIES]);
    expect(report.rows.every((row) => row.ok)).toBe(true);
    expect(report.measuredAt).toBe(new Date(CLOCK_START).toISOString());
    expect(report.elapsedMs).toBe(measuredMs);
    expect(LegionCapabilityReport.parse(report)).toEqual(report);
  });

  // If this test fails because it is brittle, delete it.
  test("a check that throws is a failing row carrying the first line of its message; the others stand", async () => {
    const rows = await measure(
      fakeHost({
        discoverAgents: async () => {
          throw new Error("agents directory unreadable: EACCES\n    at readdir (node:fs)");
        },
      })
    );
    expect(rows.subagents).toEqual({ ok: false, detail: "agents directory unreadable: EACCES" });
    expect(rows["web-search"].ok).toBe(true);
    expect(rows.github.ok).toBe(true);
  });

  test("a host failing everywhere still yields six rows and never throws", async () => {
    const refuse = async (): Promise<never> => {
      throw new TypeError("host.discoverAgents is not a function");
    };
    const report = await measureCapabilities(
      {
        discoverAgents: refuse,
        disabledAgents: refuse,
        runSearchQuery: refuse,
        loadMCPConfigs: refuse,
        discoverMCPServers: refuse,
        discoverExtensionPaths: refuse,
        loadSkills: refuse,
        namesIn: refuse,
        kindOf: refuse,
        run: refuse,
      },
      input()
    );
    expect(report.rows).toHaveLength(6);
    expect(report.rows.map((row) => row.ok)).toEqual([false, false, false, false, false, false]);
    expect(report.rows[0]?.detail).toBe("host.discoverAgents is not a function");
  });

  test("a check still pending at its budget is a failing row and its signal is aborted", async () => {
    let seen: AbortSignal | undefined;
    const host = fakeHost({
      runSearchQuery: (_args, options) => {
        seen = options.signal;
        return Promise.withResolvers<never>().promise;
      },
    });
    const report = await measureCapabilities(host, input(), { checkMs: 20, reportMs: 500 });
    const row = report.rows.find((candidate) => candidate.name === "web-search");
    expect(row).toEqual({ name: "web-search", ok: false, detail: "did not finish within 20 ms" });
    expect(seen?.aborted).toBe(true);
    expect(report.rows.filter((row) => row.ok).map((row) => row.name)).toEqual([
      "subagents",
      "mcp",
      "repository-extensions",
      "dispatch-envoy-tools",
      "github",
    ]);
  });

  test("a row still pending at the report's budget is a failing row naming that budget, and the report does not wait for it", async () => {
    const pending = Promise.withResolvers<CommandResult>();
    const host = fakeHost({ run: () => pending.promise });
    const order: string[] = [];
    jest.useFakeTimers({ now: CLOCK_START });
    const measuring = measureCapabilities(host, input(), { checkMs: 30_000, reportMs: 20 }).then(
      (report) => {
        order.push("the report came back");
        return report;
      }
    );
    await turn();
    jest.advanceTimersByTime(20);
    await turn();
    order.push("the commands answered");
    pending.resolve({ code: 0, stdout: "", stderr: "" });
    const report = await measuring;
    jest.useRealTimers();

    expect(order).toEqual(["the report came back", "the commands answered"]);
    expect(report.elapsedMs).toBe(20);
    for (const name of ["github", "dispatch-envoy-tools"])
      expect(report.rows.find((row) => row.name === name)).toEqual({
        name,
        ok: false,
        detail: "did not finish within 20 ms",
      });
    expect(report.rows.filter((row) => row.ok).map((row) => row.name)).toEqual([
      "subagents",
      "web-search",
      "mcp",
      "repository-extensions",
    ]);
  });

  test("a whole-second budget reads in seconds", async () => {
    const host = fakeHost({ run: () => Promise.withResolvers<never>().promise });
    jest.useFakeTimers({ now: CLOCK_START });
    const measuring = measureCapabilities(host, input(), { checkMs: 1_000, reportMs: 1_500 });
    await turn();
    jest.advanceTimersByTime(1_000);
    const report = await measuring;
    expect(report.rows.find((row) => row.name === "dispatch-envoy-tools")).toEqual({
      name: "dispatch-envoy-tools",
      ok: false,
      detail: "did not finish within 1 s",
    });
    expect(report.rows.find((row) => row.name === "github")).toEqual({
      name: "github",
      ok: false,
      detail: "did not finish within 1 s; legion gh wrote no step",
    });
  });

  test("a second measurement carries nothing of the first: every row is measured again, and the one that failed on its budget passes", async () => {
    let searches = 0;
    const host = fakeHost({
      runSearchQuery: () => {
        searches += 1;
        return searches === 1
          ? Promise.withResolvers<never>().promise
          : Promise.resolve({
              content: [{ type: "text", text: "[1] Jujutsu—a version control system" }],
              details: { response: { provider: "parallel" } },
            });
      },
    });
    const budgets = { checkMs: 20, reportMs: 500 };

    jest.useFakeTimers({ now: CLOCK_START });
    const measuringFirst = measureCapabilities(host, input(), budgets);
    await turn();
    jest.advanceTimersByTime(budgets.checkMs);
    const first = await measuringFirst;
    const second = await measureCapabilities(host, input(), budgets);
    jest.useRealTimers();

    expect(first.rows.find((row) => row.name === "web-search")).toEqual({
      name: "web-search",
      ok: false,
      detail: "did not finish within 20 ms",
    });
    expect(second.rows.map((row) => row.name)).toEqual([...LIVE_CAPABILITIES]);
    expect(second.rows.every((row) => row.ok)).toBe(true);
    expect(first.measuredAt).toBe(new Date(CLOCK_START).toISOString());
    expect(first.elapsedMs).toBe(budgets.checkMs);
    expect(second.measuredAt).toBe(new Date(CLOCK_START + budgets.checkMs).toISOString());
    expect(searches).toBe(2);
    expect(host.runs.map((run) => run.command)).toEqual(["dispatch", "gh", "dispatch", "gh"]);
  });
});

describe("subagents", () => {
  test("passes when task resolves every agent the prompts dispatch", async () => {
    const rows = await measure(fakeHost());
    expect(rows.subagents).toEqual({
      ok: true,
      detail: "task resolves 3 agents, every one the prompts dispatch",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("fails when the host exposes no pi.agents", async () => {
    const rows = await measure(fakeHost(), { agentsExposed: false });
    expect(rows.subagents).toEqual({ ok: false, detail: "pi.agents is not exposed" });
  });

  test("fails when task is not an active tool", async () => {
    const rows = await measure(fakeHost(), { activeTools: ["read", "web_search"] });
    expect(rows.subagents).toEqual({ ok: false, detail: "task is not a registered tool" });
  });

  test("names the prompts' agents task does not resolve", async () => {
    const rows = await measure(fakeHost(), { promptAgents: ["oracle", "ghost", "phantom"] });
    expect(rows.subagents).toEqual({
      ok: false,
      detail: "agents the prompts dispatch that the task tool does not resolve: ghost, phantom",
    });
  });

  test("names the prompts' agents task.disabledAgents turns off", async () => {
    const rows = await measure(fakeHost({ disabledAgents: async () => ["oracle", "scout"] }));
    expect(rows.subagents).toEqual({
      ok: false,
      detail: "disabled by task.disabledAgents: oracle",
    });
  });

  test("reports both problems when both hold", async () => {
    const rows = await measure(fakeHost({ disabledAgents: async () => ["deep-worker"] }), {
      promptAgents: ["oracle", "deep-worker", "ghost"],
    });
    expect(rows.subagents).toEqual({
      ok: false,
      detail:
        "agents the prompts dispatch that the task tool does not resolve: ghost; disabled by task.disabledAgents: deep-worker",
    });
  });
});

describe("web-search", () => {
  // If this test fails because it is brittle, delete it.
  test("runs the fixed probe query once, with the session id and the check's signal", async () => {
    const host = fakeHost();
    const rows = await measure(host);
    expect(rows["web-search"].ok).toBe(true);
    expect(rows["web-search"].detail).toMatch(
      /^web_search registered; provider parallel answered in \d+ ms$/
    );
    expect(host.searches).toHaveLength(1);
    expect(host.searches[0]?.args).toEqual({ query: WEB_SEARCH_PROBE_QUERY, limit: 1 });
    expect(WEB_SEARCH_PROBE_QUERY).toBe("jujutsu version control");
    expect(host.searches[0]?.options.sessionId).toBe("ses_capability");
    expect(host.searches[0]?.options.signal).toBeInstanceOf(AbortSignal);
  });

  test("fails without a search when web_search is not an active tool", async () => {
    const host = fakeHost();
    const rows = await measure(host, { activeTools: ["read", "task", ...registeredTools] });
    expect(rows["web-search"]).toEqual({
      ok: false,
      detail: "web_search is not a registered tool",
    });
    expect(host.searches).toEqual([]);
  });

  // If this test fails because it is brittle, delete it.
  test("fails with the provider's error", async () => {
    const rows = await measure(
      fakeHost({
        runSearchQuery: async () => ({
          content: [],
          details: { error: "rate limited by exa", provider: "exa" },
        }),
      })
    );
    expect(rows["web-search"]).toEqual({
      ok: false,
      detail: "web_search failed: rate limited by exa",
    });
  });

  test("fails when no provider answered", async () => {
    for (const details of [{ provider: "none" }, { response: { provider: "none" } }, {}]) {
      const rows = await measure(
        fakeHost({
          runSearchQuery: async () => ({ content: [{ type: "text", text: "" }], details }),
        })
      );
      expect(rows["web-search"]).toEqual({
        ok: false,
        detail: "web_search failed: no provider answered",
      });
    }
  });

  test("fails with the first line of a text answer that is an error", async () => {
    const rows = await measure(
      fakeHost({
        runSearchQuery: async () => ({
          content: [{ type: "text", text: "Error: provider exa refused the key\nTry again later" }],
          details: { provider: "exa" },
        }),
      })
    );
    expect(rows["web-search"]).toEqual({
      ok: false,
      detail: "web_search failed: Error: provider exa refused the key",
    });
  });

  test("reads the provider from details.provider when the response names none", async () => {
    const rows = await measure(
      fakeHost({
        runSearchQuery: async () => ({
          content: [{ type: "text", text: "[1] Jujutsu" }],
          details: { provider: "brave" },
        }),
      })
    );
    expect(rows["web-search"].detail).toMatch(/^web_search registered; provider brave answered/);
  });
});

describe("mcp", () => {
  interface FakeManager {
    readonly statuses: Record<string, string>;
    readonly calls: string[];
    readonly waitError?: Error;
  }
  const manager = (fake: FakeManager) => ({
    waitForPendingConnections: async () => {
      fake.calls.push("wait");
      if (fake.waitError !== undefined) throw fake.waitError;
    },
    getConnectionStatus: (name: string) => fake.statuses[name] ?? "unknown",
    disconnectAll: async () => {
      fake.calls.push("disconnectAll");
    },
  });
  const configuredAs = (configs: Record<string, unknown>) => async () => ({
    configs,
    sources: {
      alpha: { path: path.join(workspace, ".omp", "mcp.json") },
      beta: { path: path.join(workspace, ".mcp.json") },
    },
  });
  const configured = configuredAs({ alpha: { command: "alpha" }, beta: { url: "http://beta" } });

  test("passes with no server configured, connecting nothing", async () => {
    const rows = await measure(fakeHost());
    expect(rows.mcp).toEqual({ ok: true, detail: "no MCP server configured" });
  });

  test("passes naming every connected server and the file it is configured in, then disconnects", async () => {
    const fake: FakeManager = { statuses: { alpha: "connected", beta: "connected" }, calls: [] };
    const rows = await measure(
      fakeHost({
        loadMCPConfigs: configured,
        discoverMCPServers: async () => ({ manager: manager(fake), errors: [] }),
      })
    );
    expect(rows.mcp).toEqual({
      ok: true,
      detail: "connected: alpha (.omp/mcp.json), beta (.mcp.json)",
    });
    expect(fake.calls).toEqual(["wait", "disconnectAll"]);
  });

  // If this test fails because it is brittle, delete it.
  test("fails naming the server that did not connect with the error recorded for it", async () => {
    const fake: FakeManager = { statuses: { alpha: "connected", beta: "disconnected" }, calls: [] };
    const rows = await measure(
      fakeHost({
        loadMCPConfigs: configured,
        discoverMCPServers: async () => ({
          manager: manager(fake),
          errors: [
            { path: "mcp:beta", error: "ENOENT: no such file or directory, posix_spawn 'beta'" },
          ],
        }),
      })
    );
    expect(rows.mcp).toEqual({
      ok: false,
      detail:
        "not connected: beta (ENOENT: no such file or directory, posix_spawn 'beta'); connected: alpha (.omp/mcp.json)",
    });
    expect(fake.calls).toEqual(["wait", "disconnectAll"]);
  });

  // If this test fails because it is brittle, delete it.
  test("fails with the connection status when no error names the server, and reads server/message entries", async () => {
    const fake: FakeManager = { statuses: { alpha: "failed" }, calls: [] };
    const rows = await measure(
      fakeHost({
        loadMCPConfigs: configured,
        discoverMCPServers: async () => ({
          manager: manager(fake),
          errors: [{ server: "alpha", message: "handshake refused" }],
        }),
      })
    );
    expect(rows.mcp).toEqual({
      ok: false,
      detail: "not connected: alpha (handshake refused), beta (status unknown)",
    });
  });

  test("a lazy server that is not connected and has no recorded error gives an ok row that names it lazy", async () => {
    const fake: FakeManager = { statuses: { alpha: "connected", beta: "disconnected" }, calls: [] };
    const both = await measure(
      fakeHost({
        loadMCPConfigs: configuredAs({
          alpha: { command: "alpha", lazy: true },
          beta: { url: "http://beta", lazy: true },
        }),
        discoverMCPServers: async () => ({ manager: manager(fake), errors: [] }),
      })
    );
    expect(both.mcp).toEqual({
      ok: true,
      detail: "connected: alpha (.omp/mcp.json); lazy: beta (.mcp.json)",
    });
    expect(fake.calls).toEqual(["wait", "disconnectAll"]);

    const alone = await measure(
      fakeHost({
        loadMCPConfigs: configuredAs({ beta: { url: "http://beta", lazy: true } }),
        discoverMCPServers: async () => ({
          manager: manager({ statuses: { beta: "disconnected" }, calls: [] }),
          errors: [],
        }),
      })
    );
    expect(alone.mcp).toEqual({ ok: true, detail: "lazy: beta (.mcp.json)" });
  });

  test("a lazy server with a recorded error fails the row, beside a lazy one with none", async () => {
    const fake: FakeManager = {
      statuses: { alpha: "disconnected", beta: "disconnected" },
      calls: [],
    };
    const rows = await measure(
      fakeHost({
        loadMCPConfigs: configuredAs({
          alpha: { command: "alpha", lazy: true },
          beta: { type: "stdio", command: "", lazy: true },
        }),
        discoverMCPServers: async () => ({
          manager: manager(fake),
          errors: [
            { path: "mcp:beta", error: 'Server "beta": stdio server requires "command" field' },
          ],
        }),
      })
    );
    expect(rows.mcp).toEqual({
      ok: false,
      detail:
        'not connected: beta (Server "beta": stdio server requires "command" field); lazy: alpha (.omp/mcp.json)',
    });
  });

  test("a server that is not lazy and not connected fails the row, beside a lazy one", async () => {
    const fake: FakeManager = {
      statuses: { alpha: "connected", beta: "disconnected", gamma: "disconnected" },
      calls: [],
    };
    const rows = await measure(
      fakeHost({
        loadMCPConfigs: configuredAs({
          alpha: { command: "alpha" },
          beta: { url: "http://beta", lazy: true },
          gamma: { command: "gamma", lazy: false },
        }),
        discoverMCPServers: async () => ({ manager: manager(fake), errors: [] }),
      })
    );
    expect(rows.mcp).toEqual({
      ok: false,
      detail:
        "not connected: gamma (status disconnected); connected: alpha (.omp/mcp.json); lazy: beta (.mcp.json)",
    });
  });

  test("disconnects even when waiting for the connections throws, and the row carries the error", async () => {
    const fake: FakeManager = {
      statuses: {},
      calls: [],
      waitError: new Error("connection pool closed\nat MCPManager.wait"),
    };
    const rows = await measure(
      fakeHost({
        loadMCPConfigs: configured,
        discoverMCPServers: async () => ({ manager: manager(fake), errors: [] }),
      })
    );
    expect(rows.mcp).toEqual({ ok: false, detail: "connection pool closed" });
    expect(fake.calls).toEqual(["wait", "disconnectAll"]);
  });

  test("disconnects when the check's budget aborts a connection that never finishes", async () => {
    const fake: FakeManager = { statuses: {}, calls: [] };
    const never = new Promise<void>(() => undefined);
    const stuck = {
      ...manager(fake),
      waitForPendingConnections: () => {
        fake.calls.push("wait");
        return never;
      },
    };
    const report = await measureCapabilities(
      fakeHost({
        loadMCPConfigs: configured,
        discoverMCPServers: async () => ({ manager: stuck, errors: [] }),
      }),
      input(),
      { checkMs: 20, reportMs: 500 }
    );
    const mcp = report.rows.find((row) => row.name === "mcp");
    expect(mcp).toEqual({ name: "mcp", ok: false, detail: "did not finish within 20 ms" });
    expect(fake.calls).toEqual(["wait", "disconnectAll"]);
  });

  test("redacts the userinfo of a URL the recorded error quotes", async () => {
    const fake: FakeManager = { statuses: { alpha: "connected", beta: "failed" }, calls: [] };
    const rows = await measure(
      fakeHost({
        loadMCPConfigs: configured,
        discoverMCPServers: async () => ({
          manager: manager(fake),
          errors: [
            {
              path: "mcp:beta",
              error: "fetch failed: https://user:secret@mcp.example/sse (HTTP 401)",
            },
          ],
        }),
      })
    );
    expect(rows.mcp).toEqual({
      ok: false,
      detail:
        "not connected: beta (fetch failed: https://***@mcp.example/sse (HTTP 401)); connected: alpha (.omp/mcp.json)",
    });
  });

  test("disconnects when the budget aborted while the manager was still being made", async () => {
    const fake: FakeManager = { statuses: {}, calls: [] };
    const tornDown = Promise.withResolvers<void>();
    const stuck = {
      ...manager(fake),
      waitForPendingConnections: () => {
        fake.calls.push("wait");
        return new Promise<void>(() => undefined);
      },
      disconnectAll: async () => {
        fake.calls.push("disconnectAll");
        tornDown.resolve();
      },
    };
    const reportSettled = Promise.withResolvers<void>();
    const report = await measureCapabilities(
      fakeHost({
        loadMCPConfigs: configured,
        discoverMCPServers: async () => {
          await reportSettled.promise;
          return { manager: stuck, errors: [] };
        },
        run: async (_command, _args, options) => {
          options.signal.addEventListener("abort", () => reportSettled.resolve(), { once: true });
          return { code: 0, stdout: "legion-implementer[bot]\n", stderr: "" };
        },
      }),
      input(),
      { checkMs: 20, reportMs: 500 }
    );
    const mcp = report.rows.find((row) => row.name === "mcp");
    expect(mcp).toEqual({ name: "mcp", ok: false, detail: "did not finish within 20 ms" });
    await settled("the check to disconnect the late-made MCP manager", tornDown.promise);
    expect(fake.calls).toEqual(["disconnectAll", "wait"]);
  });
});

describe("repository-extensions", () => {
  const { namesIn, kindOf } = ompCapabilityHost();
  let repository: string;
  beforeAll(async () => {
    repository = path.join(workspace, "repository");
    await mkdir(path.join(repository, ".omp", "extensions", "dirext"), { recursive: true });
    await mkdir(path.join(repository, ".omp", "extensions", "notes"), { recursive: true });
    await mkdir(path.join(repository, ".omp", "skills", "alpha"), { recursive: true });
    await mkdir(path.join(repository, ".omp", "skills", "stray"), { recursive: true });
    await mkdir(path.join(repository, ".claude", "skills", "beta"), { recursive: true });
    await writeFile(path.join(repository, ".omp", "extensions", "flat.ts"), "export {};\n");
    await writeFile(path.join(repository, ".omp", "extensions", "README.md"), "# not a module\n");
    await writeFile(
      path.join(repository, ".omp", "extensions", "dirext", "index.ts"),
      "export {};\n"
    );
    await writeFile(
      path.join(repository, ".omp", "extensions", "notes", "notes.txt"),
      "no index\n"
    );
    await writeFile(path.join(repository, ".omp", "skills", "alpha", "SKILL.md"), "# alpha\n");
    await writeFile(path.join(repository, ".claude", "skills", "beta", "SKILL.md"), "# beta\n");
  });

  test("passes when the repository carries nothing to load, asking the host to discover nothing", async () => {
    const empty = path.join(workspace, "empty");
    await mkdir(empty, { recursive: true });
    const rows = await measure(
      fakeHost({
        namesIn,
        kindOf,
        discoverExtensionPaths: async () => {
          throw new Error("must not be asked");
        },
      }),
      { cwd: empty }
    );
    expect(rows["repository-extensions"]).toEqual({
      ok: true,
      detail: "the repository carries no .omp/extensions, .omp/skills or .claude/skills",
    });
  });

  test("passes when every module and skill on disk is among what the host discovers", async () => {
    const rows = await measure(
      fakeHost({
        namesIn,
        kindOf,
        discoverExtensionPaths: async (cwd) => [
          path.join(cwd, ".omp", "extensions", "flat.ts"),
          path.join(cwd, ".omp", "extensions", "dirext", "index.ts"),
        ],
        loadSkills: async (cwd) => ({
          skills: [
            { filePath: path.join(cwd, ".omp", "skills", "alpha", "SKILL.md") },
            { filePath: path.join(cwd, ".claude", "skills", "beta", "SKILL.md") },
          ],
        }),
      }),
      { cwd: repository }
    );
    expect(rows["repository-extensions"]).toEqual({
      ok: true,
      detail:
        "discovered: .claude/skills/beta/SKILL.md, .omp/extensions/dirext, .omp/extensions/flat.ts, .omp/skills/alpha/SKILL.md",
    });
  });

  // If this test fails because it is brittle, delete it.
  test("fails naming what is on disk and not discovered", async () => {
    const rows = await measure(
      fakeHost({
        namesIn,
        kindOf,
        discoverExtensionPaths: async (cwd) => [
          path.join(cwd, ".omp", "extensions", "dirext", "index.ts"),
        ],
        loadSkills: async (cwd) => ({
          skills: [{ filePath: path.join(cwd, ".omp", "skills", "alpha", "SKILL.md") }],
        }),
      }),
      { cwd: repository }
    );
    expect(rows["repository-extensions"]).toEqual({
      ok: false,
      detail:
        "not discovered: .claude/skills/beta/SKILL.md, .omp/extensions/flat.ts; discovered: .omp/extensions/dirext, .omp/skills/alpha/SKILL.md",
    });
  });

  test("walks the workspace through the host's reads, never around them", async () => {
    const cwd = path.join(workspace, "only-in-the-host");
    const skills = path.join(cwd, ".claude", "skills");
    const rows = await measure(
      fakeHost({
        namesIn: async (directory) => (directory === skills ? ["gamma"] : []),
        kindOf: async (file) =>
          file === path.join(skills, "gamma", "SKILL.md") ? "file" : undefined,
      }),
      { cwd }
    );
    expect(rows["repository-extensions"]).toEqual({
      ok: false,
      detail: "not discovered: .claude/skills/gamma/SKILL.md",
    });
  });
});

describe("dispatch-envoy-tools", () => {
  test("passes when the eleven tools are active and dispatch read answers, naming PATH's dispatch", async () => {
    const bin = path.join(workspace, "bin");
    await mkdir(bin, { recursive: true });
    const dispatch = path.join(bin, "dispatch");
    await writeFile(dispatch, "#!/bin/sh\nexit 0\n");
    await chmod(dispatch, 0o755);
    process.env.PATH = `${path.join(workspace, "nowhere")}${path.delimiter}${bin}`;
    const host = fakeHost();

    const rows = await measure(host);
    expect(rows["dispatch-envoy-tools"]).toEqual({
      ok: true,
      detail: `11 Envoy tools registered; dispatch read LEGION-663 answered from ${dispatch}`,
    });
    const run = host.runs.find((candidate) => candidate.command === "dispatch");
    expect(run?.args).toEqual(["read", "--issue", "LEGION-663"]);
    expect(run?.cwd).toBe(workspace);
    expect(run?.signal).toBeInstanceOf(AbortSignal);
  });

  test("names dispatch itself when PATH has none", async () => {
    process.env.PATH = path.join(workspace, "nowhere");
    const rows = await measure(fakeHost());
    expect(rows["dispatch-envoy-tools"].detail).toBe(
      "11 Envoy tools registered; dispatch read LEGION-663 answered from dispatch"
    );
  });

  test.each(registeredTools)(
    "refuses to run dispatch when %s is not registered",
    async (missing) => {
      const host = fakeHost();
      const rows = await measure(host, {
        activeTools: ["task", "web_search", ...registeredTools.filter((name) => name !== missing)],
      });
      expect(rows["dispatch-envoy-tools"].ok).toBe(false);
      expect(rows["dispatch-envoy-tools"].detail).toContain(missing);
      expect(host.runs.map((run) => run.command)).toEqual(["gh"]);
    }
  );

  test("names every missing Envoy tool before running dispatch", async () => {
    const missing = ["envoy_whoami", "envoy_sessions", "slack_post"];
    const host = fakeHost();
    const present = registeredTools.filter((name) => !missing.includes(name));
    const rows = await measure(host, {
      activeTools: ["task", "web_search", ...present],
    });
    expect(rows["dispatch-envoy-tools"].ok).toBe(false);
    for (const name of missing) expect(rows["dispatch-envoy-tools"].detail).toContain(name);
    expect(host.runs.map((run) => run.command)).toEqual(["gh"]);
  });

  // If this test fails because it is brittle, delete it.
  test("fails with dispatch's first stderr line, else its exit code", async () => {
    const withStderr = await measure(
      fakeHost({
        run: async (command) =>
          command === "dispatch"
            ? { code: 1, stdout: "", stderr: "dispatch: issue LEGION-663 not found\nrun --help\n" }
            : { code: 0, stdout: "legion-implementer[bot]\n", stderr: "" },
      })
    );
    expect(withStderr["dispatch-envoy-tools"]).toEqual({
      ok: false,
      detail: "dispatch read failed: dispatch: issue LEGION-663 not found",
    });
    const silent = await measure(
      fakeHost({
        run: async (command) =>
          command === "dispatch"
            ? { code: 2, stdout: "", stderr: "" }
            : { code: 0, stdout: "legion-implementer[bot]\n", stderr: "" },
      })
    );
    expect(silent["dispatch-envoy-tools"]).toEqual({
      ok: false,
      detail: "dispatch read failed: exit code 2",
    });
  });
});

describe("github", () => {
  test("passes with the login the viewer query answers", async () => {
    const host = fakeHost();
    const rows = await measure(host);
    expect(rows.github).toEqual({ ok: true, detail: "gh viewer login: legion-implementer[bot]" });
    const run = host.runs.find((candidate) => candidate.command === "gh");
    expect(run?.args).toEqual([
      "api",
      "graphql",
      "-f",
      "query={viewer{login}}",
      "--jq",
      ".data.viewer.login",
    ]);
    expect(run?.cwd).toBe("/");
  });

  // If this test fails because it is brittle, delete it.
  test("fails with gh's first stderr line, else its exit code", async () => {
    const withStderr = await measure(
      fakeHost({
        run: async (command) =>
          command === "gh"
            ? {
                code: 1,
                stdout: "",
                stderr: "gh: HTTP 401: Bad credentials (https://api.github.com/graphql)\n",
              }
            : { code: 0, stdout: "", stderr: "" },
      })
    );
    expect(withStderr.github).toEqual({
      ok: false,
      detail:
        "gh viewer login failed: gh: HTTP 401: Bad credentials (https://api.github.com/graphql)",
    });
    const silent = await measure(
      fakeHost({
        run: async (command) =>
          command === "gh"
            ? { code: 4, stdout: "", stderr: "" }
            : { code: 0, stdout: "", stderr: "" },
      })
    );
    expect(silent.github).toEqual({ ok: false, detail: "gh viewer login failed: exit code 4" });
  });

  test("passes under a GitHub App installation token, the only credential a Legion role holds", async () => {
    const installationToken = async (command: string, args: readonly string[]) => {
      if (command !== "gh") return { code: 0, stdout: "", stderr: "" };
      if (
        args[0] === "api" &&
        args[1] === "graphql" &&
        args.some((arg) => arg.includes("viewer"))
      ) {
        return { code: 0, stdout: "legion-reviewer[bot]\n", stderr: "" };
      }
      return {
        code: 1,
        stdout: "",
        stderr: "gh: Resource not accessible by integration (HTTP 403)\n",
      };
    };
    const rows = await measure(fakeHost({ run: installationToken }));
    expect(rows.github.ok).toBe(true);
    expect(rows.github.detail).toContain("legion-reviewer[bot]");
  });

  // If this test fails because it is brittle, delete it.
  test("the call's environment names a step file in a directory of mode 0700 and the row's own deadline; dispatch's names neither", async () => {
    const runs: RecordedRun[] = [];
    let stepDirectory:
      | { readonly mode: number; readonly uid: number; readonly link: boolean }
      | undefined;
    let ranAt = 0;
    const host = fakeHost({
      run: async (command, args, options) => {
        runs.push({ command, args, cwd: options.cwd, signal: options.signal, env: options.env });
        if (command !== "gh")
          return { code: 0, stdout: "LEGION-663 · Capability report\n", stderr: "" };
        ranAt = Date.now();
        const info = lstatSync(path.dirname(stepFile(options)));
        stepDirectory = { mode: info.mode & 0o7777, uid: info.uid, link: info.isSymbolicLink() };
        return { code: 0, stdout: "legion-implementer[bot]\n", stderr: "" };
      },
    });
    const before = Date.now();
    const report = await measureCapabilities(host, input());

    expect(report.rows.find((row) => row.name === "github")?.ok).toBe(true);
    const gh = runs.find((run) => run.command === "gh");
    expect(gh?.args).toEqual([
      "api",
      "graphql",
      "-f",
      "query={viewer{login}}",
      "--jq",
      ".data.viewer.login",
    ]);
    expect(Object.keys(gh?.env ?? {}).sort()).toEqual([
      "LEGION_GH_DEADLINE",
      "LEGION_GH_STEP_FILE",
    ]);
    expect(path.isAbsolute(gh?.env?.LEGION_GH_STEP_FILE ?? "")).toBe(true);
    expect(stepDirectory).toEqual({ mode: 0o700, uid: process.getuid?.() ?? -1, link: false });
    expect(gh?.env?.LEGION_GH_DEADLINE).toMatch(/^[1-9][0-9]*$/);
    const deadline = Number(gh?.env?.LEGION_GH_DEADLINE);
    expect(deadline).toBeGreaterThanOrEqual(before + CAPABILITY_CHECK_TIMEOUT_MS);
    expect(deadline).toBeLessThanOrEqual(ranAt + CAPABILITY_CHECK_TIMEOUT_MS);
    expect(runs.find((run) => run.command === "dispatch")?.env).toBeUndefined();
  });

  test("a call that answers before its deadline reads its login, and its step file's directory is gone", async () => {
    const host = fakeHost();
    const rows = await measure(host);
    expect(rows.github).toEqual({ ok: true, detail: "gh viewer login: legion-implementer[bot]" });
    const file = host.runs.find((run) => run.command === "gh")?.env?.LEGION_GH_STEP_FILE ?? "";
    expect(file).not.toBe("");
    expect(existsSync(path.dirname(file))).toBe(false);
  });

  test("a call that fails before its deadline reads gh's first stderr line, and its step file's directory is gone", async () => {
    let file = "";
    const rows = await measure(
      ghHost((options) => {
        file = stepFile(options);
        writeFileSync(file, "gh 2210\n");
        return { code: 1, stdout: "", stderr: "gh: HTTP 502: Bad Gateway\nsecond line\n" };
      })
    );
    expect(rows.github).toEqual({
      ok: false,
      detail: "gh viewer login failed: gh: HTTP 502: Bad Gateway",
    });
    expect(existsSync(path.dirname(file))).toBe(false);
  });

  test("a call that fails at its deadline reads the missed budget and its step, as a call still running there does", async () => {
    let file = "";
    const rows = await measure(
      ghHost((options) => {
        file = stepFile(options);
        writeFileSync(file, "visibility 7990\n");
        setSystemTime(new Date(Number(options.env?.LEGION_GH_DEADLINE)));
        return {
          code: 2,
          stdout: "",
          stderr:
            "legion gh: LEAK CHECK SETUP ERROR: the gh call: the visibility of invented-org/invented-repo could not be read: gh api exited -1: signal: terminated\n",
        };
      })
    ).finally(() => setSystemTime());
    expect(rows.github).toEqual({
      ok: false,
      detail: "did not finish within 8 s; at visibility, 7990 ms after legion gh started",
    });
    expect(existsSync(path.dirname(file))).toBe(false);
  });

  test("a call still running at its deadline names the step its step file holds, and the deadline removes its step file's directory", async () => {
    let file = "";
    const report = await measureCapabilities(
      ghHost((options) => {
        file = stepFile(options);
        writeFileSync(file, "visibility 6120\n");
        return Promise.withResolvers<never>().promise;
      }),
      input(),
      { checkMs: 20, reportMs: 500 }
    );
    expect(report.rows.find((row) => row.name === "github")).toEqual({
      name: "github",
      ok: false,
      detail: "did not finish within 20 ms; at visibility, 6120 ms after legion gh started",
    });
    expect(existsSync(path.dirname(file))).toBe(false);
  });

  test("a call still running at its deadline with no step file says legion gh wrote no step, read before the abort", async () => {
    let file = "";
    const report = await measureCapabilities(
      ghHost((options) => {
        file = stepFile(options);
        const lateStep = () => {
          try {
            writeFileSync(file, "gh 9999\n");
          } catch {}
        };
        options.signal.addEventListener("abort", lateStep, { once: true });
        return untilAborted(options.signal);
      }),
      input(),
      { checkMs: 20, reportMs: 500 }
    );
    expect(report.rows.find((row) => row.name === "github")).toEqual({
      name: "github",
      ok: false,
      detail: "did not finish within 20 ms; legion gh wrote no step",
    });
    expect(existsSync(path.dirname(file))).toBe(false);
  });

  const longest = `visibility ${"1".repeat(52)}`;
  for (const [name, text, detail] of [
    ["64 bytes", `${longest}\n`, `at visibility, ${"1".repeat(52)} ms after legion gh started`],
    ["65 bytes", `${longest}1\n`, "legion gh wrote no step"],
    ["empty", "", "legion gh wrote no step"],
    ["two lines", "check 10\nvisibility 20\n", "legion gh wrote no step"],
    ["no line end", "visibility 6120", "legion gh wrote no step"],
    ["a carriage return before the line end", "visibility 6120\r\n", "legion gh wrote no step"],
    ["a step legion gh does not start", "waiting 6120\n", "legion gh wrote no step"],
    ["a negative count", "visibility -1\n", "legion gh wrote no step"],
    ["a count with a leading zero", "visibility 06120\n", "legion gh wrote no step"],
    ["two spaces", "visibility  6120\n", "legion gh wrote no step"],
    ["no count", "visibility\n", "legion gh wrote no step"],
  ] as const) {
    test(`a call still running at its deadline whose step file holds ${name} reads ${detail}`, async () => {
      jest.useFakeTimers({ now: CLOCK_START });
      const measuring = measureCapabilities(
        ghHost((options) => {
          writeFileSync(stepFile(options), text);
          return untilAborted(options.signal);
        }),
        input(),
        { checkMs: 20, reportMs: 500 }
      );
      await turn();
      jest.advanceTimersByTime(20);
      const report = await measuring;
      expect(report.rows.find((row) => row.name === "github")?.detail).toBe(
        `did not finish within 20 ms; ${detail}`
      );
    });
  }

  test("every other row that misses its deadline reads the budget alone", async () => {
    const never = () => Promise.withResolvers<never>().promise;
    const report = await measureCapabilities(
      fakeHost({
        discoverAgents: never,
        runSearchQuery: never,
        loadMCPConfigs: never,
        run: async (command, _args, options) => {
          if (command === "gh") writeFileSync(stepFile(options), "gh 15\n");
          return untilAborted(options.signal);
        },
      }),
      input(),
      { checkMs: 20, reportMs: 500 }
    );
    const details = Object.fromEntries(report.rows.map((row) => [row.name, row.detail]));
    for (const name of ["subagents", "web-search", "mcp", "dispatch-envoy-tools"])
      expect({ name, detail: details[name] }).toEqual({
        name,
        detail: "did not finish within 20 ms",
      });
    expect(details.github).toBe(
      "did not finish within 20 ms; at gh, 15 ms after legion gh started"
    );
  });

  test("measures the credential from a fork checkout whose remotes name two owners", async () => {
    const repo = path.join(workspace, "fork");
    await mkdir(repo, { recursive: true });
    const env = {
      PATH: process.env.PATH ?? "",
      ...versionControlEnvironment(path.join(workspace, "fork-git-home")),
    };
    for (const args of [
      ["init", "--quiet"],
      ["remote", "add", "origin", "https://github.com/cybermonklabs/oh-my-pi"],
      ["remote", "add", "upstream", "https://github.com/can1357/oh-my-pi"],
    ]) {
      expect(Bun.spawnSync(["git", "-C", repo, ...args], { env, stderr: "pipe" }).exitCode).toBe(0);
    }
    const wrapper: CapabilityHost["run"] = async (command, args, options) => {
      if (command !== "gh") return fakeHost().run(command, args, options);
      const remotes = Bun.spawnSync(["git", "-C", options.cwd, "remote", "-v"], {
        env,
        stderr: "pipe",
      });
      const owners = new Set<string>();
      if (remotes.exitCode === 0) {
        for (const match of remotes.stdout.toString().matchAll(/github\.com[/:]([^/\s]+)\//g))
          owners.add(match[1] as string);
      }
      return owners.size >= 2
        ? {
            code: 2,
            stdout: "",
            stderr:
              "legion gh: the command names more than one owner, can1357 (...) and cybermonklabs (...), so it sends no token; name one repository\n",
          }
        : { code: 0, stdout: "legion-implementer[bot]\n", stderr: "" };
    };
    const rows = await measure(fakeHost({ run: wrapper }), { cwd: repo });
    expect(rows.github).toEqual({ ok: true, detail: "gh viewer login: legion-implementer[bot]" });
  });
});

describe("the production host", () => {
  test("combines skill settings, cwd and disabled extensions in loadSkills options", async () => {
    const settings = { layer: "merged" };
    const loadSkills = mock(async (_options: unknown) => ({ skills: [] }));
    mock.module("@oh-my-pi/pi-coding-agent/config/settings", () => ({ settings }));
    mock.module("@oh-my-pi/pi-coding-agent/extensibility/settings", () => ({
      cfgDisabledExtensions: { get: (from: unknown) => (from === settings ? ["off"] : []) },
      cfgSkills: {
        get: (from: unknown) => (from === settings ? { enableSkillCommands: true } : {}),
      },
    }));
    mock.module("@oh-my-pi/pi-coding-agent/extensibility/skills", () => ({ loadSkills }));
    await ompCapabilityHost().loadSkills(workspace);
    expect(loadSkills).toHaveBeenCalledWith({
      enableSkillCommands: true,
      cwd: workspace,
      disabledExtensions: ["off"],
    });
  });
});

interface RedactionFixture {
  readonly patterns: readonly {
    readonly pattern: string;
    readonly name: string;
    readonly pad?: number;
    readonly detail: string;
    readonly want: string;
  }[];
  readonly branches: readonly {
    readonly name: string;
    readonly row: LiveCapability;
    readonly upstream: string;
    readonly credential: string;
    readonly redacted: string;
  }[];
  readonly linear: readonly { readonly name: string; readonly unit: string }[];
}

const fixtures = path.resolve(import.meta.dir, "../../contracts/fixtures");
const redaction = JSON.parse(
  readFileSync(path.join(fixtures, "capability-redaction.json"), "utf8")
) as RedactionFixture;

const PLUGIN_REPORT = path.join(fixtures, "capability-redaction-plugin-report.json");

describe("cleanDetail", () => {
  for (const { pattern, name, pad = 0, detail, want } of redaction.patterns) {
    test(`${pattern}: ${name}`, () => {
      const padding = "a".repeat(pad);
      expect(cleanDetail(padding + detail)).toBe(padding + want);
      expect(cleanDetail(padding + want)).toBe(padding + want);
    });
  }

  for (const { pattern, name, pad, detail } of redaction.patterns) {
    test(`at the cut keeps what came before it and is idempotent: ${pattern}: ${name}, each byte cut once`, () => {
      const problems: string[] = [];
      const whole = cleanDetail(detail);
      for (
        let letters = Math.max(0, 1024 - Buffer.byteLength(detail) - 16);
        letters <= 1024 + 8;
        letters++
      ) {
        const padding = "a".repeat(letters);
        const once = cleanDetail(`${padding} ${detail}`);
        const label = `pushed by ${letters} letters`;
        if (cleanDetail(once) !== once) problems.push(`${label}: not idempotent`);
        if (!once.startsWith(padding.slice(0, 1024))) problems.push(`${label}: lost its padding`);
        if (pad === undefined && !`${padding} ${whole}`.startsWith(once)) {
          problems.push(`${label}: not a prefix of the case cleaned whole`);
        }
      }
      expect(problems).toEqual([]);
    });
  }

  const RULES = CREDENTIAL_RULES.length;
  const READINGS = HELD_READINGS.length;
  for (const { name, unit } of redaction.linear) {
    test(`cleans 64 KiB of ${name} in rule passes bounded by its length`, () => {
      const text = unit.repeat(Math.ceil((64 * 1024) / unit.length));
      const before = credentialRuleCharacters();
      const cleaned = cleanDetail(text);
      const handed = credentialRuleCharacters() - before;
      expect(cleaned).not.toContain("***");
      const allowed = RULES * ((1 + READINGS) * text.length + MAX_DETAIL_BYTES);
      expect(
        handed,
        `cleaning 64 KiB of ${name} handed the rules ${handed} characters, where at most ${allowed} (${RULES} rules, each over the ${text.length} characters once and once more after each of ${READINGS} readings, and over the ${MAX_DETAIL_BYTES} the cut keeps) are allowed`
      ).toBeLessThanOrEqual(allowed);
    });
  }
});

describe("credential redaction", () => {
  test("every row passes cleanDetail: each branch that quotes upstream text carries it redacted", async () => {
    const upstream = (row: LiveCapability): string => {
      const branch = redaction.branches.find((candidate) => candidate.row === row);
      if (branch === undefined) throw new Error(`the fixture has no branch on the ${row} row`);
      return branch.upstream;
    };
    const report = await measureCapabilities(
      fakeHost({
        runSearchQuery: async () => ({ content: [], details: { error: upstream("web-search") } }),
        discoverAgents: async () => {
          throw new Error(`${upstream("subagents")}\n    at discoverAgents`);
        },
        run: async (command) =>
          command === "dispatch"
            ? { code: 1, stdout: "", stderr: `${upstream("dispatch-envoy-tools")}\nsecond line\n` }
            : { code: 1, stdout: "", stderr: `${upstream("github")}\n` },
        loadMCPConfigs: async () => ({
          configs: { alpha: { url: "https://mcp.example/sse" } },
          sources: {},
        }),
        discoverMCPServers: async () => ({
          manager: {
            waitForPendingConnections: async () => undefined,
            getConnectionStatus: () => upstream("mcp"),
            disconnectAll: async () => undefined,
          },
          errors: [],
        }),
      }),
      input()
    );

    const details = Object.fromEntries(report.rows.map((row) => [row.name, row.detail]));
    for (const { name, row, redacted } of redaction.branches) {
      expect({ name, detail: details[row] }).toEqual({
        name,
        detail: expect.stringContaining(redacted),
      });
    }
    const wire = JSON.stringify(report);
    for (const { credential } of redaction.branches) expect(wire).not.toContain(credential);

    const sent = { rows: report.rows };
    const written = `${JSON.stringify(sent, null, 2)}\n`;
    if (process.env.UPDATE_FIXTURES === "1") {
      writeFileSync(PLUGIN_REPORT, written);
    }
    const committed = readFileSync(PLUGIN_REPORT, "utf8");
    expect(JSON.parse(committed)).toEqual(sent);
    expect(committed).toBe(written);
  });
});
