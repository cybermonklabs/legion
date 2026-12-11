import type { Store } from '../store';
import { readWithRetry } from './retry';
import { requestContext } from './request-context';

export interface RestResponse {status:number;headers:Record<string,string>;body:unknown}
export type RestTransport = (args:string[],env:NodeJS.ProcessEnv) => Promise<{stdout:string;stderr:string;exit:number}>;
export class GithubRestError extends Error {
  constructor(readonly status:number,readonly body:unknown) { super(`GitHub REST HTTP ${status}: ${JSON.stringify(body)}`); }
}
export class GithubRestBudgetError extends Error {
  constructor(readonly org:string,readonly remaining:number,readonly resetAt:string) { super(`GitHub REST budget below 5000 for ${org} until ${resetAt}`); }
}

interface RestBudget {remaining:number;reset_at:string;observed_at:string}
let inFlight=0;
const activeByOrg=new Map<string,number>();
const waiting:(() => void)[]=[];

async function acquire(db:Store,org:string):Promise<void> {
  for (;;) {
    const row=db.query<RestBudget,[string]>('SELECT remaining,reset_at,observed_at FROM rest_budget WHERE org=?').get(org);
    const known=row && Date.parse(row.reset_at) > Date.now();
    if (known && row.remaining < 5000) {
      const at=new Date().toISOString();
      const context=requestContext.getStore();
      db.query('INSERT INTO runs(id,kind,started_at,ended_at,ok,note,run_id,issue) VALUES(?,?,?,?,?,?,?,?)').run(crypto.randomUUID(),'github_rest_stop',at,at,0,JSON.stringify({org,remaining:row.remaining,resetAt:row.reset_at}),context?.runId ?? null,context?.issue ?? null);
      throw new GithubRestBudgetError(org,row.remaining,row.reset_at);
    }
    const cap=known ? Math.min(4,row.remaining-4999) : 1;
    const own=activeByOrg.get(org) ?? 0;
    if (inFlight < 4 && own < cap) { inFlight++; activeByOrg.set(org,own+1); return; }
    const ready=Promise.withResolvers<void>();
    waiting.push(ready.resolve);
    await ready.promise;
  }
}

function release(org:string):void {
  inFlight--;
  const remaining=(activeByOrg.get(org) ?? 1)-1;
  if (remaining) activeByOrg.set(org,remaining); else activeByOrg.delete(org);
  for (const resume of waiting.splice(0)) resume();
}

function saveBudget(db:Store,org:string,headers:Record<string,string>):void {
  const remaining=Number(headers['x-ratelimit-remaining']);
  const reset=Number(headers['x-ratelimit-reset']);
  if (!headers['x-ratelimit-remaining'] || !headers['x-ratelimit-reset'] || !Number.isSafeInteger(remaining) || remaining < 0 || !Number.isSafeInteger(reset) || reset <= 0) throw new Error('GitHub REST rate headers missing or malformed');
  const resetAt=new Date(reset*1000).toISOString(),at=new Date().toISOString();
  db.transaction(() => {
    const old=db.query<RestBudget,[string]>('SELECT remaining,reset_at,observed_at FROM rest_budget WHERE org=?').get(org);
    if (old && Date.parse(old.reset_at) > Date.parse(resetAt)) return;
    const value=old?.reset_at === resetAt ? Math.min(old.remaining,remaining) : remaining;
    db.query('INSERT OR REPLACE INTO rest_budget(org,remaining,reset_at,observed_at) VALUES(?,?,?,?)').run(org,value,resetAt,at);
  })();
}

export function parseIncludedResponse(output:string):RestResponse {
  let rest=output;
  let header='';
  while (/^HTTP\/\S+\s+\d{3}/.test(rest)) {
    const boundary=/\r?\n\r?\n/.exec(rest);
    if (!boundary) throw new Error('GitHub REST response missing header terminator');
    header=rest.slice(0,boundary.index);
    rest=rest.slice(boundary.index+boundary[0].length);
    if (!/^HTTP\/\S+\s+\d{3}/.test(rest)) break;
  }
  const lines=header.split(/\r?\n/);
  const status=Number(/^HTTP\/\S+\s+(\d{3})/.exec(lines[0] ?? '')?.[1]);
  if (!Number.isInteger(status) || status < 100) throw new Error('GitHub REST response missing status');
  const headers:Record<string,string>={};
  for (const line of lines.slice(1)) {
    const colon=line.indexOf(':');
    if (colon > 0) headers[line.slice(0,colon).trim().toLowerCase()]=line.slice(colon+1).trim();
  }
  let body:unknown=null;
  if (rest.trim()) { try { body=JSON.parse(rest); } catch { throw new Error('GitHub REST response is not JSON'); } }
  return {status,headers,body};
}

async function transport(args:string[],env:NodeJS.ProcessEnv) {
  if (process.env.NODE_ENV === 'test' || /\.(?:test|spec)\.[cm]?[jt]sx?$/.test(Bun.main)) throw new Error('real GitHub call in a test');
  const proc=Bun.spawn(args,{env,stdout:'pipe',stderr:'pipe'});
  const [stdout,stderr,exit]=await Promise.all([new Response(proc.stdout).text(),new Response(proc.stderr).text(),proc.exited]);
  return {stdout,stderr,exit};
}

export class GithubRestClient {
  constructor(private readonly db:Store,private readonly execute:RestTransport = transport) {
    db.exec('CREATE TABLE IF NOT EXISTS rest_budget (org TEXT PRIMARY KEY, remaining INTEGER, reset_at TEXT, observed_at TEXT)');
  }
  async request(path:string,repo:string):Promise<{body:unknown;headers:Record<string,string>}> {
    const org=repo.split('/')[0]?.toLowerCase();
    if (!org || repo.split('/').length !== 2) throw new Error('invalid GitHub repository');
    return readWithRetry(this.db,'github REST',async () => {
      await acquire(this.db,org);
      const started=new Date().toISOString();
      let status:number | null=null;
      let remaining:string | null=null;
      let ok=false;
      try {
        const result=await this.execute(['gh','api','--include',path],{...process.env,GH_REPO:repo});
        let response:RestResponse;
        try { response=parseIncludedResponse(result.stdout); }
        catch (error) { throw new Error(`GitHub REST response unreadable: ${String(error)} ${result.stderr}`); }
        status=response.status;
        remaining=response.headers['x-ratelimit-remaining'] ?? null;
        saveBudget(this.db,org,response.headers);
        if (response.status < 200 || response.status >= 300 || result.exit !== 0) throw new GithubRestError(response.status,response.body);
        ok=true;
        return {body:response.body,headers:response.headers};
      } finally {
        try { const context=requestContext.getStore(); this.db.query('INSERT INTO runs(id,kind,started_at,ended_at,ok,note,run_id,issue) VALUES(?,?,?,?,?,?,?,?)').run(crypto.randomUUID(),'github_rest',started,new Date().toISOString(),ok ? 1 : 0,JSON.stringify({repo,path,status,remaining}),context?.runId ?? null,context?.issue ?? null); }
        finally { release(org); }
      }
    });
  }
}
