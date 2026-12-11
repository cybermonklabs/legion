import { segments } from './toolclass';

export interface Message { session_id: string; ts: string | null; role: string; kind: string; text?:string | null }
export interface Call { session_id: string; call_id: string; started_at: string | null; ended_at: string | null; exit_code: number | null; is_error: boolean | null; command: string | null }
export interface Turn { session: string; started_at: string; ended_at: string; calls: Call[]; inputRole?:string; inputText?:string | null }
export interface Change { at: string; session?: string | null; kind: string }
export interface Head { pushed_at: string | null; checks_started_at: string | null }
const instant = (time: string) => Date.parse(time.includes('T') ? time : time.replace(' ','T') + 'Z');

export function turnsOf(messages: readonly Message[], calls: readonly Call[], _changes: readonly Change[]): Turn[] {
  const result:Turn[] = [];
  const sessions=new Set([...messages.map(message => message.session_id),...calls.map(call => call.session_id)]);
  for (const session of sessions) {
    const rows=messages.filter(message => message.session_id === session && message.ts !== null).sort((a,b) => instant(a.ts!)-instant(b.ts!));
    const sessionCalls=calls.filter(call => call.session_id === session && call.started_at !== null);
    let current:Turn | null = null;
    let last:'assistant' | 'input' | 'busy' | null = null;
    for (const row of rows) {
      const at=instant(row.ts!);
      const input=row.role === 'user' || ['custom:envoy-message','custom:irc:incoming','custom:async-result'].includes(row.role);
      const pending=input && current !== null && last === 'assistant' && sessionCalls.some(call => instant(call.started_at!) <= at && (!call.ended_at || instant(call.ended_at) > at));
      if (input && (!current || (last === 'assistant' && !pending))) {
        current={session,started_at:row.ts!,ended_at:row.ts!,calls:[],inputRole:row.role,inputText:row.text};
        result.push(current);
      }
      if (!current) continue;
      if (input) { current.ended_at=row.ts!; last='input'; }
      else if (row.role === 'assistant') { current.ended_at=row.ts!; last=row.kind === 'assistant' ? 'assistant' : 'busy'; }
      else if (row.role === 'toolResult') { current.ended_at=row.ts!; last='busy'; }
    }
    const turns=result.filter(turn => turn.session === session);
    for (const call of sessionCalls) {
      const at=instant(call.started_at!);
      let turn:Turn | undefined;
      for (let index=turns.length-1;index>=0;index--) if (instant(turns[index].started_at) <= at) { turn=turns[index]; break; }
      if (!turn) continue;
      turn.calls.push(call);
      if (call.ended_at && instant(call.ended_at) > instant(turn.ended_at)) turn.ended_at=call.ended_at;
    }
  }
  return result.sort((a,b) => instant(a.started_at)-instant(b.started_at));
}

export function madeChange(turn: Turn, changes: readonly Change[], heads: readonly Head[]): {made:boolean; kinds:string[]} {
  const start = instant(turn.started_at);
  const end = instant(turn.ended_at);
  const inside = (time: string | null) => time !== null && instant(time) >= start && instant(time) <= end;
  const kinds = new Set<string>();
  const commandPattern = /^(?:git(?:\s+(?:-C|-c)\s+\S+)*\s+(?:push|commit)|jj(?:\s+(?:-R|--repository)\s+\S+)*\s+(?:commit|git\s+push))(?:\s|$)/;
  for (const call of turn.calls) if (call.exit_code === 0 && !call.is_error && call.command) {
    const parts = segments(call.command);
    const certain = call.command.includes('||') ? [] : call.command.includes(';') ? parts.slice(-1) : parts;
    for (const segment of certain) if (commandPattern.test(segment) && !/(?:^|\s)--dry-run(?:\s|$)/.test(segment) && !(/\bpush\b/.test(segment) && /(?:^|\s)-n(?:\s|$)/.test(segment))) kinds.add(/\bpush\b/.test(segment) ? 'push' : 'commit');
  }
  for (const change of changes) if ((!change.session || change.session === turn.session) && inside(change.at)) kinds.add(change.kind);
  for (const head of heads) if (inside(head.pushed_at)) {
    kinds.add('push');
    if (inside(head.checks_started_at)) kinds.add('checks');
  }
  return {made:kinds.size > 0,kinds:[...kinds]};
}
