import { expect, test } from "bun:test";
import { mkdtemp, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureCommand } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;

async function fixture() {
  const directory = await mkdtemp(join(tmpdir(), "test-owner-proxy-daily-"));
  const statePath = join(directory, "dispatch.json");
  const script = String.raw`#!${process.execPath}
import { readFileSync, writeFileSync } from 'node:fs';
const [command, ...args] = process.argv.slice(2);
const file = process.env.OWNER_PROXY_TEST_DISPATCH;
const state = JSON.parse(readFileSync(file, 'utf8'));
const flag = (name) => args[args.indexOf(name) + 1];
const save = () => writeFileSync(file, JSON.stringify(state));
const print = (value) => console.log(JSON.stringify(value));
const path = flag('--path');
const write = args.includes('--method');
if (command === 'artifact') {
  if (state.markdown !== undefined || flag('--issue') !== 'TEST-7') process.exit(73);
  state.markdown = await Bun.stdin.text();
  save();
  print({id:'review-document'});
} else if (path.startsWith('/api/v1/issues/TEST-7/artifacts/')) {
  if (!state.markdown) { console.log('ARTIFACT_NOT_FOUND: no document'); process.exit(1); }
  print({id:'review-document',kind:'doc'});
} else if (path === '/api/v1/artifacts/review-document/text?blocks=true') {
  let pos = 0;
  const blocks = [];
  for (const line of state.markdown.split('\n')) {
    const end = pos + Buffer.byteLength(line);
    if (line) blocks.push({id:'mark-'+pos, type:line.startsWith('#')?'heading':'paragraph', from:pos, to:end});
    pos = end + 1;
  }
  print({markdown:state.markdown,token:'document-token',blocks});
} else if (path === '/api/v1/issues/TEST-7/asks' || path === '/api/v1/issues/TEST-7/comments') {
  const rows = path.endsWith('/asks') ? state.asks : state.comments;
  if (!write) print(rows);
  else {
    const input = JSON.parse(await Bun.stdin.text());
    if (path.endsWith('/asks') && input.asked_of !== 'owner@example.test') process.exit(74);
    const row = {id:'row-'+rows.length, author:{kind:'session',id:process.env.OMP_SESSION_ID}, ...input};
    rows.push(row);
    save();
    print(row);
  }
} else { console.error(path); process.exit(75); }
`;
  await writeFile(join(directory, "dispatch"), script, { mode: 0o700 });
  await writeFile(statePath, JSON.stringify({ asks: [], comments: [] }));
  const config = join(directory, "config.yaml");
  const ledger = openLedger(join(directory, "ledger.md"));
  await writeFile(
    config,
    `owner: {email: owner@example.test, github: example-owner}
ledger: ${join(directory, "ledger.md")}
report_to: dispatch://TEST-7
model: test-model
kinds: {approvals: off, questions: shadow, code_owner_reviews: off, deployments: off}
credentials: {dispatch: TEST_READ}
review_at: 00:00Z
`
  );
  const invoke = async (command: string) => {
    const output = await captureCommand([process.execPath, cli, command, "--config", config], {
      timeoutMs: 10_000,
      env: {
        ...process.env,
        PATH: `${directory}:${process.env.PATH}`,
        OWNER_PROXY_TEST_DISPATCH: statePath,
        OMP_SESSION_ID: "local-review-parent",
      },
    });
    if (output.code !== 0)
      throw new Error(`${command} exited ${output.code}: ${output.stdout}${output.stderr}`);
    return JSON.parse(output.stdout);
  };
  return { config, directory, ledger, invoke, statePath };
}

test("the daily CLI publishes a review and report once, and writes no review on an empty day", async () => {
  const f = await fixture();
  const dayStart = Date.parse(`${new Date().toISOString().slice(0, 10)}T00:00:00Z`);
  const actAt = new Date(dayStart - 60_000).toISOString();
  const oldArrival = new Date(dayStart - 2 * 86_400_000).toISOString();
  const verdict = newEntry({
    type: "verdict",
    kind: "questions",
    at: actAt,
    item: "dispatch://TEST-7/ask/external-fixture",
    revision: null,
    project: "TEST",
    mode: "decide",
    verdict: "act",
    act_text: "Keep the fixture local",
    action: "answer",
    cost: 0.4,
    actor: "agent:judge",
    session: "judge",
    arrived: oldArrival,
    review: {
      reason: "scope",
      confidence: 0.4,
      impact: 4,
      situation: "A reviewer asked about fixture placement.",
      asker: "Test author",
      uncertainty: "Whether imported suites share its setup",
      owner_words: [],
    },
  });
  await f.ledger.append(verdict);
  await f.ledger.append(
    newEntry({
      ...verdict,
      id: undefined,
      type: "confirmed",
      verdict_id: verdict.id,
      at: actAt,
      acted_at: actAt,
      receipt: { link: "dispatch://TEST-7/ask/act-receipt" },
    })
  );
  const day = new Date(dayStart).toISOString().slice(0, 10);
  await writeFile(
    f.statePath,
    JSON.stringify({
      asks: [
        {
          id: "non-proxy-ask",
          asked_of: "owner@example.test",
          author: { kind: "session", id: "unrelated-session" },
          question: `An unrelated ask with the same marker. <!-- owner-proxy:daily-review-${day} -->`,
        },
      ],
      comments: [
        {
          id: "non-proxy-comment",
          author: { kind: "user", id: "different@example.test" },
          body: `An unrelated comment with the same marker. <!-- owner-proxy:daily-report-${day} -->`,
        },
      ],
    })
  );
  expect((await f.invoke("review")).state).toBe("sent");
  expect((await f.invoke("report")).acts).toBe(1);
  await f.invoke("review");
  await f.invoke("report");
  const out = JSON.parse(await readFile(f.statePath, "utf-8"));
  expect(out.asks).toHaveLength(2);
  expect(out.comments).toHaveLength(2);
  expect(out.asks[1].question).toContain("dispatch://TEST-7/artifact/owner-proxy-review-");
  expect(out.markdown).toContain("Keep the fixture local");
  expect(out.comments[1].body).toContain("dispatch://TEST-7/ask/act-receipt");

  const empty = await fixture();
  expect((await empty.invoke("review")).state).toBe("empty");
  expect((await empty.invoke("report")).acts).toBe(0);
  const emptyOut = JSON.parse(await readFile(empty.statePath, "utf-8"));
  expect(emptyOut.asks).toHaveLength(0);
  expect(emptyOut.markdown).toBeUndefined();
  expect(emptyOut.comments[0].body).toContain("No daily review was written.");
}, 20_000);

test.each(["review", "report"])("%s rejects the ledger staged for a switch", async (command) => {
  const f = await fixture();
  const active = join(f.directory, "active.md");
  await writeFile(active, "");
  await writeFile(`${f.config}.ledger-location`, JSON.stringify(active));
  if (command === "report") {
    await f.ledger.append(
      newEntry({
        type: "daily_review",
        kind: "proxy",
        day: new Date().toISOString().slice(0, 10),
        state: "empty",
        session: "local-review-parent",
        actor: "agent:local-review-parent",
      })
    );
  }
  const before = await f.ledger.readDays();
  await expect(f.invoke(command)).rejects.toThrow(/switch-ledger/);
  expect(await f.ledger.readDays()).toEqual(before);
  expect(JSON.parse(await readFile(f.statePath, "utf-8"))).toEqual({ asks: [], comments: [] });
});

test("the credentialed correction subprocess rejects the staged ledger", async () => {
  const f = await fixture();
  const active = join(f.directory, "active.md");
  await writeFile(active, "");
  await writeFile(`${f.config}.ledger-location`, JSON.stringify(active));
  const child = new URL(
    "../../../skills/owner-proxy/scripts/lib/daily-review-repair-transport.ts",
    import.meta.url
  ).pathname;
  const result = await captureCommand([process.execPath, child], {
    timeoutMs: 10_000,
    env: {
      PATH: process.env.PATH,
      OWNER_PROXY_ACT_CREDENTIAL: "fixture-credential",
      DISPATCH_URL: "http://127.0.0.1:1",
    },
    stdin: JSON.stringify({
      configPath: f.config,
      session: "fixture-review-worker",
      source: "dispatch",
      path: "/api/v1/asks/fixture/answer",
      key: "fixture-repair",
      body: { selected: ["A"] },
    }),
  });
  expect(result.code).toBe(1);
  expect(result.stderr).toMatch(/switch-ledger/);
});
