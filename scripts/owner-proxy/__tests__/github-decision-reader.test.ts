import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const id = "8416cb2d-428a-45a6-b588-d1ca72f5f1f3";
const issue = "TEST-42";
const owner = "owner@example.test";
const hidden = "AUTHOR_FRAMING_SENTINEL";
const answer = "The owner's decision";

// This fixture installs a private Dispatch shim for the reader subprocesses.
test("the first reader sees the owner's linked decision without the asker's framing", async () => {
  const directory = await mkdtemp(join(tmpdir(), "github-linked-ask-"));
  const ask = {
    id,
    issue_key: issue,
    question: hidden,
    options: [{ label: `Use ${hidden}` }],
    answer: { user: owner, text: answer },
  };
  const responses = {
    [`/api/v1/asks/${id}`]: { ask },
    "/api/v1/search": {
      results: [
        { id, snippet: hidden, ask },
        { id: "unrelated", issue_key: "TEST-7", question: "Unrelated question" },
      ],
    },
    [`/api/v1/issues/${issue}`]: { issue: { key: issue, title: hidden, asks: [ask] } },
    "/api/v1/me/answers": {
      rows: [
        {
          ask_id: id,
          ref: `dispatch://${issue}/ask/${id}`,
          question: hidden,
          answer: ask.answer,
        },
      ],
    },
  };
  const settings = {
    PATH: directory,
    OWNER_PROXY_JUDGE_DIRECTORY: directory,
    OWNER_PROXY_READER_CUT: "2026-01-06T00:00:00Z",
    OWNER_PROXY_READER_CHECKOUT: directory,
    OWNER_PROXY_READER_OWNER: owner,
    OWNER_PROXY_READER_LINKED_DECISIONS: JSON.stringify([{ id, issue }]),
  };
  try {
    await writeFile(
      join(directory, "dispatch"),
      `#!${process.execPath}\nconst responses = ${JSON.stringify(responses)};\nconst path = new URL(process.argv[process.argv.indexOf('--path')+1], 'http://localhost').pathname;\nconsole.log(JSON.stringify(responses[path]));\n`,
      { mode: 0o700 }
    );
    const launcher = join(directory, "read.ts");
    const extension = new URL(
      "../../../skills/owner-proxy/scripts/lib/judge-reader-tools.ts",
      import.meta.url
    ).href;
    await writeFile(
      launcher,
      `import readerTools from ${JSON.stringify(extension)};
const tools = new Map();
readerTools({on(){},registerTool(tool){ tools.set(tool.name, tool.execute); }});
const all = await Promise.all(${JSON.stringify(Object.keys(responses))}.map(path =>
  tools.get("decision_dispatch_read")("fixture", {path})));
console.log(JSON.stringify(all));`
    );
    const probe = Bun.spawnSync([process.execPath, launcher], { env: settings, cwd: directory });
    expect(probe.stderr.toString()).toBe("");
    expect(probe.exitCode).toBe(0);
    const all: { content: { text: string }[] }[] = JSON.parse(probe.stdout.toString());
    for (const result of all) {
      const text = result.content[0]?.text;
      expect(text).toContain(answer);
      expect(text).not.toContain(hidden);
    }
    expect(all[1]?.content[0]?.text).toContain("Unrelated question");
    expect(all[3]?.content[0]?.text).toContain(id);
  } finally {
    await rm(directory, { recursive: true });
  }
});
