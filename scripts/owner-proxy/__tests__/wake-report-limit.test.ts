import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const session = "00000000-0000-0000-0000-000000000001";

test("a wake counts historical failures in its final summary and retries only the started notice", async () => {
  const dir = mkdtempSync(join(tmpdir(), "owner-proxy-report-limit-"));
  const config = join(dir, "owner-proxy.yaml");
  const ledgerPath = join(dir, "ledger.md");
  const postsPath = join(dir, "posts.jsonl");
  const rowsPath = join(dir, "inbox.json");
  try {
    const now = Date.now();
    writeFileSync(
      config,
      JSON.stringify({
        owner: { email: "owner@example.com", github: "example-owner" },
        model: "example-model",
        ledger: ledgerPath,
        report_to: "dispatch://FIXTURE-9",
        credentials: { dispatch: "EXAMPLE_DISPATCH" },
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    writeFileSync(postsPath, "");
    writeFileSync(
      rowsPath,
      JSON.stringify(
        Array.from({ length: 5 }, (_, index) => ({
          id: `ask-${index}`,
          kind: "question",
          issue_key: "FIXTURE-1",
          created_at: new Date(now).toISOString(),
        }))
      )
    );
    const ledger = openLedger(ledgerPath);
    await ledger.append(
      newEntry({
        type: "start",
        kind: "proxy",
        state: "running",
        session,
        actor: session,
        at: new Date(now - 6_000).toISOString(),
        event_cursor: 0,
        grants: [],
      })
    );
    const retries = [
      ["session_only", "prior session retry"],
      ["source_unreadable", "first post will be rejected"],
      ["notice_from_new_kind", "first unknown type"],
      ["missed_event", "earlier missed event"],
      ["another_unrecognized_type", "second unknown type"],
    ];
    for (const [index, [type, message]] of retries.entries()) {
      await ledger.append(
        newEntry({
          type: "report",
          kind: "proxy",
          state: index === 0 ? "reported" : "delivery_failed",
          session,
          actor: session,
          at: new Date(now - 5_000 + index).toISOString(),
          failure_type: type,
          message,
          attempted_key: `fixture-retry-${index}`,
          delivery_pending: [index === 0 ? "session" : "owner"],
        })
      );
    }

    writeFileSync(
      join(dir, "agent-secrets"),
      `#!/bin/bash
if [[ "$1" == "self" ]]; then
  printf '%s\\n' '{"grants":[],"pending_requests":[]}'
  exit 0
fi
if [[ "$1" == "DATADOG_HOST_INTAKE=DD_API_KEY" ]]; then
  cat >/dev/null
  exit 0
fi
case "\${!#}" in
  /auth/whoami) printf '%s\\n' '{"event_head":"0"}' ;;
  /api/v1/events/log\\?*) printf '%s\\n' '[]' ;;
  /api/v1/inbox\\?*) cat "$REPORT_LIMIT_INBOX" ;;
  *) exit 2 ;;
esac
`,
      { mode: 0o700 }
    );
    writeFileSync(join(dir, "envoy"), `#!/bin/sh\nprintf '%s\\n' '${session}'\n`, { mode: 0o700 });
    writeFileSync(
      join(dir, "dispatch"),
      `#!/bin/bash
if [[ "$1" == api && "$3" == /api/v1/issues/FIXTURE-8/events\\?* ]]; then
  printf '%s\\n' '[{"type":"comment.created","issue_key":"FIXTURE-8","actor":{"kind":"session","id":"${session}","proven":true},"payload":{"body":"owner-proxy example-owner route 00000000-0000-0000-0000-000000000002 FIXTURE-9"}}]'
  exit 0
fi
if [[ "$1" != api || "$3" != /api/v1/issues/FIXTURE-9/comments ]]; then exit 2; fi
if [[ "$4" != --method || "$5" != POST ]]; then
  printf '%s\\n' '[]'
  exit 0
fi
request=$(cat)
body=$("${process.execPath}" -e 'console.log(JSON.parse(process.argv.at(-1)).body)' "$request")
first=0
if [[ ! -s "$REPORT_LIMIT_POSTS" ]]; then first=1; fi
printf '%s\\000' "$body" >> "$REPORT_LIMIT_POSTS"
if [[ "$first" == 1 && "$body" == *"first post will be rejected"* ]]; then exit 1; fi
"${process.execPath}" -e 'const { body } = JSON.parse(process.argv.at(-1)); console.log(JSON.stringify({ status: "created", receipt: { id: crypto.randomUUID(), body } }))' "$request"
`,
      { mode: 0o700 }
    );

    const clock = join(dir, "clock.ts");
    const wake = (at = now) => {
      writeFileSync(clock, `Date.now = () => ${at};\n`);
      const result = Bun.spawnSync(
        [process.execPath, "--preload", clock, cli, "wake", "--config", config],
        {
          env: {
            ...process.env,
            PATH: `${dir}:/usr/bin:/bin`,
            XDG_STATE_HOME: dir,
            ...attestDispatchFixture(dir, "http://127.0.0.1:32579"),
            OWNER_PROXY_DOWNTIME_ISSUE: "FIXTURE-8",
            OMP_SESSION_ID: session,
            REPORT_LIMIT_INBOX: rowsPath,
            REPORT_LIMIT_POSTS: postsPath,
          },
        }
      );
      if (result.exitCode !== 0)
        throw new Error(result.stdout.toString() + result.stderr.toString());
      return JSON.parse(result.stdout.toString());
    };
    const posts = () => readFileSync(postsPath, "utf8").split("\0").filter(Boolean);

    expect(wake()).toMatchObject({ sources: { questions: { ok: true, count: 5 } } });
    const written = posts();
    expect(written).toEqual([
      expect.stringContaining("first post will be rejected"),
      expect.stringContaining("first unknown type"),
      expect.stringContaining("earlier missed event"),
    ]);
    const records = await ledger.readDays();
    expect(
      records.filter((entry) => entry.type === "report" && typeof entry.failure_item === "string")
    ).toHaveLength(5);
    const unknown = records.findLast((entry) => entry.failure_type === "another_unrecognized_type");
    expect(unknown?.state).toBe("observed");
    expect(written[2]).toContain("second unknown type");
    for (const { failure_item } of records.filter(
      (entry) => typeof entry.failure_item === "string"
    )) {
      expect(written[2]).toContain(failure_item as string);
    }
    const journalPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
    const receipts = () =>
      readFileSync(journalPath, "utf8")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
    expect(receipts().filter((row) => row.type === "report_post_refused")).toEqual([]);

    expect(wake(now + 5 * 60_000)).toMatchObject({
      sources: { questions: { ok: true, count: 5 } },
    });
    expect(posts()).toEqual([...written, written[0]]);
    const batch = (await ledger.readDays()).findLast(
      (entry) => entry.failure_type === "failure_summary"
    );
    expect(batch).toMatchObject({
      owner_delivered: true,
      owner_receipt: expect.any(String),
      delivery_pending: [],
    });
    expect(receipts().filter(({ type }) => type === "report_posts_omitted")).toEqual([]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}, 90_000);
