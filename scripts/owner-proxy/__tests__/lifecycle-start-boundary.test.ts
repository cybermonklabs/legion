import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runStart } from "../../../skills/owner-proxy/scripts/lib/lifecycle.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const replacement = "00000000-0000-0000-0000-000000000002";
const email = "owner@example.com";
const ask = "11111111-1111-4111-8111-111111111111";

const broker = `#!/bin/sh
case "$1 $2" in
  'request READER')
    touch "$FIXTURE/granted"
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
      report_to: "dispatch://EXAMPLE-1",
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
  for (const tool of ["dispatch", "envoy"]) {
    writeFileSync(join(dir, tool), "#!/bin/sh\ncat > /dev/null\n", { mode: 0o700 });
  }
  function environment(parent = session, head?: string) {
    return {
      OMP_SESSION_ID: parent,
      XDG_STATE_HOME: join(dir, "state"),
      ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
      OWNER_PROXY_SHADOW_DISPATCH_ORIGIN: undefined,
      PATH: `${dir}:${process.env.PATH}`,
      FIXTURE: dir,
      FIXTURE_HEAD: head,
    };
  }
  function call(action: string, parent = session, head?: string) {
    const result = Bun.spawnSync([process.execPath, cli, action, "--config", config], {
      env: { ...process.env, ...environment(parent, head) },
    });
    if (result.exitCode !== 0)
      throw new Error(result.stderr.toString() || result.stdout.toString());
    return JSON.parse(result.stdout.toString());
  }
  return { call, config, environment, headReads, ledger: openLedger(ledgerPath) };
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
    const dir = mkdtempSync(join(tmpdir(), "owner-proxy-start-boundary-"));
    try {
      const { call, headReads, ledger } = fixture(dir);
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
      const start = call("start");
      if (boundary === "first start") expect(call("start").started).toBe(start.started);
      plantAnswer(dir);
      const parent =
        boundary === "first start" || boundary === "historical start" ? session : replacement;
      if (parent === replacement) expect(call("start", parent).started).not.toBe(start.started);
      expect(call("wake", parent)).toMatchObject({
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
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-unsafe-head-"));
  try {
    const { call, config, environment, ledger } = fixture(dir);
    expect(() => call("start", session, "9007199254740993")).toThrow("invalid event head");
    expect((await ledger.readDays()).some(({ type }) => type === "start")).toBe(false);
    const env = environment();
    const restore = captureEnvironment(Object.keys(env));
    try {
      for (const [name, value] of Object.entries(env)) {
        if (value === undefined) delete process.env[name];
        else process.env[name] = value;
      }
      expect((await runStart([], config)).started).toBeString();
    } finally {
      restore();
    }
    expect((await ledger.readDays()).find(({ type }) => type === "start")).toMatchObject({
      event_cursor: 42,
    });
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("a replacement start does not sample a new head after a legacy Dispatch start", async () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-legacy-boundary-"));
  try {
    const { call, headReads, ledger } = fixture(dir);
    await ledger.append(newEntry({ kind: "proxy", type: "start", session, actor: session }));
    plantAnswer(dir);
    const { started } = call("start", replacement);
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
    const dir = mkdtempSync(join(tmpdir(), "owner-proxy-inactive-dispatch-"));
    try {
      const { call, headReads, ledger } = fixture(dir, sources);
      const start = call("start");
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
