export type Bucket = 'slot_wait' | 'ci_wait' | 'idle_wake' | 'agent_work' | 'person_wait' | 'handoff_wait' | 'unknown';
export interface Facts {
  steps: {id:string; role:string; session:string; started_at:string; ended_at:string | null; returned_to:number | null; result:string | null}[];
  statuses: {status:string;from:string;to:string | null}[];
  turns: {session:string;started_at:string;ended_at:string;made:boolean}[];
  sessions: {id:string;title:string | null}[];
  heads: {checks_started_at:string | null;checks_settled_at:string | null}[];
  asks: {opened_at:string;answered_at:string | null}[];
  slots: {from:string;to:string | null}[] | null;
  prs: {merged_at:string | null;closed_at:string | null}[];
}
interface Span {from:number;to:number;bucket:Bucket}
const millis = (value: string) => Date.parse(value.includes('T') ? value : value.replace(' ','T')+'Z');

export function account(issue: string, facts: Facts, now: Date) {
  const buckets: Record<Bucket,number | 'unknown'> = {slot_wait:0,ci_wait:0,idle_wake:0,agent_work:0,person_wait:0,handoff_wait:0,unknown:0};
  const unknownReasons: string[] = [];
  if (facts.slots === null) { buckets.slot_wait = 'unknown'; unknownReasons.push('no slot source'); }
  const sorted = [...facts.steps].sort((a,b) => millis(a.started_at)-millis(b.started_at));
  const first = sorted.find(step => step.role === 'implementer');
  if (!first) return {buckets,rework:0,reworkCauses:[],clock:0,unknownReasons:[...unknownReasons,'no implementer step']};
  const start = millis(first.started_at);
  const merged = facts.prs.flatMap(pr => pr.merged_at ? [millis(pr.merged_at)] : []);
  const end = Math.min(now.getTime(),merged.length ? Math.max(...merged) : now.getTime());
  const spans: Span[] = [];
  const push = (bucket: Bucket, from: string | null, to: string | null) => {
    if (!from) return;
    const a = Math.max(start,millis(from));
    const b = Math.min(end,to ? millis(to) : end);
    if (Number.isFinite(a) && Number.isFinite(b) && b > a) spans.push({from:a,to:b,bucket});
  };
  for (const slot of facts.slots ?? []) push('slot_wait',slot.from,slot.to);
  for (const head of facts.heads) if (head.checks_started_at && head.checks_settled_at) push('ci_wait',head.checks_started_at,head.checks_settled_at);
  for (const ask of facts.asks) push('person_wait',ask.opened_at,ask.answered_at);
  for (let index=0;index<sorted.length;index++) {
    const step = sorted[index];
    const stepStart = millis(step.started_at);
    const stepEnd = step.ended_at ? Math.min(end,millis(step.ended_at)) : end;
    const ids = step.session ? [step.session] : facts.sessions.filter(session => session.title === `Legion ${step.role} · ${issue}`).map(session => session.id);
    const turns = facts.turns.filter(turn => ids.includes(turn.session) && millis(turn.started_at) >= stepStart && millis(turn.started_at) < stepEnd).sort((a,b) => millis(a.started_at)-millis(b.started_at));
    let idle: string | null = null;
    for (const turn of turns) {
      if (turn.made) {
        if (idle) push('idle_wake',idle,turn.started_at);
        idle = null;
        push('agent_work',turn.started_at,turn.ended_at);
      } else if (!idle) idle = turn.started_at;
    }
    if (idle) push('idle_wake',idle,new Date(stepEnd).toISOString());
    const next = sorted[index+1];
    if (step.ended_at && next) push('handoff_wait',step.ended_at,next.started_at);
  }
  const reworkSpans: {from:number;to:number;cause:string}[] = [];
  for (const [index,step] of sorted.entries()) if (step.returned_to !== null && step.ended_at) {
    const next = sorted.slice(index+1).find(candidate => candidate.role === step.role);
    const from = Math.max(start,millis(step.ended_at));
    const to = Math.min(end,next?.ended_at ? millis(next.ended_at) : end);
    if (to > from) reworkSpans.push({from,to,cause:step.result || 'unspecified return'});
  }
  const off = facts.statuses.filter(status => status.status === 'backlog' || status.status === 'icebox').map(status => ({from:millis(status.from),to:status.to ? millis(status.to) : end}));
  const bounds = new Set<number>([start,end]);
  for (const span of [...spans,...off,...reworkSpans]) { bounds.add(Math.max(start,Math.min(end,span.from))); bounds.add(Math.max(start,Math.min(end,span.to))); }
  const points = [...bounds].sort((a,b) => a-b);
  const precedence: Bucket[] = ['slot_wait','ci_wait','idle_wake','agent_work','person_wait','handoff_wait','unknown'];
  let clock = 0;
  let rework = 0;
  const causes = new Set<string>();
  for (let i=0;i+1<points.length;i++) {
    const from=points[i],to=points[i+1];
    if (to <= from || off.some(span => span.from <= from && span.to >= to)) continue;
    const hours=(to-from)/3_600_000;
    clock += hours;
    const bucket = precedence.find(name => spans.some(span => span.bucket === name && span.from <= from && span.to >= to)) ?? 'unknown';
    const old = buckets[bucket];
    if (typeof old === 'number') buckets[bucket] = old+hours;
    const matching = reworkSpans.filter(span => span.from <= from && span.to >= to);
    if (matching.length) { rework += hours; for (const item of matching) causes.add(item.cause); }
  }
  if ((buckets.unknown as number) > 0) unknownReasons.push('no source covers these hours');
  return {buckets,rework,reworkCauses:[...causes],clock,unknownReasons};
}
