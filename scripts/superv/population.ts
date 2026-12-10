import { readConfig, type ProjectConfig } from './config';

export interface SessionRow { host: string; title: string | null; session_id: string }
export interface IssueRef { key: string; project: string; repo: string | null; status: string; parent: string | null; root: string | null }
interface DispatchIssue { key: string; project: string; status: string; parent: string | null; resolved_repo?: string | null; repo?: string | null }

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

export async function projects(): Promise<string[]> {
  const config = await readConfig();
  const hosts = config.projects.map(project => `'${project.host}'`).join(',');
  return projectsFromRows(await sql(`SELECT DISTINCT host, NULL AS title, '' AS session_id FROM sessions_latest WHERE host IN (${hosts})`),config.projects);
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
      result[index] = { key: issue.key, project: issue.project, repo: issue.resolved_repo ?? issue.repo ?? null, status: issue.status, parent: issue.parent, root: null };
    }
  }));
  return result;
}

export async function population(since: Date): Promise<IssueRef[]> {
  const config = await readConfig();
  const timestamp = since.toISOString().replace('T', ' ').replace('Z', '');
  const hosts = config.projects.map(project => `'${project.host}'`).join(',');
  const rows = await sql(`SELECT host, title, session_id FROM sessions_latest WHERE host IN (${hosts}) AND (started_at >= parseDateTime64BestEffort('${timestamp}') OR ended_at >= parseDateTime64BestEffort('${timestamp}') OR ended_at IS NULL)`);
  return populationFromRows(rows,config.projects, async key => JSON.parse(await command(['dispatch', 'api', '--path', `/api/v1/issues/${key}`])) as DispatchIssue);
}
