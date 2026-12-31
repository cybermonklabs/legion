import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";
const ask = "11111111-1111-4111-8111-111111111111";

const broker = `#!/bin/sh
printf '%s\\n' "$*" >> "$FIXTURE_COMMANDS"
case "$1 $2" in
  'request READER') printf '%s\\n' '{"state":"granted","request_id":"read-1","grant_id":"read-grant"}' ;;
  'request WRITER')
    if [ "$FIXTURE_PHASE" = start ]; then
      printf '%s\\n' '{"state":"granted","request_id":"write-1","grant_id":"write-grant"}'
    else
      printf '%s\\n' '{"state":"pending","request_id":"write-2"}'
      exit 75
    fi ;;
  'self --json') cat "$FIXTURE_SELF" ;;
  '--grant write-grant'|'--grant next-grant')
    if [ "$FIXTURE_PHASE" = lost-release ]; then exit 78; fi
    if [ "$FIXTURE_PHASE" = unavailable ]; then exit 1; fi ;;
  'READER=DISPATCH_TOKEN --reason')
    case "$*" in
      */auth/whoami) printf '%s\\n' '{"event_head":"42"}' ;;
      */api/v1/events/log*) printf '%s\\n' '[]' ;;
      *kind="$FIXTURE_QUERY_KIND"*)
        if [ "$FIXTURE_PHASE" = lost-release ] || [ "$FIXTURE_PHASE" = lost-list ]; then
          grep -q 'No usable write grant for WRITER' "$FIXTURE_LEDGER" || exit 93
        fi
        cat "$FIXTURE_ITEM" ;;
      *) exit 92 ;;
    esac ;;
  *) exit 91 ;;
esac
`;

for (const [loss, kind, project] of [
  ["lost-list", "questions", undefined],
  ["lost-release", "questions", undefined],
  ["lost-release", "questions", "EXAMPLE"],
  ["lost-release", "approvals", "EXAMPLE"],
] as const) {
  test(`wake reports ${loss} once and gates ${project ?? "owner-wide"} ${kind} before reading work`, async () => {
    const dir = mkdtempSync(join(tmpdir(), "owner-proxy-write-grants-"));
    try {
      const config = join(dir, "config.yaml");
      const ledgerPath = join(dir, "ledger.md");
      const self = join(dir, "self.json");
      const commands = join(dir, "commands.log");
      const clock = Date.now();
      const at = (offset: number) => new Date(clock + offset).toISOString();
      const preload = join(dir, "clock.ts");
      writeFileSync(
        preload,
        `const NativeDate = Date;
globalThis.Date = class extends NativeDate {
  constructor(...args) {
    super(args.length ? new NativeDate(...args).getTime() : ${clock});
  }
  static now() { return ${clock}; }
};
`
      );
      const initial = {
        grant_id: "write-grant",
        request_id: "write-1",
        expires_at: at(48 * 60 * 60_000),
        session_id: session,
      };
      const writeSelf = (grants: object[], pending_requests: object[] = []) =>
        writeFileSync(self, JSON.stringify({ grants, pending_requests }));
      const ledger = openLedger(ledgerPath);
      await ledger.append(
        newEntry({
          type: "round",
          measurement: "historical",
          kind,
          actor: session,
          session,
          at: at(-4000),
          state: "met",
        })
      );
      const round = await ledger.append(
        newEntry({
          type: "round",
          kind,
          measurement: "shadow",
          actor: session,
          session,
          at: at(-3000),
          state: "met",
          owner_answers: 20,
          report: "dispatch://EXAMPLE/artifact/measurement-md",
        })
      );
      await ledger.append(
        newEntry({
          type: "shadow_report",
          kind,
          actor: session,
          session,
          at: at(-2000),
          round_id: round.id,
          report: round.report,
          answered_at: at(-1000),
        })
      );
      await ledger.append(
        newEntry({
          type: "daily_report",
          kind: "proxy",
          actor: session,
          session,
          day: at(0).slice(0, 10),
          at: at(0),
          state: "sent",
        })
      );
      await ledger.append(
        newEntry({
          type: "daily_review",
          kind: "proxy",
          actor: session,
          session,
          day: at(0).slice(0, 10),
          at: at(0),
          state: "empty",
        })
      );
      writeFileSync(
        config,
        JSON.stringify({
          owner: { email: "owner@example.com", github: "example-owner" },
          model: "fixture",
          ledger: ledgerPath,
          kinds: {
            approvals: kind === "approvals" ? "decide" : "off",
            questions: kind === "questions" ? "decide" : "off",
            code_owner_reviews: "off",
            deployments: "off",
          },
          credentials: { dispatch: { read: "READER", write: "WRITER" } },
        })
      );
      const item = join(dir, "item.json");
      writeFileSync(
        item,
        JSON.stringify([
          {
            id: ask,
            project: "EXAMPLE",
            issue_key: "EXAMPLE-1",
            kind: kind === "approvals" ? "approval" : "question",
            ...(kind === "approvals" && {
              approval: { documents: [{ artifact_id: "example-artifact", version: 1 }] },
            }),
            created_at: at(-2000),
            revision: 1,
          },
        ])
      );
      writeFileSync(join(dir, "agent-secrets"), broker, { mode: 0o700 });
      for (const tool of ["dispatch", "envoy"]) {
        writeFileSync(join(dir, tool), "#!/bin/sh\ncat > /dev/null\n", { mode: 0o700 });
      }
      async function invoke(action: string, phase: string) {
        const child = Bun.spawn(
          [process.execPath, "--preload", preload, cli, action, "--config", config],
          {
            env: {
              ...process.env,
              OMP_SESSION_ID: session,
              XDG_STATE_HOME: join(dir, "state"),
              DISPATCH_URL: "http://127.0.0.1:1",
              PATH: `${dir}:${process.env.PATH}`,
              FIXTURE_SELF: self,
              FIXTURE_PHASE: phase,
              FIXTURE_COMMANDS: commands,
              FIXTURE_ITEM: item,
              FIXTURE_LEDGER: ledgerPath,
              FIXTURE_QUERY_KIND: kind === "approvals" ? "approval" : "ask",
            },
            stdout: "pipe",
            stderr: "pipe",
          }
        );
        const [code, out, err] = await Promise.all([
          child.exited,
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
        ]);
        if (code !== 0) throw new Error(err || out);
        return JSON.parse(out);
      }
      if (project) {
        const coldWake = await invoke("wake", "before-start");
        expect(coldWake).toMatchObject({ wake: null, sources: {}, work: [] });
        expect(existsSync(commands)).toBe(false);
      }
      expect((await invoke("start", "start")).grants).toMatchObject([
        { secret: "READER", permission: "read" },
        { secret: "WRITER", permission: "write" },
      ]);
      writeSelf([initial]);
      expect((await invoke("wake", "usable")).work).toMatchObject([{ mode: "decide" }]);
      expect((await invoke("wake", "unavailable")).work).toMatchObject([{ mode: "shadow" }]);
      expect(readFileSync(commands, "utf8").match(/^request WRITER\b/gm)).toHaveLength(1);
      if (loss === "lost-list") writeSelf([]);
      const lostWake = await invoke("wake", loss);
      expect(lostWake.sources[kind]).toMatchObject({ ok: true, count: 1 });
      expect(lostWake.work).toMatchObject([{ kind, mode: "shadow" }]);
      expect((await invoke("wake", loss)).work).toMatchObject([{ mode: "shadow" }]);
      const records = await ledger.readDays();
      const lost = records.filter((entry) => entry.failure_type === "grant_lost");
      expect(lost).toMatchObject([{ delivery_route: "local", owner_delivered: false }]);
      const log = readFileSync(
        join(dir, "state", "legion", "owner-proxy", "reports.jsonl"),
        "utf8"
      );
      const notices = log
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(notices.filter((row) => row.failure?.type === "grant_lost")).toMatchObject([
        { failure: { message: expect.stringContaining("Broker request write-2 is pending") } },
      ]);
      expect(readFileSync(commands, "utf8").match(/^request WRITER\b/gm)).toHaveLength(2);
      writeSelf([
        { ...initial, grant_id: "next-grant", request_id: "write-2", expires_at: at(60 * 60_000) },
      ]);
      expect((await invoke("wake", "usable")).work).toMatchObject([{ mode: "decide" }]);
      expect(readFileSync(commands, "utf8")).toMatch(/^request WRITER .* --replaces next-grant$/m);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }, 45_000);
}
