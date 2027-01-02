import { isDeepStrictEqual } from 'node:util';
type Workflow=any;
let bad=0;
const same=(n:string,g:unknown,w:unknown)=>{ const ok=isDeepStrictEqual(g,w); if(!ok){bad=1;console.log('NOT',n,JSON.stringify(g));} else console.log('ok',n); };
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
function storedIn(texts: string[]): Line[] {
  const known = new Set<string>();
  const wordsOf = (content: string | RowPart[] = []) =>
    (typeof content === "string" ? [{ type: "text", text: content }] : content)
      .filter((part) => part.type === "text")
      .map((part) => part.text ?? "");
  return texts
    .flatMap((text) => text.split("\n").map((line) => entryOf(line) as Row | undefined))
    .flatMap((row): Line[] => {
      const id = row?.copyOf ?? row?.id;
      if (!row || !id || known.has(id)) return [];
      const at = row.timestamp ? Date.parse(row.timestamp) / 1000 : null;
      const lines = (kind: Line["kind"], name: string, texts: string[]) =>
        texts.map((text) => ({ at, id, kind, name, text }));
      const said = row.type === "message" ? row.message : undefined;
      if (!said && row.type !== "custom_message") return [];
      known.add(id);
      if (!said) return lines("message", row.customType ?? "custom", wordsOf(row.content));
      if (said.role === "toolResult")
        return [
          {
            at,
            id: said.toolCallId ?? "",
            kind: "result",
            name: said.toolName ?? "",
            text: wordsOf(said.content).join("\n"),
          },
        ];
      if (said.role !== "assistant") {
        const own = said.role === "user" && said.attribution === "agent" ? "agent" : said.role;
        return lines("message", own === "user" ? "" : (own ?? ""), wordsOf(said.content));
      }
      const parts = typeof said.content === "string" ? [] : (said.content ?? []);
      const answer = typeof said.content === "string" ? wordsOf(said.content) : [];
      const failed =
        said.stopReason === "error"
          ? [`API Error: ${[said.errorStatus, said.errorMessage].filter(Boolean).join(" ")}`]
          : [];
      return [
        ...lines("answer", "", answer),
        ...parts.flatMap((part): Line[] => {
          if (part.type === "text") return lines("answer", "", [part.text ?? ""]);
          if (part.type !== "toolCall") return [];
          const text = JSON.stringify(part.arguments ?? {});
          return [{ at, id: part.id ?? "", kind: "call", name: part.name ?? "", text }];
        }),
        ...lines("answer", "", failed),
      ];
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
    omp("8", {
      ...{ role: "assistant", content: [], stopReason: "error" },
      ...{ errorStatus: 529, errorMessage: "busy" },
    }),
    '{"type":"compaction","id":"9","summary":"x"}',
    '{"type":"message","id":"10',
  ].join("\n");
  const line = (id: string, kind: string, name: string, text: string, at: number | null = 9.5) => ({
    ...{ at, id, kind, name, text },
  });
  same("a conversation of Oh My Pi", storedIn([kept, kept]), [
    line("1", "message", "", "a task"),
    line("2", "answer", "", "I look"),
    line("c1", "call", "bash", '{"command":"ls"}'),
    line("c1", "result", "bash", "one\ntwo"),
    line("c2", "call", "bash", '{"command":"ls"}'),
    line("5", "message", "agent", "a job ended"),
    line("6", "message", "developer", "a rule"),
    line("7", "message", "envoy", "a notice", null),
    line("8", "answer", "", "API Error: 529 busy"),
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
