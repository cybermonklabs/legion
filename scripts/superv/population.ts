import { readConfig, type ProjectConfig } from './config';

export interface SessionRow { host: string; title: string | null; session_id: string }
export interface IssueRef { key: string; project: string; repo: string | null; status: string; parent: string | null; root: string | null; sessions: SessionRow[]; linkedPrs: {repo:string;number:number}[]; children:string[] | null; updatedAt:string | null; closedAt:string | null }
interface DispatchIssue { key: string; project: string; status: string; parent: string | null; resolved_repo?: string | null; repo?: string | null; pull_request?: {repo:string;number:number} | null; external_links?: {url:string}[]; children?:{key:string}[]; updated_at?:string; closed_at?:string | null }
export type ReadOperation = <T>(source:string,read:() => Promise<T>) => Promise<T>;
const direct:ReadOperation = (_source,read) => read();

async function command(args: string[]): Promise<string> {
  const proc = Bun.spawn(args, { stdout: 'pipe', stderr: 'pipe' });
  const [out, err, exit] = await Promise.all([new Response(proc.stdout).text(), new Response(proc.stderr).text(), proc.exited]);
  if (exit !== 0) throw new Error(`${args[0]} exited ${exit}: ${err}`);
  return out;
}

async function sql(query: string): Promise<SessionRow[]> {
  const text = await command(['tq', 'sql', `${query} FORMAT JSONEachRow`]);
  return text.split('\n').filter(Boolean).map(line => JSON.parse(line) as SessionRow);
}

export function projectsFromRows(rows: readonly SessionRow[], projects: readonly ProjectConfig[]): string[] {
  const present = new Set(rows.map(row => row.host));
  return projects.filter(project => present.has(project.host)).map(project => project.key).sort();
}

export function configuredProjects(rows:readonly SessionRow[],projects:readonly ProjectConfig[]):string[] {
  if (!rows.length) throw new Error('no observed hosts returned by the transcript store');
  const known=new Set(projects.map(project => project.host));
  const missing=[...new Set(rows.map(row => row.host).filter(host => !known.has(host)))];
  if (missing.length) throw new Error(`missing project configuration for host(s): ${missing.join(', ')}`);
  return projectsFromRows(rows,projects);
}

export async function projects(retry:ReadOperation = direct): Promise<string[]> {
  const config = await readConfig();
  const rows=await retry('projects',() => sql("SELECT DISTINCT host, NULL AS title, '' AS session_id FROM sessions_latest WHERE host LIKE 'legion-%'"));
  return configuredProjects(rows,config.projects);
}

export async function populationFromRows(rows: readonly SessionRow[], projects: readonly ProjectConfig[], readIssue: (key: string) => Promise<DispatchIssue>): Promise<IssueRef[]> {
  const hosts = new Map(projects.map(project => [project.host,project.key]));
  const keys = [...new Set(rows.flatMap(row => {
    const project = hosts.get(row.host);
    if (!project) return [];
    const match = /^Legion .+ · ([A-Z][A-Z0-9]*-\d+)$/.exec(row.title ?? '');
    return match && match[1].split('-')[0] === project ? [match[1]] : [];
  }))].sort();
  const result: IssueRef[] = new Array(keys.length);
  let next = 0;
  await Promise.all(Array.from({ length: Math.min(8, keys.length) }, async () => {
    while (next < keys.length) {
      const index = next++;
      const issue = await readIssue(keys[index]);
      const repo = issue.resolved_repo ?? issue.repo ?? null;
      const linked = new Map<string,{repo:string;number:number}>();
      if (issue.pull_request) linked.set(`${issue.pull_request.repo}#${issue.pull_request.number}`,{repo:issue.pull_request.repo,number:issue.pull_request.number});
      for (const link of issue.external_links ?? []) {
        try {
          const url = new URL(link.url);
          const match = /^\/([^/]+\/[^/]+)\/pull\/(\d+)\/?$/.exec(url.pathname);
          if (url.hostname === 'github.com' && match) linked.set(`${match[1]}#${match[2]}`,{repo:match[1],number:Number(match[2])});
        } catch { /* A non-URL external link is not a pull request. */ }
      }
      const sessions = rows.filter(row => row.title?.endsWith(` · ${issue.key}`) && hosts.get(row.host) === issue.project);
      result[index] = { key: issue.key, project: issue.project, repo, status: issue.status, parent: issue.parent, root: null, sessions, linkedPrs:[...linked.values()], children:Array.isArray(issue.children) ? issue.children.map(child => child.key) : null, updatedAt:issue.updated_at ?? null, closedAt:issue.closed_at ?? null };
    }
  }));
  return result;
}

export async function population(since: Date, only?:readonly string[], retry:ReadOperation = direct): Promise<IssueRef[]> {
  const config = await readConfig();
  const timestamp = since.toISOString().replace('T', ' ').replace('Z', '');
  const hosts = "host LIKE 'legion-%'";
  const expression = "extract(ifNull(title,''), '· ([A-Z][A-Z0-9]*-[0-9]+)$')";
  if (only?.some(key => !/^[A-Z][A-Z0-9]*-\d+$/.test(key))) throw new Error('invalid issue key');
  const filter = only ? `${expression} IN (${only.map(key => `'${key}'`).join(',')})` : `${expression} IN (SELECT DISTINCT ${expression} FROM sessions_latest WHERE ${hosts} AND (started_at >= parseDateTime64BestEffort('${timestamp}') OR ended_at >= parseDateTime64BestEffort('${timestamp}') OR ended_at IS NULL) AND ${expression} != '')`;
  const rows = await retry('population',() => sql(`SELECT host, title, session_id FROM sessions_latest WHERE ${hosts} AND ${filter}`));
  configuredProjects(rows,config.projects);
  const result = await populationFromRows(rows,config.projects, async key => retry('issue',async () => JSON.parse(await command(['dispatch', 'api', '--path', `/api/v1/issues/${key}`])) as DispatchIssue));
  if (only) {
    const found = new Set(result.map(issue => issue.key));
    const missing = only.filter(key => !found.has(key));
    if (missing.length) throw new Error(`No configured session found for: ${missing.join(', ')}`);
  }
  return result;
}
