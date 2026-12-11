import type { Store } from '../store';
import { GithubRestBudgetError } from './github-rest';

export interface CommitStatus {
  context:string;
  state:'pending' | 'success' | 'failure' | 'error';
  created_at:string;
}

export type StatusExecutor = (path:string,repo:string) => Promise<{body:unknown;headers:Record<string,string>}>;

/** Read all commit statuses, oldest first. The executor owns each REST request and its accounting. */
export async function readStatusHistory(repo:string,sha:string,execute:StatusExecutor):Promise<CommitStatus[]> {
  const parts=repo.split('/');
  if (parts.length !== 2 || parts.some(part => !part) || !sha) throw new Error('GitHub status history: invalid repository or commit');
  const endpoint=`/repos/${encodeURIComponent(parts[0])}/${encodeURIComponent(parts[1])}/commits/${encodeURIComponent(sha)}/statuses`;
  let path:string | null=`${endpoint}?per_page=100`;
  const seen=new Set<string>();
  const statuses:CommitStatus[]=[];
  while (path !== null) {
    if (seen.has(path)) throw new Error('GitHub status history: pagination loop');
    seen.add(path);
    let page:{body:unknown;headers:Record<string,string>};
    try { page=await execute(path,repo); }
    catch (error) { if (error instanceof GithubRestBudgetError) throw error; throw new Error(`GitHub status history: cannot read ${path}: ${error}`); }
    if (!page || !Array.isArray(page.body) || !page.headers || typeof page.headers !== 'object' || Array.isArray(page.headers)) throw new Error(`GitHub status history: malformed page at ${path}`);
    for (const item of page.body) {
      if (!item || typeof item !== 'object' || typeof item.context !== 'string' || !item.context || typeof item.state !== 'string' || !['pending','success','failure','error'].includes(item.state) || typeof item.created_at !== 'string' || !Number.isFinite(Date.parse(item.created_at))) {
        throw new Error(`GitHub status history: malformed status at ${path}`);
      }
      statuses.push({context:item.context,state:item.state as CommitStatus['state'],created_at:item.created_at});
    }
    const link=Object.entries(page.headers).find(([name]) => name.toLowerCase() === 'link')?.[1];
    if (link === undefined) { path=null; continue; }
    if (typeof link !== 'string' || !link.trim()) throw new Error(`GitHub status history: malformed Link header at ${path}`);
    let next:string | null=null;
    let last:string | null=null;
    for (const part of link.split(',')) {
      const match=part.trim().match(/^<([^>]+)>\s*;(.*)$/);
      const relation=match?.[2].match(/(?:^|;)\s*rel\s*=\s*"([^"]+)"\s*(?:;|$)/i);
      if (!match || !relation) throw new Error(`GitHub status history: malformed Link header at ${path}`);
      const relations=relation[1].split(/\s+/);
      if (!relations.includes('next') && !relations.includes('last')) continue;
      let url:URL;
      try { url=new URL(match[1],'https://api.github.com'); }
      catch { throw new Error(`GitHub status history: malformed pagination link at ${path}`); }
      if (url.pathname !== endpoint || url.hash) throw new Error(`GitHub status history: pagination link targets another resource at ${path}`);
      const target=url.pathname+url.search;
      if (relations.includes('next')) {
        if (next !== null) throw new Error(`GitHub status history: multiple next links at ${path}`);
        next=target;
      }
      if (relations.includes('last')) last=target;
    }
    if (next === null && last !== null && last !== path) throw new Error(`GitHub status history: missing next page at ${path}`);
    path=next;
  }
  return statuses.sort((a,b) => Date.parse(a.created_at)-Date.parse(b.created_at));
}

export interface LatestStatusContext {context:string;state:string;created_at:string}
export interface StatusHistoryResult {statuses:CommitStatus[] | null;lastGoodAt:string | null;unknownFrom:string | null;error:string | null}

export async function cachedStatusHistory(db:Store,repo:string,sha:string,refresh:boolean,execute:StatusExecutor,latest?:readonly LatestStatusContext[],through?:string):Promise<StatusHistoryResult> {
  if (through && !Number.isFinite(Date.parse(through))) throw new Error('invalid status history end time');
  db.exec(`CREATE TABLE IF NOT EXISTS commit_status_rows (repo TEXT, sha TEXT, context TEXT, state TEXT, created_at TEXT, PRIMARY KEY(repo,sha,context,state,created_at));
    CREATE TABLE IF NOT EXISTS commit_status_reads (repo TEXT, sha TEXT, read_at TEXT, ok INTEGER, error TEXT);`);
  const previous=db.query<{read_at:string},[string,string]>('SELECT read_at FROM commit_status_reads WHERE repo=? AND sha=? AND ok=1 ORDER BY read_at DESC LIMIT 1').get(repo,sha)?.read_at ?? null;
  const select=db.query<CommitStatus,[string,string]>('SELECT context,state,created_at FROM commit_status_rows WHERE repo=? AND sha=? ORDER BY created_at');
  if (!refresh && previous) return {statuses:select.all(repo,sha),lastGoodAt:previous,unknownFrom:through && Date.parse(previous) < Date.parse(through) ? previous : null,error:null};
  try {
    const statuses=await readStatusHistory(repo,sha,execute);
    const old=select.all(repo,sha);
    const observed=new Set(statuses.map(row => JSON.stringify([row.context,row.state,row.created_at])));
    if (old.some(row => !observed.has(JSON.stringify([row.context,row.state,row.created_at])))) throw new Error('status history omitted a previously recorded row');
    if (latest && new Set(statuses.map(row => row.context)).size !== new Set(latest.map(row => row.context)).size) throw new Error('status history disagrees with latest context count');
    if (latest) for (const expected of latest) {
      const found=statuses.filter(row => row.context === expected.context).at(-1);
      if (!found || found.state.toUpperCase() !== expected.state.toUpperCase() || Date.parse(found.created_at) !== Date.parse(expected.created_at)) throw new Error(`status history disagrees with latest context ${expected.context}`);
    }
    const at=new Date().toISOString();
    db.transaction(() => {
      const insert=db.query('INSERT OR IGNORE INTO commit_status_rows(repo,sha,context,state,created_at) VALUES(?,?,?,?,?)');
      for (const row of statuses) insert.run(repo,sha,row.context,row.state,row.created_at);
      db.query('INSERT INTO commit_status_reads(repo,sha,read_at,ok,error) VALUES(?,?,?,?,?)').run(repo,sha,at,1,null);
    })();
    return {statuses:select.all(repo,sha),lastGoodAt:at,unknownFrom:null,error:null};
  } catch (error) {
    const message=String(error);
    db.query('INSERT INTO commit_status_reads(repo,sha,read_at,ok,error) VALUES(?,?,?,?,?)').run(repo,sha,new Date().toISOString(),0,message);
    return {statuses:previous ? select.all(repo,sha) : null,lastGoodAt:previous,unknownFrom:previous,error:message};
  }
}
