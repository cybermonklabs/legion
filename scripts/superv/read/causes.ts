import type { Event } from './dispatch';

export interface ReturningStep {role:string;session?:string;started_at?:string;ended_at:string | null;report:string | null}
export interface ReturnCause {cause:string;source:'reviewer report' | 'step comment' | 'return message' | 'unknown'}

function finding(text:string):string | null {
  const trimmed=text.trim();
  if (!trimmed) return null;
  if (/^[{[]/.test(trimmed)) {
    let parsed:unknown;
    try { parsed=JSON.parse(trimmed); } catch { return null; }
    if (!parsed || typeof parsed !== 'object' || !('findings' in parsed) || !Array.isArray(parsed.findings) || !parsed.findings.length) return null;
    const first:unknown=parsed.findings[0];
    if (typeof first === 'string') return first.trim() || null;
    if (!first || typeof first !== 'object') return null;
    for (const field of ['heading','title','summary']) if (field in first) {
      const value:unknown=Reflect.get(first,field);
      if (typeof value === 'string' && value.trim()) return value.trim();
    }
    return null;
  }
  const lines=trimmed.split(/\r?\n/).map(line => line.trim()).filter(Boolean);
  for (const line of lines) {
    const heading=/^#{1,6}\s+(.+)$/.exec(line);
    if (heading && !/^(review|review report|findings|summary|verdict|result)$/i.test(heading[1].trim())) return heading[1].trim();
  }
  const first=lines.find(line => !line.startsWith('#') && !/^\s*[-*]\s*$/.test(line));
  return first ? first.replace(/^[-*]\s+/, '').trim() : null;
}

export async function resolveReturnCause(step:ReturningStep,events:readonly Event[],readReport:(id:string) => Promise<string | null>):Promise<ReturnCause> {
  if (step.role === 'reviewer' && step.report) {
    const report=await readReport(step.report);
    const cause=report && finding(report);
    if (cause) return {cause,source:'reviewer report'};
  }
  if (step.session && step.started_at && step.ended_at) {
    const start=Date.parse(step.started_at),end=Date.parse(step.ended_at);
    const comments=events.filter(event => event.type === 'comment.created' && event.actor?.kind === 'session' && event.actor.id === step.session && Date.parse(event.created_at) >= start && Date.parse(event.created_at) <= end && typeof event.payload?.body === 'string').sort((a,b) => Date.parse(b.created_at)-Date.parse(a.created_at));
    const body=comments[0]?.payload?.body;
    if (typeof body === 'string') {
      const first=body.split(/\r?\n/).find(line => line.trim())?.trim();
      if (first) return {cause:first,source:'step comment'};
    }
  }
  if (step.ended_at) {
    const end=Date.parse(step.ended_at);
    const messages=events.filter(event => event.type === 'message.created' && Math.abs(Date.parse(event.created_at)-end) <= 5*60_000 && typeof event.payload?.body === 'string').sort((a,b) => Math.abs(Date.parse(a.created_at)-end)-Math.abs(Date.parse(b.created_at)-end));
    for (const event of messages) {
      const body=String(event.payload?.body).replace(/\*\*/g,'');
      if (!/Legion moved this issue/i.test(body)) continue;
      const match=/\brequest:\s*([^\n]+)/i.exec(body);
      if (match?.[1].trim()) return {cause:match[1].trim(),source:'return message'};
    }
  }
  return {cause:'unknown (no cause recorded)',source:'unknown'};
}
