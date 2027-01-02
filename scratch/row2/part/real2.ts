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


const admin=new Bun.SQL(process.env.ADMIN!,{max:1});
const name="infra8609_real_"+process.pid;
await admin.unsafe(`create database ${name}`);
const url=new URL(process.env.ADMIN!); url.pathname="/"+name;
try {
  const sql=new Bun.SQL(url.toString(),{max:1});
  await sql.unsafe(`create table public.omp_session_files (path text primary key, content text not null, mtime_ms bigint not null);
  create table public.omp_session_files_parts (path text not null, start_offset bigint not null, content text not null, primary key (path,start_offset));
  create table public.omp_session_files_ids (path text primary key, session_id text not null)`);
  const file=process.argv[2]!, text=await Bun.file(file).text(), cut=Math.floor(text.length/2);
  const session=file.split("_").at(-1)!.replace(".jsonl","");
  await sql`insert into omp_session_files values (${file},${text.slice(0,cut)},1)`;
  await sql`insert into omp_session_files_parts values (${file},${cut},${text.slice(cut)})`;
  await sql`insert into omp_session_files_ids values (${file},${session})`;
  await sql.close();
  const r=Bun.spawnSync(["bun",import.meta.dir+"/stored.ts",JSON.stringify([session.toUpperCase()])],{env:{...process.env,TEST_DSN:url.toString()}});
  const texts=JSON.parse(r.stdout.toString());
  console.log("same text:", texts.length===1 && texts[0]===text, r.stderr.toString().slice(0,200));
  for (const line of storedIn(texts)) console.log(JSON.stringify(line));
} finally { await admin.unsafe(`drop database ${name}`); await admin.close(); }
