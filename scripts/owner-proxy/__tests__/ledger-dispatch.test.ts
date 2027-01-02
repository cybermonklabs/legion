import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  dispatchApiAnswer,
  dispatchCreateKey,
  dispatchCreateStore,
} from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { savedDispatchCreateAttempts } from "../../../skills/owner-proxy/scripts/lib/dispatch-create-attempt.ts";
import { newEntry, registerEntryType } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { sendFailureWithDestination } from "../../../skills/owner-proxy/scripts/lib/failure-delivery.ts";
import {
  type DispatchLedgerDeps,
  openLedger,
} from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  createProjectDay,
  DispatchLedgerCreateUnknown,
  unconfirmedProjectDayCreates,
} from "../../../skills/owner-proxy/scripts/lib/ledger-day-create.ts";
import { dispatchBackend } from "../../../skills/owner-proxy/scripts/lib/ledger-dispatch.ts";
import { deliverReportDocument } from "../../../skills/owner-proxy/scripts/lib/report-document.ts";
import { DispatchDocuments } from "./fixtures/dispatch-documents.ts";

const day = "2026-12-10";
const next = "2026-12-11";
const dayName = `owner-proxy-record-${day}.md`;
const daySlug = `owner-proxy-record-${day}-md`;
const dayLookup = `/api/v2/artifacts?project=REC&issue=none&slug=${daySlug}&limit=2`;
const firstDocumentText =
  "/api/v2/artifacts/0193a000-0000-7000-8000-000000000001?include=text,blocks";
const graph = `## graph_items\n\n**graph_items** \`notes/é.md\` · in_progress (shadow)\n\n\`\`\`json\n{"kind":"graph_items","id":"old-graph","item":"notes/é.md"}\n\`\`\`\n`;
const found = newEntry({
  type: "found",
  kind: "questions",
  mode: "shadow",
  item: "dispatch://REC-1/ask/item",
  revision: { edited_at: "2026-12-10T23:58:00.000Z", sequence: 1 },
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAV",
  actor: "proxy-writer",
  session: "parent-1",
  arrived: `${day}T23:59:00.000Z`,
  at: `${next}T00:01:00.000Z`,
  found_by: "event",
  event_id: 19,
});
const claim = newEntry({
  ...found,
  type: "judging",
  id: "01ARZ3NDEKTSV4RRFFQ69G5FAW",
  at: `${next}T00:02:00.000Z`,
  judge_session: "judge-3",
  started: `${next}T00:02:00.000Z`,
});

registerEntryType("graph_fixture", (entry) => ({ graph_ref: entry.graph_ref }));

function fixture(mode: "project" | "document") {
  const project = mode === "project";
  const slug = project ? daySlug : "owner-ledger-md";
  const name = project ? dayName : "owner-ledger.md";
  const title = project ? `# Owner proxy record ${day}\n\n` : `# ${day}\n\n`;
  const docs = new DispatchDocuments();
  docs.put("REC", name, `${title}## questions\n\n${graph}`);
  const deps: DispatchLedgerDeps = {
    get: async (path) =>
      docs.answer(path) ?? { status: 404, body: { error: "NOT_FOUND: test route missing" } },
    create: docs.artifact,
    insert: (edit) => {
      if (edit.scope !== "project") throw new Error("test holds a project document");
      return docs.docEdit({ ...edit, project: edit.key });
    },
  };
  const ref = project ? "dispatch://REC" : `dispatch://REC/artifact/${slug}`;
  const ledger = openLedger(ref, { dispatch: deps });
  return { docs, deps, ledger, slug, name, ref };
}

test.each(["project", "document"] as const)(
  "Dispatch %s ledger reads equal-time appends in write order despite their IDs",
  async (mode) => {
    const { ledger, deps, ref } = fixture(mode);
    const first = newEntry({
      type: "wake",
      kind: "proxy",
      id: "01ARZ3NDEKTSV4RRFFQ69G5FAZ",
      session: "parent-1",
      actor: "proxy-writer",
      at: `${day}T23:59:59.000Z`,
    });
    const second = newEntry({ ...first, id: "01ARZ3NDEKTSV4RRFFQ69G5FA0" });
    expect(second.at).toBe(first.at);
    expect(second.id.localeCompare(first.id)).toBeLessThan(0);
    await ledger.append(first);
    await ledger.append(second);
    expect(await openLedger(ref, { dispatch: deps }).readDays()).toEqual([first, second]);
  }
);

for (const mode of ["project", "document"] as const) {
  test(`${mode} retries an entire conditional batch after a competing revision and commits one version`, async () => {
    const { docs, deps, ref, slug } = fixture(mode);
    const observation = newEntry({
      type: "wake",
      kind: "proxy",
      at: `${day}T23:59:59Z`,
      session: "parent-1",
      actor: "proxy-writer",
    });
    const tokens: string[] = [];
    const edits: string[][] = [];
    let revisionWithoutBatch: string | undefined;
    deps.insertBatch = async (edit) => {
      tokens.push(edit.token);
      edits.push(edit.inserts.map(({ markdown }) => markdown));
      const before = docs.version("REC", slug);
      const result = await docs.docEditBatch(
        { ...edit, project: edit.key },
        tokens.length === 1
          ? () => docs.insert("REC", slug, "end", "The competing writer kept this.")
          : undefined
      );
      if (tokens.length === 1) {
        expect(result.text).toMatch(/^PRECONDITION_FAILED:/);
        expect(docs.version("REC", slug)).toBe((before ?? 0) + 1);
        revisionWithoutBatch = docs.markdown("REC", slug);
      }
      return result;
    };
    const ledger = openLedger(ref, { dispatch: deps });
    expect(await ledger.appendBatch([found, observation])).toEqual([found, observation]);
    expect(tokens).toHaveLength(2);
    expect(tokens[1]).not.toBe(tokens[0]);
    expect(edits).toHaveLength(2);
    for (const operations of edits) {
      expect(operations).toHaveLength(2);
      expect(operations.some((markdown) => markdown.includes(found.id))).toBe(true);
      expect(operations.some((markdown) => markdown.includes(observation.id))).toBe(true);
    }
    expect(revisionWithoutBatch).toContain("The competing writer kept this.");
    expect(revisionWithoutBatch).not.toContain(found.id);
    expect(revisionWithoutBatch).not.toContain(observation.id);
    expect(docs.version("REC", slug)).toBe(3);
    expect(await ledger.readDays()).toEqual([observation, found]);
    expect(await ledger.appendBatch([found, observation])).toEqual([found, observation]);
    expect(tokens).toHaveLength(2);
  });
}

test.each(["project", "document"] as const)(
  "%s keeps an atomic batch within one physical ledger document",
  async (mode) => {
    const { docs, deps, ref, slug } = fixture(mode);
    const observation = newEntry({
      type: "wake",
      kind: "proxy",
      at: `${next}T00:03:00Z`,
      session: "parent-1",
      actor: "proxy-writer",
    });
    let edits = 0;
    deps.insertBatch = (edit) => {
      edits++;
      return docs.docEditBatch({ ...edit, project: edit.key });
    };
    const ledger = openLedger(ref, { dispatch: deps });
    if (mode === "project") {
      await expect(ledger.appendBatch([found, observation])).rejects.toThrow("one daily document");
      expect(edits).toBe(0);
      expect(docs.version("REC", slug)).toBe(1);
      expect(docs.calls).toEqual([]);
      expect(await ledger.readDays()).toEqual([]);
    } else {
      expect(await ledger.appendBatch([found, observation])).toEqual([found, observation]);
      expect(edits).toBe(1);
      expect(docs.version("REC", slug)).toBe(2);
      expect(await ledger.readDays(day, day)).toEqual([found]);
      expect(await ledger.readDays(next, next)).toEqual([observation]);
    }
  }
);

test("a known arrival selects the document without listing the ledger's other days", async () => {
  const { ledger, deps } = fixture("project");
  const calls: string[] = [];
  const get = deps.get;
  deps.get = (path) => {
    calls.push(path);
    return get(path);
  };
  expect(await ledger.append(found)).toEqual(found);
  expect(calls).toEqual([dayLookup, firstDocumentText, dayLookup, firstDocumentText]);

  const { arrived, ...unknownArrival } = claim;
  expect(arrived).toBe(`${day}T23:59:00.000Z`);
  const before = calls.length;
  expect(await ledger.append(unknownArrival)).toEqual(unknownArrival);
  expect(calls[before]).toBe("/api/v2/artifacts?project=REC&issue=none&limit=200");
  expect(await ledger.readDays(day, day)).toEqual([found, unknownArrival]);
});

test("serial native appends use the preceding read-back and retry a concurrent edit", async () => {
  const { ledger, deps, docs, slug } = fixture("document");
  const observation = newEntry({
    type: "report",
    kind: "proxy",
    state: "observed",
    failure_type: "missed_event",
    failure_item: found.item,
    at: `${day}T23:59:59Z`,
    actor: "proxy-writer",
    session: "parent-1",
  });
  const calls: string[] = [];
  const get = deps.get;
  deps.get = (path) => {
    calls.push(path);
    return get(path);
  };
  expect(await ledger.append(found)).toEqual(found);
  const before = calls.length;
  expect(await ledger.append(observation)).toEqual(observation);
  expect(calls.slice(before)).toEqual([
    `/api/v2/artifacts?project=REC&issue=none&slug=${slug}&limit=2`,
    firstDocumentText,
  ]);

  docs.insert("REC", slug, "end", "Other writer's note.");
  const insert = deps.insert;
  const outcomes: boolean[] = [];
  deps.insert = async (edit) => {
    const result = await insert(edit);
    outcomes.push(result.ok);
    return result;
  };
  const fresh = newEntry({ ...observation, id: undefined, at: `${day}T23:59:59.500Z` });
  expect(await ledger.append(fresh)).toEqual(fresh);
  expect(outcomes).toEqual([false, true]);
  expect(await ledger.append(fresh)).toEqual(fresh);
  expect(outcomes).toEqual([false, true]);
  expect(await ledger.readDays()).toContainEqual(fresh);
  expect(docs.markdown("REC", slug)).toContain("Other writer's note.");
});

test("a claim with the original arrival reads only that day", async () => {
  const { ledger, deps } = fixture("project");
  await ledger.append(found);
  const calls: string[] = [];
  const get = deps.get;
  deps.get = (path) => {
    calls.push(path);
    return get(path);
  };
  expect(await ledger.append(claim, { ifLatest: found.id })).toEqual(claim);
  expect(calls).toEqual([dayLookup, firstDocumentText, dayLookup, firstDocumentText]);
});

test("a later arrival still checks a claim against its original day", async () => {
  const { ledger, docs } = fixture("project");
  await ledger.append(found);
  const later = { ...claim, arrived: `${next}T00:01:00.000Z` };
  const laterSlug = `owner-proxy-record-${next}-md`;
  docs.put("REC", `owner-proxy-record-${next}.md`, `# Owner proxy record ${next}\n`);
  await expect(ledger.append(later, { ifLatest: null })).rejects.toThrow("Ledger claim conflict");
  expect(await ledger.append(later, { ifLatest: found.id })).toEqual(later);
  expect(await ledger.readDays(day, day)).toEqual([found, later]);
  expect(docs.markdown("REC", laterSlug)).toBe(`# Owner proxy record ${next}\n`);
});

for (const mode of ["project", "document"] as const) {
  test(`${mode} round-trips graph_items while preserving the separate graph_records section`, async () => {
    const { docs, ledger, slug } = fixture(mode);
    const external = graph
      .replace("## graph_items", "## graph_records")
      .replace("**graph_items**", "**graph_records**");
    docs.insert("REC", slug, "end", external.trim());
    const entry = newEntry({
      ...found,
      type: "graph_fixture",
      kind: "graph_items",
      graph_ref: "notes/new.md",
    });
    expect(await ledger.append(entry)).toEqual(entry);
    expect(await ledger.readDays(day, day)).toEqual([entry]);
    expect(docs.markdown("REC", slug)).toContain(graph.trim());
    expect(docs.markdown("REC", slug)).toContain(external.trim());
  });

  test(`${mode} retries a proven stale token and preserves the other writer and graph section`, async () => {
    const { docs, deps, ledger, slug } = fixture(mode);
    const send = deps.insert;
    let first = true;
    deps.insert = async (edit) => {
      if (first) {
        first = false;
        docs.insert("REC", slug, "end", "Other writer's note.");
      }
      return send(edit);
    };
    expect(await ledger.append(found)).toEqual(found);
    expect(await ledger.readDays(day, day)).toEqual([found]);
    expect(await ledger.readDays(next, next)).toEqual([]);
    const text = docs.markdown("REC", slug) ?? "";
    expect(text).toContain(graph.trim());
    expect(text).toContain("Other writer's note.");
    expect(text.indexOf("**questions**")).toBeLessThan(text.indexOf("## graph_items"));
    expect(docs.calls.filter((line) => line.startsWith("dispatch doc-edit"))).toHaveLength(2);
  });

  test(`${mode} refuses a different record with the same ID and compares the claim against the live record`, async () => {
    const { docs, ledger, slug } = fixture(mode);
    await ledger.append(found);
    await ledger.append({
      ...found,
      revision: { sequence: 1, edited_at: "2026-12-10T23:58:00.000Z" },
    });
    await expect(ledger.append({ ...found, event_id: 20 })).rejects.toThrow(/conflict/i);
    const peer = { ...claim, id: "01ARZ3NDEKTSV4RRFFQ69G5FAX", judge_session: "judge-4" };
    const claims = await Promise.allSettled([
      ledger.append(claim, { ifLatest: found.id }),
      ledger.append(peer, { ifLatest: found.id }),
    ]);
    expect(claims.filter((result) => result.status === "fulfilled")).toHaveLength(1);
    expect(claims.filter((result) => result.status === "rejected")).toEqual([
      { status: "rejected", reason: expect.objectContaining({ name: "LedgerConflictError" }) },
    ]);
    expect(await ledger.openEntries()).toHaveLength(1);
    expect(docs.version("REC", slug)).toBe(3);
  });

  test(`${mode} reports an unconfirmed write and never resends it on a blind retry`, async () => {
    const { docs, deps, ledger, slug } = fixture(mode);
    const send = deps.insert;
    let attempts = 0;
    deps.insert = async () => {
      attempts += 1;
      docs.insert("REC", slug, "end", "Concurrent edit with an unrelated change.");
      return { ok: false, text: "dispatch doc-edit timed out" };
    };
    await expect(ledger.append(found)).rejects.toThrow(/ambiguous/i);
    expect(attempts).toBe(1);
    expect(await ledger.readDays()).toEqual([]);
    deps.insert = async (edit) => {
      await send(edit);
      throw new Error("the client lost its response");
    };
    expect(await ledger.append(found)).toEqual(found);
    expect(await ledger.readDays()).toEqual([found]);
  });
}

test("a missing project day is created without overwriting a day opened by the graph writer", async () => {
  const { docs, deps, ledger } = fixture("project");
  const tomorrowSlug = `owner-proxy-record-${next}-md`;
  const create = deps.create;
  deps.create = async (project, name, content) => {
    docs.put(project, name, `# Owner proxy record ${next}\n\n${graph}`);
    return create(project, name, content);
  };
  const wake = newEntry({
    type: "wake",
    kind: "proxy",
    session: "parent-1",
    actor: "proxy-writer",
    at: `${next}T00:00:00.000Z`,
  });
  expect(await ledger.append(wake)).toEqual(wake);
  expect(await ledger.readDays(next, next)).toEqual([wake]);
  expect(docs.markdown("REC", tomorrowSlug)).toContain(graph.trim());
  expect(docs.version("REC", tomorrowSlug)).toBe(2);
});

test.each([
  {
    status: 401,
    stdout: "ARTIFACT_NOT_FOUND: document not found\n",
    stderr: "dispatch: status: 401\n",
  },
  {
    status: 500,
    stdout: "",
    stderr:
      "ARTIFACT_NOT_FOUND: document not found\ndispatch: status: 404\nwarning: transport stopped before response\n",
  },
])(
  "a project ledger read with status $status cannot create a day",
  async ({ status, stdout, stderr }) => {
    const { deps, ledger } = fixture("project");
    const get = deps.get;
    const lookup = `/api/v2/artifacts?project=REC&issue=none&slug=${daySlug}&limit=2`;
    let refusals = 0;
    deps.get = async (path) => {
      if (path !== lookup) return get(path);
      refusals += 1;
      return dispatchApiAnswer(1, stdout, stderr);
    };
    let creates = 0;
    deps.create = async () => {
      creates += 1;
      throw new Error("The fixture did not authorize a create");
    };

    const wake = newEntry({
      type: "wake",
      kind: "proxy",
      actor: "proxy-writer",
      session: "parent-1",
      at: `${day}T00:01:00Z`,
    });
    await expect(ledger.append(wake)).rejects.toThrow(`answered ${status}`);
    expect(refusals).toBe(1);
    expect(creates).toBe(0);
  }
);

test("the ledger follows the final project artifact list through its last page", async () => {
  const { deps } = fixture("project");
  const path = "/api/v2/artifacts?project=REC&issue=none&limit=200";
  const continuation = `${path}&page_token=next%2Bpage`;
  const first = {
    id: "a",
    name: dayName,
    slug: daySlug,
    kind: "doc",
    project: "REC",
    issue_key: null,
    session_id: null,
  };
  const second = {
    ...first,
    id: "b",
    name: "owner-proxy-record-2026-12-11.md",
    slug: "owner-proxy-record-2026-12-11-md",
  };
  const paths: string[] = [];
  deps.get = async (route) => {
    paths.push(route);
    if (route === path)
      return { status: 200, body: { items: [first], total: 2, next: continuation } };
    if (route === continuation)
      return { status: 200, body: { items: [second], total: 2, next: null } };
    throw new Error(`Unexpected path: ${route}`);
  };
  expect(await dispatchBackend("dispatch://REC", deps).days()).toEqual([day, next]);
  expect(paths).toEqual([path, continuation]);
});

test("the ledger reads issue document text from the final issue-scoped list", async () => {
  const { docs, deps } = fixture("project");
  docs.put("REC-1", "spec.md", `# ${day}\n`);
  const seen: string[] = [];
  const get = deps.get;
  deps.get = async (path) => {
    seen.push(path);
    return get(path);
  };
  const ledger = dispatchBackend("dispatch://REC-1/artifact/spec-md", deps);
  expect(await ledger.days()).toEqual([day]);
  expect(seen).toEqual([
    "/api/v2/artifacts?issue=REC-1&slug=spec-md&limit=2",
    expect.stringMatching(/^\/api\/v2\/artifacts\/[^?]+\?include=text,blocks$/),
  ]);
});

const commentTestDir = temporaryDirectory("ledger-comment-history");
const documentTestDir = temporaryDirectory("ledger-document-history");
const commentWriteTestDir = temporaryDirectory("ledger-comment-create");
const reportWriteTestDir = temporaryDirectory("ledger-report-create");
const foreignReportWriteDir = temporaryDirectory("ledger-report-foreign-history");
const refusedLegacyReportDir = temporaryDirectory("ledger-report-legacy-refused");
const dayWriteTestDir = temporaryDirectory("ledger-day-create");
const conflictingDayDir = temporaryDirectory("ledger-day-conflict");
const staleDayDir = temporaryDirectory("ledger-day-precondition");
const unreadableDayDir = temporaryDirectory("ledger-day-history-unreadable");
const legacyDayDir = temporaryDirectory("ledger-day-legacy-keyed");
const expiredLegacyDayDir = temporaryDirectory("ledger-day-expired-legacy-keyed");
const unreadableExpiredDayDir = temporaryDirectory("ledger-day-expired-history-unreadable");
const expiredCommentDir = temporaryDirectory("ledger-comment-expired");
const redirectedCommentDir = temporaryDirectory("ledger-comment-superseded");
const unavailableLoginDir = temporaryDirectory("ledger-comment-login-unavailable");
const fixtureActor = { kind: "session", id: "saved-fixture", proven: true };
const fixtureLogin = JSON.stringify({
  kind: "agent",
  person: null,
  session: fixtureActor.id,
  service: null,
});
const fixtureBrokerLogin = JSON.stringify({
  kind: "user",
  person: "owner@example.test",
  session: null,
  service: null,
  grantAlias: "REPORT_WRITER",
});

function expectWireKey(dir: string, logicalKey: string) {
  const wireKey = readFileSync(join(dir, "calls.keys"), "utf8").trim();
  const records = readFileSync(
    join(dir, "legion", "owner-proxy", "reports.jsonl.dispatch-creates.jsonl"),
    "utf8"
  )
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(wireKey).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  expect(records).toContainEqual(
    expect.objectContaining({
      type: "dispatch_create_attempt",
      key: logicalKey,
      requestKey: wireKey,
    })
  );
}

async function readSavedCreates(
  dir: string,
  entries: {
    path: string;
    key: string;
    body: Record<string, unknown>;
    firstPostAt?: number;
    login?: string;
    keyed?: false;
    requestKey?: string;
    refusal?: string;
  }[],
  responses: Record<string, unknown>,
  read: () => Promise<void>,
  posts: Record<string, { body: unknown; status?: number }> = {},
  {
    proxyLogin = true,
    session = fixtureActor.id,
    afterUpload = {},
  }: {
    proxyLogin?: boolean;
    session?: string;
    afterUpload?: Record<string, unknown>;
  } = {}
): Promise<string[]> {
  const origin = "http://127.0.0.1:1";
  const journal = join(dir, "legion", "owner-proxy", "reports.jsonl.dispatch-creates.jsonl");
  const attestation = join(dir, "dispatch-origin");
  const calls = join(dir, "calls");
  const before = captureEnvironment([
    "PATH",
    "XDG_STATE_HOME",
    "DISPATCH_URL",
    "OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION",
    "OMP_SESSION_ID",
    "LEDGER_TEST_DISPATCH_CALLS",
  ]);
  const rows = entries.flatMap(
    ({ path, key, body, firstPostAt, login, keyed, requestKey, refusal }) => {
      const identity = { origin, path, key };
      return [
        {
          type: "dispatch_create_attempt",
          ...identity,
          session: fixtureActor.id,
          body,
          keyed,
          requestKey,
        },
        {
          type: "dispatch_create_started",
          ...identity,
          at: firstPostAt ?? Date.now(),
          endpoint: keyed === false || requestKey ? path : undefined,
          login,
          keyed,
        },
        ...(refusal ? [{ type: "dispatch_create_refused", ...identity, code: refusal }] : []),
      ];
    }
  );
  mkdirSync(join(dir, "legion", "owner-proxy"), { recursive: true, mode: 0o700 });
  if (rows.length) {
    writeFileSync(journal, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`, {
      mode: 0o600,
    });
  }
  writeFileSync(calls, "", { mode: 0o600 });
  writeFileSync(attestation, origin, { mode: 0o600 });
  const proxyIdentity = JSON.stringify({ kind: "agent", person: null, session, service: null });
  const startModule = new URL(
    "../../../skills/owner-proxy/scripts/lib/dispatch-keyed-command.ts",
    import.meta.url
  );
  writeFileSync(
    join(dir, "verified-start.ts"),
    `import { recordVerifiedDispatchStart } from ${JSON.stringify(startModule.href)};
await recordVerifiedDispatchStart();
`,
    { mode: 0o600 }
  );
  writeFileSync(
    join(dir, "dispatch"),
    `#!/bin/sh
reply() {
  IFS= read -r answer
  printf '%s\\n' "$answer"
}
command="$*"
if [ "$1" = proxy ]; then
  command="proxy $9"
  if [ "$9" = post ]; then
    command="$command \${10}"
    key=\${11}
    login=\${12}
    expected_login='${proxyIdentity}'
  fi
elif [ "\${0##*/}" = agent-secrets ]; then
  [ "$1" = REPORT_WRITER=DISPATCH_TOKEN ] || exit 73
  if [ "\${13}" = login ]; then
    command="broker login"
  else
    command="broker post \${13}"
    key=\${14}
    login=\${16}
    expected_login='${fixtureBrokerLogin}'
  fi
elif [ "$1" = artifact ]; then
  [ "$#" -eq 7 ] && [ "$6" = --path ] || exit 73
  command="$1 $2 $3 $4 $5"
  {
    while IFS= read -r line; do printf '%s\\n' "$line"; done
    if [ -n "$line" ]; then printf '%s' "$line"; fi
  } < "$7" >> "$LEDGER_TEST_DISPATCH_CALLS".bodies
fi
printf '%s\\n' "$command" >> "$LEDGER_TEST_DISPATCH_CALLS"
case "$command" in
  'proxy login') ${
    proxyLogin
      ? `reply <<'JSON'
${JSON.stringify(proxyIdentity)}
JSON`
      : "exit 74"
  }
  ;;
  'broker login') reply <<'JSON'
${JSON.stringify(fixtureBrokerLogin)}
JSON
  ;;
${Object.entries(responses)
  .map(([path, body]) => {
    const changed = afterUpload[path];
    return `  'api --path ${path}')
${
  changed === undefined
    ? ""
    : `if [ -s "$LEDGER_TEST_DISPATCH_CALLS".bodies ]; then
reply <<'JSON'
${JSON.stringify(changed)}
JSON
else
`
}
reply <<'JSON'
${JSON.stringify(body)}
JSON
${changed === undefined ? "" : "fi"}
  ;;`;
  })
  .join("\n")}
${Object.entries(posts)
  .map(
    ([command, { body, status }]) => `  '${command}')
if [ "$1" != artifact ]; then
  IFS= read -r posted || [ -n "$posted" ] || exit 73
  [ "$login" = "$expected_login" ] || exit 73
  case "$key" in ''|*[!a-zA-Z0-9._:-]*) exit 73 ;; esac
  bun "\${0%/*}/verified-start.ts" || exit 73
  printf '%s\\n' "$key" >> "$LEDGER_TEST_DISPATCH_CALLS".keys
  printf '%s\\n' "$posted" >> "$LEDGER_TEST_DISPATCH_CALLS".bodies
fi
reply <<'JSON'
${JSON.stringify(body)}
JSON
${status === undefined ? "" : `printf '%s\\n' 'dispatch: status: ${status}' >&2\nexit 1`}
  ;;`
  )
  .join("\n")}
  *) printf 'Unexpected Dispatch command: %s\\n' "$command" >&2; exit 74 ;;
esac
`,
    { mode: 0o700 }
  );
  symlinkSync("dispatch", join(dir, "agent-secrets"));
  try {
    process.env.PATH = `${dir}:${process.env.PATH}`;
    process.env.XDG_STATE_HOME = dir;
    process.env.DISPATCH_URL = origin;
    process.env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION = attestation;
    process.env.OMP_SESSION_ID = session;
    process.env.LEDGER_TEST_DISPATCH_CALLS = calls;
    await read();
    return readFileSync(calls, "utf8").trim().split("\n").filter(Boolean);
  } finally {
    before();
  }
}

test("paged failure history proves the direct receipt alongside matching replies and document comments", async () => {
  const path = "/api/v2/comments?issue=REC-1&limit=200";
  const nextPage = `${path}&page_token=more`;
  const body = "Failure text\n\n<!-- owner-proxy-report:known-k -->";
  const row = (id: string, text: string) => ({
    id,
    body: text,
    issue_key: "REC-1",
    artifact_id: null,
    author: fixtureActor,
    reply_to: null,
    ask_id: null,
    deleted_at: null,
  });
  const calls = await readSavedCreates(
    commentTestDir,
    [
      {
        path: "/api/v1/issues/REC-1/comments",
        key: "known-k",
        body: { body },
        firstPostAt: Date.now() - 25 * 60 * 60_000,
      },
    ],
    {
      [path]: {
        items: [
          { ...row("reply", body), reply_to: "parent", author: { id: fixtureActor.id } },
          {
            ...row("anchored", body),
            issue_key: null,
            artifact_id: "b474f375-44cf-446f-8a97-065aea75a1e4",
            anchor: { block_id: "block-1" },
          },
        ],
        total: 3,
        next: nextPage,
      },
      [nextPage]: { items: [row("receipt-1", body)], total: 3, next: null },
    },
    async () => {
      expect(
        await sendFailureWithDestination({
          channel: "comment",
          issue: "dispatch://REC-1",
          replacementIssue: "dispatch://REC-2",
          key: "known-k",
          body: "Failure text",
        })
      ).toEqual({ destination: "dispatch://REC-1", receipt: "receipt-1" });
    }
  );
  expect(calls).toEqual([`api --path ${path}`, `api --path ${nextPage}`]);
});

test("saved ledger-day and report creates prove their first version on the final routes", async () => {
  const daily = {
    id: "daily-document",
    name: dayName,
    slug: daySlug,
    kind: "doc",
    project: "REC",
    issue_key: null,
    session_id: null,
  };
  const report = {
    id: "report-document",
    key: "report-key",
    name: "failure-list.md",
    slug: "failure-list-md",
    content: "# Failure list\n",
  };
  const content = `# Owner proxy record ${day}\n`;
  const responses = {
    [`/api/v2/artifacts?project=REC&issue=none&slug=${daySlug}&limit=2`]: {
      items: [daily],
      total: 1,
      next: null,
    },
    "/api/v2/artifacts/daily-document?include=text,blocks": {
      ...daily,
      markdown: content,
      token: "sha256:daily",
      blocks: [],
    },
    "/api/v2/artifacts/daily-document/versions/1": {
      number: 1,
      markdown: content,
      authors: [fixtureActor],
    },
    "/api/v2/artifacts?issue=REC-1&slug=failure-list-md&limit=2": {
      items: [
        {
          id: report.id,
          name: report.name,
          slug: report.slug,
          kind: "doc",
          project: "REC",
          issue_key: "REC-1",
          session_id: null,
        },
      ],
      total: 1,
      next: null,
    },
    "/api/v2/artifacts/report-document/versions/1": {
      number: 1,
      markdown: report.content,
      authors: [fixtureActor],
    },
  };
  const calls = await readSavedCreates(
    documentTestDir,
    [
      {
        path: "/api/v1/projects/REC/artifacts",
        key: dispatchCreateKey("ledger-day", "REC", day),
        body: { name: dayName, content },
      },
      {
        path: "/api/v1/issues/REC-1/artifacts",
        key: report.key,
        body: { name: report.name, content: report.content },
      },
    ],
    responses,
    async () => {
      const pending = [];
      for await (const create of unconfirmedProjectDayCreates("dispatch://REC"))
        pending.push(create);
      expect(pending).toEqual([]);
      expect(
        await deliverReportDocument(
          { owner: { email: "owner@example.test", github: "owner" }, ledger: "dispatch://REC" },
          "dispatch://REC-1",
          report,
          "notice-key",
          `${day}T12:00:00Z`
        )
      ).toBeUndefined();
    }
  );
  expect(calls).toEqual(Object.keys(responses).map((path) => `api --path ${path}`));
});

test("a new failure comment sends its recorded wire key and issue through Dispatch proxy", async () => {
  const key = "new-failure";
  const body = "Failure text\n\n<!-- owner-proxy-report:new-failure -->";
  const command = "proxy post /api/v2/comments";
  const calls = await readSavedCreates(
    commentWriteTestDir,
    [],
    {},
    async () => {
      expect(
        await sendFailureWithDestination({
          channel: "comment",
          issue: "dispatch://REC-1",
          key,
          body: "Failure text",
        })
      ).toEqual({ destination: "dispatch://REC-1", receipt: "new-receipt" });
    },
    {
      [command]: {
        body: {
          status: 201,
          body: {
            id: "new-receipt",
            body,
            issue_key: "REC-1",
            artifact_id: null,
            reply_to: null,
            ask_id: null,
            deleted_at: null,
            author: fixtureActor,
          },
        },
      },
    }
  );
  expect(calls).toEqual(["proxy login", command]);
  expectWireKey(commentWriteTestDir, key);
  expect(JSON.parse(readFileSync(join(commentWriteTestDir, "calls.bodies"), "utf8"))).toEqual({
    issue: "REC-1",
    body,
    actor: { kind: "session", id: fixtureActor.id },
  });
});

test.each([
  { target: "REC-1", dir: expiredCommentDir },
  { target: "REC-2", dir: redirectedCommentDir },
])(
  "an expired failure with no saved login creates a fresh attempt for $target after proving absence",
  async ({ target, dir }) => {
    const key = "expired-failure";
    const body = "Failure text\n\n<!-- owner-proxy-report:expired-failure -->";
    const history = "/api/v2/comments?issue=REC-1&limit=200";
    const command = "proxy post /api/v2/comments";
    const calls = await readSavedCreates(
      dir,
      [
        {
          path: "/api/v1/issues/REC-1/comments",
          key,
          body: { body },
          firstPostAt: Date.now() - 25 * 60 * 60_000,
        },
      ],
      {
        [history]: {
          items: [
            {
              id: "anchored-nonreceipt",
              body,
              issue_key: null,
              artifact_id: "b474f375-44cf-446f-8a97-065aea75a1e4",
              anchor: { block_id: "block-1" },
              author: { ...fixtureActor, proven: false },
              ask_id: null,
              reply_to: null,
              deleted_at: null,
            },
          ],
          total: 1,
          next: null,
        },
      },
      async () => {
        const delivery = {
          channel: "comment" as const,
          issue: "dispatch://REC-1",
          replacementIssue: `dispatch://${target}`,
          key,
          body: "Failure text",
        };
        if (target === "REC-2") {
          await expect(sendFailureWithDestination(delivery, () => false)).rejects.toThrow(
            "The report resend is queued for a later wake"
          );
          delivery.replacementIssue = "dispatch://REC-3";
        }
        expect(await sendFailureWithDestination(delivery)).toEqual({
          destination: `dispatch://${target}`,
          receipt: "new-receipt",
        });
      },
      {
        [command]: {
          body: {
            status: 201,
            body: {
              id: "new-receipt",
              body,
              issue_key: target,
              artifact_id: null,
              reply_to: null,
              ask_id: null,
              deleted_at: null,
              author: fixtureActor,
            },
          },
        },
      }
    );
    expect(calls[0]).toBe(`api --path ${history}`);
    expect(calls.filter((command) => command.startsWith("proxy post"))).toEqual([command]);
    expect(readFileSync(join(dir, "calls.keys"), "utf8").trim()).toMatch(
      /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
    );
    expect(JSON.parse(readFileSync(join(dir, "calls.bodies"), "utf8"))).toEqual({
      issue: target,
      body,
      actor: { kind: "session", id: fixtureActor.id },
    });
  }
);

test("an unavailable writer login still permits proving a previously sent failure from history", async () => {
  const key = "writer-not-available";
  const body = "Failure text\n\n<!-- owner-proxy-report:writer-not-available -->";
  const history = "/api/v2/comments?issue=REC-1&limit=200";
  const calls = await readSavedCreates(
    unavailableLoginDir,
    [{ path: "/api/v1/issues/REC-1/comments", key, body: { body }, login: fixtureLogin }],
    {
      [history]: {
        items: [
          {
            id: "saved-receipt",
            body,
            issue_key: "REC-1",
            artifact_id: null,
            reply_to: null,
            ask_id: null,
            deleted_at: null,
            author: fixtureActor,
          },
        ],
        total: 1,
        next: null,
      },
    },
    async () => {
      expect(
        await sendFailureWithDestination({
          channel: "comment",
          issue: "dispatch://REC-1",
          key,
          body: "Failure text",
        })
      ).toEqual({ destination: "dispatch://REC-1", receipt: "saved-receipt" });
    },
    {},
    { proxyLogin: false }
  );
  expect(calls).toContain(`api --path ${history}`);
  expect(calls.filter((command) => command.startsWith("proxy post"))).toEqual([]);
});

test("one day upload handles a 428 with readback and leaves the scan read-only", async () => {
  const name = dayName;
  const content = `# Owner proxy record ${day}\n`;
  const key = dispatchCreateKey("ledger-day", "REC", day);
  const command = `artifact --project REC --name ${name}`;
  const path = `/api/v2/artifacts?project=REC&issue=none&slug=${daySlug}&limit=2`;
  const calls = await readSavedCreates(
    dayWriteTestDir,
    [],
    { [path]: { items: [], total: 0, next: null } },
    async () => {
      expect(await createProjectDay("REC", name, content)).toMatchObject({ status: "uncertain" });
      for await (const pending of unconfirmedProjectDayCreates("dispatch://REC")) {
        throw pending;
      }
    },
    { [command]: { body: {}, status: 428 } }
  );
  expect(calls).toEqual([
    "proxy login",
    "proxy login",
    command,
    `api --path ${path}`,
    `api --path ${path}`,
  ]);
  expect(readFileSync(join(dayWriteTestDir, "calls.bodies"), "utf8")).toBe(content);
  const journal = readFileSync(
    join(dayWriteTestDir, "legion", "owner-proxy", "reports.jsonl.dispatch-creates.jsonl"),
    "utf8"
  );
  expect(
    journal
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
  ).toContainEqual(expect.objectContaining({ type: "dispatch_create_attempt", key, keyed: false }));
});

test.each([
  {
    source: "an unkeyed",
    status: 409,
    code: "CONFLICT",
    author: "replacement-fixture",
    dir: conflictingDayDir,
    legacy: false,
  },
  {
    source: "an unkeyed",
    status: 428,
    code: "PRECONDITION_REQUIRED",
    author: fixtureActor.id,
    dir: staleDayDir,
    legacy: false,
  },
  {
    source: "an expired legacy keyed",
    status: 428,
    code: "PRECONDITION_REQUIRED",
    author: fixtureActor.id,
    dir: expiredLegacyDayDir,
    legacy: true,
  },
])(
  "a replacement session proves $source day absent before uploading and reconciles a late $status",
  async ({ status, code, author, dir, legacy }) => {
    const content = `# Owner proxy record ${day}\n`;
    const command = `artifact --project REC --name ${dayName}`;
    const path = "/api/v2/artifacts?project=REC";
    const previousPath = "/api/v1/projects/REC/artifacts";
    const key = dispatchCreateKey("ledger-day", "REC", day);
    const scope = `/api/v2/artifacts?project=REC&issue=none&slug=${daySlug}&limit=2`;
    const detail = "/api/v2/artifacts/racing-day?include=text,blocks";
    const version = "/api/v2/artifacts/racing-day/versions/1";
    const doc = {
      id: "racing-day",
      name: dayName,
      slug: daySlug,
      kind: "doc",
      project: "REC",
      issue_key: null,
      session_id: null,
    };
    const calls = await readSavedCreates(
      dir,
      [
        {
          path: legacy ? previousPath : path,
          key,
          body: { name: dayName, content },
          login: fixtureLogin,
          firstPostAt: legacy ? Date.now() - 25 * 60 * 60_000 : undefined,
          keyed: legacy ? undefined : false,
        },
      ],
      {
        [scope]: { items: [], total: 0, next: null },
        [detail]: { ...doc, markdown: content, token: "sha256:racing", blocks: [] },
        [version]: { number: 1, markdown: content, authors: [{ ...fixtureActor, id: author }] },
      },
      async () => {
        expect(await createProjectDay("REC", dayName, content)).toEqual({ status: "confirmed" });
        if (legacy) {
          const previous = await savedDispatchCreateAttempts(
            path,
            { logicalKey: key, previousPaths: [previousPath] },
            dispatchCreateStore
          );
          const successor = previous?.get(key)?.supersededBy;
          expect(successor).toEqual({
            path,
            logicalKey: dispatchCreateKey("ledger-day-unkeyed", "REC", day),
          });
          const pending = await savedDispatchCreateAttempts(path, undefined, dispatchCreateStore);
          const request = successor && pending?.get(successor.logicalKey)?.request;
          expect(request).toMatchObject({
            body: { name: dayName, content },
            keyed: false,
            session: "replacement-fixture",
          });
          expect(request?.requestKey).toBeUndefined();
          expect(await createProjectDay("REC", dayName, content)).toEqual({ status: "confirmed" });
        }
      },
      { [command]: { body: { code }, status } },
      {
        session: "replacement-fixture",
        afterUpload: { [scope]: { items: [doc], total: 1, next: null } },
      }
    );
    const upload = calls.indexOf(command);
    expect(calls.filter((call) => call.startsWith("artifact "))).toEqual([command]);
    expect(calls.filter((call) => /^(proxy|broker) post /.test(call))).toEqual([]);
    expect(calls.slice(0, upload)).toContain(`api --path ${scope}`);
    expect(calls.slice(upload + 1)).toContain(`api --path ${version}`);
    expect(readFileSync(join(dir, "calls.bodies"), "utf8")).toBe(content);
  }
);

test.each([
  {
    source: "unkeyed with incomplete history",
    dir: unreadableDayDir,
    legacy: false,
    readable: false,
  },
  { source: "legacy keyed within retention", dir: legacyDayDir, legacy: true, readable: true },
  {
    source: "expired legacy keyed with incomplete history",
    dir: unreadableExpiredDayDir,
    legacy: true,
    readable: false,
  },
])(
  "a replacement session never uploads a saved day that is $source",
  async ({ dir, legacy, readable }) => {
    const content = `# Owner proxy record ${day}\n`;
    const apiPath = `/api/v2/artifacts?project=REC&issue=none&slug=${daySlug}&limit=2`;
    const calls = await readSavedCreates(
      dir,
      [
        {
          path: legacy ? "/api/v1/projects/REC/artifacts" : "/api/v2/artifacts?project=REC",
          key: dispatchCreateKey("ledger-day", "REC", day),
          body: { name: dayName, content },
          login: fixtureLogin,
          firstPostAt: legacy && !readable ? Date.now() - 25 * 60 * 60_000 : undefined,
          keyed: legacy ? undefined : false,
        },
      ],
      { [apiPath]: { items: [], total: readable ? 0 : 1, next: null } },
      async () => {
        const result = createProjectDay("REC", dayName, content);
        if (readable) {
          expect(await result).toMatchObject({ status: "uncertain" });
        } else {
          await expect(result).rejects.toBeInstanceOf(DispatchLedgerCreateUnknown);
        }
      },
      {},
      { session: "replacement-fixture" }
    );
    expect(calls.filter((call) => call.startsWith("api "))).toEqual([`api --path ${apiPath}`]);
    expect(calls.filter((call) => call.startsWith("artifact "))).toEqual([]);
    if (legacy) expect(calls).toEqual([`api --path ${apiPath}`]);
  }
);

const report = {
  key: "first-report",
  name: "report.md",
  slug: "report-md",
  content: "# A report\n",
};
const reportPath = "/api/v2/artifacts?issue=REC-1";

function deliverFullList() {
  return deliverReportDocument(
    {
      ledger: "dispatch://REC",
      owner: { email: "owner@example.test", github: "owner" },
      credentials: { dispatch: { write: "REPORT_WRITER" }, grant_ttl: 60_000 },
    },
    "dispatch://REC-1",
    report,
    "notice",
    `${day}T12:00:00Z`
  );
}

test.each([
  {
    author: fixtureActor.id,
    dir: reportWriteTestDir,
    confirmed: true,
    history: "the writer's version",
  },
  {
    author: "other-session",
    dir: foreignReportWriteDir,
    confirmed: false,
    history: "another session's version",
  },
])(
  "a named report upload returning 428 keeps its key and sends once with $history",
  async ({ author, dir, confirmed }) => {
    const command = "artifact --issue REC-1 --name report.md";
    const lookup = "/api/v2/artifacts?issue=REC-1&slug=report-md&limit=2";
    const version = "/api/v2/artifacts/report-artifact/versions/1";
    const document = {
      id: "report-artifact",
      name: "report.md",
      slug: "report-md",
      kind: "doc",
      project: "REC",
      issue_key: "REC-1",
      session_id: null,
    };
    const failure =
      "Full-list document delivery failed: Error: dispatch://REC-1/artifact/report-md";
    const calls = await readSavedCreates(
      dir,
      [],
      {
        [lookup]: { items: [], total: 0, next: null },
        [version]: {
          number: 1,
          markdown: report.content,
          authors: [{ ...fixtureActor, id: author }],
        },
      },
      async () => {
        expect(await deliverFullList()).toEqual(
          confirmed
            ? undefined
            : {
                errors: [`${failure}: The session artifact command requires history`],
                pending: ["owner"],
              }
        );
        const saved = await savedDispatchCreateAttempts(reportPath, undefined, dispatchCreateStore);
        expect(Array.from(saved?.keys() ?? [])).toEqual([report.key]);
        const attempt = saved?.get(report.key);
        expect(attempt).toMatchObject({
          path: reportPath,
          endpoint: reportPath,
          firstPostAt: expect.any(Number),
          login: fixtureLogin,
          request: {
            keyed: false,
            session: fixtureActor.id,
            body: { name: report.name, content: report.content },
          },
        });
        expect(attempt?.request?.requestKey).toBeUndefined();
        expect(attempt?.committed).toBeUndefined();
        expect(attempt?.refusal).toBeUndefined();
        expect(attempt?.confirmed).toBe(confirmed ? true : undefined);
        expect(attempt?.unknown).toBe(confirmed ? undefined : true);
        expect(await deliverFullList()).toEqual(
          confirmed
            ? undefined
            : { errors: [`${failure}: The saved receipt could not be read`], pending: ["owner"] }
        );
        expect(
          await savedDispatchCreateAttempts(reportPath, undefined, dispatchCreateStore)
        ).toEqual(saved);
      },
      { [command]: { body: { code: "PRECONDITION_REQUIRED" }, status: 428 } },
      { afterUpload: { [lookup]: { items: [document], total: 1, next: null } } }
    );
    const readback = [`api --path ${lookup}`, `api --path ${version}`];
    expect(calls).toEqual([
      "proxy login",
      "proxy login",
      command,
      ...readback,
      ...(confirmed ? [] : ["proxy login", ...readback]),
    ]);
    expect(readFileSync(join(dir, "calls.bodies"), "utf8")).toBe(report.content);
  }
);

test("a saved owner-keyed report refused with 428 retains both keys across read-only retries", async () => {
  const requestKey = "5a3b68ab-508b-4bab-8f29-80a145729e9a";
  const refusal = "PRECONDITION_REQUIRED";
  const calls = await readSavedCreates(
    refusedLegacyReportDir,
    [
      {
        path: reportPath,
        key: report.key,
        body: { name: report.name, content: report.content },
        login: fixtureBrokerLogin,
        requestKey,
        refusal,
      },
    ],
    {},
    async () => {
      const before = await savedDispatchCreateAttempts(reportPath, undefined, dispatchCreateStore);
      expect(Array.from(before?.keys() ?? [])).toEqual([report.key]);
      expect(before?.get(report.key)).toMatchObject({
        firstPostAt: expect.any(Number),
        request: { requestKey },
        refusal,
      });
      for (let attempt = 0; attempt < 2; attempt++) {
        expect(await deliverFullList()).toEqual({
          errors: [
            "Full-list document delivery failed: DispatchCreateRefused: Dispatch refused the create (PRECONDITION_REQUIRED)",
          ],
          pending: ["owner"],
        });
      }
      expect(await savedDispatchCreateAttempts(reportPath, undefined, dispatchCreateStore)).toEqual(
        before
      );
    }
  );
  expect(calls).toEqual([]);
});
