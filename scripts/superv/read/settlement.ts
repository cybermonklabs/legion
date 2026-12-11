export interface CheckRun {
  name:string;
  suiteCreatedAt:string | null;
  startedAt:string | null;
  completedAt:string | null;
  status:string;
  attemptId:string | null;
}
export interface AttemptJob { createdAt:string; startedAt:string | null; completedAt:string | null; status:string }
export interface WorkflowAttempt {
  id:string;
  runStartedAt:string | null;
  status:string | null;
  jobs:readonly AttemptJob[] | null;
  readAt:string;
  previousEnd?:string | null;
  rerunRequestedAt?:string | null;
}
export interface CommitStatus { context:string; state:string; createdAt:string }
export interface CIHead {
  pushedAt:string;
  nextPushAt:string | null;
  clockEnd:string;
  readAt:string;
  runs:readonly CheckRun[] | null;
  statuses:readonly CommitStatus[] | null;
  statusUnknownFrom?:string | null;
  pendingReruns?:readonly string[];
  attempts:readonly WorkflowAttempt[] | null;
}
export interface CIInterval { from:string; to:string; state:'pending' | 'unknown'; reason:string }

interface Span { from:number; to:number; state:CIInterval['state']; reason:string; priority:number }

function time(value:string):number {
  const result=Date.parse(value);
  if (!Number.isFinite(result)) throw new Error('invalid CI evidence timestamp');
  return result;
}

export function ciIntervals(head:CIHead):CIInterval[] {
  const start=time(head.pushedAt);
  const end=Math.min(time(head.clockEnd),head.nextPushAt === null ? Infinity : time(head.nextPushAt));
  if (end <= start) return [];
  const spans:Span[]=[];
  const add=(from:number,to:number,state:Span['state'],reason:string,priority:number) => {
    from=Math.max(start,from);
    to=Math.min(end,to);
    if (from < to) spans.push({from,to,state,reason,priority});
  };

  if (head.runs === null) add(start,end,'unknown','check runs unreadable',0);
  else for (const run of head.runs) {
    if (run.attemptId !== null) {
      if (!head.attempts?.some(attempt => attempt.id === run.attemptId)) {
        add(run.suiteCreatedAt === null ? start : time(run.suiteCreatedAt),time(head.readAt),'unknown','attempt not recorded',0);
      }
      continue;
    }
    const completed=run.completedAt === null ? null : time(run.completedAt);
    const started=run.startedAt === null ? null : time(run.startedAt);
    if (started !== null && completed !== null && completed < started) continue;
    const suiteStart=run.suiteCreatedAt === null ? start : time(run.suiteCreatedAt);
    if (started === null) {
      add(suiteStart,completed ?? time(head.readAt),'unknown','run queued time not recorded',4);
      continue;
    }
    add(suiteStart,started,'unknown','run queued time not recorded',4);
    if (completed !== null) add(started,completed,'pending','check run pending',2);
    else if (run.status.toUpperCase() === 'COMPLETED') add(started,time(head.readAt),'unknown','check run completion unreadable',0);
    else add(started,time(head.readAt),'pending','check run pending',2);
  }

  if (head.attempts === null) add(start,time(head.readAt),'unknown','attempt not recorded',0);
  else for (const attempt of head.attempts) {
    const readAt=time(attempt.readAt);
    if (attempt.runStartedAt === null || attempt.status === null || attempt.jobs === null) {
      const separator=attempt.id.lastIndexOf(':');
      const workflow=separator < 0 ? attempt.id : attempt.id.slice(0,separator);
      const number=separator < 0 ? NaN : Number(attempt.id.slice(separator+1));
      const next=head.attempts.filter(candidate => candidate.runStartedAt !== null && candidate.id.startsWith(`${workflow}:`) && Number(candidate.id.slice(workflow.length+1)) > number).map(candidate => time(candidate.runStartedAt!)).sort((a,b) => a-b)[0];
      add(attempt.previousEnd ? time(attempt.previousEnd) : start,Math.min(readAt,next ?? readAt),'unknown','attempt not recorded',0);
      continue;
    }
    const from=time(attempt.runStartedAt);
    if (from > readAt) throw new Error('attempt started after it was read');
    if (attempt.rerunRequestedAt) {
      const requested=time(attempt.rerunRequestedAt);
      if (from-requested > 60_000) add(requested,from,'unknown','rerun start uncertain',0);
    }
    if (attempt.status.toUpperCase() !== 'COMPLETED') {
      add(from,readAt,'pending','Actions attempt pending',2);
      continue;
    }
    const current=attempt.jobs.filter(job => job.completedAt === null || time(job.completedAt) >= from);
    if (!current.length || current.some(job => job.status.toUpperCase() !== 'COMPLETED' || job.completedAt === null)) {
      add(from,readAt,'unknown','attempt completion unreadable',0);
      continue;
    }
    add(from,Math.max(...current.map(job => time(job.completedAt!))),'pending','Actions attempt pending',2);
  }
  for (const request of head.pendingReruns ?? []) add(time(request),end,'unknown','rerun start uncertain',0);

  if (head.statuses === null) add(start,end,'unknown','status history unreadable',0);
  else {
    const contexts=new Map<string,CommitStatus[]>();
    for (const status of head.statuses) {
      const group=contexts.get(status.context) ?? [];
      group.push(status);
      contexts.set(status.context,group);
    }
    for (const statuses of contexts.values()) {
      statuses.sort((a,b) => time(a.createdAt)-time(b.createdAt));
      for (let i=0;i<statuses.length;i++) {
        const status=statuses[i], state=status.state.toUpperCase();
        const until=i+1 < statuses.length ? time(statuses[i+1].createdAt) : end;
        if (state === 'PENDING') add(time(status.createdAt),until,'pending','commit status pending',3);
        else if (!['SUCCESS','FAILURE','ERROR'].includes(state)) add(time(status.createdAt),until,'unknown','commit status state unreadable',0);
      }
    }
  }
  if (head.statusUnknownFrom) add(time(head.statusUnknownFrom),end,'unknown','status history unreadable',0);

  const boundaries=new Set<number>([start,end]);
  for (const span of spans) { boundaries.add(span.from); boundaries.add(span.to); }
  const points=[...boundaries].sort((a,b) => a-b);
  const result:CIInterval[]=[];
  for (let i=0;i+1<points.length;i++) {
    const from=points[i],to=points[i+1];
    if (from === to) continue;
    const active=spans.filter(span => span.from <= from && span.to >= to).sort((a,b) => a.priority-b.priority || a.reason.localeCompare(b.reason))[0];
    if (!active) continue;
    const fromText=new Date(from).toISOString(),toText=new Date(to).toISOString();
    const previous=result.at(-1);
    if (previous && previous.to === fromText && previous.state === active.state && previous.reason === active.reason) previous.to=toText;
    else result.push({from:fromText,to:toText,state:active.state,reason:active.reason});
  }
  return result;
}
