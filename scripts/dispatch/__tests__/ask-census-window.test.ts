import { afterEach, describe, expect, test } from "bun:test";
import { existsSync } from "node:fs";
import { mkdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { approvalAsk, edited, handedBack, opened, recordedAt } from "./approval-events.ts";

const script = join(import.meta.dir, "..", "ask-census.ts");
const makeDirectory = temporaryDirectories("ask-census");
const servers: Array<{ stop: (force?: boolean) => void }> = [];

// The caller's Dispatch, Envoy and secrets-broker settings, which would outrank the stub's.
const callerSettings: readonly string[] = [
  "ACTIONS_ID_TOKEN_REQUEST_TOKEN",
  "ACTIONS_ID_TOKEN_REQUEST_URL",
  "AGENTBOX_HOST",
  "CLAUDE_CONFIG_DIR",
  "DISPATCH_BROKER_DPOP_KEY_FILE",
  "DISPATCH_BROKER_TOKEN_FILE",
  "DISPATCH_PUBLIC_URL",
  "DISPATCH_RESULTS_TOKEN",
  "DISPATCH_STATE_DIR",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_BROKER_AS_OF",
  "DISPATCH_TOKEN_BROKER_READ",
  "DISPATCH_TOKEN_FILE",
  "DISPATCH_URL",
  "ENVOY_CONFIG_FILE",
  "ENVOY_INBOUND",
  "ENVOY_MACHINE_ID",
  "ENVOY_NATS_URL",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "ENVOY_URL",
  "GCE_METADATA_HOST",
  "NATS_AUTH",
  "NATS_NKEY_SEED",
  "NATS_NKEY_SEED_FILE",
  "OMP_PROFILE",
  "PERSON_SIGNIN_TRADE",
  "PI_CODING_AGENT_DIR",
  "XDG_CONFIG_HOME",
];
const withoutCallerSettings = (): Record<string, string | undefined> =>
  Object.fromEntries(
    Object.entries(process.env).filter(
      ([name]) => !callerSettings.includes(name) && !name.startsWith("AGENT_SECRETS_")
    )
  );

/** `value` as one single-quoted shell word, each `'` in it closed, escaped and reopened. */
function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

describe("ask census since #1671", () => {
  test("counts in-window hand-backs of an approval request opened before the window", async () => {
    // Since #1671 one approval row follows the document for its whole life, so a request opened
    // before the window and handed back twice inside it, with no human turn, is the loop the
    // census exists to flag, even though no ask was opened in the window.
    const events = [
      opened(1, 1),
      edited(2, 2, 1, { version: 1 }),
      handedBack(3, 2),
      edited(4, 3, 2, { version: 2 }),
      edited(5, 3, 2, { version: 3 }, "Proposes an hourly export."),
      handedBack(6, 3, "Proposes an hourly export."),
    ];
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const url = new URL(request.url);
        if (url.pathname === "/api/v1/issues") return Response.json([{ key: "TEST-1" }]);
        if (url.pathname === "/api/v1/issues/TEST-1/asks") {
          return Response.json([approvalAsk(3, 3, "Proposes an hourly export.")]);
        }
        if (url.pathname === "/api/v1/issues/TEST-1/events") {
          return Response.json(url.searchParams.get("after") === "0" ? events : []);
        }
        return new Response("not found", { status: 404 });
      },
    });
    servers.push(server);

    const home = makeDirectory();
    const environment = withoutCallerSettings();
    const census = Bun.spawn(
      ["bun", script, "--from", recordedAt(2), "--to", recordedAt(7), "--project", "TEST"],
      {
        env: {
          ...environment,
          ...bunCacheOff,
          HOME: home,
          DISPATCH_URL: `http://127.0.0.1:${server.port}`,
          DISPATCH_TOKEN: "token",
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [stdout, stderr, exitCode] = await Promise.all([
      new Response(census.stdout).text(),
      new Response(census.stderr).text(),
      census.exited,
    ]);

    expect(stderr).toBe("");
    expect(exitCode).toBe(0);
    const flagged = stdout.slice(stdout.indexOf("Approval rounds above the human-turn budget"));
    expect(flagged).toMatch(/│ TEST-1\s*│ artifact-1\s*│ 0\s*│ 2\s*│ 0\s*│ true\s*│/);
  });
  test("refuses while only the OpenCode-era user file is there, naming the move and sending nothing", async () => {
    let requests = 0;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch() {
        requests += 1;
        return Response.json([]);
      },
    });
    servers.push(server);

    const home = makeDirectory();
    const marker = join(home, "old-token-ran");
    const oldConfig = join(home, ".config", "opencode", "envoy.json");
    await mkdir(join(home, ".config", "opencode"), { recursive: true });
    await writeFile(
      oldConfig,
      JSON.stringify({
        dispatch: {
          enabled: true,
          serverUrl: `http://127.0.0.1:${server.port}`,
          token: `!touch ${shellQuote(marker)}; echo token`,
        },
      })
    );
    const environment = withoutCallerSettings();
    const census = Bun.spawn(
      ["bun", script, "--from", recordedAt(2), "--to", recordedAt(7), "--project", "TEST"],
      {
        cwd: home,
        env: { ...environment, ...bunCacheOff, HOME: home },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [stderr, exitCode] = await Promise.all([
      new Response(census.stderr).text(),
      census.exited,
    ]);

    expect(stderr).toContain(
      `Dispatch is not configured: no envoy.json at ${join(home, ".config", "legion", "envoy.json")}: Dispatch is off; ${oldConfig} is not read: mkdir -p ~/.config/legion && mv ~/.config/opencode/envoy.json ~/.config/legion/`
    );
    expect(exitCode).toBe(1);
    expect(existsSync(marker)).toBe(false);
    expect(requests).toBe(0);
  });
  test("names a checkout's unread .opencode/envoy.json on stderr and uses the user file's server", async () => {
    let requests = 0;
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        requests += 1;
        if (new URL(request.url).pathname === "/api/v1/issues") return Response.json([]);
        return new Response("not found", { status: 404 });
      },
    });
    servers.push(server);

    const home = makeDirectory();
    const checkout = makeDirectory("checkout");
    await mkdir(join(home, ".config", "legion"), { recursive: true });
    await writeFile(
      join(home, ".config", "legion", "envoy.json"),
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${server.port}`, token: "token" },
      })
    );
    const old = join(checkout, ".opencode", "envoy.json");
    await mkdir(join(checkout, ".opencode"));
    await writeFile(
      old,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: "http://127.0.0.1:1", token: "checkout-token" },
      })
    );
    const environment = withoutCallerSettings();
    const census = Bun.spawn(
      ["bun", script, "--from", recordedAt(2), "--to", recordedAt(7), "--project", "TEST"],
      {
        cwd: checkout,
        env: { ...environment, ...bunCacheOff, HOME: home },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [stderr, exitCode] = await Promise.all([
      new Response(census.stderr).text(),
      census.exited,
    ]);

    expect(stderr).toBe(
      `dispatch: ${old} is not read: mkdir -p ${join(checkout, ".envoy")} && mv ${old} ${join(checkout, ".envoy", "envoy.json")}\n`
    );
    expect(exitCode).toBe(0);
    expect(requests).toBeGreaterThan(0);
  });
});
