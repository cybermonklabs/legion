import type { HeadRecord, PullRequest } from './github';
import type { AttemptJobsResult, AttemptMetadata } from './github-attempts';
import type { LatestStatusContext, StatusHistoryResult } from './github-status';
import { rerunKey, type RerunRequest } from './reruns';
import { ciIntervals, type CheckRun, type CIInterval, type WorkflowAttempt } from './settlement';

export interface CiReaders {
  status:(repo:string,sha:string,refresh:boolean,latest:readonly LatestStatusContext[] | undefined,through:string) => Promise<StatusHistoryResult>;
  metadata:(repo:string,runId:string,attempt:number) => Promise<AttemptMetadata>;
  jobs:(repo:string,runId:string,attempt:number,finished:boolean) => Promise<AttemptJobsResult>;
}
export interface CiSourceResult {intervals:CIInterval[];errors:string[];matchedRerunKeys:string[]}

function timestamp(value:string):number {
  return Date.parse(value.includes('T') ? value : `${value.replace(' ','T')}Z`);
}
function iso(value:string):string { return new Date(timestamp(value)).toISOString(); }

export async function readCiForHead(pr:PullRequest,head:HeadRecord,nextPushAt:string | null,clockEnd:string,refresh:boolean,reruns:readonly RerunRequest[],readers:CiReaders,clockStart?:string):Promise<CiSourceResult> {
  const end=nextPushAt && timestamp(nextPushAt) < timestamp(clockEnd) ? nextPushAt : clockEnd;
  if (clockStart && timestamp(end) <= timestamp(clockStart)) return {intervals:[],errors:[],matchedRerunKeys:[]};
  if (!head.pushed_at) {
    if (!clockStart) throw new Error('head push time is unknown');
    return {intervals:[{from:iso(clockStart),to:iso(end),state:'unknown',reason:'head push time unknown'}],errors:['head push time unknown'],matchedRerunKeys:[]};
  }
  const pushedAt=iso(head.pushed_at);
  if (timestamp(end) <= timestamp(pushedAt)) return {intervals:[],errors:[],matchedRerunKeys:[]};
  const errors:string[]=[];
  const latest=head.latestStatusContexts?.every(row => row.context !== null && row.state !== null && row.createdAt !== null)
    ? head.latestStatusContexts.map(row => ({context:row.context!,state:row.state!,created_at:row.createdAt!})) : undefined;
  let status:StatusHistoryResult;
  try { status=await readers.status(pr.repo,head.sha,refresh,latest,end); }
  catch (error) { status={statuses:null,lastGoodAt:null,unknownFrom:null,error:String(error)}; }
  if (status.unknownFrom) errors.push('status history not read through head end');
  if (status.error) errors.push(`status history unreadable: ${status.error}`);
  if (latest === undefined) errors.push('latest status snapshot unreadable');
  const statuses=latest === undefined ? null : status.statuses?.map(row => ({context:row.context,state:row.state,createdAt:row.created_at})) ?? null;
  let runs:CheckRun[] | null=[];
  let attempts:WorkflowAttempt[] | null=[];
  const workflows=new Map<string,number>();
  if (head.suites === null) { runs=null; attempts=null; errors.push('check suites unreadable'); }
  else for (const suite of head.suites) {
    if (suite.runs === null) { runs=null; attempts=null; errors.push('check runs unreadable'); continue; }
    if (!suite.runs.length && !suite.workflowRun) continue;
    const workflow=suite.workflowRun;
    if (suite.workflowIdentityUnknown || (suite.appSlug === null && !workflow)) { runs=null; attempts=null; errors.push('check app identity unreadable'); continue; }
    if (workflow && (!workflow.runId || !workflow.runAttempt)) { runs=null; attempts=null; errors.push('workflow identity unreadable'); continue; }
    const runId=workflow?.runId ? String(workflow.runId) : null;
    if (runId && workflow?.runAttempt) workflows.set(runId,Math.max(workflows.get(runId) ?? 0,workflow.runAttempt));
    for (const source of suite.runs) {
      if (!source.name || !source.status) { runs=null; errors.push('check run fields unreadable'); continue; }
      runs?.push({name:source.name,suiteCreatedAt:suite.createdAt,startedAt:source.startedAt,completedAt:source.completedAt,status:source.status,attemptId:runId && workflow?.runAttempt ? `${runId}:${workflow.runAttempt}` : null});
    }
  }
  const attemptRows:{runId:string;number:number;attempt:WorkflowAttempt;jobIds:Set<string>}[]=[];
  if (attempts !== null) for (const [runId,count] of workflows) {
    let previousEnd:string | null=null;
    for (let number=1;number<=count;number++) {
      const id=`${runId}:${number}`;
      let metadata:AttemptMetadata;
      try { metadata=await readers.metadata(pr.repo,runId,number); }
      catch (error) {
        errors.push(`attempt ${id} unreadable: ${String(error)}`);
        attemptRows.push({runId,number,jobIds:new Set(),attempt:{id,runStartedAt:null,status:null,jobs:null,readAt:new Date().toISOString(),previousEnd}});
        continue;
      }
      try {
        const response=await readers.jobs(pr.repo,runId,number,metadata.status === 'completed');
        const jobs=response.jobs.map(job => ({createdAt:job.created_at,startedAt:job.started_at,completedAt:job.completed_at,status:job.status}));
        const attempt:WorkflowAttempt={id,runStartedAt:metadata.runStartedAt,status:metadata.status,jobs,readAt:response.readAt,previousEnd};
        attemptRows.push({runId,number,attempt,jobIds:new Set(response.jobs.flatMap(job => job.id ? [job.id] : []))});
        const ended=jobs.flatMap(job => job.completedAt && timestamp(job.completedAt) >= timestamp(metadata.runStartedAt) ? [job.completedAt] : []).sort((a,b) => timestamp(a)-timestamp(b)).at(-1);
        if (metadata.status === 'completed' && ended) previousEnd=ended;
      } catch (error) {
        errors.push(`attempt ${id} jobs unreadable: ${String(error)}`);
        attemptRows.push({runId,number,jobIds:new Set(),attempt:{id,runStartedAt:metadata.runStartedAt,status:metadata.status,jobs:null,readAt:new Date().toISOString(),previousEnd}});
      }
    }
  }
  const matchedRerunKeys=new Set<string>();
  const pendingReruns:string[]=[];
  for (const [runId] of workflows) {
    const group=attemptRows.filter(row => row.runId === runId);
    const jobIds=new Set(group.flatMap(row => [...row.jobIds]));
    const relevant=reruns.filter(request => (!request.repo || request.repo === pr.repo) && (request.runId === runId || (request.jobId !== undefined && jobIds.has(request.jobId)))).sort((a,b) => timestamp(a.at)-timestamp(b.at));
    for (const request of relevant) matchedRerunKeys.add(rerunKey(request));
    let consumed=0;
    for (const row of group) {
      if (row.number < 2 || !row.attempt.runStartedAt) continue;
      const before=consumed;
      while (consumed < relevant.length && timestamp(relevant[consumed].at) <= timestamp(row.attempt.runStartedAt)) consumed++;
      if (consumed > before) row.attempt.rerunRequestedAt=iso(relevant[before].at);
    }
    for (const request of relevant.slice(consumed)) pendingReruns.push(iso(request.at));
  }
  if (attempts !== null) attempts.push(...attemptRows.map(row => row.attempt));
  const readAt=new Date().toISOString();
  const intervals=ciIntervals({pushedAt,nextPushAt:nextPushAt ? iso(nextPushAt) : null,clockEnd:iso(clockEnd),readAt,runs,statuses,statusUnknownFrom:status.unknownFrom,attempts,pendingReruns});
  return {intervals,errors,matchedRerunKeys:[...matchedRerunKeys]};
}
