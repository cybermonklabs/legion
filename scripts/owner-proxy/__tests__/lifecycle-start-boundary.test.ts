import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runStart } from "../../../skills/owner-proxy/scripts/lib/lifecycle.ts";
import { withLifecycleLock } from "../../../skills/owner-proxy/scripts/lib/lifecycle-location.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";
import { downtimeFixtureFetch } from "./fixtures/downtime-fetch.ts";
import { writeLifecycleDispatchFixture } from "./fixtures/lifecycle-dispatch.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const downtimeTransport = new URL("./fixtures/downtime-transport.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const replacement = "00000000-0000-0000-0000-000000000002";
const email = "owner@example.com";
const ask = "11111111-1111-4111-8111-111111111111";

const broker = `#!/bin/sh
case "$1 $2" in
  'request READER')
    : > "$FIXTURE/granted"
    printf '%s\\n' '{"state":"granted","request_id":"read-1","grant_id":"read-grant"}' ;;
  'request GITHUB') printf '%s\\n' '{"state":"granted","request_id":"github-1","grant_id":"github-grant"}' ;;
  'self --json') printf '%s\\n' '{"grants":[],"pending_requests":[]}' ;;
  'READER=DISPATCH_TOKEN --reason')
    test -f "$FIXTURE/granted" || exit 91
    case "$*" in
      *'--expect-owner owner@example.com --path '*) ;;
      *) exit 92 ;;
    esac
    case "$*" in
      */auth/whoami)
        head=\${FIXTURE_HEAD:-42}
        if [ -f "$FIXTURE/event-index" ]; then head=43; fi
        if [ "$head" = 42 ] && grep -q '"config_at"' "$FIXTURE/ledger.md" 2>/dev/null; then
          exit 93
        fi
        printf '%s\\n' "$head" >> "$FIXTURE/head-reads"
        printf '{"kind":"user","login":"owner@example.com","event_head":"%s"}\\n' "$head" ;;
      *'/api/v1/events/log?view=ids&after=42&limit=1000') cat "$FIXTURE/event-index" ;;
      *'/api/v1/events/log?view=ids&after=43&limit=1000') printf '%s\\n' '[]' ;;
      *'/api/v2/events/43?assignee=me&kind=ask&project=EXAMPLE') cat "$FIXTURE/event-detail" ;;
      *'/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&project=EXAMPLE&'*)
        printf '%s\\n' '{"status":"none_waiting"}' ;;
      *) exit 94 ;;
    esac ;;
  'DATADOG_HOST_INTAKE=DD_API_KEY --wait') while IFS= read -r line; do :; done ;;
  *) exit 95 ;;
esac
`;

function fixture(dir: string, sources: "dispatch" | "github" | "off" = "dispatch") {
  const ledgerPath = join(dir, "ledger.md");
  const config = join(dir, "config.yaml");
  const headReads = join(dir, "head-reads");
  writeFileSync(
    config,
    JSON.stringify({
      owner: { email, github: "example-owner" },
      model: "fixture",
      ledger: ledgerPath,
      kinds: {
        approvals: "off",
        questions: "off",
        code_owner_reviews: sources === "github" ? "shadow" : "off",
        deployments: "off",
      },
      projects: sources === "dispatch" ? { EXAMPLE: { kinds: { questions: "shadow" } } } : {},
      github: { orgs: ["example-org"] },
      credentials: { dispatch: "READER", github: "GITHUB" },
    })
  );
  writeFileSync(join(dir, "agent-secrets"), broker, { mode: 0o700 });
  writeLifecycleDispatchFixture(dir);
  writeFileSync(join(dir, "envoy"), "#!/bin/sh\ncat > /dev/null\n", { mode: 0o700 });
  let postClock = Date.now();
  const environment = (parent: string, head?: string) => ({
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    HOME: dir,
    TMPDIR: dir,
    XDG_CONFIG_HOME: dir,
    OMP_SESSION_ID: parent,
    XDG_STATE_HOME: join(dir, "state"),
    ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
    OWNER_PROXY_SHADOW_DISPATCH_ORIGIN: undefined,
    OWNER_PROXY_DOWNTIME_ISSUE: "EXAMPLE-2",
    FIXTURE_POST_CLOCK: String(postClock),
    PATH: `${dir}:/usr/bin:/bin`,
    FIXTURE: dir,
    FIXTURE_HEAD: head,
  });
  async function startProxy(parent = session, head?: string) {
    const env = environment(parent, head);
    const keys = new Set([...Object.keys(process.env), ...Object.keys(env)]);
    const restore = captureEnvironment([...keys]);
    const realFetch = globalThis.fetch;
    const realNow = Date.now;
    try {
      for (const key of keys) delete process.env[key];
      for (const [key, value] of Object.entries(env)) {
        if (value !== undefined) process.env[key] = value;
      }
      globalThis.fetch = downtimeFixtureFetch(realFetch);
      Date.now = () => postClock;
      return await withLifecycleLock(config, () => runStart([], config));
    } finally {
      globalThis.fetch = realFetch;
      Date.now = realNow;
      restore();
    }
  }
  function wake(parent: string) {
    const result = Bun.spawnSync(
      [
        process.execPath,
        "--no-env-file",
        "--preload",
        downtimeTransport,
        cli,
        "wake",
        "--config",
        config,
      ],
      { env: environment(parent) }
    );
    if (result.exitCode !== 0)
      throw new Error(result.stderr.toString() || result.stdout.toString());
    return JSON.parse(result.stdout.toString());
  }
  return {
    startProxy,
    wake,
    headReads,
    ledger: openLedger(ledgerPath),
    advancePostWindow: () => {
      postClock += 5 * 60_000;
    },
  };
}

function plantAnswer(dir: string) {
  const row = { id: 43, project: "EXAMPLE", kind: "question", type: "ask.answered" };
  const at = new Date().toISOString();
  writeFileSync(join(dir, "event-index"), JSON.stringify([row]));
  writeFileSync(
    join(dir, "event-detail"),
    JSON.stringify({
      ...row,
      created_at: at,
      issue_key: "EXAMPLE-1",
      actor: { kind: "user", id: email },
      payload: {
        id: ask,
        kind: "question",
        state: "answered",
        created_at: at,
        answer: { user: email, at, selected: ["Yes"] },
      },
    })
  );
}

test.each(["first start", "replacement start", "durable cursor", "historical start"] as const)(
  "first wake replays a Dispatch answer posted after start (%s)",
  async (boundary) => {
    useRowGuard(30_000);
    const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-start-boundary-"));
    try {
      const { startProxy, wake, headReads, ledger, advancePostWindow } = fixture(dir);
      const identity = { kind: "proxy", session, actor: session };
      if (boundary === "durable cursor" || boundary === "historical start") {
        await ledger.append(newEntry({ ...identity, type: "start", state: "running" }));
      }
      if (boundary === "historical start") {
        await ledger.append(newEntry({ ...identity, type: "start", event_cursor: 42 }));
      }
      if (boundary === "durable cursor") {
        await ledger.append(newEntry({ ...identity, type: "cursor", cursor: 42, verified: true }));
      }
      const start = await startProxy();
      if (boundary === "first start") expect((await startProxy()).started).toBe(start.started);
      plantAnswer(dir);
      const parent =
        boundary === "first start" || boundary === "historical start" ? session : replacement;
      if (parent === replacement) {
        advancePostWindow();
        expect((await startProxy(parent)).started).not.toBe(start.started);
      }
      expect(wake(parent)).toMatchObject({
        cursor: 43,
        sources: { questions: { ok: true, count: 0 } },
      });
      const records = await ledger.readDays();
      expect(records.find((entry) => entry.type === "handled")).toMatchObject({
        event_id: 43,
        state: "closed",
        item: `dispatch://EXAMPLE-1/ask/${ask}`,
      });
      if (boundary === "historical start")
        expect(records.findLast(({ type }) => type === "cursor")).toMatchObject({
          verified: false,
        });
      const record = records.find(({ id }) => id === start.started);
      if (boundary === "durable cursor" || boundary === "historical start") {
        expect(record).not.toHaveProperty("event_cursor");
        expect(existsSync(headReads)).toBe(false);
      } else {
        expect(record).toMatchObject({ event_cursor: 42 });
        expect(readFileSync(headReads, "utf8")).toBe("42\n");
      }
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  },
  30_000
);

test("a new Dispatch start fails if it cannot read a valid event head", async () => {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-unsafe-head-"));
  try {
    const { startProxy, ledger } = fixture(dir);
    await expect(startProxy(session, "9007199254740993")).rejects.toThrow("invalid event head");
    expect((await ledger.readDays()).some(({ type }) => type === "start")).toBe(false);
    expect((await startProxy()).started).toBeString();
    expect((await ledger.readDays()).find(({ type }) => type === "start")).toMatchObject({
      event_cursor: 42,
    });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("a replacement start does not sample a new head after a legacy Dispatch start", async () => {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-legacy-boundary-"));
  try {
    const { startProxy, headReads, ledger } = fixture(dir);
    await ledger.append(newEntry({ kind: "proxy", type: "start", session, actor: session }));
    plantAnswer(dir);
    const { started } = await startProxy(replacement);
    expect((await ledger.readDays()).find(({ id }) => id === started)).not.toHaveProperty(
      "event_cursor"
    );
    expect(existsSync(headReads)).toBe(false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test.each(["off", "github"] as const)(
  "a %s start reads no Dispatch event head",
  async (sources) => {
    useRowGuard(30_000);
    const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-inactive-dispatch-"));
    try {
      const { startProxy, headReads, ledger } = fixture(dir, sources);
      const start = await startProxy();
      expect(start.grants).toMatchObject(
        sources === "off"
          ? []
          : [
              { secret: "GITHUB", permission: "read" },
              { secret: "READER", permission: "read" },
            ]
      );
      const record = (await ledger.readDays()).find(({ id }) => id === start.started);
      expect(record).toMatchObject({ dispatch_events_off: true });
      expect(record).not.toHaveProperty("event_cursor");
      expect(existsSync(headReads)).toBe(false);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  },
  30_000
);
