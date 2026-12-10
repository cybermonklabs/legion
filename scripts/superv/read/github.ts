import type { Store } from '../store';

interface Suite { createdAt: string; completedAt: string | null; conclusion: string | null }
interface HeadResponse { commits: { sha: string; suites: Suite[] }[]; forcePushes: { sha: string; createdAt: string }[] }
export interface PullRequest { repo: string; number: number; headRefName: string; body: string; openedAt: string; mergedAt: string | null; closedAt: string | null }
interface Page<T> { nodes: T[]; pageInfo: {hasNextPage: boolean; endCursor: string | null} }
interface SearchPr { number: number; headRefName: string; body: string; createdAt: string; mergedAt: string | null; closedAt: string | null }
interface GhSuite { id: string; createdAt: string; status: string; conclusion: string | null }
interface GhRun { completedAt: string | null }
interface TimelineEvent { createdAt?: string; afterCommit?: {oid: string} | null }

export function matchesIssue(pr: {headRefName: string; body: string}, key: string): boolean {
  return pr.headRefName === `legion/${key}` || pr.body.split(/\r?\n/).some(line => line.trim() === `Dispatch: ${key}`);
}
export function headsFromResponse(response: HeadResponse, transcriptPushes: {sha: string; at: string}[]) {
  return response.commits.map(commit => {
    const suites = [...commit.suites].sort((a,b) => a.createdAt.localeCompare(b.createdAt));
    const force = response.forcePushes.filter(push => push.sha === commit.sha).map(push => push.createdAt).sort()[0];
    const ordinary = [suites[0]?.createdAt, ...transcriptPushes.filter(push => push.sha === commit.sha).map(push => push.at)].filter((x): x is string => !!x).sort()[0];
    const settled = suites.length > 0 && suites.every(s => s.completedAt) ? suites.map(s => s.completedAt as string).sort().at(-1) ?? null : null;
    return {sha:commit.sha,pushed_at:force ?? ordinary ?? null,checks_started_at:suites[0]?.createdAt ?? null,checks_settled_at:settled,conclusion:settled ? suites.map(s => s.conclusion).find(c => c !== 'SUCCESS') ?? 'SUCCESS' : null};
  });
}

export function reserveBudget(store: Store, kind: string, estimate: number, now = new Date()): string | null {
  const spent = store.query<{ cost: number }, [string]>("SELECT coalesce(sum(CAST(note AS REAL)),0) AS cost FROM runs WHERE kind LIKE 'github:%' AND julianday(started_at) > julianday(?)").get(new Date(now.getTime() - 3_600_000).toISOString())?.cost ?? 0;
  const maximum = store.query<{ cost: number }, [string]>("SELECT coalesce(max(CAST(note AS REAL)),0) AS cost FROM runs WHERE kind = ? AND ok = 1").get(`github:${kind}`)?.cost ?? 0;
  const need = Math.max(estimate, maximum);
  if (spent + need > 150) return null;
  const id = crypto.randomUUID();
  store.query('INSERT INTO runs(id,kind,started_at,ok,note) VALUES(?,?,?,?,?)').run(id,`github:${kind}`,now.toISOString(),0,String(need));
  return id;
}

export function settleBudget(store: Store, id: string, cost: number): void {
  store.query('UPDATE runs SET note = ?, ok = 1, ended_at = ? WHERE id = ?').run(String(cost),new Date().toISOString(),id);
}

export class GithubBudgetError extends Error {
  constructor() { super('unknown (GitHub budget)'); }
}

export class GithubReader {
  constructor(private readonly store: Store) {}
  async graphql<T>(kind: string, estimate: number, query: string, variables: Record<string, string | number | null>): Promise<T> {
    const ticket = reserveBudget(this.store, kind, estimate);
    if (ticket === null) throw new GithubBudgetError();
    const args = ['gh','api','graphql','-f',`query=${query}`];
    for (const [name,value] of Object.entries(variables)) {
      if (value !== null) args.push(typeof value === 'number' ? '-F' : '-f', `${name}=${value}`);
    }
    const proc = Bun.spawn(args, {stdout:'pipe',stderr:'pipe'});
    const [out,err,code] = await Promise.all([new Response(proc.stdout).text(),new Response(proc.stderr).text(),proc.exited]);
    if (code !== 0) throw new Error(`gh graphql: ${err}`);
    const response = JSON.parse(out) as {data:T & {rateLimit:{cost:number}}, errors?:unknown};
    if (response.errors || !response.data?.rateLimit) throw new Error(`GitHub GraphQL response: ${out}`);
    settleBudget(this.store,ticket,response.data.rateLimit.cost);
    return response.data;
  }
}

function repository(repo: string): [string, string] {
  const parts = repo.split('/');
  if (parts.length !== 2 || !parts[0] || !parts[1]) throw new Error(`invalid repository ${repo}`);
  return [parts[0],parts[1]];
}

export async function readPrs(reader: Pick<GithubReader, 'graphql'>, repo: string, key: string, linkedNumbers: readonly number[] = []): Promise<PullRequest[]> {
  const [owner,name] = repository(repo);
  const found = new Map<number, SearchPr>();
  let cursor: string | null = null;
  do {
    const data: {repository:{pullRequests:Page<SearchPr>}} = await reader.graphql('pr-head',2,
      `query($owner:String!,$name:String!,$head:String!,$cursor:String){ repository(owner:$owner,name:$name){pullRequests(first:20,after:$cursor,headRefName:$head,states:[OPEN,CLOSED,MERGED]){nodes{number headRefName body createdAt mergedAt closedAt} pageInfo{hasNextPage endCursor}}} rateLimit{cost}}`,
      {owner,name,head:`legion/${key}`,cursor});
    const page = data.repository.pullRequests;
    for (const pr of page.nodes) found.set(pr.number,pr);
    cursor = page.pageInfo.hasNextPage ? page.pageInfo.endCursor : null;
    if (page.pageInfo.hasNextPage && !cursor) throw new Error('GitHub pull requests returned no next cursor');
  } while (cursor);
  for (const number of new Set(linkedNumbers)) {
    if (found.has(number)) continue;
    const data = await reader.graphql<{repository:{pullRequest:SearchPr | null}}>('pr-number',2,
      `query($owner:String!,$name:String!,$number:Int!){ repository(owner:$owner,name:$name){pullRequest(number:$number){number headRefName body createdAt mergedAt closedAt}} rateLimit{cost}}`,
      {owner,name,number});
    if (!data.repository.pullRequest) throw new Error(`GitHub cannot read ${repo}#${number}`);
    found.set(number,data.repository.pullRequest);
  }
  return [...found.values()].map(pr => ({repo,number:pr.number,headRefName:pr.headRefName,body:pr.body,openedAt:pr.createdAt,mergedAt:pr.mergedAt,closedAt:pr.closedAt}));
}

export async function readHeads(reader: GithubReader, pr: PullRequest, transcriptPushes: {sha: string; at: string}[] = []) {
  const [owner,name] = repository(pr.repo);
  const vars = {owner,name,number:pr.number};
  const shas = new Set<string>();
  const forcePushes: {sha:string;createdAt:string}[] = [];
  let cursor: string | null = null;
  do {
    const data: {repository:{pullRequest:{commits:Page<{commit:{oid:string}}>}}} = await reader.graphql('pr-commits',2,
      `query($owner:String!,$name:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$number){commits(first:100,after:$cursor){nodes{commit{oid}} pageInfo{hasNextPage endCursor}}}} rateLimit{cost}}`,
      {...vars,cursor});
    const page = data.repository.pullRequest.commits;
    for (const node of page.nodes) shas.add(node.commit.oid);
    cursor = page.pageInfo.hasNextPage ? page.pageInfo.endCursor : null;
    if (page.pageInfo.hasNextPage && !cursor) throw new Error('GitHub commits returned no next cursor');
  } while (cursor);
  do {
    const data = await reader.graphql<{repository:{pullRequest:{timelineItems:Page<TimelineEvent>}}}>('pr-force-pushes',2,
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
  const commits: HeadResponse['commits'] = [];
  for (const sha of shas) {
    const suites: Suite[] = [];
    do {
      const data = await reader.graphql<{repository:{object:{checkSuites:Page<GhSuite>} | null}}>('check-suites',2,
        `query($owner:String!,$name:String!,$oid:GitObjectID!,$cursor:String){repository(owner:$owner,name:$name){object(oid:$oid){... on Commit{checkSuites(first:100,after:$cursor){nodes{id createdAt status conclusion} pageInfo{hasNextPage endCursor}}}}} rateLimit{cost}}`,
        {owner,name,oid:sha,cursor});
      if (!data.repository.object) throw new Error(`GitHub cannot read commit ${sha}`);
      const page = data.repository.object.checkSuites;
      for (const suite of page.nodes) {
        let runCursor: string | null = null;
        const runs: GhRun[] = [];
        do {
          const runData: {node:{checkRuns:Page<GhRun>}} = await reader.graphql('check-runs',2,
            `query($id:ID!,$cursor:String){node(id:$id){... on CheckSuite{checkRuns(first:100,after:$cursor){nodes{completedAt} pageInfo{hasNextPage endCursor}}}} rateLimit{cost}}`,
            {id:suite.id,cursor:runCursor});
          const runPage = runData.node.checkRuns;
          runs.push(...runPage.nodes);
          runCursor = runPage.pageInfo.hasNextPage ? runPage.pageInfo.endCursor : null;
          if (runPage.pageInfo.hasNextPage && !runCursor) throw new Error('GitHub check runs returned no next cursor');
        } while (runCursor);
        const completed = suite.status === 'COMPLETED' && runs.length > 0 && runs.every(run => run.completedAt);
        suites.push({createdAt:suite.createdAt,completedAt:completed ? runs.map(run => run.completedAt!).sort().at(-1)! : null,conclusion:suite.conclusion});
      }
      cursor = page.pageInfo.hasNextPage ? page.pageInfo.endCursor : null;
      if (page.pageInfo.hasNextPage && !cursor) throw new Error('GitHub suites returned no next cursor');
    } while (cursor);
    commits.push({sha,suites});
  }
  return headsFromResponse({commits,forcePushes},transcriptPushes);
}
