import { segments } from './toolclass';

export interface Message { session_id: string; ts: string | null; role: string; kind: string }
export interface Call { session_id: string; call_id: string; started_at: string | null; ended_at: string | null; exit_code: number | null; is_error: boolean | null; command: string | null }
export interface Turn { session: string; started_at: string; ended_at: string; calls: Call[] }
export interface Change { at: string; session?: string | null; kind: string }
export interface Head { pushed_at: string | null; checks_started_at: string | null }
const instant = (time: string) => Date.parse(time.includes('T') ? time : time.replace(' ','T') + 'Z');

export function turnsOf(messages: readonly Message[], calls: readonly Call[], _changes: readonly Change[]): Turn[] {
  const users = messages.filter(message => message.role === 'user' && message.ts !== null).sort((a,b) => instant(a.ts!) - instant(b.ts!));
  return users.map((user,index) => {
    const start = instant(user.ts!);
    const next = users.slice(index + 1).find(message => message.session_id === user.session_id);
    const end = next?.ts ? instant(next.ts) : Infinity;
    const turnCalls = calls.filter(call => call.session_id === user.session_id && call.started_at && instant(call.started_at) >= start && instant(call.started_at) < end);
    const times = [user.ts!,...messages.filter(message => message.session_id === user.session_id && message.ts && instant(message.ts) >= start && instant(message.ts) < end).map(message => message.ts!),...turnCalls.flatMap(call => call.ended_at && instant(call.ended_at) < end ? [call.ended_at] : [])];
    times.sort((a,b) => instant(a)-instant(b));
    return {session:user.session_id,started_at:user.ts!,ended_at:times.at(-1)!,calls:turnCalls};
  });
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
    for (const segment of certain) if (commandPattern.test(segment)) kinds.add(/\bpush\b/.test(segment) ? 'push' : 'commit');
  }
  for (const change of changes) if ((!change.session || change.session === turn.session) && inside(change.at)) kinds.add(change.kind);
  for (const head of heads) if (inside(head.pushed_at)) {
    kinds.add('push');
    if (inside(head.checks_started_at)) kinds.add('checks');
  }
  return {made:kinds.size > 0,kinds:[...kinds]};
}
