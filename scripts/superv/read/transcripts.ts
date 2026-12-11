import { madeChange, type Message } from '../ledger/turns';
export interface MessageRow { session_id: string; tool_call_id: string | null; role: string; kind: string; text: string; ts: string | null }
export interface CallRow { session_id: string; call_id: string; is_error: boolean | null; exit_code: number | null; command: string | null; tool: string | null; started_at: string | null; ended_at: string | null; duration_s: number | null }
export type ParsedCall = CallRow & {error_sig:string | null};

export function callsFromRows(calls: readonly CallRow[], messages: readonly MessageRow[]) {
  const results = new Map(messages.filter(m => m.role === 'toolResult' && m.kind === 'tool_result').map(m => [m.tool_call_id, m.text]));
  return calls.map(call => {
    const failed = call.is_error || (call.exit_code !== null && call.exit_code !== 0);
    const firstLine = results.get(call.call_id)?.split('\n')[0];
    const error_sig = failed && firstLine ? firstLine.replace(/\b[0-9a-f]{6,}\b/gi, '').replace(/\d+/g, '').replace(/\s+/g, ' ').trim() : null;
    return { ...call, error_sig: error_sig || null };
  });
}

export function groupTranscripts(messages:readonly MessageRow[],calls:readonly CallRow[]) {
  const ids=new Set([...messages.map(row => row.session_id),...calls.map(row => row.session_id)]);
  const result=new Map<string,{messages:MessageRow[];calls:ParsedCall[]}>();
  for (const id of ids) {
    const sessionMessages=messages.filter(row => row.session_id === id);
    result.set(id,{messages:sessionMessages,calls:callsFromRows(calls.filter(row => row.session_id === id),sessionMessages)});
  }
  return result;
}

export function pushEvidenceFromTranscripts(issue:string,calls:readonly CallRow[],messages:readonly MessageRow[]):{pushes:{sha:string;at:string}[];unresolved:number} {
  const results=new Map(messages.filter(message => message.role === 'toolResult' && message.kind === 'tool_result').map(message => [JSON.stringify([message.session_id,message.tool_call_id]),message.text]));
  const pushes:{sha:string;at:string}[] = [];
  let unresolved=0;
  const branch=`legion/${issue}`;
  for (const call of calls) {
    if (!call.started_at || !call.ended_at || call.exit_code !== 0 || call.is_error || !call.command) continue;
    const change=madeChange({session:call.session_id,started_at:call.started_at,ended_at:call.ended_at,calls:[call]},[],[]);
    if (!change.kinds.includes('push')) continue;
    const text=results.get(JSON.stringify([call.session_id,call.call_id])) ?? '';
    let sawRef=false;
    for (const line of text.split('\n')) {
      const jj=line.match(/^\s*bookmark:\s+(\S+)\s+\[([^\]]+)\]/i);
      if (jj) {
        sawRef=true;
        if (jj[1] !== branch) continue;
        if (/^delete\b/i.test(jj[2])) continue;
        const target=jj[2].match(/(?:\bto\s+)([0-9a-f]{7,40})$/i);
        if (target) pushes.push({sha:target[1].toLowerCase(),at:call.started_at});
        else unresolved++;
        continue;
      }
      const porcelain=line.match(/^([ +*=!-])\t([^:\t]*):([^\t]+)\t([^\t]+)/);
      if (porcelain) {
        sawRef=true;
        if (porcelain[3].replace(/^refs\/heads\//,'') !== branch || porcelain[1] === '-' || porcelain[1] === '=') continue;
        const target=porcelain[4].match(/^[0-9a-f]{7,40}\.{2,3}([0-9a-f]{7,40})(?:\s|$)/i);
        if (target) pushes.push({sha:target[1].toLowerCase(),at:call.started_at});
        else unresolved++;
        continue;
      }
      if (/^\s*-\s+\[deleted\]\s+\S+/.test(line)) { sawRef=true; continue; }
      const git=line.match(/^\s*(?:[+*!= -]\s*)?(\S+)\s+(\S+)\s+->\s+(\S+)/);
      if (git) {
        sawRef=true;
        if (git[3].replace(/^refs\/heads\//,'') !== branch) continue;
        const target=git[1].match(/^[0-9a-f]{7,40}\.{2,3}([0-9a-f]{7,40})$/i);
        if (target) pushes.push({sha:target[1].toLowerCase(),at:call.started_at});
        else unresolved++;
        continue;
      }
      const newBranch=line.match(/^\s*\*\s+\[new branch\]\s+\S+\s+->\s+(\S+)/i);
      if (newBranch) {
        sawRef=true;
        if (newBranch[1].replace(/^refs\/heads\//,'') === branch) unresolved++;
      }
    }
    if (!sawRef && !/everything up[- ]to[- ]date|nothing changed|nothing to push/i.test(text)) unresolved++;
  }
  return {pushes,unresolved};
}

export function pushesFromTranscripts(issue:string,calls:readonly CallRow[],messages:readonly MessageRow[]) {
  return pushEvidenceFromTranscripts(issue,calls,messages).pushes;
}
async function query<T>(sql: string): Promise<T[]> {
  const proc = Bun.spawn(['tq', 'sql', `${sql} FORMAT JSONEachRow`], {stdout:'pipe',stderr:'pipe'});
  const [out, err, code] = await Promise.all([new Response(proc.stdout).text(),new Response(proc.stderr).text(),proc.exited]);
  if (code !== 0) throw new Error(`tq sql: ${err}`);
  return out.split('\n').filter(Boolean).map(line => JSON.parse(line) as T);
}
function safeSession(session: string): string {
  if (!/^[a-zA-Z0-9-]+$/.test(session)) throw new Error('invalid session id');
  return session;
}
const taskOpeningSql="if(role='user' AND startsWith(text,'Working copy: branch '),concat(splitByChar('\\n',text)[1],'\\n',splitByChar('\\n',text)[2],if(position(text,'Resume the existing phase work.')>0,' Resume the existing phase work.','')),'')";
export async function readTurns(session: string): Promise<Message[]> {
  return query<Message>(`SELECT session_id, ts, role, kind, ${taskOpeningSql} AS text FROM messages WHERE session_id = '${safeSession(session)}' AND kind != 'file' ORDER BY ts, seq`);
}
export async function readCalls(session: string, since: Date) {
  const id = safeSession(session);
  const timestamp = since.toISOString();
  const [calls, messages] = await Promise.all([
    query<CallRow>(`SELECT * FROM calls WHERE session_id = '${id}' AND started_at >= parseDateTime64BestEffort('${timestamp}') ORDER BY started_at`),
    query<MessageRow>(`SELECT session_id,tool_call_id,role,kind,splitByChar('\\n',text)[1] AS text FROM messages WHERE session_id = '${id}' AND role = 'toolResult' AND kind = 'tool_result' AND ts >= parseDateTime64BestEffort('${timestamp}')`),
  ]);
  return callsFromRows(calls,messages);
}

export async function readSessionBatch(sessions:readonly string[],since:Date) {
  if (!sessions.length) return new Map<string,{messages:MessageRow[];calls:ParsedCall[]}>();
  const ids=sessions.map(session => `'${safeSession(session)}'`).join(',');
  const timestamp=since.toISOString();
  const [messages,calls]=await Promise.all([
    query<MessageRow>(`SELECT session_id,ts,role,kind,tool_call_id,if(role='toolResult' AND kind='tool_result',if(position(text,'Changes to push to')>0 OR position(text,' -> ')>0 OR position(text,'refs/heads/')>0 OR position(text,'[deleted]')>0,text,splitByChar('\\n',text)[1]),${taskOpeningSql}) AS text FROM messages WHERE session_id IN (${ids}) AND kind != 'file' AND ts >= parseDateTime64BestEffort('${timestamp}') ORDER BY session_id,ts,seq`),
    query<CallRow>(`SELECT * FROM calls WHERE session_id IN (${ids}) AND started_at >= parseDateTime64BestEffort('${timestamp}') ORDER BY session_id,started_at`),
  ]);
  return groupTranscripts(messages,calls);
}
