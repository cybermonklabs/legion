import type { Store } from '../store';
import { readWithRetry } from './retry';
import type { CIInterval } from './settlement';
import { requestContext } from './request-context';

// Null source fields mean GitHub did not supply a usable fact; an empty array is a read empty list.
export interface SourceCheckRun { name:string | null; status:string | null; startedAt:string | null; completedAt:string | null }
export interface SourceWorkflowRun { url:string | null; runId:number | null; runAttempt:number | null }
export interface SourceCheckSuite { createdAt:string | null; appSlug:string | null; workflowRun:SourceWorkflowRun | null; workflowIdentityUnknown:boolean | null; runs:SourceCheckRun[] | null }
export interface SourceStatusContext { context:string | null; state:string | null; createdAt:string | null }
interface Suite { createdAt: string | null; status?:string; source?:SourceCheckSuite }
// latestStatusContexts is a snapshot for cross-checking, not the REST status history.
export interface HeadRecord { sha:string; pushed_at:string | null; push_kind:'force' | 'ordinary' | 'unknown'; checks_started_at:string | null; suites:SourceCheckSuite[] | null; latestStatusContexts:SourceStatusContext[] | null; ciIntervals?:CIInterval[] }
export class HeadHistoryIncompleteError extends Error {}
interface HeadResponse { commits: { sha: string; suites: Suite[]; latestStatusContexts?:SourceStatusContext[] | null }[]; forcePushes: { sha: string; createdAt: string }[] }
export interface PullRequest { repo: string; number: number; headRefName: string; headRefOid?:string | null; body: string; openedAt: string; mergedAt: string | null; closedAt: string | null; updatedAt?: string; state?: string }
interface Page<T> { nodes: T[]; pageInfo: {hasNextPage: boolean; endCursor: string | null} }
interface SearchPr { number: number; headRefName: string; headRefOid?:string | null; body: string; createdAt: string; mergedAt: string | null; closedAt: string | null; updatedAt?:string; state?:string }
interface GhSuite { id: string; createdAt: string | null; status: string; app?:{slug?:string | null} | null; workflowRun?:{url?:string | null;runAttempt?:number | null} | null; checkRuns?:Page<GhRun> & {totalCount:number} }
interface GhRun { name?:string | null; status?:string | null; startedAt?:string | null; completedAt?:string | null }
interface TimelineEvent { createdAt?: string; afterCommit?: {oid: string} | null }
const timeMs = (value:string) => Date.parse(value.includes('T') ? value : `${value.replace(' ','T')}Z`);
const sourceSchema = 'source-facts-v2-batched';
const textOrNull = (value:unknown):string | null => typeof value === 'string' ? value : null;

function workflowRunFact(value:GhSuite['workflowRun']):SourceWorkflowRun | null {
  if (!value) return null;
  const url=textOrNull(value.url);
  const match=url?.match(/\/actions\/runs\/(\d+)(?:[/?#]|$)/);
  const parsed=match ? Number(match[1]) : NaN;
  const runId=Number.isSafeInteger(parsed) && parsed > 0 ? parsed : null;
  const runAttempt=typeof value.runAttempt === 'number' && Number.isSafeInteger(value.runAttempt) && value.runAttempt > 0 ? value.runAttempt : null;
  return {url,runId,runAttempt};
}

export function matchesIssue(pr: {headRefName: string; body: string}, key: string): boolean {
  return pr.headRefName === `legion/${key}` || pr.body.split(/\r?\n/).some(line => line.trim() === `Dispatch: ${key}`);
}
export function headsFromResponse(response: HeadResponse, transcriptPushes: {sha: string; at: string}[]):HeadRecord[] {
  return response.commits.map(commit => {
    const suites = [...commit.suites].sort((a,b) => (a.createdAt ?? '\uffff').localeCompare(b.createdAt ?? '\uffff'));
    const force = response.forcePushes.filter(push => push.sha === commit.sha).map(push => push.createdAt).sort()[0];
    const ordinary = [suites[0]?.createdAt, ...transcriptPushes.filter(push => push.sha.length >= 7 && commit.sha.startsWith(push.sha)).map(push => push.at)].filter((x): x is string => !!x).sort((a,b) => timeMs(a)-timeMs(b))[0];
    const runStarts=suites.flatMap(suite => suite.source?.runs?.flatMap(run => run.startedAt ? [run.startedAt] : []) ?? []).sort((a,b) => timeMs(a)-timeMs(b));
    return {sha:commit.sha,pushed_at:force ?? ordinary ?? null,push_kind:force ? 'force' as const : ordinary ? 'ordinary' as const : 'unknown' as const,checks_started_at:runStarts[0] ?? null,suites:suites.every(s => s.source !== undefined) ? suites.map(s => s.source!) : null,latestStatusContexts:commit.latestStatusContexts ?? null};
  });
}

export function applyTranscriptPushes(heads:readonly HeadRecord[],pushes:readonly {sha:string;at:string}[]):HeadRecord[] {
  const result=heads.map(head => ({...head}));
  for (const push of pushes) {
    if (push.sha.length < 7) continue;
    const matches=result.filter(head => head.sha.startsWith(push.sha));
    if (matches.length !== 1 || matches[0].push_kind === 'force') continue;
    const head=matches[0];
    const at=timeMs(push.at);
    if (!Number.isFinite(at)) continue;
    if (!head.pushed_at || at < timeMs(head.pushed_at)) { head.pushed_at=push.at; head.push_kind='ordinary'; }
  }
  return result;
}

export function reserveBudget(store: Store, kind: string, estimate: number, now = new Date(), batchSize:number | null = null): string | null {
  const spent = store.query<{ cost: number }, [string]>("SELECT coalesce(sum(CAST(note AS REAL)),0) AS cost FROM runs WHERE kind LIKE 'github:%' AND julianday(started_at) > julianday(?)").get(new Date(now.getTime() - 3_600_000).toISOString())?.cost ?? 0;
  const maximum = store.query<{ cost: number }, [string]>("SELECT coalesce(max(CAST(note AS REAL)),0) AS cost FROM runs WHERE kind = ? AND ok = 1").get(`github:${kind}`)?.cost ?? 0;
  const need = Math.max(estimate, maximum);
  if (spent + need > 150) return null;
  const id = crypto.randomUUID();
  const context=requestContext.getStore();
  store.query('INSERT INTO runs(id,kind,started_at,ok,note,run_id,issue,batch_size) VALUES(?,?,?,?,?,?,?,?)').run(id,`github:${kind}`,now.toISOString(),0,String(need),context?.runId ?? null,context?.issue ?? null,batchSize);
  return id;
}

export function settleBudget(store: Store, id: string, cost: number, remaining: number | null = null, limit: number | null = null, resetAt: string | null = null): void {
  store.query('UPDATE runs SET note = ?, remaining = ?, rate_limit = ?, reset_at = ?, ok = 1, ended_at = ? WHERE id = ?').run(String(cost),remaining,limit,resetAt,new Date().toISOString(),id);
}

export class GithubBudgetError extends Error {
  constructor() { super('unknown (GitHub budget)'); }
}

type GithubExecutor = (args:string[],env:NodeJS.ProcessEnv) => Promise<string>;
async function executeGithub(args:string[],env:NodeJS.ProcessEnv):Promise<string> {
  if (process.env.NODE_ENV === 'test' || /\.(?:test|spec)\.[cm]?[jt]sx?$/.test(Bun.main)) throw new Error('real GitHub call in a test');
  const proc=Bun.spawn(args,{env,stdout:'pipe',stderr:'pipe'});
  const [out,err,code]=await Promise.all([new Response(proc.stdout).text(),new Response(proc.stderr).text(),proc.exited]);
  if (code !== 0) throw new Error(`gh graphql: ${err}`);
  return out;
}

export class GithubReader {
  constructor(private readonly store: Store, private readonly execute:GithubExecutor = executeGithub) {}
  async graphql<T>(kind: string, estimate: number, query: string, variables: Record<string, string | number | null>, repo?:string, batchSize:number | null = null): Promise<T> {
    return readWithRetry(this.store,`github:${kind}`,async () => {
      const ticket = reserveBudget(this.store, kind, estimate, new Date(), batchSize);
      if (ticket === null) throw new GithubBudgetError();
      const args = ['gh','api','graphql','-f',`query=${query.replace(/rateLimit\s*\{[^}]*\}/,'rateLimit{cost remaining limit resetAt}')}`];
      for (const [name,value] of Object.entries(variables)) {
        if (value !== null) args.push(typeof value === 'number' ? '-F' : '-f', `${name}=${value}`);
      }
      const env=repo ? {...process.env,GH_REPO:repo} : process.env;
      const out=await this.execute(args,env);
      const response = JSON.parse(out) as {data:T & {rateLimit:{cost:number;remaining:number;limit:number;resetAt:string}}, errors?:unknown};
      if (response.errors || !response.data?.rateLimit || typeof response.data.rateLimit.remaining !== 'number' || typeof response.data.rateLimit.limit !== 'number' || typeof response.data.rateLimit.resetAt !== 'string') throw new Error(`GitHub GraphQL response: ${out}`);
      settleBudget(this.store,ticket,response.data.rateLimit.cost,response.data.rateLimit.remaining,response.data.rateLimit.limit,response.data.rateLimit.resetAt);
      return response.data;
    });
  }
}

function repository(repo: string): [string, string] {
  const parts = repo.split('/');
  if (parts.length !== 2 || !parts[0] || !parts[1]) throw new Error(`invalid repository ${repo}`);
  return [parts[0],parts[1]];
}

export async function readPrsBatch(reader: Pick<GithubReader,'graphql'>, repo:string, issues:readonly {key:string;numbers:readonly number[]}[]): Promise<Map<string,PullRequest[]>> {
  const [owner,name] = repository(repo);
  const result = new Map<string,PullRequest[]>();
  for (let offset=0;offset<issues.length;offset+=25) {
    const batch = issues.slice(offset,offset+25);
    for (const issue of batch) if (!/^[A-Z][A-Z0-9]*-\d+$/.test(issue.key)) throw new Error('invalid issue key');
    const fields = batch.map((issue,index) => `p${index}: pullRequests(headRefName:${JSON.stringify(`legion/${issue.key}`)},states:[OPEN,CLOSED,MERGED],first:5){nodes{number headRefName headRefOid body createdAt updatedAt state mergedAt closedAt} pageInfo{hasNextPage endCursor}}`).join(' ');
    const data = await reader.graphql<{repository:Record<string,Page<SearchPr>>}>('pr-head-batch',2+Math.ceil(batch.length/4),
      `query{repository(owner:${JSON.stringify(owner)},name:${JSON.stringify(name)}){${fields}} rateLimit{cost remaining}}`,{},repo);
    const needsPaging: typeof batch[number][] = [];
    batch.forEach((issue,index) => {
      const page = data.repository[`p${index}`];
      if (!page) throw new Error(`GitHub did not return an issue's pull requests`);
      if (page.pageInfo.hasNextPage) needsPaging.push(issue);
      result.set(issue.key,page.nodes.map(pr => ({repo,number:pr.number,headRefName:pr.headRefName,headRefOid:pr.headRefOid ?? null,body:pr.body,openedAt:pr.createdAt,updatedAt:pr.updatedAt,state:pr.state,mergedAt:pr.mergedAt,closedAt:pr.closedAt})));
    });
    for (const issue of needsPaging) result.set(issue.key,await readPrs(reader,repo,issue.key,[]));
    const missing = batch.flatMap(issue => issue.numbers.filter(number => !result.get(issue.key)?.some(pr => pr.number === number)).map(number => ({key:issue.key,number})));
    if (missing.length) {
      const extra=await readLinkedPrsBatch(reader,repo,missing);
      for (const [key,prs] of extra) result.get(key)!.push(...prs);
    }
  }
  return result;
}

export async function readLinkedPrsBatch(reader:Pick<GithubReader,'graphql'>,repo:string,items:readonly {key:string;number:number}[]):Promise<Map<string,PullRequest[]>> {
  const [owner,name]=repository(repo);
  const result=new Map<string,PullRequest[]>();
  for (let offset=0;offset<items.length;offset+=25) {
    const batch=items.slice(offset,offset+25);
    for (const item of batch) if (!Number.isSafeInteger(item.number) || item.number <= 0) throw new Error('invalid pull request number');
    const lookup=batch.map((item,index) => `p${index}: pullRequest(number:${item.number}){number headRefName headRefOid body createdAt updatedAt state mergedAt closedAt}`).join(' ');
    const response=await reader.graphql<{repository:Record<string,SearchPr | null>}>('pr-number-batch',2+Math.ceil(batch.length/4),
      `query{repository(owner:${JSON.stringify(owner)},name:${JSON.stringify(name)}){${lookup}} rateLimit{cost remaining}}`,{},repo);
    batch.forEach((item,index) => {
      const pr=response.repository[`p${index}`];
      if (!pr) throw new Error(`GitHub did not return linked pull request ${repo}#${item.number}`);
      const list=result.get(item.key) ?? [];
      list.push({repo,number:pr.number,headRefName:pr.headRefName,headRefOid:pr.headRefOid ?? null,body:pr.body,openedAt:pr.createdAt,updatedAt:pr.updatedAt,state:pr.state,mergedAt:pr.mergedAt,closedAt:pr.closedAt});
      result.set(item.key,list);
    });
  }
  return result;
}

export async function readPrs(reader: Pick<GithubReader, 'graphql'>, repo: string, key: string, linkedNumbers: readonly number[] = []): Promise<PullRequest[]> {
  const [owner,name] = repository(repo);
  const found = new Map<number, SearchPr>();
  let cursor: string | null = null;
  do {
    const data: {repository:{pullRequests:Page<SearchPr>}} = await reader.graphql('pr-head',2,
      `query($owner:String!,$name:String!,$head:String!,$cursor:String){ repository(owner:$owner,name:$name){pullRequests(first:20,after:$cursor,headRefName:$head,states:[OPEN,CLOSED,MERGED]){nodes{number headRefName headRefOid body createdAt updatedAt state mergedAt closedAt} pageInfo{hasNextPage endCursor}}} rateLimit{cost}}`,
      {owner,name,head:`legion/${key}`,cursor},repo);
    const page = data.repository.pullRequests;
    for (const pr of page.nodes) found.set(pr.number,pr);
    cursor = page.pageInfo.hasNextPage ? page.pageInfo.endCursor : null;
    if (page.pageInfo.hasNextPage && !cursor) throw new Error('GitHub pull requests returned no next cursor');
  } while (cursor);
  for (const number of new Set(linkedNumbers)) {
    if (found.has(number)) continue;
    const data = await reader.graphql<{repository:{pullRequest:SearchPr | null}}>('pr-number',2,
      `query($owner:String!,$name:String!,$number:Int!){ repository(owner:$owner,name:$name){pullRequest(number:$number){number headRefName headRefOid body createdAt updatedAt state mergedAt closedAt}} rateLimit{cost}}`,
      {owner,name,number},repo);
    if (!data.repository.pullRequest) throw new Error(`GitHub cannot read ${repo}#${number}`);
    found.set(number,data.repository.pullRequest);
  }
  return [...found.values()].map(pr => ({repo,number:pr.number,headRefName:pr.headRefName,headRefOid:pr.headRefOid ?? null,body:pr.body,openedAt:pr.createdAt,updatedAt:pr.updatedAt,state:pr.state,mergedAt:pr.mergedAt,closedAt:pr.closedAt}));
}

export async function readHeads(reader: Pick<GithubReader,'graphql'>, pr: PullRequest, transcriptPushes: readonly {sha: string; at: string}[] = [], db?:Store, unresolvedPushes = 0) {
  const [owner,name] = repository(pr.repo);
  const vars = {owner,name,number:pr.number};
  const scope=JSON.stringify([sourceSchema,pr.repo,pr.number,pr.updatedAt ?? null,pr.state ?? null]);
  const cache=db && (pr.updatedAt || pr.state === 'MERGED' || pr.state === 'CLOSED') ? db : undefined;
  async function load<T>(kind:string,estimate:number,query:string,variables:Record<string,string | number | null>,canCache:(data:T) => boolean = () => true,fresh=false,batchSize:number | null = null):Promise<T> {
    const request=JSON.stringify([kind,query,variables]);
    const saved=fresh ? null : cache?.query<{data:string},[string,string]>('SELECT data FROM graphql_checkpoint WHERE scope=? AND request=?').get(scope,request);
    if (saved) return JSON.parse(saved.data) as T;
    const data=await reader.graphql<T>(kind,estimate,query,variables,pr.repo,batchSize);
    if (cache && !fresh && canCache(data)) cache.query('INSERT OR REPLACE INTO graphql_checkpoint(scope,request,data) VALUES(?,?,?)').run(scope,request,JSON.stringify(data));
    return data;
  }
  const shas = new Set<string>();
  const forcePushes: {sha:string;createdAt:string}[] = [];
  let commitCount=0;
  let totalCount=0;
  let cursor: string | null = null;
  do {
    const data: {repository:{pullRequest:{commits:Page<{commit:{oid:string}}> & {totalCount:number}}}} = await load('pr-commits',2,
      `query($owner:String!,$name:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$number){commits(first:100,after:$cursor){totalCount nodes{commit{oid}} pageInfo{hasNextPage endCursor}}}} rateLimit{cost}}`,
      {...vars,cursor});
    const page = data.repository.pullRequest.commits;
    if (!Number.isInteger(page.totalCount) || page.totalCount < 0) throw new Error('GitHub commits returned no total count');
    totalCount=page.totalCount;
    commitCount+=page.nodes.length;
    for (const node of page.nodes) shas.add(node.commit.oid);
    cursor = page.pageInfo.hasNextPage ? page.pageInfo.endCursor : null;
    if (page.pageInfo.hasNextPage && !cursor) throw new Error('GitHub commits returned no next cursor');
  } while (cursor);
  if (commitCount < totalCount && (unresolvedPushes > 0 || transcriptPushes.length === 0)) throw new HeadHistoryIncompleteError(`GitHub commits truncated: ${unresolvedPushes} unresolved push(es)${transcriptPushes.length ? '' : ', no transcript push evidence'}; CI settlement unknown`);
  do {
    const data = await load<{repository:{pullRequest:{timelineItems:Page<TimelineEvent>}}}>('pr-force-pushes',2,
      `query($owner:String!,$name:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$number){timelineItems(first:100,after:$cursor,itemTypes:[HEAD_REF_FORCE_PUSHED_EVENT]){nodes{... on HeadRefForcePushedEvent{createdAt afterCommit{oid}}} pageInfo{hasNextPage endCursor}}}} rateLimit{cost}}`,
      {...vars,cursor});
    const page = data.repository.pullRequest.timelineItems;
    for (const event of page.nodes) if (event.afterCommit && event.createdAt) {
      shas.add(event.afterCommit.oid);
      forcePushes.push({sha:event.afterCommit.oid,createdAt:event.createdAt});
    }
    cursor = page.pageInfo.hasNextPage ? page.pageInfo.endCursor : null;
    if (page.pageInfo.hasNextPage && !cursor) throw new Error('GitHub timeline returned no next cursor');
  } while (cursor);
  const resolvedPushes:{sha:string;at:string}[] = [];
  const resolved=new Map<string,string>();
  for (const push of transcriptPushes) {
    const prefix=push.sha.toLowerCase();
    if (!/^[0-9a-f]{7,40}$/.test(prefix)) throw new Error(`GitHub cannot resolve pushed head ${push.sha}; CI settlement unknown`);
    let sha=prefix;
    if (prefix.length < 40) {
      let oid=resolved.get(prefix);
      if (!oid) {
        try {
          const data=await load<{repository:{object:{oid:string} | null}}>('resolve-push',2,
            `query($owner:String!,$name:String!,$expression:String!){repository(owner:$owner,name:$name){object(expression:$expression){... on Commit{oid}}} rateLimit{cost}}`,
            {owner,name,expression:prefix}, value => !!value.repository.object?.oid);
          oid=data.repository.object?.oid?.toLowerCase();
        } catch (error) {
          if (error instanceof GithubBudgetError) throw error;
          throw new Error(`GitHub cannot resolve pushed head ${prefix}; CI settlement unknown: ${error}`);
        }
        if (!oid || !/^[0-9a-f]{40}$/.test(oid) || !oid.startsWith(prefix)) throw new Error(`GitHub cannot resolve pushed head ${prefix}; CI settlement unknown`);
        resolved.set(prefix,oid);
      }
      sha=oid;
    }
    shas.add(sha);
    resolvedPushes.push({sha,at:push.at});
  }
  const pushedShas=new Set(resolvedPushes.map(push => push.sha));
  const commits:HeadResponse['commits']=[];
  type HeadPage={status?:{contexts?:Array<{context?:string | null;state?:string | null;createdAt?:string | null}> | null} | null;checkSuites:Page<GhSuite>};
  const headShas=[...shas];
  for (let offset=0;offset<headShas.length;offset+=25) {
    const batch=headShas.slice(offset,offset+25);
    const fields=batch.map((sha,index) => `h${index}:object(oid:${JSON.stringify(sha)}){... on Commit{status{contexts{context state createdAt}} checkSuites(first:10){nodes{id createdAt status app{slug} workflowRun{url runAttempt} checkRuns(first:20){totalCount nodes{name status startedAt completedAt} pageInfo{hasNextPage endCursor}}} pageInfo{hasNextPage endCursor}}}}`).join(' ');
    const query=`query{repository(owner:${JSON.stringify(owner)},name:${JSON.stringify(name)}){${fields}} rateLimit{cost remaining}}`;
    const currentOpen=pr.state === 'OPEN' && !!pr.headRefOid && batch.includes(pr.headRefOid);
    const response=await load<{repository:Record<string,HeadPage | null>}>('heads-batch',2+Math.ceil(batch.length/4),query,{},value => Object.values(value.repository).every(head => head !== null && head.checkSuites.nodes.every(suite => suite.status === 'COMPLETED')),currentOpen,batch.length);
    for (let index=0;index<batch.length;index++) {
      const sha=batch[index],head=response.repository[`h${index}`];
      if (!head || !head.checkSuites || !Array.isArray(head.checkSuites.nodes) || !head.checkSuites.pageInfo) throw new Error(pushedShas.has(sha) ? `GitHub cannot read pushed head ${sha}; CI settlement unknown` : `GitHub cannot read commit ${sha}`);
      const contexts=head.status?.contexts;
      const latestStatusContexts='status' in head && head.status === null ? [] : Array.isArray(contexts) ? contexts.map(context => ({context:textOrNull(context?.context),state:textOrNull(context?.state),createdAt:textOrNull(context?.createdAt)})) : null;
      const current=pr.state === 'OPEN' && pr.headRefOid === sha;
      const cached=current ? null : cache?.query<{data:string},[string,string]>('SELECT data FROM head_checkpoint WHERE scope=? AND sha=?').get(scope,sha);
      if (cached) { commits.push({sha,suites:JSON.parse(cached.data) as Suite[],latestStatusContexts}); continue; }
      const suites:Suite[]=[];
      let page:Page<GhSuite>=head.checkSuites;
      for (;;) {
        for (const suite of page.nodes) {
          const suiteKey=JSON.stringify([sourceSchema,suite.id]);
          const workflowRun=workflowRunFact(suite.workflowRun);
          const appSlug=textOrNull(suite.app?.slug);
          const saved=cache?.query<{data:string},[string]>('SELECT data FROM suite_checkpoint WHERE id=?').get(suiteKey);
          if (saved && suite.status === 'COMPLETED' && appSlug !== 'github-actions' && !workflowRun) { suites.push(JSON.parse(saved.data) as Suite); continue; }
          let runs:GhRun[] | null = [];
          if (appSlug === null && !workflowRun) runs=null;
          else if (appSlug !== 'github-actions' && !workflowRun) {
            const initial=suite.checkRuns;
            if (!initial || !Array.isArray(initial.nodes) || !initial.pageInfo || !Number.isInteger(initial.totalCount)) throw new Error('GitHub check runs unreadable; CI settlement unknown');
            runs.push(...initial.nodes);
            let runCursor:string | null=initial.pageInfo.hasNextPage ? initial.pageInfo.endCursor : null;
            if (initial.pageInfo.hasNextPage && !runCursor) throw new Error('GitHub check runs returned no next cursor');
            while (runCursor) {
              const data:{node:{checkRuns:Page<GhRun>} | null}=await load('check-runs',2,
                `query($id:ID!,$cursor:String){node(id:$id){... on CheckSuite{checkRuns(first:50,after:$cursor){nodes{name status startedAt completedAt} pageInfo{hasNextPage endCursor}}}} rateLimit{cost}}`,
                {id:suite.id,cursor:runCursor},value => suite.status === 'COMPLETED' && !!value.node?.checkRuns);
              const runPage:Page<GhRun> | undefined=data.node?.checkRuns;
              if (!runPage || !Array.isArray(runPage.nodes) || !runPage.pageInfo) throw new Error('GitHub check runs unreadable; CI settlement unknown');
              runs.push(...runPage.nodes);
              runCursor=runPage.pageInfo.hasNextPage ? runPage.pageInfo.endCursor : null;
              if (runPage.pageInfo.hasNextPage && !runCursor) throw new Error('GitHub check runs returned no next cursor');
            }
          }
          const workflowIdentityUnknown=appSlug === null ? null : appSlug === 'github-actions' && (!workflowRun?.runId || !workflowRun.runAttempt);
          const source:SourceCheckSuite={createdAt:textOrNull(suite.createdAt),appSlug,workflowRun,workflowIdentityUnknown,runs:runs?.map(run => ({name:textOrNull(run?.name),status:textOrNull(run?.status),startedAt:textOrNull(run?.startedAt),completedAt:textOrNull(run?.completedAt)})) ?? null};
          const recorded:Suite={createdAt:source.createdAt,status:suite.status,source};
          suites.push(recorded);
          if (cache && suite.status === 'COMPLETED' && appSlug !== 'github-actions' && !workflowRun) cache.query('INSERT OR REPLACE INTO suite_checkpoint(id,data) VALUES(?,?)').run(suiteKey,JSON.stringify(recorded));
        }
        if (!page.pageInfo.hasNextPage) break;
        const cursor=page.pageInfo.endCursor;
        if (!cursor) throw new Error('GitHub suites returned no next cursor');
        const data=await load<{repository:{object:{checkSuites:Page<GhSuite>} | null}}>('check-suites',2,
          `query($owner:String!,$name:String!,$oid:GitObjectID!,$cursor:String){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{checkSuites(first:10,after:$cursor){nodes{id createdAt status app{slug} workflowRun{url runAttempt} checkRuns(first:20){totalCount nodes{name status startedAt completedAt} pageInfo{hasNextPage endCursor}}} pageInfo{hasNextPage endCursor}}}}} rateLimit{cost}}`,
          {owner,name,oid:sha,cursor},value => value.repository.object !== null && value.repository.object.checkSuites.nodes.every(suite => suite.status === 'COMPLETED'),current);
        const next=data.repository.object?.checkSuites;
        if (!next || !Array.isArray(next.nodes) || !next.pageInfo) throw new Error('GitHub suites unreadable; CI settlement unknown');
        page=next;
      }
      if (cache && suites.every(suite => suite.status === 'COMPLETED') && (suites.length > 0 || pr.state === 'MERGED' || pr.state === 'CLOSED')) cache.query('INSERT OR REPLACE INTO head_checkpoint(scope,sha,data) VALUES(?,?,?)').run(scope,sha,JSON.stringify(suites));
      commits.push({sha,suites,latestStatusContexts});
    }
  }
  return headsFromResponse({commits,forcePushes},resolvedPushes);
}
