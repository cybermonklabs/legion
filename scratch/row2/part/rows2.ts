import { isDeepStrictEqual } from 'node:util';
type Workflow=any;
let bad=0;
const same=(n:string,g:unknown,w:unknown)=>{ if(!isDeepStrictEqual(g,w)){bad=1;console.log('NOT',n,JSON.stringify(g));} else console.log('ok',n); };
type Line = {
  at: number | null;
  id: string;
  kind: "message" | "call" | "result" | "answer";
  name: string;
  text: string;
};
function entryOf(line: string): Entry | undefined {
  try {
    return JSON.parse(line);
  } catch {
    return undefined;
  }
}
type Row = {
  type?: string;
  id?: string;
  copyOf?: string;
  timestamp?: string;
  customType?: string;
  attribution?: string;
  content?: string | RowPart[];
  message?: {
    role?: string;
    attribution?: string;
    toolCallId?: string;
    toolName?: string;
    stopReason?: string;
    errorStatus?: number;
    errorMessage?: string;
    content?: string | RowPart[];
  };
};
type RowPart = { type?: string; id?: string; name?: string; text?: string; arguments?: unknown };
const byTime = (a: Line, b: Line) => (a.at ?? 0) - (b.at ?? 0);
function storedIn(text: string): Line[] {
  const known = new Set<string>();
  const neverRan = new Set<string>();
  const partsOf = (content: string | RowPart[] = []) =>
    typeof content === "string" ? [{ type: "text", text: content }] : content;
  return text
    .split("\n")
    .map((line) => entryOf(line) as Row | undefined)
    .flatMap((row): Line[] => {
      const id = row?.copyOf ?? row?.id;
      if (!row || !id || known.has(id)) return [];
      const said = row.type === "message" ? row.message : undefined;
      if (!said && row.type !== "custom_message") return [];
      known.add(id);
      const at = row.timestamp ? Date.parse(row.timestamp) / 1000 : null;
      const parts: RowPart[] = partsOf(said ? said.content : row.content);
      const words = parts.filter(({ type }) => type === "text").map(({ text }) => text ?? "");
      const lines = (kind: Line["kind"], name: string, texts: string[]) =>
        texts.map((text) => ({ at, id, kind, name, text }));
      if (said?.role === "toolResult") {
        const call = said.toolCallId ?? "";
        if (neverRan.has(call)) return [];
        const text = words.join("\n");
        return [{ at, id: call, kind: "result", name: said.toolName ?? "", text }];
      }
      if (said?.role !== "assistant") {
        const kind = said ? (said.role ?? "") : (row.customType ?? "custom");
        const by = (said ?? row).attribution ?? (kind === "user" ? "user" : "");
        return lines("message", by === "user" ? "" : kind === "user" ? by : kind, words);
      }
      if (said.stopReason === "error" || said.stopReason === "aborted") {
        for (const part of parts) if (part.type === "toolCall") neverRan.add(part.id ?? "");
        const why = [said.errorStatus, said.errorMessage].filter(Boolean).join(" ");
        return said.stopReason === "error" ? lines("answer", "", [`API Error: ${why}`]) : [];
      }
      return parts.flatMap((part): Line[] => {
        if (part.type === "text") return lines("answer", "", [part.text ?? ""]);
        if (part.type !== "toolCall") return [];
        const text = JSON.stringify(part.arguments ?? {});
        return [{ at, id: part.id ?? "", kind: "call", name: part.name ?? "", text }];
      });
    });
}

function sessionsOf(work: Workflow, agents: string[]): string[] {
  const sessions = work.attempts
    .flatMap((attempt) => attempt.launches)
    .filter((launch) => agents.includes(launch.agent_key ?? ""))
    .flatMap((launch) => launch.session || []);
  return [...new Set(sessions)];
}

{
  const omp = (id: string, message: unknown, more = {}) =>
    JSON.stringify({
      type: "message",
      id,
      timestamp: "1970-01-01T00:00:09.500Z",
      message,
      ...more,
    });
  const bash = { type: "toolCall", id: "c1", name: "bash", arguments: { command: "ls" } };
  const calls = {
    role: "assistant",
    content: [{ type: "thinking" }, { type: "text", text: "I look" }, bash],
  };
  const only = { role: "assistant", content: [{ ...bash, id: "c2" }] };
  const cut = (id: string) => [
    { type: "text", text: "half" },
    { ...bash, id },
  ];
  const kept = [
    '{"type":"session","id":"s"}',
    omp("1", { role: "user", attribution: "user", content: [{ type: "text", text: "a task" }] }),
    omp("2", calls),
    omp("3", {
      role: "toolResult",
      ...{ toolCallId: "c1", toolName: "bash" },
      content: [
        { type: "text", text: "one" },
        { type: "image", data: "x" },
        { type: "text", text: "two" },
      ],
    }),
    omp("2-copy", calls, { copyOf: "2" }),
    omp("4-copy", only, { copyOf: "4" }),
    omp("4-again", only, { copyOf: "4" }),
    omp("5", { role: "user", attribution: "agent", content: "a job ended" }),
    omp("6", { role: "developer", content: [{ type: "text", text: "a rule" }] }),
    '{"type":"custom_message","id":"7","customType":"envoy","content":"a notice"}',
    '{"type":"custom_message","id":"7b","customType":"skill-prompt","attribution":"user","content":"a skill"}',
    omp("8", {
      ...{ role: "assistant", content: cut("c3"), stopReason: "error" },
      ...{ errorStatus: 529, errorMessage: "busy" },
    }),
    omp("8b", { role: "toolResult", toolCallId: "c3", toolName: "bash", content: "not run" }),
    omp("8c", { role: "assistant", content: cut("c4"), stopReason: "aborted" }),
    omp("8d", { role: "assistant", content: "I go on", stopReason: "stop" }),
    '{"type":"compaction","id":"9","content":"x"}',
    '{"type":"message","id":"10',
  ].join("\n");
  const line = (id: string, kind: string, name: string, text: string, at: number | null = 9.5) => ({
    ...{ at, id, kind, name, text },
  });
  const at = (second: number, id: string) =>
    omp(id, { role: "user", content: `${second}` }).replace("09.500", `0${second}.000`);
  const two = [`${at(1, "a")}\n${at(4, "b")}`, `${at(2, "a")}\n${at(3, "b")}`];
  same(
    "two sessions of one agent",
    two
      .flatMap(storedIn)
      .sort(byTime)
      .map(({ text }) => text),
    ["1", "2", "3", "4"]
  );
  same("a conversation of Oh My Pi", storedIn(kept), [
    line("1", "message", "", "a task"),
    line("2", "answer", "", "I look"),
    line("c1", "call", "bash", '{"command":"ls"}'),
    line("c1", "result", "bash", "one\ntwo"),
    line("c2", "call", "bash", '{"command":"ls"}'),
    line("5", "message", "agent", "a job ended"),
    line("6", "message", "developer", "a rule"),
    line("7", "message", "envoy", "a notice", null),
    line("7b", "message", "", "a skill", null),
    line("8", "answer", "", "API Error: 529 busy"),
    line("8d", "answer", "", "I go on"),
  ]);
  same(
    "the sessions of the agents",
    sessionsOf(
      {
        attempts: [
          {
            definition: { role: "implementer" },
            launches: [
              { agent_key: "a", session: "s1" },
              { agent_key: "a", session: "s1" },
              { agent_key: "a" },
            ],
          },
          { definition: { role: "tester" }, launches: [{ agent_key: "b", session: "s2" }] },
          { definition: { role: "implementer" }, launches: [{ agent_key: "c", session: "s3" }] },
        ],
      },
      ["a", "c"]
    ),
    ["s1", "s3"]
  );

}
process.exit(bad);
