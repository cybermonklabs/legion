import { expect, test } from "bun:test";
import { chmod, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { parseModelReply } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { decisionContext } from "../../../skills/owner-proxy/scripts/lib/judge-context.ts";
import type { DispatchItem } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { decisionReadPath } from "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts";

const priorAnswer = {
  kind: "answer" as const,
  link: "dispatch://TEST-7/ask/01333333-1111-4222-8333-444444444444",
  date: "2026-01-01T00:00:00Z",
  quotes: ["Include the migration costs in the comparison."],
  same_question: false,
  context: "A direct answer on comparing two migration proposals.",
};

test("a fenced model reply must carry one unambiguous JSON value", () => {
  const fenced = '```json\n{"verdict":"hold"}\n```';
  expect(parseModelReply(`Here is the verdict.\n${fenced}`)).toEqual({ verdict: "hold" });
  expect(() => parseModelReply(`${fenced}\n${fenced}`)).toThrow();
  expect(() => parseModelReply(`${fenced}\n{"verdict":"act"}`)).toThrow();
});

// Not parallel: the judge launcher reads OWNER_PROXY_OMP from the process environment.
test("decision support passes only the factual question and issue to a fresh skill reader", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-decision-reader-"));
  const launcher = join(directory, "omp");
  const oldLauncher = process.env.OWNER_PROXY_OMP;
  const work: DispatchItem = {
    item: "dispatch://TEST-42/ask/01222222-1111-4222-8333-444444444444",
    id: "01222222-1111-4222-8333-444444444444",
    issue: "TEST-42",
    project: "TEST",
    kind: "questions",
    revision: null,
    arrived: "2026-01-02T00:00:00Z",
    documents: [],
  };
  try {
    await writeFile(
      launcher,
      `#!${process.execPath}\n${`
      const flags = process.argv.slice(2);
      if (!flags.some((flag) => flag.startsWith("--skills=") && flag.includes("dispatch-decision-support"))) process.exit(4);
      const {default: activate} = await import(flags[flags.indexOf("--extension") + 1]);
      const tools = new Map();
      activate({on() {}, registerTool(tool) { tools.set(tool.name, tool); }});
      for await (const line of console) {
        const request = JSON.parse(line);
        for (const uri of ["skill://dispatch-decision-support", "skill://using-dispatch"]) {
          await tools.get("decision_read_skill").execute("test-read", {uri});
        }
        await Bun.write("reader-input.json", request.message);
        const reply = ["\x60\x60\x60json", JSON.stringify(${JSON.stringify([priorAnswer])}), "\x60\x60\x60", "I used the dated records."].join("\\n");
        console.log(JSON.stringify({type: "message_end", message: {role: "assistant", content: [{type: "text", text: reply}]}}));
        console.log(JSON.stringify({type: "prompt_result", id: request.id, status: "completed"}));
      }
    `}`
    );
    await chmod(launcher, 0o700);
    process.env.OWNER_PROXY_OMP = launcher;
    const facts = {
      subject: "Should we compare both migration proposals?",
      evidence: [
        {
          link: "dispatch://TEST-42",
          text: "This detail must stay in the facts packet.",
        },
      ],
    };
    const context = await decisionContext(work, facts, "owner@example.test", directory, {
      directory,
      model: "test-model",
      timeoutMs: 3_000,
    });
    expect(context.records).toEqual([priorAnswer]);
    const input = await readFile(
      join(directory, "decision-support", context.session, "reader-input.json"),
      "utf8"
    );
    expect(JSON.parse(input)).toEqual({ question: facts.subject, issue: "TEST-42" });
  } finally {
    if (oldLauncher === undefined) delete process.env.OWNER_PROXY_OMP;
    else process.env.OWNER_PROXY_OMP = oldLauncher;
    await rm(directory, { recursive: true, force: true });
  }
});

test("decision history uses until and historical source reads use as_of", () => {
  const cut = "2026-01-01T23:59:59.999Z";
  const history = decisionReadPath("/api/v1/me/answers?limit=50&offset=50&as_of=now", cut);
  expect(history).toBe("/api/v1/me/answers?limit=50&offset=50&until=2026-01-01T23%3A59%3A59.999Z");
  const search = decisionReadPath("/api/v1/search?q=migration&as_of=now", cut);
  expect(search).toBe("/api/v1/search?q=migration&as_of=2026-01-01T23%3A59%3A59.999Z");
});
