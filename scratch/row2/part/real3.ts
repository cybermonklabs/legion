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
function storedIn(texts: string[]): Line[] {
  const known = new Set<string>();
  const neverRan = new Set<string>();
  const partsOf = (content: string | RowPart[] = []) =>
    typeof content === "string" ? [{ type: "text", text: content }] : content;
  return texts
    .flatMap((text) => text.split("\n").map((line) => entryOf(line) as Row | undefined))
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

for (const f of process.argv.slice(2)) console.log(storedIn([await Bun.file(f).text()]).map(l=>[l.kind,l.name,l.text.slice(0,70)].join(' | ')).join('\n'),'\n--');
