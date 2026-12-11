import type { Store } from '../store';
import type { StatusExecutor } from './github-status';

export interface AttemptJob {
  created_at:string;
  started_at:string | null;
  completed_at:string | null;
  status:'queued' | 'in_progress' | 'completed' | 'waiting' | 'requested' | 'pending';
}

const timestamp=(value:unknown):value is string => typeof value === 'string' && Number.isFinite(Date.parse(value));

export async function readAttemptJobs(repo:string,runId:string | number,attempt:number,execute:StatusExecutor):Promise<AttemptJob[]> {
  const parts=repo.split('/');
  if (parts.length !== 2 || parts.some(part => !part) || !/^[1-9]\d*$/.test(String(runId)) || !Number.isSafeInteger(attempt) || attempt < 1) throw new Error('GitHub attempt jobs: invalid repository, run, or attempt');
  const endpoint=`/repos/${encodeURIComponent(parts[0])}/${encodeURIComponent(parts[1])}/actions/runs/${runId}/attempts/${attempt}/jobs`;
  let path:string | null=`${endpoint}?per_page=100`;
  const seen=new Set<string>();
  const jobs:AttemptJob[]=[];
  let total:number | undefined;
  while (path !== null) {
    if (seen.has(path)) throw new Error('GitHub attempt jobs: pagination loop');
    seen.add(path);
    const page=await execute(path,repo);
    if (!page || !page.body || typeof page.body !== 'object' || !page.headers || typeof page.headers !== 'object' || Array.isArray(page.headers)) throw new Error(`GitHub attempt jobs: malformed page at ${path}`);
    const body=page.body as {total_count?:unknown;jobs?:unknown};
    if (!Number.isSafeInteger(body.total_count) || (body.total_count as number) < 0 || !Array.isArray(body.jobs)) throw new Error(`GitHub attempt jobs: malformed page at ${path}`);
    if (total !== undefined && total !== body.total_count) throw new Error('GitHub attempt jobs: incomplete read; total changed during pagination');
    total=body.total_count as number;
    for (const job of body.jobs) {
      if (!job || typeof job !== 'object' || !timestamp(job.created_at) || !(job.started_at === null || timestamp(job.started_at)) || !(job.completed_at === null || timestamp(job.completed_at)) || !['queued','in_progress','completed','waiting','requested','pending'].includes(job.status)) throw new Error(`GitHub attempt jobs: malformed job at ${path}`);
      jobs.push({created_at:job.created_at,started_at:job.started_at,completed_at:job.completed_at,status:job.status});
    }
    const link=Object.entries(page.headers).find(([name]) => name.toLowerCase() === 'link')?.[1];
    if (link === undefined) { path=null; continue; }
    if (typeof link !== 'string' || !link.trim()) throw new Error(`GitHub attempt jobs: malformed Link header at ${path}`);
    let next:string | null=null;
    let last:string | null=null;
    for (const part of link.split(',')) {
      const match=part.trim().match(/^<([^>]+)>\s*;(.*)$/);
      const relation=match?.[2].match(/(?:^|;)\s*rel\s*=\s*"([^"]+)"\s*(?:;|$)/i);
      if (!match || !relation) throw new Error(`GitHub attempt jobs: malformed Link header at ${path}`);
      const relations=relation[1].split(/\s+/);
      if (!relations.includes('next') && !relations.includes('last')) continue;
      let url:URL;
      try { url=new URL(match[1],'https://api.github.com'); }
      catch { throw new Error(`GitHub attempt jobs: malformed pagination link at ${path}`); }
      if (url.pathname !== endpoint || url.hash) throw new Error(`GitHub attempt jobs: pagination link targets another resource at ${path}`);
      const target=url.pathname+url.search;
      if (relations.includes('next')) {
        if (next !== null) throw new Error(`GitHub attempt jobs: multiple next links at ${path}`);
        next=target;
      }
      if (relations.includes('last')) last=target;
    }
    if (next === null && last !== null && last !== path) throw new Error(`GitHub attempt jobs: incomplete pagination at ${path}`);
    path=next;
  }
  if (jobs.length !== total) throw new Error(`GitHub attempt jobs: incomplete read, received ${jobs.length} of ${total}`);
  return jobs;
}

export function initAttemptJobsCache(db:Store):void {
  db.exec('CREATE TABLE IF NOT EXISTS attempt_jobs_checkpoint (repo TEXT NOT NULL, run_id TEXT NOT NULL, attempt INTEGER NOT NULL, data TEXT NOT NULL, PRIMARY KEY(repo,run_id,attempt))');
}

export async function cachedAttemptJobs(db:Store,repo:string,runId:string | number,attempt:number,execute:StatusExecutor):Promise<AttemptJob[]> {
  initAttemptJobsCache(db);
  const cached=db.query<{data:string},[string,string,number]>('SELECT data FROM attempt_jobs_checkpoint WHERE repo=? AND run_id=? AND attempt=?').get(repo,String(runId),attempt);
  if (cached) return JSON.parse(cached.data) as AttemptJob[];
  const jobs=await readAttemptJobs(repo,runId,attempt,execute);
  if (jobs.length > 0 && jobs.every(job => job.status === 'completed' && job.completed_at !== null)) {
    db.query('INSERT OR REPLACE INTO attempt_jobs_checkpoint(repo,run_id,attempt,data) VALUES(?,?,?,?)').run(repo,String(runId),attempt,JSON.stringify(jobs));
  }
  return jobs;
}
