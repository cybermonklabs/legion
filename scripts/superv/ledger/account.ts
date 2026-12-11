import type { ToolClass } from './toolclass';

export type Bucket = 'slot_wait' | 'ci_wait' | 'idle_wake' | 'agent_work' | 'person_wait' | 'handoff_wait' | 'unknown';
export interface Facts {
  steps: {id:string; role:string; session:string; started_at:string; ended_at:string | null; returned_to:number | null; result:string | null; cause?:string | null}[];
  statuses: {status:string;from:string;to:string | null}[];
  turns: {session:string;started_at:string;ended_at:string;made:boolean;phaseTask?:boolean;phaseTaskRole?:string;calls?:{started_at:string;ended_at:string;class:ToolClass}[]}[];
  sessions: {id:string;title:string | null}[];
  heads: {ciIntervals?:{from:string;to:string;state:'pending' | 'unknown';reason:string}[]}[] | null;
  headsReason?:string;
  asks: {opened_at:string;answered_at:string | null}[];
  slots: {from:string;to:string | null}[] | null;
  waits: {from:string;to:string | null;reason:string}[] | null;
  waitsReason?:string;
  awaitingChildren: {from:string;to:string | null}[];
  prs: {merged_at:string | null;closed_at:string | null}[] | null;
  prsReason?:string;
}
interface Span {from:number;to:number;bucket:Bucket}
const millis = (value: string) => Date.parse(value.includes('T') ? value : value.replace(' ','T')+'Z');

export function account(issue: string, facts: Facts, now: Date) {
  const buckets: Record<Bucket,number | 'unknown'> = {slot_wait:0,ci_wait:0,idle_wake:0,agent_work:0,person_wait:0,handoff_wait:0,unknown:0};
  const reworkByBucket:Record<Bucket,number | 'unknown'> = {slot_wait:0,ci_wait:0,idle_wake:0,agent_work:0,person_wait:0,handoff_wait:0,unknown:0};
  const agentClasses: Record<ToolClass,number | 'unknown'> = {local_test_build:0,remote_wait:0,credential_wait:0,git_merge:0,other:0};
  const unknownReasons: string[] = [];
  if (facts.slots === null) { buckets.slot_wait = 'unknown'; reworkByBucket.slot_wait = 'unknown'; unknownReasons.push('no slot source'); }
  if (facts.heads === null) { buckets.ci_wait = 'unknown'; reworkByBucket.ci_wait = 'unknown'; unknownReasons.push(facts.headsReason ?? 'checks not read'); }
  if (facts.prs === null) {
    for (const key of Object.keys(buckets) as Bucket[]) { buckets[key] = 'unknown'; reworkByBucket[key] = 'unknown'; }
    for (const key of Object.keys(agentClasses) as ToolClass[]) agentClasses[key] = 'unknown';
    return {buckets,agentClasses,reworkByBucket,rework:'unknown' as const,reworkCauses:[],reworkOpen:[],slotUnknownHours:'unknown' as const,slotIdleEvidenceHours:'unknown' as const,slotUnknownSpans:[],clock:'unknown' as const,unknownReasons:[...unknownReasons,facts.prsReason ?? 'pull requests not read (GitHub budget)']};
  }
  const sorted = [...facts.steps].sort((a,b) => millis(a.started_at)-millis(b.started_at));
  const first = sorted.find(step => step.role === 'implementer');
  if (!first) return {buckets,agentClasses,reworkByBucket,rework:0,reworkCauses:[],reworkOpen:[],slotUnknownHours:0,slotIdleEvidenceHours:0,slotUnknownSpans:[],clock:0,unknownReasons:[...unknownReasons,'no implementer step']};
  const start = millis(first.started_at);
  const merged = facts.prs.flatMap(pr => pr.merged_at ? [millis(pr.merged_at)] : []);
  const end = Math.max(start,Math.min(now.getTime(),merged.length ? Math.max(...merged) : now.getTime()));
  const spans: Span[] = [];
  const classSpans: {from:number;to:number;class:ToolClass}[] = [];
  const slotUnknown:{from:number;to:number;includesSlotless:boolean}[] = [];
  const ciUnknown=facts.heads === null ? [{from:start,to:end,reason:facts.headsReason ?? 'checks not read'}] : facts.heads.flatMap(head => head.ciIntervals === undefined ? [{from:start,to:end,reason:'CI intervals unreadable'}] : head.ciIntervals.filter(span => span.state === 'unknown').map(span => ({from:millis(span.from),to:millis(span.to),reason:span.reason})));
  if (facts.heads?.some(head => head.ciIntervals === undefined)) { buckets.ci_wait='unknown'; reworkByBucket.ci_wait='unknown'; unknownReasons.push('CI intervals unreadable'); }
  const slotless:{from:number;to:number}[] = [];
  const slotKeeping:{from:number;to:number}[] = [];
  const keepsSlot=(role:string) => ['planner','implementer','tester','reviewer'].includes(role);
  const noSlot=(role:string) => ['acceptance','acceptance:owner','merger','retro','accepting','merging','awaiting_children'].includes(role);
  const waitSpans=(facts.waits ?? []).map(wait => ({from:millis(wait.from),to:wait.to ? millis(wait.to) : end,includesSlotless:wait.reason === 'child' || wait.reason.startsWith('child:')}));
  const proofs:number[] = [];
  for (const step of sorted) {
    const from=millis(step.started_at),to=step.ended_at ? millis(step.ended_at) : end;
    if (noSlot(step.role)) slotless.push({from,to});
    if (!keepsSlot(step.role)) continue;
    slotKeeping.push({from,to});
    const ids=step.session ? [step.session] : facts.sessions.filter(session => session.title === `Legion ${step.role} · ${issue}`).map(session => session.id);
    for (const turn of facts.turns) {
      const at=millis(turn.started_at);
      if (ids.includes(turn.session) && at >= from && at < to && turn.phaseTask && (!turn.phaseTaskRole || turn.phaseTaskRole === step.role) && !waitSpans.some(wait => wait.from <= at && at < wait.to)) proofs.push(at);
    }
  }
  for (const span of facts.awaitingChildren) slotless.push({from:millis(span.from),to:span.to ? millis(span.to) : end});
  proofs.sort((a,b) => a-b);
  const uncertainAfter=(from:number,releaseEnd:number,includesSlotless=false) => {
    const proof=proofs.find(at => at >= releaseEnd);
    const to=Math.min(end,proof ?? end);
    if (Number.isFinite(from) && to > from) slotUnknown.push({from:Math.max(start,from),to,includesSlotless});
  };
  if (facts.slots === null) {
    if (facts.waits === null) { slotUnknown.push({from:start,to:end,includesSlotless:true}); unknownReasons.push(facts.waitsReason ?? 'dependency history unavailable'); }
    else for (const wait of waitSpans) uncertainAfter(wait.from,wait.to,wait.includesSlotless);
    for (const step of sorted) if (noSlot(step.role) && step.returned_to !== null && step.ended_at) uncertainAfter(millis(step.ended_at),millis(step.ended_at));
    for (const span of facts.awaitingChildren) if (span.to) uncertainAfter(millis(span.to),millis(span.to));
  }
  const push = (bucket: Bucket, from: string | null, to: string | null) => {
    if (!from) return;
    const a = Math.max(start,millis(from));
    const b = Math.min(end,to ? millis(to) : end);
    if (Number.isFinite(a) && Number.isFinite(b) && b > a) spans.push({from:a,to:b,bucket});
  };
  for (const slot of facts.slots ?? []) push('slot_wait',slot.from,slot.to);
  for (const head of facts.heads ?? []) {
    if (head.ciIntervals) for (const interval of head.ciIntervals) { if (interval.state === 'pending') push('ci_wait',interval.from,interval.to); }
  }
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
        push('agent_work',turn.started_at,new Date(Math.min(stepEnd,millis(turn.ended_at))).toISOString());
        for (const call of turn.calls ?? []) {
          const from = Math.max(start,stepStart,millis(turn.started_at),millis(call.started_at));
          const to = Math.min(end,stepEnd,millis(turn.ended_at),millis(call.ended_at));
          if (to > from) classSpans.push({from,to,class:call.class});
        }
      } else if (!idle) idle = turn.started_at;
    }
    if (idle) push('idle_wake',idle,new Date(stepEnd).toISOString());
    const next = sorted[index+1];
    if (step.ended_at && next) push('handoff_wait',step.ended_at,next.started_at);
  }
  const reworkSpans: {from:number;to:number;cause:string}[] = [];
  const reworkOpen:{since:string;role:string}[] = [];
  for (const [index,step] of sorted.entries()) if (step.returned_to !== null && step.ended_at) {
    const next = sorted.slice(index+1).find(candidate => candidate.role === step.role && millis(candidate.started_at) >= millis(step.ended_at!));
    const from = Math.max(start,millis(step.ended_at));
    const to = Math.min(end,next?.ended_at ? millis(next.ended_at) : end);
    if (to > from) {
      reworkSpans.push({from,to,cause:step.cause || 'unknown (no cause recorded)'});
      if (!next?.ended_at || millis(next.ended_at) > end) reworkOpen.push({since:step.ended_at,role:step.role});
    }
  }
  const off = facts.statuses.filter(status => status.status === 'backlog' || status.status === 'icebox').map(status => ({from:millis(status.from),to:status.to ? millis(status.to) : end}));
  const bounds = new Set<number>([start,end]);
  for (const span of [...spans,...off,...reworkSpans,...classSpans,...slotUnknown,...ciUnknown,...slotless,...slotKeeping]) { bounds.add(Math.max(start,Math.min(end,span.from))); bounds.add(Math.max(start,Math.min(end,span.to))); }
  const points = [...bounds].sort((a,b) => a-b);
  const precedence: Bucket[] = ['slot_wait','ci_wait','idle_wake','agent_work','person_wait','handoff_wait','unknown'];
  let clock = 0;
  let rework = 0;
  const causes = new Set<string>();
  let slotUnknownHours=0,slotIdleEvidenceHours=0,uncoveredHours=0;
  const slotUnknownSpans:{from:string;to:string;idleWake:boolean}[] = [];
  const suiteReasons=new Set<string>();
  for (let i=0;i+1<points.length;i++) {
    const from=points[i],to=points[i+1];
    if (to <= from || off.some(span => span.from <= from && span.to >= to)) continue;
    const hours=(to-from)/3_600_000;
    clock += hours;
    const inSlotless=slotless.some(span => span.from <= from && span.to >= to);
    const inKeeping=slotKeeping.some(span => span.from <= from && span.to >= to);
    const uncertain=slotUnknown.some(span => span.from <= from && span.to >= to && (span.includesSlotless || !inSlotless || inKeeping));
    const uncertainCi=ciUnknown.filter(span => span.from <= from && span.to >= to);
    const observedSlot=spans.some(span => span.bucket === 'slot_wait' && span.from <= from && span.to >= to);
    const bucket = observedSlot ? 'slot_wait' : uncertain || uncertainCi.length ? 'unknown' : precedence.find(name => spans.some(span => span.bucket === name && span.from <= from && span.to >= to)) ?? 'unknown';
    if (bucket === 'unknown') for (const span of uncertainCi) suiteReasons.add(span.reason);
    if (bucket === 'unknown' && !uncertain && !uncertainCi.length) uncoveredHours+=hours;
    if (uncertain) {
      slotUnknownHours+=hours;
      const idleWake=spans.some(span => span.bucket === 'idle_wake' && span.from <= from && span.to >= to);
      if (idleWake) slotIdleEvidenceHours+=hours;
      const previous=slotUnknownSpans.at(-1);
      const a=new Date(from).toISOString(),b=new Date(to).toISOString();
      if (previous && previous.to === a && previous.idleWake === idleWake) previous.to=b;
      else slotUnknownSpans.push({from:a,to:b,idleWake});
    }
    const old = buckets[bucket];
    if (typeof old === 'number') buckets[bucket] = old+hours;
    if (bucket === 'agent_work') {
      const active = classSpans.filter(span => span.from <= from && span.to >= to).sort((a,b) => a.from-b.from);
      const kind = active[0]?.class ?? 'other';
      const total = agentClasses[kind];
      if (typeof total === 'number') agentClasses[kind] = total+hours;
    }
    const matching = reworkSpans.filter(span => span.from <= from && span.to >= to);
    if (matching.length) { rework += hours; const previous=reworkByBucket[bucket]; if (typeof previous === 'number') reworkByBucket[bucket]=previous+hours; for (const item of matching) causes.add(item.cause); }
  }
  if (slotUnknownHours > 0) unknownReasons.push('slot state');
  unknownReasons.push(...suiteReasons);
  if (uncoveredHours > 0) unknownReasons.push('no source covers these hours');
  return {buckets,agentClasses,reworkByBucket,rework,reworkCauses:[...causes],reworkOpen,slotUnknownHours,slotIdleEvidenceHours,slotUnknownSpans,clock,unknownReasons};
}
