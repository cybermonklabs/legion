import { mkdirSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { DispatchClient } from '../../packages/envoy-client/src/dispatch-http';
import { sessionConfigFile, sessionDispatchSettings } from '../../packages/envoy-client/src/session-settings';
import { readConfig } from './config';
import { acquireRunLock } from './lock';
import { account, type Facts, type Bucket } from './ledger/account';
import { outcome, type OutcomeAccount } from './ledger/outcome';
import { madeChange, turnsOf } from './ledger/turns';
import { isPhaseTask } from './ledger/phase-task';
import { classify, segments } from './ledger/toolclass';
import { population, projects, type IssueRef, type SessionRow } from './population';
import { changesFromEvents, readAsks, readEvents, readSteps, statusSpansFromEvents, type Step } from './read/dispatch';
import { GithubBudgetError, GithubReader, HeadHistoryIncompleteError, readHeads, readPrsBatch, readLinkedPrsBatch, applyTranscriptPushes, type PullRequest, type HeadRecord } from './read/github';
import { readSessionBatch, pushesFromTranscripts, pushEvidenceFromTranscripts } from './read/transcripts';
import { readWithRetry } from './read/retry';
import { resolveReturnCause } from './read/causes';
import { dependencyKeys, waitsFromEvents, type DependencyWait } from './read/waits';
import { readCiForHead, type CiReaders } from './read/ci-source';
import { rerunsFromCalls, rerunKey, type RerunRequest } from './read/reruns';
import { GithubRestClient } from './read/github-rest';
import { cachedStatusHistory } from './read/github-status';
import { cachedAttemptMetadata, cachedAttemptJobsWithReadAt } from './read/github-attempts';
import { requestContext } from './read/request-context';
import { ciIntervals, type CIInterval } from './read/settlement';
import { renderReading } from './reading';
import { openStore, type Store } from './store';

export function parseArguments(args: readonly string[]): {day:string;dryRun:boolean;issues?:string[]} {
  const dayIndex = args.indexOf('--day');
  const day = dayIndex < 0 ? (args.includes('--today') ? new Date().toISOString().slice(0,10) : '') : args[dayIndex+1] ?? '';
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || new Date(`${day}T00:00:00Z`).toISOString().slice(0,10) !== day) throw new Error('Pass --day YYYY-MM-DD or --today');
  const index=args.indexOf('--issues');
  if (index < 0) return {day,dryRun:args.includes('--dry-run')};
  const issues=[...new Set((args[index+1] ?? '').split(','))];
  if (!issues.length || issues.some(key => !/^[A-Z][A-Z0-9]*-\d+$/.test(key))) throw new Error('Pass comma-separated issue keys after --issues');
  return {day,dryRun:args.includes('--dry-run'),issues};
}

interface CachedPr {pr:PullRequest;heads:HeadRecord[] | null;headError?:string}
interface Prepared {issue:IssueRef;steps:Step[]}
interface Ask {issue:string;id:string;opened_at:string;answered_at:string | null;asked_of:string | null}
export function sessionsForSteps(key:string,sessions:readonly SessionRow[],steps:readonly Step[]):SessionRow[] {
  return sessions.filter(session => steps.some(step => step.session === session.session_id || (!step.session && session.title === `Legion ${step.role} · ${key}`)));
}

const ms = (value:string) => Date.parse(value.includes('T') ? value : value.replace(' ','T')+'Z');

export function orderBackfill<T extends {key:string;status:string;updatedAt:string | null;mergedAt:string | null;cached?:boolean;closedAt?:string | null}>(items:readonly T[],day:string):T[] {
  const end=Date.parse(`${day}T00:00:00Z`)+86_400_000;
  const start=end-7*86_400_000;
  const inWindow=(time:string | null | undefined) => !!time && ms(time) >= start && ms(time) < end;
  const rank=(item:T) => inWindow(item.mergedAt) ? 0 : item.status === 'done' && !item.cached && inWindow(item.closedAt) ? 1 : item.status !== 'done' ? 2 : 3;
  return [...items].sort((a,b) => rank(a)-rank(b) || (rank(a) === 2 ? (b.updatedAt ?? '').localeCompare(a.updatedAt ?? '') : 0) || a.key.localeCompare(b.key));
}

export async function processBatches<T,L,R>(items:readonly T[],size:number,lists:(batch:readonly T[]) => Promise<L>,heads:(value:L,batch:readonly T[]) => Promise<void>,record:(batch:readonly T[],value:L) => Promise<readonly R[]>):Promise<R[]> {
  if (!Number.isInteger(size) || size < 1) throw new Error('batch size must be positive');
  const result:R[]=[];
  for (let offset=0;offset<items.length;offset+=size) {
    const batch=items.slice(offset,offset+size);
    const value=await lists(batch);
    await heads(value,batch);
    result.push(...await record(batch,value));
  }
  return result;
}

export function batchCost(points:number,completed:number) {
  return {points,completed,pointsPerCompleted:completed ? points/completed : null};
}

export function discardOutsidePopulation(db:Store,day:string,issues:readonly string[]):void {
  if (!issues.length) throw new Error('cannot replace a reading with an empty population');
  const allowed=new Set(issues);
  db.transaction(() => {
    for (const table of ['accounts','issue_clocks','account_receipts','agent_classes','open_rework','slot_unknown','slot_call_evidence','dependency_waits','return_causes','source_failures']) {
      const rows=db.query<{issue:string},[string]>(`SELECT DISTINCT issue FROM ${table} WHERE day=?`).all(day);
      const remove=db.query(`DELETE FROM ${table} WHERE day=? AND issue=?`);
      for (const row of rows) if (!allowed.has(row.issue)) remove.run(day,row.issue);
    }
  })();
}

export function recordAccountReceipt(db:Store,day:string,issue:string,revision:string,runId:string,checksComplete:boolean):void {
  db.query('INSERT OR REPLACE INTO account_receipts(day,issue,revision,run_id,recorded_at,checks_complete) VALUES(?,?,?,?,?,?)').run(day,issue,revision,runId,new Date().toISOString(),checksComplete ? 1 : 0);
}

export function recordFailure(db:Store,day:string,issue:string,stage:string,reason:string,startedAt:string | null):void {
  db.transaction(() => {
    db.query('INSERT INTO source_failures(day,issue,stage,reason) VALUES(?,?,?,?)').run(day,issue,stage,reason);
    db.query('DELETE FROM accounts WHERE day=? AND issue=?').run(day,issue);
    for (const bucket of ['slot_wait','ci_wait','idle_wake','agent_work','person_wait','handoff_wait','unknown']) db.query('INSERT INTO accounts(day,issue,bucket,hours,rework_cause) VALUES(?,?,?,?,?)').run(day,issue,bucket,null,`${stage} not read`);
    db.query('DELETE FROM agent_classes WHERE day=? AND issue=?').run(day,issue);
    db.query('DELETE FROM open_rework WHERE day=? AND issue=?').run(day,issue);
    db.query('DELETE FROM return_causes WHERE day=? AND issue=?').run(day,issue);
    db.query('DELETE FROM slot_unknown WHERE day=? AND issue=?').run(day,issue);
    db.query('DELETE FROM dependency_waits WHERE day=? AND issue=?').run(day,issue);
    db.query('DELETE FROM slot_call_evidence WHERE day=? AND issue=?').run(day,issue);
    db.query('DELETE FROM account_receipts WHERE day=? AND issue=?').run(day,issue);
    db.query('DELETE FROM issue_clocks WHERE day=? AND issue=?').run(day,issue);
    db.query('INSERT INTO issue_clocks(day,issue,started_at,merged_at,hours,reason) VALUES(?,?,?,?,?,?)').run(day,issue,startedAt,null,null,`${stage} not read`);
  })();
}
export function countBudgetUnknown(db:Store,day:string,issues?:readonly string[]):number {
  if (issues?.length === 0) return 0;
  const restriction=issues ? ` AND issue IN (${issues.map(() => '?').join(',')})` : '';
  return db.query<{n:number},string[]>(`SELECT count(DISTINCT issue) AS n FROM accounts WHERE day=? AND hours IS NULL AND instr(coalesce(rework_cause,''),'GitHub budget')>0${restriction}`).get(day,...(issues ?? []))?.n ?? 0;
}


async function command(args:string[], stdin?:string): Promise<string> {
  const proc = Bun.spawn(args,{stdin:stdin === undefined ? 'ignore' : 'pipe',stdout:'pipe',stderr:'pipe'});
  if (stdin !== undefined && proc.stdin && typeof proc.stdin !== 'number') { proc.stdin.write(stdin); proc.stdin.end(); }
  const [out,err,code] = await Promise.all([new Response(proc.stdout).text(),new Response(proc.stderr).text(),proc.exited]);
  if (code !== 0) throw new Error(`${args[0]} exited ${code}: ${err}`);
  return out;
}

async function parallelMap<T,R>(items:readonly T[],limit:number,fn:(item:T) => Promise<R>):Promise<R[]> {
  const result:R[] = new Array(items.length);
  let next=0;
  await Promise.all(Array.from({length:Math.min(limit,items.length)},async () => {
    while (next < items.length) { const index=next++; result[index]=await fn(items[index]); }
  }));
  return result;
}

function toStep(step:Step): Facts['steps'][number] {
  if (typeof step.started_at !== 'string') throw new Error(`step ${step.id} has no start time`);
  return {id:step.id,role:step.role,session:typeof step.session === 'string' ? step.session : '',started_at:step.started_at,ended_at:typeof step.ended_at === 'string' ? step.ended_at : null,returned_to:typeof step.returned_to === 'number' ? step.returned_to : null,result:typeof step.result === 'string' ? step.result : null};
}

function cachedPrs(db:Store,issue:string):CachedPr[] {
  const rows = db.query<{facts:string},[string]>('SELECT facts FROM pr_cache WHERE issue=? ORDER BY number').all(issue);
  return rows.map(row => {
    const entry=JSON.parse(row.facts) as CachedPr;
    if (entry.pr.state === 'OPEN' || entry.heads?.some(head => !head.push_kind || !Array.isArray(head.suites) || head.latestStatusContexts === undefined || head.suites.some(suite => suite.runs === null || suite.runs.some(run => run.status !== 'COMPLETED')))) entry.heads=null;
    return entry;
  });
}

export async function pullRequests(db:Store,reader:Pick<GithubReader,'graphql'>,prepared:readonly Prepared[]) {
  const values = new Map<string,CachedPr[] | null>();
  const errors = new Map<string,string>();
  const repositories = new Map<string,Prepared[]>();
  const failure = (key:string,error:unknown) => {
    values.set(key,null);
    errors.set(key,error instanceof GithubBudgetError ? 'pull requests not read (GitHub budget)' : `pull request read failed: ${String(error)}`);
    db.query('UPDATE pr_read_state SET complete=0 WHERE issue=?').run(key);
  };
  for (const item of prepared) {
    const state = db.query<{complete:number},[string]>('SELECT complete FROM pr_read_state WHERE issue=?').get(item.issue.key);
    if (state?.complete && item.issue.status === 'done') { values.set(item.issue.key,cachedPrs(db,item.issue.key)); continue; }
    if (!item.issue.repo) { failure(item.issue.key,'no issue repository'); continue; }
    const list = repositories.get(item.issue.repo) ?? [];
    list.push(item); repositories.set(item.issue.repo,list);
  }
  for (const [repo,items] of repositories) for (let offset=0;offset<items.length;offset+=25) {
    const batch=items.slice(offset,offset+25);
    try {
      const found = await readPrsBatch(reader,repo,batch.map(item => ({key:item.issue.key,numbers:item.issue.linkedPrs.filter(link => link.repo === repo).map(link => link.number)})));
      for (const item of batch) {
        const old = new Map(cachedPrs(db,item.issue.key).map(row => [`${row.pr.repo}#${row.pr.number}`,row]));
        const next:CachedPr[] = (found.get(item.issue.key) ?? []).map(pr => {
          const previous=old.get(`${pr.repo}#${pr.number}`);
          const unchanged=previous && (previous.pr.state === 'CLOSED' || previous.pr.state === 'MERGED' || (pr.updatedAt && pr.updatedAt === previous.pr.updatedAt));
          return {pr,heads:unchanged ? previous.heads : null,headError:unchanged ? previous.headError : undefined};
        });
        for (const link of item.issue.linkedPrs.filter(link => link.repo !== repo)) {
          const previous=old.get(`${link.repo}#${link.number}`);
          if (previous && (previous.pr.state === 'CLOSED' || previous.pr.state === 'MERGED')) next.push(previous);
        }
        values.set(item.issue.key,next);
      }
    } catch (error) { for (const item of batch) failure(item.issue.key,error); }
  }
  const external=new Map<string,{key:string;number:number}[]>();
  for (const item of prepared) {
    const current=values.get(item.issue.key);
    if (!current) continue;
    for (const link of item.issue.linkedPrs) {
      if (link.repo === item.issue.repo || current.some(entry => entry.pr.repo === link.repo && entry.pr.number === link.number)) continue;
      const list=external.get(link.repo) ?? [];
      list.push({key:item.issue.key,number:link.number}); external.set(link.repo,list);
    }
  }
  for (const [repo,links] of external) for (let offset=0;offset<links.length;offset+=25) {
    const batch=links.slice(offset,offset+25);
    try {
      const found=await readLinkedPrsBatch(reader,repo,batch);
      for (const [key,prs] of found) {
        const current=values.get(key);
        if (!current) continue;
        const old=new Map(cachedPrs(db,key).map(entry => [`${entry.pr.repo}#${entry.pr.number}`,entry]));
        for (const pr of prs) {
          const previous=old.get(`${pr.repo}#${pr.number}`);
          const unchanged=previous && (previous.pr.state === 'CLOSED' || previous.pr.state === 'MERGED' || (pr.updatedAt && pr.updatedAt === previous.pr.updatedAt));
          current.push({pr,heads:unchanged ? previous.heads : null,headError:unchanged ? previous.headError : undefined});
        }
      }
    } catch (error) { for (const item of batch) failure(item.key,error); }
  }
  for (const [key,entries] of values) if (entries) db.transaction(() => {
    db.query('DELETE FROM pr_cache WHERE issue=?').run(key);
    for (const entry of entries) db.query('INSERT INTO pr_cache(issue,repo,number,updated_at,state,facts) VALUES(?,?,?,?,?,?)').run(key,entry.pr.repo,entry.pr.number,entry.pr.updatedAt ?? null,entry.pr.state ?? null,JSON.stringify(entry));
    db.query('INSERT OR REPLACE INTO pr_read_state(issue,complete,read_at) VALUES(?,?,?)').run(key,1,new Date().toISOString());
  })();
  return {values,errors};
}

export async function populateHeads(db:Store,reader:Pick<GithubReader,'graphql'>,prepared:readonly Prepared[],prs:Map<string,CachedPr[] | null>,readPushes?:(item:Prepared) => Promise<{pushes:{sha:string;at:string}[];unresolved:number}>):Promise<void> {
  const evidence=new Map<string,Promise<{pushes:{sha:string;at:string}[];unresolved:number}>>();
  const getPushes=readPushes ?? (async (item:Prepared) => {
    const first=item.steps.filter(step => step.role === 'implementer' && typeof step.started_at === 'string').sort((a,b) => ms(String(a.started_at))-ms(String(b.started_at)))[0];
    if (!first || typeof first.started_at !== 'string') throw new Error('implementer step missing for push recovery');
    const firstAt=first.started_at;
    const sessions=sessionsForSteps(item.issue.key,item.issue.sessions,item.steps);
    if (!sessions.length) throw new Error('worker sessions missing for push recovery');
    const batch=await readWithRetry(db,'push transcripts',() => readSessionBatch(sessions.map(session => session.session_id),new Date(firstAt)));
    if (sessions.some(session => !batch.has(session.session_id))) throw new Error('transcript rows missing for push recovery');
    const results=[...batch.values()].map(data => pushEvidenceFromTranscripts(item.issue.key,data.calls,data.messages));
    return {pushes:results.flatMap(result => result.pushes),unresolved:results.reduce((sum,result) => sum+result.unresolved,0)};
  });
  for (const item of prepared) {
    const entries=prs.get(item.issue.key);
    if (!entries) continue;
    for (const entry of entries) {
      const parent=requestContext.getStore();
      const read=(pushes:readonly {sha:string;at:string}[],unresolved:number) => parent
        ? requestContext.run({...parent,issue:item.issue.key},() => readHeads(reader,entry.pr,pushes,db,unresolved))
        : readHeads(reader,entry.pr,pushes,db,unresolved);
      if (entry.heads !== null) continue;
      try {
        try { entry.heads=await read([],0); }
        catch (error) {
          if (!(error instanceof HeadHistoryIncompleteError)) throw error;
          let pending=evidence.get(item.issue.key);
          if (!pending) { pending=getPushes(item); evidence.set(item.issue.key,pending); }
          const recovered=await pending;
          entry.heads=await read(recovered.pushes,recovered.unresolved);
        }
        delete entry.headError;
        db.query('UPDATE pr_cache SET facts=? WHERE issue=? AND repo=? AND number=?').run(JSON.stringify(entry),item.issue.key,entry.pr.repo,entry.pr.number);
      } catch (error) {
        entry.headError=error instanceof GithubBudgetError ? 'checks not read (GitHub budget)' : `checks not read: ${String(error)}`;
        db.query('UPDATE pr_cache SET facts=? WHERE issue=? AND repo=? AND number=?').run(JSON.stringify(entry),item.issue.key,entry.pr.repo,entry.pr.number);
        if (!(error instanceof GithubBudgetError)) console.error(`check read failed: ${String(error)}`);
      }
    }
  }
}

export async function computeIssueCi(entries:CachedPr[],pushes:readonly {sha:string;at:string}[],reruns:readonly RerunRequest[],clockStart:string,clockEnd:string,live:boolean,readers:CiReaders) {
  const all=applyTranscriptPushes(entries.flatMap(entry => entry.heads ?? []),pushes);
  let offset=0;
  const heads:(HeadRecord & {ciIntervals:CIInterval[]})[]=[];
  const errors:string[]=[];
  const repos=new Set(entries.map(entry => entry.pr.repo));
  const unmatched=new Map(reruns.filter(request => (!request.repo || repos.has(request.repo)) && ms(request.at) >= ms(clockStart) && ms(request.at) < ms(clockEnd)).map(request => [rerunKey(request),request]));
  for (const entry of entries) {
    if (!entry.heads) { errors.push(entry.headError ?? 'head source unreadable'); continue; }
    const firstHead=heads.length;
    const source=all.slice(offset,offset+entry.heads.length); offset+=entry.heads.length;
    const timed=source.filter(head => head.pushed_at !== null).sort((a,b) => ms(a.pushed_at!)-ms(b.pushed_at!));
    const untimed=source.filter(head => head.pushed_at === null && (head.sha === entry.pr.headRefOid || head.suites === null || head.suites.some(suite => suite.runs === null || suite.runs.length > 0) || head.latestStatusContexts === null || head.latestStatusContexts.length > 0));
    for (const head of untimed) {
      const interval:CIInterval={from:new Date(ms(clockStart)).toISOString(),to:new Date(ms(clockEnd)).toISOString(),state:'unknown',reason:'head push time unknown'};
      heads.push({...head,ciIntervals:[interval]}); errors.push('head push time unknown');
    }
    for (let index=0;index<timed.length;index++) {
      const head=timed[index],next=timed[index+1]?.pushed_at ?? null;
      const current=entry.pr.state === 'OPEN' && entry.pr.headRefOid === head.sha;
      if (entry.pr.state === 'OPEN' && !entry.pr.headRefOid) {
        heads.push({...head,ciIntervals:[{from:new Date(ms(clockStart)).toISOString(),to:new Date(ms(clockEnd)).toISOString(),state:'unknown',reason:'current head unknown'}]});
        errors.push('current head unknown'); continue;
      }
      const result=await readCiForHead(entry.pr,head,next,clockEnd,live && current,reruns,readers,clockStart);
      heads.push({...head,ciIntervals:result.intervals});
      errors.push(...result.errors);
      for (const key of result.matchedRerunKeys) unmatched.delete(key);
    }
    entry.heads=heads.slice(firstHead);
  }
  if (unmatched.size) {
    const intervals=ciIntervals({pushedAt:new Date(ms(clockStart)).toISOString(),nextPushAt:null,clockEnd:new Date(ms(clockEnd)).toISOString(),readAt:new Date().toISOString(),runs:[],statuses:[],attempts:[],pendingReruns:[...unmatched.values()].map(request => new Date(ms(request.at)).toISOString())});
    if (intervals.length) {
      const synthetic:HeadRecord={sha:'',pushed_at:clockStart,push_kind:'unknown',checks_started_at:null,suites:[],latestStatusContexts:[]};
      heads.push({...synthetic,ciIntervals:intervals});
      errors.push('rerun could not be associated with a workflow');
    }
  }
  return {heads,errors,complete:errors.length === 0};
}

async function recordIssue(db:Store,item:Prepared,prs:CachedPr[] | null,prsReason:string | undefined,day:string,at:Date,receipt:{revision:string;runId:string},client:() => DispatchClient,ciReaders:CiReaders):Promise<OutcomeAccount> {
  const {issue} = item;
  const steps=item.steps.map(toStep);
  const first = steps.filter(step => step.role === 'implementer').sort((a,b) => ms(a.started_at)-ms(b.started_at))[0];
  if (!first) throw new Error('issue has no implementer step');
  const relevantSteps=item.steps.filter(step => typeof step.ended_at !== 'string' || ms(step.ended_at) >= ms(first.started_at));
  const sessions=sessionsForSteps(issue.key,issue.sessions,relevantSteps);
  if (!sessions.length) throw new Error('no worker sessions found');
  const [events,asks,batch] = await Promise.all([
    readWithRetry(db,'events',() => readEvents(client(),issue.key)),readWithRetry(db,'asks',() => readAsks(issue.key)),
    readWithRetry(db,'transcripts',() => readSessionBatch(sessions.map(session => session.session_id),new Date(first.started_at))),
  ]);
  if (sessions.some(session => !batch.has(session.session_id))) throw new Error('transcript store returned no rows for a worker session');
  const transcripts=sessions.map(session => ({session,...(batch.get(session.session_id) ?? {messages:[],calls:[]})}));
  const spans=statusSpansFromEvents(issue.key,events);
  let waits:DependencyWait[] | null=null;
  let waitsReason:string | undefined;
  try {
    if (issue.children === null) throw new Error('current child links unavailable');
    const keys=dependencyKeys(events,issue.children);
    const histories=await parallelMap(keys,4,async key => ({key,events:await readWithRetry(db,'dependency events',() => readEvents(client(),key))}));
    waits=waitsFromEvents(issue.key,events,histories,issue.children);
  } catch (error) { waitsReason=`dependency history unavailable: ${String(error)}`; }
  const readReport=async (id:string):Promise<string | null> => {
    const handoff=events.some(event => event.type === 'handoff.recorded' && event.payload?.handoff_id === id);
    const path=handoff ? `/api/v1/handoffs/${encodeURIComponent(id)}` : `/api/v1/artifacts/${encodeURIComponent(id)}/text`;
    try {
      const result=JSON.parse(await readWithRetry(db,'return report',() => command(['dispatch','api','--path',path]))) as {body?:unknown;markdown?:unknown;issue_key?:unknown};
      if (handoff && result.issue_key !== issue.key) throw new Error('handoff belongs to a different issue');
      const body=handoff ? result.body : result.markdown;
      return typeof body === 'string' ? body : null;
    } catch (error) {
      if (/HANDOFF_NOT_FOUND|ARTIFACT_NOT_FOUND|404/.test(String(error))) return null;
      throw error;
    }
  };
  const returnCauses=await parallelMap(steps.filter(step => step.returned_to !== null),4,async step => {
    const raw=item.steps.find(row => row.id === step.id);
    const cause=await resolveReturnCause({role:step.role,session:step.session,started_at:step.started_at,ended_at:step.ended_at,report:typeof raw?.report === 'string' ? raw.report : null},events,readReport);
    step.cause=cause.cause;
    return {step:step.id,...cause};
  });
  const reports=item.steps.flatMap(step => typeof step.report === 'string' ? [step.report] : []);
  const changes=changesFromEvents(issue.key,events,sessions.map(session => session.session_id),reports).map(change => ({at:change.at,kind:change.kind,session:change.kind === 'artifact.version' ? null : change.actor}));
  const pushes=transcripts.flatMap(transcript => pushesFromTranscripts(issue.key,transcript.calls,transcript.messages));
  const reruns=transcripts.flatMap(transcript => rerunsFromCalls(transcript.calls));
  const merged=prs?.flatMap(entry => entry.pr.mergedAt ? [entry.pr.mergedAt] : []).sort((a,b) => ms(a)-ms(b)).at(-1) ?? null;
  const clockEnd=new Date(Math.min(at.getTime(),merged ? ms(merged) : at.getTime())).toISOString();
  const live=merged === null && Date.parse(`${day}T00:00:00Z`)+86_400_000 > Date.now();
  const ci=prs ? await computeIssueCi(prs,pushes,reruns,first.started_at,clockEnd,live,ciReaders) : null;
  const recordedHeads=ci?.heads ?? [];
  const heads=prs && prs.every(entry => entry.heads !== null) ? recordedHeads : null;
  const turns=transcripts.flatMap(transcript => turnsOf(transcript.messages,transcript.calls,changes));
  const classified=turns.map(turn => {
    const phaseTaskRole=['planner','implementer','tester','reviewer'].find(role => isPhaseTask(turn.inputRole ?? '',turn.inputText,issue.key,role));
    return {...turn,...madeChange(turn,changes,recordedHeads),phaseTaskRole,phaseTask:phaseTaskRole !== undefined};
  });
  const facts:Facts = {steps,statuses:spans,turns:classified.map(turn => ({session:turn.session,started_at:turn.started_at,ended_at:turn.ended_at,made:turn.made,phaseTask:turn.phaseTask,phaseTaskRole:turn.phaseTaskRole,calls:turn.calls.flatMap(call => call.started_at && call.ended_at ? [{started_at:call.started_at,ended_at:call.ended_at,class:call.command ? classify(call.command) : 'other' as const}] : [])})),sessions:issue.sessions.map(session => ({id:session.session_id,title:session.title})),heads,asks,slots:null,waits,waitsReason,awaitingChildren:[],prs:prs?.map(entry => ({merged_at:entry.pr.mergedAt,closed_at:entry.pr.closedAt})) ?? null};
  facts.prsReason=prsReason;
  const checkErrors=[...new Set([...(prs ?? []).flatMap(entry => entry.headError ? [entry.headError] : []),...(ci?.errors ?? [])])];
  if (checkErrors.length) facts.headsReason=checkErrors.join('; ');
  const calculated=account(issue.key,facts,at);
  const reason=calculated.unknownReasons.join('; ') || null;
  db.transaction(() => {
    db.query('INSERT OR REPLACE INTO issues(key,project,repo,status,parent,root) VALUES(?,?,?,?,?,?)').run(issue.key,issue.project,issue.repo,issue.status,issue.parent,issue.root);
    for (const table of ['steps','status_spans','asks','prs','heads','turns']) db.query(`DELETE FROM ${table} WHERE issue=?`).run(issue.key);
    for (const step of item.steps) db.query('INSERT INTO steps(issue,id,task,step,role,session,started_at,ended_at,result,returned_to,start_commit,end_commit) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)').run(issue.key,step.id,step.task,step.step,step.role,typeof step.session === 'string' ? step.session : null,typeof step.started_at === 'string' ? step.started_at : null,typeof step.ended_at === 'string' ? step.ended_at : null,typeof step.result === 'string' ? step.result : null,step.returned_to,typeof step.start_commit === 'string' ? step.start_commit : null,typeof step.end_commit === 'string' ? step.end_commit : null);
    for (const span of spans) db.query('INSERT INTO status_spans(issue,status,"from","to") VALUES(?,?,?,?)').run(issue.key,span.status,span.from,span.to);
    for (const ask of asks as Ask[]) db.query('INSERT INTO asks(issue,id,opened_at,answered_at,asked_of) VALUES(?,?,?,?,?)').run(issue.key,ask.id,ask.opened_at,ask.answered_at,ask.asked_of);
    for (const entry of prs ?? []) {
      db.query('UPDATE pr_cache SET facts=? WHERE issue=? AND repo=? AND number=?').run(JSON.stringify(entry),issue.key,entry.pr.repo,entry.pr.number);
      const pr=entry.pr;
      db.query('INSERT INTO prs(issue,repo,number,opened_at,merged_at,closed_at,head_ref) VALUES(?,?,?,?,?,?,?)').run(issue.key,pr.repo,pr.number,pr.openedAt,pr.mergedAt,pr.closedAt,pr.headRefName);
      for (const head of entry.heads ?? []) db.query('INSERT INTO heads(issue,repo,pr,sha,pushed_at,push_kind,checks_started_at,ci_intervals,ci_sources) VALUES(?,?,?,?,?,?,?,?,?)').run(issue.key,pr.repo,pr.number,head.sha,head.pushed_at,head.push_kind,head.checks_started_at,JSON.stringify(head.ciIntervals ?? null),JSON.stringify({suites:head.suites,latestStatusContexts:head.latestStatusContexts}));
    }
    for (const turn of classified) db.query('INSERT INTO turns(issue,session,role,started_at,ended_at,calls,made_change,change_kinds,input_role,gated_start) VALUES(?,?,?,?,?,?,?,?,?,?)').run(issue.key,turn.session,issue.sessions.find(session => session.session_id === turn.session)?.title?.match(/^Legion ([^ ]+) · /)?.[1] ?? '',turn.started_at,turn.ended_at,JSON.stringify(turn.calls.map(call => call.call_id)),turn.made ? 1 : 0,JSON.stringify(turn.kinds),turn.inputRole ?? null,turn.phaseTask ? 1 : 0);
    for (const transcript of transcripts) {
      db.query('DELETE FROM calls WHERE session=?').run(transcript.session.session_id);
      for (const call of transcript.calls) db.query('INSERT INTO calls(session,call_id,started_at,duration_s,tool,class,segments,exit_code,error_sig) VALUES(?,?,?,?,?,?,?,?,?)').run(call.session_id,call.call_id,call.started_at,call.duration_s,call.tool,call.command ? classify(call.command) : 'other',JSON.stringify(call.command ? segments(call.command) : []),call.exit_code,call.error_sig);
    }
    db.query('DELETE FROM accounts WHERE day=? AND issue=?').run(day,issue.key);
    for (const [bucket,hours] of Object.entries(calculated.buckets)) {
      const tagged=calculated.reworkByBucket[bucket as Bucket];
      db.query('INSERT INTO accounts(day,issue,bucket,hours,rework_hours,rework_cause) VALUES(?,?,?,?,?,?)').run(day,issue.key,bucket,typeof hours === 'number' ? hours : null,typeof tagged === 'number' ? tagged : null,[...calculated.reworkCauses,...(typeof hours === 'string' ? calculated.unknownReasons : [])].join('; ') || null);
    }
    db.query('DELETE FROM agent_classes WHERE day=? AND issue=?').run(day,issue.key);
    for (const [kind,hours] of Object.entries(calculated.agentClasses)) db.query('INSERT INTO agent_classes(day,issue,class,hours) VALUES(?,?,?,?)').run(day,issue.key,kind,typeof hours === 'number' ? hours : null);
    db.query('DELETE FROM open_rework WHERE day=? AND issue=?').run(day,issue.key);
    for (const interval of calculated.reworkOpen) db.query('INSERT INTO open_rework(day,issue,since,role) VALUES(?,?,?,?)').run(day,issue.key,interval.since,interval.role);
    db.query('DELETE FROM return_causes WHERE day=? AND issue=?').run(day,issue.key);
    for (const cause of returnCauses) db.query('INSERT INTO return_causes(day,issue,step,cause,source) VALUES(?,?,?,?,?)').run(day,issue.key,cause.step,cause.cause,cause.source);
    db.query('DELETE FROM dependency_waits WHERE day=? AND issue=?').run(day,issue.key);
    for (const wait of waits ?? []) db.query('INSERT INTO dependency_waits(day,issue,"from","to",reason) VALUES(?,?,?,?,?)').run(day,issue.key,wait.from,wait.to,wait.reason);
    db.query('DELETE FROM slot_unknown WHERE day=? AND issue=?').run(day,issue.key);
    for (const interval of calculated.slotUnknownSpans) db.query('INSERT INTO slot_unknown(day,issue,"from","to",idle_wake) VALUES(?,?,?,?,?)').run(day,issue.key,interval.from,interval.to,interval.idleWake ? 1 : 0);
    db.query('DELETE FROM slot_call_evidence WHERE day=? AND issue=?').run(day,issue.key);
    const recordedCalls=new Set<string>();
    for (const turn of classified) for (const call of turn.calls) {
      if (!call.started_at || !call.ended_at || !call.command || recordedCalls.has(call.call_id)) continue;
      const kind=classify(call.command);
      if (kind !== 'remote_wait' && kind !== 'git_merge') continue;
      if (!calculated.slotUnknownSpans.some(span => ms(call.started_at!) < ms(span.to) && ms(call.ended_at!) > ms(span.from))) continue;
      db.query('INSERT INTO slot_call_evidence(day,issue,call_id,"from","to",class) VALUES(?,?,?,?,?,?)').run(day,issue.key,call.call_id,call.started_at,call.ended_at,kind);
      recordedCalls.add(call.call_id);
    }
    db.query('DELETE FROM source_failures WHERE day=? AND issue=? AND stage=?').run(day,issue.key,'dependencies');
    if (waitsReason) db.query('INSERT INTO source_failures(day,issue,stage,reason) VALUES(?,?,?,?)').run(day,issue.key,'dependencies',waitsReason);
    db.query('DELETE FROM source_failures WHERE day=? AND issue=? AND stage=?').run(day,issue.key,'CI');
    if (checkErrors.length) db.query('INSERT INTO source_failures(day,issue,stage,reason) VALUES(?,?,?,?)').run(day,issue.key,'CI',checkErrors.join('; '));
    db.query('DELETE FROM issue_clocks WHERE day=? AND issue=?').run(day,issue.key);
    db.query('INSERT INTO issue_clocks(day,issue,started_at,merged_at,hours,reason) VALUES(?,?,?,?,?,?)').run(day,issue.key,first.started_at,merged,typeof calculated.clock === 'number' ? calculated.clock : null,reason);
    recordAccountReceipt(db,day,issue.key,receipt.revision,receipt.runId,prs !== null && heads !== null && ci?.complete === true);
  })();
  return {project:issue.project,issue:issue.key,started_at:first.started_at,merged_at:merged,clock:calculated.clock,admission_to_production:null,unknownReason:reason ?? undefined};
}

function recordOutcomes(db:Store,day:string,projectKeys:readonly string[],accounts:readonly OutcomeAccount[]):void {
  const end=Date.parse(`${day}T00:00:00Z`)+86_400_000;
  const start=end-7*86_400_000;
  db.transaction(() => {
    db.query('DELETE FROM outcome WHERE day=?').run(day);
    db.query('DELETE FROM outcome_members WHERE day=?').run(day);
    for (const project of projectKeys) for (const row of outcome(project,accounts,day)) {
      db.query('INSERT INTO outcome(day,project,cohort,n,median_h,p90_h,adm_prod_median_h,adm_prod_p90_h) VALUES(?,?,?,?,?,?,?,?)').run(day,project,row.cohort,row.n,typeof row.median_h === 'number' ? row.median_h : null,typeof row.p90_h === 'number' ? row.p90_h : null,typeof row.adm_prod_median_h === 'number' ? row.adm_prod_median_h : null,typeof row.adm_prod_p90_h === 'number' ? row.adm_prod_p90_h : null);
      for (const item of accounts.filter(item => item.project === project && (ms(item.started_at) >= start) === (row.cohort === 'started_in_window') && ms(item.started_at) < end)) {
        const included=item.clock !== 'unknown' && item.merged_at !== null && ms(item.merged_at) >= start && ms(item.merged_at) < end;
        if (included || item.clock === 'unknown') db.query('INSERT INTO outcome_members(day,project,cohort,issue,included,reason) VALUES(?,?,?,?,?,?)').run(day,project,row.cohort,item.issue,included ? 1 : 0,included ? null : item.unknownReason ?? 'unknown');
      }
    }
  })();
}

async function main():Promise<void> {
  const options=parseArguments(Bun.argv.slice(2));
  const lock=acquireRunLock();
  const db=openStore();
  const runId=crypto.randomUUID();
  let completed=false;
  try {
    const root=join(import.meta.dir,'../..');
    const head=(await command(['git','-C',root,'rev-parse','HEAD'])).trim();
    const dirty=(await command(['git','-C',root,'status','--porcelain','--','scripts/superv'])).trim().length > 0;
    const revision=`${head}${dirty ? '+dirty' : ''}`;
    const runStarted=new Date().toISOString();
    db.query('INSERT INTO runs(id,kind,started_at,ok,note) VALUES(?,?,?,?,?)').run(runId,'ledger_run',runStarted,0,JSON.stringify({day:options.day,revision,dryRun:options.dryRun,issues:options.issues ?? null}));
    const config=await readConfig();
    const resolution=await sessionDispatchSettings(sessionConfigFile('command',process.env),process.env,{cwd:process.cwd()});
    const dispatch=resolution.dispatch;
    if (!dispatch.enabled) throw new Error(`Dispatch is not configured: ${dispatch.error ?? dispatch.notice}`);
    const until=Math.min(Date.now(),Date.parse(`${options.day}T00:00:00Z`)+86_400_000);
    const since=new Date(Date.parse(`${options.day}T00:00:00Z`)-6*86_400_000);
    const retry = <T>(source:string,read:() => Promise<T>) => readWithRetry(db,source,read);
    const projectKeys=await projects(retry);
    const issues=await population(since,options.issues,retry);
    if (!options.issues) discardOutsidePopulation(db,options.day,issues.map(issue => issue.key));
    db.transaction(() => {
      if (options.issues) for (const key of options.issues) db.query('DELETE FROM source_failures WHERE day=? AND issue=?').run(options.day,key);
      else db.query('DELETE FROM source_failures WHERE day=?').run(options.day);
      for (const issue of issues) db.query('INSERT OR REPLACE INTO issues(key,project,repo,status,parent,root) VALUES(?,?,?,?,?,?)').run(issue.key,issue.project,issue.repo,issue.status,issue.parent,issue.root);
    })();
    const gathered=await parallelMap(issues,8,async issue => {
      try { return {issue,steps:await readWithRetry(db,'steps',() => readSteps(issue.key))}; }
      catch (error) {
        recordFailure(db,options.day,issue.key,'steps',String(error).slice(0,500),null);
        return {issue,steps:[]};
      }
    });
    if (options.issues) for (const item of gathered) {
      if (!item.steps.some(step => step.role === 'implementer' && typeof step.started_at === 'string' && ms(step.started_at) < until)) {
        const already=db.query<{n:number},[string,string]>('SELECT count(*) AS n FROM source_failures WHERE day=? AND issue=?').get(options.day,item.issue.key)?.n ?? 0;
        if (!already) recordFailure(db,options.day,item.issue.key,'steps','no implementer step before the reading cutoff',null);
      }
    }
    const prepared=gathered.filter(item => item.steps.some(step => step.role === 'implementer' && typeof step.started_at === 'string' && ms(step.started_at) < until));
    const reader=new GithubReader(db);
    const rest=new GithubRestClient(db);
    const execute=(path:string,repo:string) => rest.request(path,repo);
    const ciReaders:CiReaders={
      status:(repo,sha,refresh,latest,through) => cachedStatusHistory(db,repo,sha,refresh,execute,latest,through),
      metadata:(repo,runId,attempt) => cachedAttemptMetadata(db,repo,runId,attempt,execute),
      jobs:(repo,runId,attempt,finished) => cachedAttemptJobsWithReadAt(db,repo,runId,attempt,execute,finished),
    };
    const ordered=orderBackfill(prepared.map(item => {
      const cached=db.query<{complete:number},[string]>('SELECT complete FROM pr_read_state WHERE issue=?').get(item.issue.key)?.complete === 1;
      const mergedAt=cachedPrs(db,item.issue.key).flatMap(entry => entry.pr.mergedAt ? [entry.pr.mergedAt] : []).sort().at(-1) ?? null;
      return {...item,key:item.issue.key,status:item.issue.status,updatedAt:item.issue.updatedAt,closedAt:item.issue.closedAt,mergedAt,cached};
    }),options.day);
    const actualPoints=db.query<{n:number},[]>("SELECT coalesce(sum(cast(note AS REAL)),0) AS n FROM runs WHERE kind LIKE 'github:%' AND ok=1");
    let batchStart=0,batchAt='';
    const accounts:OutcomeAccount[]=await processBatches(ordered,25,
      batch => { batchAt=new Date().toISOString(); batchStart=actualPoints.get()?.n ?? 0; return requestContext.run({runId},() => pullRequests(db,reader,batch)); },
      (prs,batch) => requestContext.run({runId},() => populateHeads(db,reader,batch,prs.values)),
      async (batch,prs) => {
        const result=await parallelMap(batch,4,async item => {
          try { return await requestContext.run({runId,issue:item.issue.key},() => recordIssue(db,item,prs.values.get(item.issue.key) ?? null,prs.errors.get(item.issue.key),options.day,new Date(until),{revision,runId},() => new DispatchClient(dispatch.url,dispatch.credential),ciReaders)); }
          catch (error) {
            const first=item.steps.find(step => step.role === 'implementer' && typeof step.started_at === 'string');
            recordFailure(db,options.day,item.issue.key,'records',String(error).slice(0,500),typeof first?.started_at === 'string' ? first.started_at : null);
            return {project:item.issue.project,issue:item.issue.key,started_at:String(first?.started_at),merged_at:null,clock:'unknown' as const,admission_to_production:null,unknownReason:'records not read'};
          }
        });
        const completed=batch.filter(item => db.query<{checks_complete:number},[string,string,string]>('SELECT checks_complete FROM account_receipts WHERE day=? AND issue=? AND run_id=?').get(options.day,item.issue.key,runId)?.checks_complete === 1).length;
        const cost=batchCost((actualPoints.get()?.n ?? 0)-batchStart,completed);
        db.query('INSERT INTO runs(id,kind,started_at,ended_at,ok,note) VALUES(?,?,?,?,?,?)').run(crypto.randomUUID(),'github_batch',batchAt,new Date().toISOString(),1,JSON.stringify({...cost,issues:batch.length}));
        console.log(`GitHub batch ${JSON.stringify(cost)}`);
        return result;
      });
    if (options.issues) {
      console.log(`run: ${runId}; revision: ${revision}; issues: ${accounts.length}; GitHub unknown: ${countBudgetUnknown(db,options.day,options.issues)}`);
      completed=true;
      return;
    }
    recordOutcomes(db,options.day,projectKeys,accounts);
    const dir=join(homedir(),'.local/state/superv'); mkdirSync(dir,{recursive:true});
    const path=join(dir,`ledger-reading-${options.day}.md`);
    const reading=renderReading(db,options.day,projectKeys);
    await Bun.write(path,reading);
    console.log(`run: ${runId}; revision: ${revision}; reading: ${path}; issues: ${accounts.length}; GitHub unknown: ${countBudgetUnknown(db,options.day)}`);
    if (options.dryRun) { completed=true; return; }
    const issue=JSON.parse(await command(['dispatch','api','--path',`/api/v1/issues/${config.readingIssue}`])) as {artifacts?:{name:string;versions:{token?:string}[]}[]};
    const artifact=issue.artifacts?.find(item => item.name === 'ledger-reading.md');
    const token=artifact?.versions.at(-1)?.token;
    const args=['dispatch','artifact','--issue',config.readingIssue,'--name','ledger-reading.md','--path',path,'--summary',`reading ${options.day}`];
    if (artifact) { if (!token) throw new Error('Existing reading has no version token'); args.push('--force','--precondition-json',JSON.stringify({document:token})); }
    const uploaded=await command(args);
    console.log(uploaded);
    const message=`${options.day}: ledger-reading.md is ready on ${config.readingIssue}.`;
    if (message.length > 600) throw new Error('wake exceeds 600 characters');
    await command([join(homedir(),'.dotfiles/scripts/envoy'),'send','--source','envoy','--message-file','-',`notifications.role.${config.wakeRole}`],message);
    completed=true;
  } finally {
    db.query('UPDATE runs SET ended_at=?,ok=? WHERE id=?').run(new Date().toISOString(),completed ? 1 : 0,runId);
    db.close(); lock.close();
  }
}

if (import.meta.main) await main();
