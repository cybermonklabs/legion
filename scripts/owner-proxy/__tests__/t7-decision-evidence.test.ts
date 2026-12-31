import { expect, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { filterDecisionRead } from "../../../skills/owner-proxy/scripts/lib/learning-decision-evidence.ts";

const owner = "owner@example.test";
const id = (suffix: string) => `4020115a-e76c-4685-8366-978988bb6a${suffix}`;
const direct = id("00");
const delegated = id("01");
const agrees = id("02");
const disagrees = id("03");
const afterCut = id("04");
const judged = id("99");
const currentReply = id("05");
const replyText = "Only we should see this lease reply.";
const act = { token_id: "fixture-delegated", session: "fixture-judge" };
const prior = "2026-01-01T00:00:00.000001Z";
const cut = "2026-01-01T00:00:00.000002Z";
const future = "2026-01-01T00:00:00.000003Z";
const answer = (text: string, at = prior) => ({ user: owner, text, selected: [], at });
const native = {
  [direct]: answer("Use a three-day lease."),
  [delegated]: { ...answer("Delegated instruction."), act },
  [agrees]: answer("Agrees with the proxy."),
  [disagrees]: answer("The owner requests a four-day lease."),
  [afterCut]: answer("After the judged revision.", future),
};

test("decision support reads personal decisions and only proof-bound sampled disagreements", async () => {
  const directory = await mkdtemp(join(tmpdir(), "t7-decision-evidence-"));
  try {
    await writeFile(
      join(directory, "dispatch"),
      String.raw`#!${process.execPath}
const data = ${JSON.stringify(native)};
const [, , command, flag, target, ...extra] = Bun.argv;
function refuse(code) {
  console.error(JSON.stringify({ code, error: code }));
  process.exit(1);
}
if (command !== "api" || flag !== "--path" || extra.length) refuse("INVALID_COMMAND");
const { pathname, searchParams: query } = new URL(target, "http://localhost");
const at = query.get("as_of");
if (query.getAll("as_of").length !== 1 || at !== ${JSON.stringify(cut)}) refuse("INVALID_AS_OF");
const issue = { key: "TEST-1", title: "Choose a lease length", status: "open" };
const author = { kind: "user", id: ${JSON.stringify(owner)}, proven: true };
const reply = {
  id: ${JSON.stringify(currentReply)}, issue_key: issue.key, artifact_id: null,
  ask_id: ${JSON.stringify(judged)}, author, body: ${JSON.stringify(replyText)},
  created_at: ${JSON.stringify(prior)}, reply_to: null, reply_block: null,
};
if (pathname === "/api/v1/search/results") {
  const q = query.get("q")?.trim() ?? "";
  const kinds = query.getAll("kind");
  const project = query.get("project")?.trim() ?? "";
  const rawLimit = query.get("limit");
  const limit = Number(rawLimit ?? 20);
  if (([...q].length < 2 && !/^\d$/.test(q)) ||
      kinds.some((kind) => !["issue", "document", "comment", "ask", "message"].includes(kind)))
    refuse("INVALID_QUERY");
  if (q.length > 1000) refuse("CAP_EXCEEDED");
  if (rawLimit !== null && (!/^\+?\d+$/.test(rawLimit) || limit < 1 || limit > 50)) refuse("INVALID_LIMIT");
  if (project && !/^[A-Z][A-Z0-9]{1,9}$/.test(project)) refuse("INVALID_PROJECT");
  const hit = (kind, id, snippet, state) => ({
    kind, id, snippet, issue, owner: { kind: "issue", ...issue }, rank: 1,
    href: "/issues/TEST-1#" + kind + "-" + id, ...(state && { ask: state }),
  });
  const hits = q.toLowerCase().includes("lease") && (!project || project === "TEST") ? [
    ...(!kinds.length || kinds.includes("ask") ? Object.entries(data).map(([id, answer]) =>
      answer.at <= at
        ? hit("ask", id, answer.text, { state: "answered", answer })
        : hit("ask", id, "Which lease?", { state: "open" })
    ) : []),
    ...(!kinds.length || kinds.includes("comment") ? [hit("comment", reply.id, reply.body)] : []),
  ] : [];
  console.log(JSON.stringify({
    results: hits.slice(0, limit), total: hits.length, reachable: hits.length, limit, offset: 0, took_ms: 1,
    query: { operators: [], broadened: false }, filters: {},
  }));
} else if (pathname === "/api/v1/comments/" + reply.id) {
  console.log(JSON.stringify({ comment: reply, replies: [] }));
} else if (/^\/api\/v1\/asks\/[a-f0-9-]{36}$/.test(pathname)) {
  const id = pathname.split("/").at(-1);
  if (!Object.hasOwn(data, id)) refuse("NOT_FOUND");
  const answer = data[id].at <= at ? data[id] : null;
  console.log(JSON.stringify({
    ask: { id, issue_key: issue.key, artifact_id: null, kind: "question", state: answer ? "answered" : "open",
      question: "Which lease?", answer, created_at: "2025-12-30T00:00:00.000001Z", author, options: [] },
    replies: [], edits: [], answers: answer ? [answer] : [], followers: [], claimant: null, route: null,
  }));
} else {
  refuse("NOT_FOUND");
}
`,
      { mode: 0o700 }
    );
    await writeFile(
      join(directory, "omp"),
      `#!${process.execPath}
const flags = Bun.argv.slice(2);
const {default: activate} = await import(flags[flags.indexOf("--extension") + 1]);
const tools = new Map();
activate({on() {}, registerTool(tool) { tools.set(tool.name, tool); }});
for await (const line of console) {
  const message = JSON.parse(line);
  for (const name of ["dispatch-decision-support", "using-dispatch"])
    await tools.get("decision_read_skill").execute("fixture", {uri: "skill://"+name});
  const read = tools.get("decision_dispatch_read");
  const response = await read.execute("fixture", {path:"/api/v1/search/results?q=lease&kind=ask&kind=comment"});
  for (const badQuery of ["q=x&kind=ask", "q=lease&kind=ask,comment"]) {
    let refusal;
    try {
      await read.execute("fixture", {path:"/api/v1/search/results?" + badQuery});
    } catch (error) {
      refusal = String(error);
    }
    if (!refusal?.includes("Could not read")) throw new Error("Invalid search query was accepted: " + badQuery);
  }
  await Bun.write("decision-results.json", response.content[0].text);
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:"[]"}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:message.id,status:"completed"}));
}
`,
      { mode: 0o700 }
    );
    const module = new URL(
      "../../../skills/owner-proxy/scripts/lib/judge-context.ts",
      import.meta.url
    ).pathname;
    const script = `
import { decisionContext } from ${JSON.stringify(module)};
const directory = ${JSON.stringify(directory)};
const work = { id: "${judged}", item:"dispatch://TEST-1/ask/${judged}", issue:"TEST-1", project:"TEST", kind:"approvals", revision:null, arrived:"${future}", documents:[] };
const qualification = {
  generated: ${JSON.stringify([agrees, disagrees, afterCut])},
  disagreements: ${JSON.stringify({ [disagrees]: native[disagrees], [afterCut]: native[afterCut] })},
};
const result = await decisionContext(work, {subject:"Choose a lease length",evidence:[]}, ${JSON.stringify(owner)}, directory, {directory, model:"fixture/model",timeoutMs:4000, qualification});
console.log(JSON.stringify(result));
`;
    const child = Bun.spawnSync([process.execPath, "--eval", script], {
      env: {
        ...process.env,
        PATH: `${directory}:${process.env.PATH}`,
        OWNER_PROXY_OMP: join(directory, "omp"),
      },
      stderr: "pipe",
      stdout: "pipe",
      timeout: 4_800,
    });
    if (child.exitCode !== 0) {
      const sessions = join(directory, "decision-support");
      const output = await Promise.all(
        (await readdir(sessions).catch(() => [])).map((session) =>
          readFile(join(sessions, session, "omp.stderr"), "utf8").catch(() => "")
        )
      );
      throw new Error([child.stderr.toString(), ...output].join("\n"));
    }
    const result = JSON.parse(child.stdout.toString());
    const readerOutput = await readFile(
      join(directory, "decision-support", result.session, "decision-results.json"),
      "utf8"
    );
    expect(readerOutput).not.toContain(replyText);
    expect(readerOutput).not.toContain(native[afterCut].text);
    expect(
      filterDecisionRead(
        { id: afterCut, answer: native[afterCut] },
        { generated: [afterCut], disagreements: { [afterCut]: native[afterCut] } },
        cut
      )
    ).toEqual({ withheld: true });
    for (const value of [
      JSON.parse(readerOutput).results.flatMap(
        ({ ask }: { ask?: { answer?: { text?: string } } }) => ask?.answer?.text ?? []
      ),
      result.records.flatMap(({ quotes }: { quotes: string[] }) => quotes),
    ]) {
      expect(value.sort()).toEqual([native[disagrees].text, native[direct].text].sort());
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
