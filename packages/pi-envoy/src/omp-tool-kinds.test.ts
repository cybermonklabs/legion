import { heapStats } from "bun:jsc";
import { describe, expect, test } from "bun:test";
import { Buffer } from "node:buffer";
import { setImmediate } from "node:timers/promises";
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamToolKind,
} from "@legion/contracts/agent-stream-tools";
import { ROW_FIXED_BYTES } from "@legion/pi-shared/agent-stream";
import type { AgentStreamToolOutcome } from "@legion/pi-shared/agent-stream-tools";
import { type DefaultTreeAdapterMap, parse } from "parse5";
import { latestPlan, planOfPhases } from "./agent-stream-work";
import { askFormView, askFormViewOf } from "./ask-form-question";
import { ompCallView, ompResultView, ompToolDescriber, ompToolKind } from "./omp-tool-kinds";

function outcome(toolName: string, details: unknown, fields: Partial<AgentStreamToolOutcome> = {}) {
  return {
    content: [],
    details,
    isError: false,
    timestamp: 60,
    toolCallId: "call-1",
    toolName,
    ...fields,
  };
}

const noBranch = () => undefined;

function todoResult(toolCallId: string, tasks: readonly { content: string; status: string }[]) {
  return {
    message: {
      details: { op: "init", phases: [{ name: "Ship", tasks }] },
      role: "toolResult",
      toolCallId,
      toolName: "todo",
    },
    type: "message",
  };
}

describe("an Oh My Pi tool's kind", () => {
  test("follows the tool's name", () => {
    const kinds: Record<string, AgentStreamToolKind> = {
      ask: "question",
      ast_edit: "edit",
      ast_grep: "search",
      bash: "execute",
      edit: "edit",
      eval: "execute",
      find: "search",
      glob: "search",
      grep: "search",
      lsp: "other",
      read: "read",
      task: "subagent",
      todo: "plan",
      web_search: "fetch",
      write: "edit",
    };
    for (const [name, kind] of Object.entries(kinds)) {
      expect([name, ompToolKind(name, {})]).toEqual([name, kind]);
    }
  });

  test("is fetch for a read of a web address, and other for a write to an internal address", () => {
    expect(ompToolKind("read", { path: "https://example.com/a" })).toBe("fetch");
    expect(ompToolKind("read", { path: "skill://plain-words" })).toBe("read");
    expect(ompToolKind("write", { path: "local://notes.md" })).toBe("other");
    expect(ompToolKind("write", { path: "src/a.ts" })).toBe("edit");
    expect(ompToolKind("toString", {})).toBe("other");
  });
});

describe("an Oh My Pi call's view", () => {
  test("reads each kind's fields from the arguments", () => {
    expect(ompCallView("bash", { command: "bun test", cwd: "/work" })).toEqual({
      command: "bun test",
      cwd: "/work",
      kind: "execute",
    });
    expect(ompCallView("eval", { code: "print(1)", language: "py" })).toEqual({
      command: "print(1)",
      kind: "execute",
    });
    expect(ompCallView("read", { path: "src/a.ts:10-20" })).toEqual({
      kind: "read",
      path: "src/a.ts:10-20",
    });
    expect(ompCallView("read", { path: "https://example.com" })).toEqual({
      kind: "fetch",
      url: "https://example.com",
    });
    expect(ompCallView("write", { content: "x", path: "src/a.ts" })).toEqual({
      kind: "edit",
      path: "src/a.ts",
    });
    expect(ompCallView("grep", { path: "src", pattern: "TODO" })).toEqual({
      kind: "search",
      path: "src",
      query: "TODO",
    });
    expect(ompCallView("glob", { path: "src/**/*.ts" })).toEqual({
      kind: "search",
      query: "src/**/*.ts",
    });
    expect(ompCallView("ast_grep", { pat: "foo($A)" })).toEqual({
      kind: "search",
      query: "foo($A)",
    });
    expect(ompCallView("todo", { op: "start", task: "Write" })).toEqual({ kind: "plan" });
    expect(
      ompCallView("task", {
        agent: "task",
        tasks: [
          { name: "FindBug", task: "Find the bug\nin detail" },
          { agent: "scout", task: "Read the spec" },
        ],
      })
    ).toEqual({
      kind: "subagent",
      tasks: [
        { agent: "task", title: "FindBug" },
        { agent: "scout", title: "Read the spec" },
      ],
    });
    expect(
      ompCallView("task", {
        agent: "scout",
        name: "FindBug",
        solutionSpace: "one fix",
        task: "Find the bug\nin detail",
      })
    ).toEqual({ kind: "subagent", tasks: [{ agent: "scout", title: "FindBug" }] });
    expect(
      ompCallView("task", { agent: "task", solutionSpace: "open", task: "Find the bug\nin detail" })
    ).toEqual({ kind: "subagent", tasks: [{ agent: "task", title: "Find the bug" }] });
    expect(ompCallView("web_search", { query: "bun test timeout" })).toEqual({
      kind: "fetch",
      query: "bun test timeout",
    });
  });

  test("finds an edit's first file in each of Oh My Pi's edit modes", () => {
    const path = (name: string, args: Record<string, unknown>) => {
      const view = ompCallView(name, args);
      return view?.kind === "edit" ? view.path : undefined;
    };
    expect(path("edit", { new_string: "b", old_string: "a", path: "src/a.ts" })).toBe("src/a.ts");
    expect(path("edit", { edits: [], path: "[src/a.ts#1A2B]" })).toBe("src/a.ts");
    expect(path("write", { content: "x", path: "[conf.yaml##host#00ff]" })).toBe("conf.yaml##host");
    expect(path("edit", { input: "[big.txt#4E1D]\nPUT 3000.=3000:\n+new-a\n[b.ts#0000]" })).toBe(
      "big.txt"
    );
    expect(
      path("edit", {
        input:
          "*** Begin Patch\n*** Add File: hello.txt\n+Hello\n*** Delete File: old.txt\n*** End Patch\n",
      })
    ).toBe("hello.txt");
    expect(path("edit", { input: "*** Update File: src/app.py\n*** Move to: src/main.py\n" })).toBe(
      "src/app.py"
    );
    expect(
      path("edit", { input: "*** Edit File: src/a.ts all\n*** Find\n[x]\n*** Replace\ny" })
    ).toBe("src/a.ts");
    expect(path("edit", { input: '*** Edit File: " all " all\n*** Find\nold' })).toBe(" all ");
    expect(path("ast_edit", { ops: [{ out: "b", pat: "a" }], paths: ["src/**/*.ts", "lib"] })).toBe(
      "src/**/*.ts"
    );
    expect(path("edit", { input: "PUT 1.=1:\n+x" })).toBeUndefined();
  });

  test("is nothing when the arguments lack the field the kind needs", () => {
    expect(ompCallView("bash", {})).toBeUndefined();
    expect(ompCallView("edit", { input: "+x" })).toBeUndefined();
    expect(ompCallView("web_search", { query: " " })).toBeUndefined();
    expect(ompCallView("task", { agent: "task", solutionSpace: "open" })).toBeUndefined();
    expect(ompCallView("lsp", { action: "hover" })).toBeUndefined();
    expect(ompCallView("bash", "ls")).toBeUndefined();
  });

  test("caps a long command and keeps at most the listed tasks", () => {
    const command = "x".repeat(AGENT_STREAM_TOOL_LIMITS.lineChars + 50);
    const view = ompCallView("bash", { command });
    expect(view?.kind === "execute" && view.command.length).toBeLessThan(command.length);
    const tasks = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.tasks + 2 }, (_, index) => ({
      name: `T${index}`,
    }));
    const many = ompCallView("task", { tasks });
    expect(many?.kind === "subagent" && many.tasks.length).toBe(AGENT_STREAM_TOOL_LIMITS.tasks);
    expect(many?.kind === "subagent" && many.omitted).toBe(2);
  });
});

describe("an ask form's question", () => {
  test("is each field's label, with a choice group's labels as its choices", () => {
    const html = `<form>
      <p>Which branch ships?</p>
      <label><input type="radio" name="branch" value="a"> Main</label>
      <label><input type="radio" name="branch" value="b"> Release</label>
      <fieldset><legend>Checks</legend>
        <label><input type="checkbox" name="checks" value="u"> Unit</label>
        <label><input type="checkbox" name="checks" value="e"> End to end</label>
      </fieldset>
      <label for="why">Why?</label><textarea id="why" name="why"></textarea>
      <button type="submit">Send</button>
    </form>`;
    expect(ompCallView("ask", { html })).toEqual({
      kind: "question",
      more: [
        { choices: ["Unit", "End to end"], multiple: true, question: "Checks" },
        { choices: [], question: "Why?" },
      ],
      question: { choices: ["Main", "Release"], question: "Which branch ships?" },
    });
  });

  test("is nothing for a form with no field a person answers", () => {
    const html = `<form><p>Thanks</p>
      <input type="hidden" name="token" value="t1">
      <input type="submit" name="go" value="Go">
      <button>OK</button>
    </form>`;
    expect(askFormView(html)).toBeUndefined();
  });

  test("prefers a group's legend to the paragraph before it, as Oh My Pi's own example form reads", () => {
    const html = `<form>
      <p>Sessions live in memory and are lost on restart.</p>
      <fieldset>
        <legend>Session store</legend>
        <label><input type="radio" name="store" value="sqlite" checked> SQLite: one file, no new service</label>
        <label><input type="radio" name="store" value="redis"> Redis: shared across instances, needs ops</label>
      </fieldset>
      <label>Session lifetime (days) <input type="number" name="ttl_days" value="30" min="1"></label>
    </form>`;
    expect(askFormView(html)).toEqual({
      kind: "question",
      more: [{ choices: [], question: "Session lifetime (days)" }],
      question: {
        choices: ["SQLite: one file, no new service", "Redis: shared across instances, needs ops"],
        question: "Session store",
      },
    });
  });

  test("leaves a list's options and a text box's text out of the label around it", () => {
    const html = `<form>
      <label>Region <select name="region"><option>East</option><option>West</option></select></label>
      <label>Notes <textarea name="notes">draft text</textarea></label>
    </form>`;
    expect(askFormView(html)).toEqual({
      kind: "question",
      more: [{ choices: [], question: "Notes" }],
      question: { choices: ["East", "West"], question: "Region" },
    });
  });

  test("is the field's own name when the name is only separators", () => {
    expect(askFormView(`<form><input name="_"></form>`)?.question).toEqual({
      choices: [],
      question: "_",
    });
  });

  test("keeps at most the listed questions and counts the rest", () => {
    const fields = Array.from(
      { length: AGENT_STREAM_TOOL_LIMITS.questions + 2 },
      (_, index) => `<label>Q${index}<input name="q${index}"></label>`
    ).join("");
    const view = askFormView(`<form>${fields}</form>`);
    expect(view?.more).toHaveLength(AGENT_STREAM_TOOL_LIMITS.questions - 1);
    expect(view?.omitted).toBe(2);
  });

  test("passes over a list with no option, and the caption before it still stands", () => {
    const html = `<form><p>Pick</p><select name="region"></select><input type="radio" name="g" value="1"></form>`;
    expect(askFormView(html)).toEqual({
      kind: "question",
      question: { choices: ["1"], question: "Pick" },
    });
  });
});

describe("the work an ask form costs", () => {
  const FIELDS = 250;
  const READS_PER_FIELD = 20;
  const GROWTH = 2.2;

  const rows = (count: number, row: (index: number) => string) =>
    Array.from({ length: count }, (_, index) => row(index)).join("");

  const SHAPES: Readonly<Record<string, (fields: number) => string>> = {
    "a deep tree": (fields) =>
      rows(
        fields,
        (index) =>
          `${"<div>".repeat(8)}<label>Q${index}<input name="q${index}"></label>${"</div>".repeat(8)}`
      ),
    "a label around many radios": (fields) =>
      `<label>Pick one${rows(fields, (index) => `<input type="radio" name="one" value="v${index}">`)}</label>`,
    "a label for each field": (fields) =>
      rows(
        fields,
        (index) => `<label for="q${index}">Q${index}</label><input id="q${index}" name="q${index}">`
      ),
    "a radio group for each field": (fields) =>
      rows(
        fields,
        (index) =>
          `<label><input type="radio" name="q${index}" value="a">A</label><label><input type="radio" name="q${index}" value="b">B</label>`
      ),
  };

  function reads(html: string): number {
    let count = 0;
    const proxies = new Map<object, object>();
    const wrap = (value: unknown): unknown => {
      if (typeof value !== "object" || value === null) return value;
      const known = proxies.get(value);
      if (known !== undefined) return known;
      const proxy = new Proxy(value, {
        get: (target, property, receiver) => {
          if (property === "childNodes" || property === "attrs") count += 1;
          return wrap(Reflect.get(target, property, receiver));
        },
      });
      proxies.set(value, proxy);
      return proxy;
    };
    askFormViewOf(wrap(parse(html)) as DefaultTreeAdapterMap["parentNode"]);
    return count;
  }

  test("grows with the number of fields, not with their square", () => {
    const over: Record<string, { grown: number; each: number }> = {};
    for (const [shape, form] of Object.entries(SHAPES)) {
      const small = reads(`<form>${form(FIELDS)}</form>`);
      const large = reads(`<form>${form(FIELDS * 2)}</form>`);
      const grown = Math.round((large / small) * 100) / 100;
      const each = Math.round((large / (FIELDS * 2)) * 100) / 100;
      if (grown > GROWTH || each > READS_PER_FIELD) over[shape] = { each, grown };
    }
    expect(over).toEqual({});
  });
});

describe("an Oh My Pi result's view", () => {
  test("carries a command's exit code", () => {
    expect(ompResultView(outcome("bash", { exitCode: 2 }), noBranch)).toEqual({
      exitCode: 2,
      kind: "execute",
    });
    expect(ompResultView(outcome("bash", { wallTimeMs: 4 }), noBranch)).toBeUndefined();
    expect(ompResultView(outcome("bash", { exitCode: "2" }), noBranch)).toBeUndefined();
  });

  test("carries an eval call's exit code from the last cell that has one", () => {
    const cells = [
      { code: "print(1)", exitCode: 0, index: 0, output: "1", status: "complete" },
      { code: "exit(3)", exitCode: 3, index: 1, output: "", status: "error" },
      { code: "print(2)", index: 2, output: "", status: "pending" },
    ];
    expect(ompResultView(outcome("eval", { cells }), noBranch)).toEqual({
      exitCode: 3,
      kind: "execute",
    });
    expect(
      ompResultView(outcome("eval", { cells: [{ code: "x", index: 0, output: "" }] }), noBranch)
    ).toBeUndefined();
  });

  test("carries an edit's applied hunks from the text before and after", () => {
    expect(
      ompResultView(
        outcome("edit", { newText: "a\nB\nc\n", oldText: "a\nb\nc\n", path: "src/a.ts" }),
        noBranch
      )
    ).toEqual({
      diff: {
        files: [
          {
            hunks: [
              {
                lines: [
                  { kind: "context", text: "a" },
                  { kind: "removed", text: "b" },
                  { kind: "added", text: "B" },
                  { kind: "context", text: "c" },
                ],
                newStart: 1,
                oldStart: 1,
              },
            ],
            path: "src/a.ts",
          },
        ],
      },
      kind: "edit",
    });
  });

  test("carries each file of a multi-file edit, a new file whole, a file whose texts were dropped from its numbered diff, and skips a failed file", () => {
    const view = ompResultView(
      outcome("edit", {
        perFileResults: [
          { newText: "new\n", path: "src/new.ts" },
          { diff: " 4|keep\n-5|old\n+5|new", path: "src/big.ts", snapshotsPruned: true },
          { isError: true, newText: "x\n", oldText: "y\n", path: "src/bad.ts" },
        ],
      }),
      noBranch
    );
    expect(view).toEqual({
      diff: {
        files: [
          {
            hunks: [{ lines: [{ kind: "added", text: "new" }], newStart: 1, oldStart: 1 }],
            path: "src/new.ts",
          },
          {
            hunks: [
              {
                lines: [
                  { kind: "context", text: "keep" },
                  { kind: "removed", text: "old" },
                  { kind: "added", text: "new" },
                ],
                newStart: 4,
                oldStart: 4,
              },
            ],
            path: "src/big.ts",
          },
        ],
      },
      kind: "edit",
    });
    expect(ompResultView(outcome("edit", { diff: "+1|x" }), noBranch)).toBeUndefined();
  });

  test("reads Oh My Pi's numbered diff of a large file into hunks where the line numbers jump", () => {
    const diff = [
      " 2998|line 2998",
      " 2999|line 2999",
      "-3000|old-a",
      "+3000|new-a",
      " 3001|line 3001",
      " 3002|line 3002",
      " 6998|line 6998",
      " 6999|line 6999",
      "-7000|old-b",
      "+7000|new-b",
      "+7001|new-b2",
      " 7001|line 7001",
      "-7002|old-c",
      " 7003|line 7003",
      " 7004|line 7004",
    ].join("\n");
    const view = ompResultView(
      outcome("edit", { diff, op: "update", path: "/tmp/big.txt", snapshotsPruned: true }),
      noBranch
    );
    const context = (text: string) => ({ kind: "context" as const, text });
    expect(view).toEqual({
      diff: {
        files: [
          {
            hunks: [
              {
                lines: [
                  context("line 2998"),
                  context("line 2999"),
                  { kind: "removed", text: "old-a" },
                  { kind: "added", text: "new-a" },
                  context("line 3001"),
                  context("line 3002"),
                ],
                newStart: 2998,
                oldStart: 2998,
              },
              {
                lines: [
                  context("line 6998"),
                  context("line 6999"),
                  { kind: "removed", text: "old-b" },
                  { kind: "added", text: "new-b" },
                  { kind: "added", text: "new-b2" },
                  context("line 7001"),
                  { kind: "removed", text: "old-c" },
                  context("line 7003"),
                  context("line 7004"),
                ],
                newStart: 6998,
                oldStart: 6998,
              },
            ],
            path: "/tmp/big.txt",
          },
        ],
      },
      kind: "edit",
    });
  });

  test("starts each hunk of a numbered diff from the lines earlier hunks added and removed", () => {
    const starts = (diff: string) => {
      const view = ompResultView(outcome("edit", { diff, path: "a.ts" }), noBranch);
      return view?.kind === "edit"
        ? view.diff.files.flatMap(({ hunks }) =>
            hunks.map(({ newStart, oldStart }) => [oldStart, newStart])
          )
        : [];
    };
    expect(starts(" 1|a\n+2|new\n 2|b\n...\n 9|h\n-10|i\n+11|I")).toEqual([
      [1, 1],
      [9, 10],
    ]);
    expect(starts("-1|a\n+1|A\n+2|B\n\n+20|Z")).toEqual([
      [1, 1],
      [19, 20],
    ]);
    expect(starts("@@ -3,2 +3,2 @@\n 3|c\n-4|d\n@@ -8,1 +7,1 @@\n 8|h")).toEqual([
      [3, 3],
      [8, 7],
    ]);
  });

  test("carries no diff for an edit with a file it cannot show whole: a line too long or a diff that ran out of time", () => {
    const long = "x".repeat(AGENT_STREAM_TOOL_LIMITS.lineChars + 1);
    const files = (second: Record<string, unknown>) =>
      outcome("edit", {
        perFileResults: [{ newText: "B\n", oldText: "b\n", path: "a.ts" }, second],
      });
    expect(
      ompResultView(files({ newText: `${long}\n`, oldText: "y\n", path: "b.ts" }), noBranch)
    ).toBeUndefined();
    expect(ompResultView(files({ diff: `+1|${long}`, path: "b.ts" }), noBranch)).toBeUndefined();
    const lines = (seed: string) =>
      Array.from({ length: 3_000 }, (_, index) => `${seed}${index * 7919}`).join("\n");
    expect(
      ompResultView(files({ newText: lines("n"), oldText: lines("o"), path: "b.ts" }), noBranch)
    ).toBeUndefined();
  });

  test("carries the to-do list and what changed since the list before this call", () => {
    const branch = [
      todoResult("call-0", [
        { content: "Write", status: "in_progress" },
        { content: "Test", status: "pending" },
      ]),
      todoResult("call-1", [
        { content: "Write", status: "completed" },
        { content: "Test", status: "pending" },
      ]),
    ];
    const done = outcome("todo", branch[1]?.message.details);
    expect(ompResultView(done, () => branch)).toEqual({
      changes: [{ content: "Write", from: "in_progress", to: "completed" }],
      kind: "plan",
      plan: {
        entries: [
          { content: "Write", phase: "Ship", status: "completed" },
          { content: "Test", phase: "Ship", status: "pending" },
        ],
      },
    });
    expect(ompResultView(done, () => branch.slice(0, 1))).toMatchObject({
      changes: [{ content: "Write", from: "in_progress", to: "completed" }],
    });
    const edited = {
      customType: "user_todo_edit",
      data: { phases: [{ name: "Ship", tasks: [{ content: "Write", status: "pending" }] }] },
      type: "custom",
    };
    expect(ompResultView(done, () => [branch[0], edited, branch[1]])).toMatchObject({
      changes: [
        { content: "Write", from: "pending", to: "completed" },
        { content: "Test", to: "pending" },
      ],
    });
  });

  test("indexes snapshot presence once and reads each requested plan from the branch", () => {
    const reads = [0, 0, 0];
    const entries = ["in_progress", "completed", "pending"].map((status, index) => {
      const entry = todoResult(`call-${index}`, [{ content: "Write", status }]);
      return {
        ...entry,
        message: {
          ...entry.message,
          get details() {
            reads[index] = (reads[index] ?? 0) + 1;
            return index === 2 ? { ...entry.message.details, op: "view" } : entry.message.details;
          },
        },
      };
    });
    const later = todoResult("call-1", [{ content: "Write", status: "completed" }]);
    const turn = { type: "message", message: { role: "user" } };
    for (let page = 0; page < 3; page += 1) {
      const branch = [{ type: `page-${page}` }, ...entries, turn];
      expect(ompResultView(outcome("todo", later.message.details), () => branch)).toMatchObject({
        changes: [{ content: "Write", from: "in_progress", to: "completed" }],
      });
      expect(reads).toEqual([page + 2, 1, 1]);
    }
    expect(latestPlan([{ type: "restore" }, ...entries, turn])).toEqual({
      plan: [{ content: "Write", phase: "Ship", status: "completed" }],
      followed: true,
    });
    expect(reads).toEqual([4, 2, 1]);
  });

  test("carries the to-do list alone when the branch cannot be read, and nothing for a view or a refusal", () => {
    const details = todoResult("call-1", [{ content: "Write", status: "pending" }]).message.details;
    expect(ompResultView(outcome("todo", details), noBranch)).toEqual({
      kind: "plan",
      plan: { entries: [{ content: "Write", phase: "Ship", status: "pending" }] },
    });
    expect(ompResultView(outcome("todo", { ...details, op: "view" }), noBranch)).toBeUndefined();
    expect(ompResultView(outcome("todo", details, { isError: true }), noBranch)).toBeUndefined();
  });

  test("gives one deadline to a whole edit, not one to each of its files", () => {
    const details = {
      perFileResults: Array.from({ length: 8 }, (_, index) => ({
        newText: "after\n",
        oldText: "before\n",
        path: `f${index}.ts`,
      })),
    };
    const whole = ompResultView(outcome("edit", details), noBranch, () => 1_000);
    expect(whole?.kind === "edit" ? whole.diff.files.length : 0).toBe(8);
    const ticking = () => {
      clock += 20;
      return clock;
    };
    let clock = 1_000;
    expect(ompResultView(outcome("edit", details), noBranch, ticking)).toBeUndefined();
    clock = 1_000;
    expect(
      ompToolDescriber({ branch: noBranch, now: ticking }).result(outcome("edit", details))
    ).toEqual({});
  });
});

test("the plan index retains fixed facts per row for both small and large cold snapshots", async () => {
  const count = 200;
  const heapBytes = () => {
    for (let pass = 0; pass < 3; pass += 1) Bun.gc(true);
    return heapStats().heapSize;
  };
  const measure = async (chars: number, retainSnapshots = false) => {
    const branch = Array.from({ length: count }, (_, index) =>
      todoResult(`plan-${index}`, [
        {
          get content() {
            const bytes = Buffer.alloc(chars, 0x70);
            bytes.write(`${index}:`, "ascii");
            return bytes.toString("latin1");
          },
          status: "completed",
        },
      ])
    );
    const render = () => {
      const result = outcome("todo", { phases: [] }, { toolCallId: "plan-1" });
      expect(ompResultView(result, () => branch)).toMatchObject({
        kind: "plan",
        plan: { entries: [] },
        changes: [{ content: expect.stringMatching(/^0/), from: "completed" }],
      });
    };
    const legacySnapshots = new WeakMap<object, ReturnType<typeof planOfPhases>>();
    const before = heapBytes();
    render();
    if (retainSnapshots) {
      for (const entry of branch) {
        legacySnapshots.set(entry, planOfPhases(entry.message.details.phases));
      }
    }
    await setImmediate();
    const after = heapBytes();
    render();
    expect(branch).toHaveLength(count);
    expect(
      branch.filter((entry) => legacySnapshots.has(entry)).length,
      "the legacy weak keys must still be reachable after collection"
    ).toBe(retainSnapshots ? count : 0);
    return after - before;
  };
  await measure(1);
  const small = await measure(1);
  const large = await measure(200_000);
  const controlSmall = await measure(1, true);
  const controlLarge = await measure(200_000, true);
  const allowance = ROW_FIXED_BYTES * count;
  const normal = large - small;
  const legacy = controlLarge - controlSmall;
  console.log("T6(d)", { normal, legacy, allowance });
  expect(legacy).toBeGreaterThan(allowance);
  expect(normal).toBeLessThanOrEqual(allowance);
});

test("the describer gives a call its kind and view, and a result its view", () => {
  const describer = ompToolDescriber({ branch: noBranch });
  expect(describer.call({ arguments: { command: "ls" }, id: "call-1", name: "bash" })).toEqual({
    kind: "execute",
    view: { command: "ls", kind: "execute" },
  });
  expect(describer.call({ arguments: { action: "hover" }, id: "call-2", name: "lsp" })).toEqual({
    kind: "other",
  });
  expect(describer.result(outcome("bash", { exitCode: 1 }))).toEqual({
    view: { exitCode: 1, kind: "execute" },
  });
  expect(describer.result(outcome("lsp", {}))).toEqual({});
});

test("the describer ends a call Oh My Pi never ran as incomplete", () => {
  const describer = ompToolDescriber({ branch: noBranch });
  const never = { __synthetic: true, executed: false };
  expect(describer.result(outcome("bash", never, { isError: true }))).toEqual({
    status: "incomplete",
  });
  expect(describer.result(outcome("bash", { ...never, executed: true }))).toEqual({});
  expect(describer.result(outcome("bash", { executed: false }))).toEqual({});
});

describe("the describer's start time for a call", () => {
  const started = (toolCallId: string, startedAt: string) => ({
    customType: "tool_execution_start",
    data: { args: { command: "ls" }, startedAt, toolCallId, toolName: "bash" },
    id: `start-${toolCallId}`,
    timestamp: "2026-12-29T05:00:00.000Z",
    type: "custom",
  });
  const bash = (id: string) => ({ arguments: { command: "ls" }, id, name: "bash" });

  test("is the start Oh My Pi recorded for it, and nothing for a call with no record", () => {
    const branch = [todoResult("call-0", []), started("call-1", "2026-12-29T05:01:02.345Z")];
    const describer = ompToolDescriber({ branch: () => branch });
    expect(describer.started?.("call-1")).toBe(Date.parse("2026-12-29T05:01:02.345Z"));
    expect(describer.started?.("call-2")).toBeUndefined();
    expect(ompToolDescriber({ branch: noBranch }).started?.("call-1")).toBeUndefined();
    expect(describer.call(bash("call-1"))).not.toHaveProperty("startedAt");
  });

  test("tracks a 256-code-unit start id and ignores a longer id with the same prefix", () => {
    const id = "🙂".repeat(128);
    const stamp = "2026-12-29T05:01:02.345Z";
    const oversized = started(`${id}x`, "2026-12-29T05:01:03.000Z");
    const describer = ompToolDescriber({ branch: () => [oversized, started(id, stamp)] });
    expect(describer.started?.(id)).toBe(Date.parse(stamp));
    expect(describer.started?.(`${id}x`)).toBeUndefined();
  });

  test("reads each start record once, and the branch once for all the calls described together", async () => {
    let reads = 0;
    const record = started("call-1", "2026-12-29T05:01:02.345Z");
    const stored = {
      ...record,
      get data() {
        reads += 1;
        return record.data;
      },
    };
    const branch = [stored, started("call-2", "2026-12-29T05:01:03.000Z")];
    let branches = 0;
    const describer = ompToolDescriber({
      branch: () => {
        branches += 1;
        return [...branch];
      },
    });
    for (const id of ["call-1", "call-2", "call-3"]) describer.started?.(id);
    expect(branches).toBe(1);
    await Promise.resolve();
    expect(describer.started?.("call-1")).toBe(Date.parse("2026-12-29T05:01:02.345Z"));
    expect(branches).toBe(2);
    branch.push(started("call-3", "2026-12-29T05:01:04.000Z"));
    await Promise.resolve();
    expect(describer.started?.("call-3")).toBe(Date.parse("2026-12-29T05:01:04.000Z"));
    branch.splice(1, 2, started("call-4", "2026-12-29T05:01:05.000Z"));
    await Promise.resolve();
    expect(describer.started?.("call-4")).toBe(Date.parse("2026-12-29T05:01:05.000Z"));
    expect(describer.started?.("call-1")).toBe(Date.parse("2026-12-29T05:01:02.345Z"));
    expect(reads).toBe(1);
  });
});
