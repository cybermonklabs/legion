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
    kind: "approvals",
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

const readerModel = process.env.OWNER_PROXY_TEST_READER_MODEL;
const readerTimeoutMs = readerModel ? 210_000 : 10_000;
const uuidSlug = "01111111-1111-4222-8333-444444444445";

test.each([
  { issue: "TEST-42", scope: "TEST-42", title: "Queue placement" },
  { issue: null, scope: "TEST/artifact/deploy-notes", title: "Deployment windows" },
  { issue: null, scope: `TEST/artifact/${uuidSlug}`, title: "Deployment windows" },
])(
  "the sealed $scope question gets a topical reader and fallback search at the earlier cutoff",
  async (fixture) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-question-reader-"));
    const marker = "Starguard recommends the concealed shortcut.";
    const askId = "01222222-1111-4222-8333-444444444444";
    const artifactId = "01111111-1111-4222-8333-444444444444";
    const document = {
      id: artifactId,
      issue_key: null,
      project: "TEST",
      slug: fixture.scope.split("/").at(-1),
      name: fixture.title,
      versions: [{ number: 1 }],
    };
    const paths = {
      ...(fixture.issue
        ? { [`/api/v1/issues/${fixture.issue}`]: { title: fixture.title } }
        : {
            [`/api/v1/artifacts/${artifactId}`]: document,
            [`/api/v1/artifacts/${uuidSlug}`]: {
              ...document,
              id: uuidSlug,
              name: "Unrelated rollout",
            },
            [`/api/v1/artifacts/${artifactId}/versions/1`]: { number: 1 },
          }),
      [`/api/v1/asks/${askId}`]: {
        ask: {
          id: askId,
          issue_key: fixture.issue,
          artifact_id: artifactId,
          kind: "question",
          created_at: "2026-01-02T00:00:00Z",
          question: marker,
          options: [{ label: "One", description: marker }],
        },
      },
    };
    try {
      await writeFile(
        join(directory, "dispatch"),
        `#!${process.execPath}
import { appendFileSync } from "node:fs";
if (Bun.argv[2] === "whoami") {
  console.log("owner@example.test");
  process.exit(0);
}
const url = new URL(Bun.argv[Bun.argv.indexOf("--path") + 1], "http://localhost");
const asOf = url.searchParams.get("as_of");
const routes = ${JSON.stringify(paths)};
if (url.pathname === "/api/v1/search") {
  appendFileSync(${JSON.stringify(join(directory, "queries.jsonl"))}, JSON.stringify(url.searchParams.get("q")) + "\\n");
  console.log(JSON.stringify({results:[]}));
} else if (url.pathname.endsWith("/comments")) {
  console.log("[]");
} else if (url.pathname === "/api/v1/me/answers") {
  console.log(JSON.stringify({answers:[]}));
} else if (url.pathname === "/api/v1/me/reviews") {
  console.log(JSON.stringify({reviews:[]}));
} else if (Object.hasOwn(routes, url.pathname) &&
    (!url.pathname.startsWith("/api/v1/asks/") || !asOf ||
      asOf === "2026-01-02T00:00:00Z" || asOf === "2026-01-02T00:00:00.000000Z")) {
  const value = routes[url.pathname];
  if (asOf !== "2026-01-01T23:59:59.999999Z") {
    if (value.title) value.title = ${JSON.stringify(marker)};
    if (value.name) value.name = ${JSON.stringify(marker)};
  }
  console.log(JSON.stringify(value));
} else {
  throw new Error("Unexpected fixture route: " + url.pathname);
}
`,
        { mode: 0o700 }
      );
      const launcher = (readerModel ? Bun.which("omp") : join(directory, "omp")) ?? "";
      if (!launcher) throw new Error("The real decision reader needs omp on PATH");
      if (!readerModel)
        await writeFile(
          launcher,
          `#!${process.execPath}
const flags = Bun.argv.slice(2);
const { default: activate } = await import(flags[flags.indexOf("--extension") + 1]);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
for await (const line of console) {
  const request = JSON.parse(line);
  for (const name of ["dispatch-decision-support", "using-dispatch"]) {
    await tools.get("decision_read_skill").execute("read-skill", { uri: "skill://" + name });
  }
  const input = JSON.parse(request.message);
  await Bun.write("reader-input.json", request.message);
  await tools.get("decision_dispatch_read").execute("search", {
    path: "/api/v1/search?" + new URLSearchParams({ q: input.question })
  });
  console.log(JSON.stringify({type:"message_end",message:{role:"assistant",content:[{type:"text",text:"[]"}]}}));
  console.log(JSON.stringify({type:"prompt_result",id:request.id,status:"completed"}));
}
`,
          { mode: 0o700 }
        );
      const lib = join(import.meta.dir, "../../../skills/owner-proxy/scripts/lib");
      const command = `
      import { decisionContext } from ${JSON.stringify(join(lib, "judge-context.ts"))};
      import { describeDispatchItem, dispatchArgument, dispatchFacts } from ${JSON.stringify(join(lib, "judge-packet.ts"))};
      const item = await describeDispatchItem(${JSON.stringify(`dispatch://${fixture.scope}/ask/${askId}`)});
      const facts = await dispatchFacts(item, "owner@example.test");
      if (JSON.stringify(facts).includes(${JSON.stringify(marker)}))
        throw new Error("The sealed question appeared in the prepared facts");
      const directory = ${JSON.stringify(directory)};
      const result = await decisionContext(item, facts, "owner@example.test", directory, {
        directory, model: ${JSON.stringify(readerModel ?? "fixture/model")}, timeoutMs: ${readerTimeoutMs}
      });
      console.log(JSON.stringify({ ...result, facts, argument: await dispatchArgument(item) }));
    `;
      const child = Bun.spawnSync([process.execPath, "--eval", command], {
        env: {
          ...process.env,
          PATH: `${directory}:${process.env.PATH}`,
          OWNER_PROXY_OMP: launcher,
        },
        stderr: "pipe",
        stdout: "pipe",
        timeout: readerTimeoutMs + 5_000,
      });
      expect(child.exitCode, child.stderr.toString()).toBe(0);
      const result = JSON.parse(child.stdout.toString());
      expect(result.argument).toContain(marker);
      expect(result.facts.subject).toBe("Answer the Dispatch question.");
      if (!fixture.issue) expect(result.facts.cannotRead).toContain("Cannot read");
      expect(result.limits).toEqual([]);
      const session = join(directory, "decision-support", result.session);
      const jsonLines = (text: string) =>
        text
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
      const input = readerModel
        ? jsonLines(await readFile(join(session, "omp.jsonl"), "utf8")).find(
            (entry) => entry.type === "message_end" && entry.message?.role === "user"
          )?.message.content[0].text
        : await readFile(join(session, "reader-input.json"), "utf8");
      const queries = jsonLines(await readFile(join(directory, "queries.jsonl"), "utf8"));
      expect(typeof input).toBe("string");
      for (const value of [input, ...queries])
        expect(value).not.toMatch(/Starguard|concealed shortcut/);
      expect(input).toContain(fixture.title);
      if (readerModel) {
        expect(queries).toContain(fixture.title);
      } else {
        expect(queries).toEqual([fixture.title, fixture.title]);
      }
      expect(JSON.parse(input)).toMatchObject(
        fixture.issue ? { issue: fixture.issue } : { project: "TEST" }
      );
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
  readerTimeoutMs + 10_000
);

test("decision history uses until and historical source reads use as_of", () => {
  const cut = "2026-01-01T23:59:59.999Z";
  const history = decisionReadPath("/api/v1/me/answers?limit=50&offset=50&as_of=now", cut);
  expect(history).toBe("/api/v1/me/answers?limit=50&offset=50&until=2026-01-01T23%3A59%3A59.999Z");
  const search = decisionReadPath("/api/v1/search?q=migration&as_of=now", cut);
  expect(search).toBe("/api/v1/search?q=migration&as_of=2026-01-01T23%3A59%3A59.999Z");
});
