import { expect, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const owner = "owner@example.test";
const id = (suffix: string) => `4020115a-e76c-4685-8366-978988bb6a${suffix}`;
const direct = id("00");
const delegated = id("01");
const agrees = id("02");
const disagrees = id("03");
const afterCut = id("04");
const act = { token_id: "fixture-delegated", session: "fixture-judge" };
const prior = "2026-01-01T00:00:00.000001Z";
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
      `#!${process.execPath}
const data = ${JSON.stringify(native)};
const path = new URL(Bun.argv[Bun.argv.indexOf("--path") + 1], "http://localhost").pathname;
if (path.endsWith("/search")) {
  console.log(JSON.stringify({results:Object.entries(data).map(([id, answer])=>({id,kind:"ask",ask:{id,answer}}))}));
} else if (path.includes("/asks/")) {
  const id = path.split("/").at(-1);
  console.log(JSON.stringify({ask:{id,question:"Which lease?",issue_key:"TEST-1",answer:data[id]}}));
} else {
  throw new Error("Unexpected Dispatch path: " + path);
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
  const response = await tools.get("decision_dispatch_read").execute("fixture", {path:"/api/v1/search?q=lease"});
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
const work = { id: "${id("99")}", item:"dispatch://TEST-1/ask/${id("99")}", issue:"TEST-1", project:"TEST", kind:"approvals", revision:null, arrived:"2026-01-01T00:00:00.000003Z", documents:[] };
const qualification = {
  generated: ${JSON.stringify([agrees, disagrees, afterCut])},
  disagreements: ${JSON.stringify({ [disagrees]: native[disagrees], [afterCut]: native[afterCut] })},
};
const result = await decisionContext(work, {subject:"Choose a lease length",evidence:[]}, ${JSON.stringify(owner)}, directory, {directory, model:"fixture/model",timeoutMs:10000, qualification});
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
      timeout: 15_000,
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
}, 20_000);
