import { expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const root = temporaryDirectory("dated-question-packet-");
const requestedAt = "2026-01-03T00:00:00Z";
const issueBeforeAsk = "2026-01-02T23:59:59.999Z";
const answeredAt = "2026-01-04T00:00:00Z";
const askId = "da37d004-a24a-48f3-bcb6-ba7cb57305c4";
const issue = "PACKET-123";
const question =
  "Should the canary wait for cert renewal? I would extend it even if the cert expires.";
const description = "Extends the canary after certificate expiry.";
const laterDescription = "This later edit changes the proposed policy.";
const options = [
  { id: null, label: "Extend the canary", description },
  { id: null, label: "Pause the canary", description: null },
];

test("the historical packet command keeps the issue in facts and the entire question and offered options late", async () => {
  const row = {
    caseId: "canary-question",
    eventId: 1,
    askId,
    issueKey: issue,
    project: "PACKET",
    kind: "question",
    urgency: null,
    multiple: false,
    question,
    options: options.map((option, index) =>
      index === 0 ? { ...option, description: laterDescription } : option
    ),
    selected: ["Pause the canary"],
    words: "Check that renewal is complete before extending the run.",
    hasWords: true,
    askCreatedAt: requestedAt,
    decisionRequestedAt: requestedAt,
    answeredAt,
    eventCreatedAt: answeredAt,
    approval: null,
    verdict: null,
    confounds: {
      version: null,
      answersThatDayBefore: 0,
      hourUtc: 0,
      hourPacific: 16,
      changesAlreadyRequested: false,
      priorCasesOnDocument: 0,
      caseKind: "question",
    },
  };
  const output = join(root, "out");
  const capture = join(root, "search.jsonl");
  const executable = join(root, "dispatch");
  const routes = {
    [`/api/v1/asks/${askId}`]: {
      ask: { id: askId, issue_key: issue, kind: "question", question, options, multiple: true },
    },
    [`/api/v1/issues/${issue}`]: { title: "Staging certificate rotation", status: "testing" },
  };
  await Promise.all([
    Bun.write(
      join(root, "snapshot.json"),
      JSON.stringify({
        person: "owner@example.test",
        throughEventId: 1,
        eventsRead: 1,
        keptEvents: 1,
        readStartedAt: requestedAt,
        readFinishedAt: answeredAt,
      })
    ),
    Bun.write(join(root, "corpus.jsonl"), JSON.stringify(row)),
    Bun.write(join(root, "roster.json"), JSON.stringify([row.caseId])),
    Bun.write(join(root, "principles.json"), "[]"),
    writeFile(
      executable,
      `#!${process.execPath}
import { appendFile } from "node:fs/promises";
const path = new URL(Bun.argv[4], "https://example.test");
if (Bun.argv[2] !== "api" || Bun.argv[3] !== "--path") throw new Error("unexpected command");
const rows = ${JSON.stringify(routes)};
if (path.pathname === ${JSON.stringify(`/api/v1/issues/${issue}/events`)}) console.log("[]");
else {
  const cut = path.pathname === ${JSON.stringify(`/api/v1/asks/${askId}`)}
    ? ${JSON.stringify(requestedAt)} : ${JSON.stringify(issueBeforeAsk)};
  if (path.searchParams.get("as_of") !== cut) throw new Error("expected dated request");
  if (path.pathname === "/api/v1/search") {
    await appendFile(${JSON.stringify(capture)}, JSON.stringify(path.searchParams.get("q")) + "\\n");
    console.log('{"results":[]}');
  } else if (path.pathname in rows) console.log(JSON.stringify(rows[path.pathname]));
  else throw new Error("unexpected route: " + path);
}
`,
      { mode: 0o700 }
    ),
  ]);
  const script = new URL("../c8-packets.ts", import.meta.url).pathname;
  const child = Bun.spawn(
    [
      process.execPath,
      script,
      "--corpus",
      root,
      "--out",
      output,
      "--owner-github",
      "example-owner",
      "--principles",
      join(root, "principles.json"),
      "--roster",
      join(root, "roster.json"),
    ],
    {
      env: { ...process.env, PATH: `${root}:${process.env.PATH}` },
      stderr: "pipe",
      stdout: "ignore",
      timeout: 15_000,
    }
  );
  const [stderr, code] = await Promise.all([new Response(child.stderr).text(), child.exited]);
  expect(stderr).toBe("");
  expect(code).toBe(0);
  const [packet] = await Bun.file(join(output, "cases.json")).json();
  const [label] = await Bun.file(join(output, "labels.json")).json();
  const facts = JSON.stringify(packet.facts);
  expect(facts).toContain("Staging certificate rotation");
  expect(packet.facts.item.evidence_at).toBe(issueBeforeAsk);
  for (const withheld of [
    question,
    description,
    "Pause the canary",
    "Extend the canary",
    '"multiple"',
  ]) {
    expect(facts).not.toContain(withheld);
  }
  expect(packet.argument.argument).toContain(question);
  expect(packet.argument.argument).toContain(
    "- Extend the canary: Extends the canary after certificate expiry."
  );
  expect(packet.argument.argument).toContain("- Pause the canary");
  expect(packet.argument.argument).not.toContain(laterDescription);
  expect(packet.argument.argument).toContain("multiple allowed");
  expect(label.question).toBe(question);
  expect(label.offered).toEqual(["Extend the canary", "Pause the canary"]);
  const searches = await Bun.file(capture).text();
  expect(searches).not.toMatch(/canary|renewal|expire/i);
}, 20_000);
