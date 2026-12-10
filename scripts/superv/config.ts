import { homedir } from 'node:os';
import { join } from 'node:path';

export interface ProjectConfig { key: string; host: string; repo: string }
export interface Config { projects: ProjectConfig[]; readingIssue: string; wakeRole: string }

export async function readConfig(path = join(homedir(),'.config/superv/config.json')): Promise<Config> {
  let raw: unknown;
  try { raw = JSON.parse(await Bun.file(path).text()); }
  catch (error) { throw new Error(`Cannot read configuration at ${path}: ${String(error)}`); }
  return parseConfig(raw);
}

export function parseConfig(raw: unknown): Config {
  if (!raw || typeof raw !== 'object' || !('projects' in raw) || !Array.isArray(raw.projects) || raw.projects.length === 0 || !('readingIssue' in raw) || typeof raw.readingIssue !== 'string' || !('wakeRole' in raw) || typeof raw.wakeRole !== 'string') throw new Error('Configuration requires projects, readingIssue and wakeRole');
  const projects: ProjectConfig[] = raw.projects.map((project: unknown) => {
    if (!project || typeof project !== 'object' || !('key' in project) || typeof project.key !== 'string' || !/^[A-Z][A-Z0-9]*$/.test(project.key) || !('host' in project) || typeof project.host !== 'string' || !/^[a-zA-Z0-9_-]+$/.test(project.host) || !('repo' in project) || typeof project.repo !== 'string' || !/^[a-zA-Z0-9_.-]+\/[a-zA-Z0-9_.-]+$/.test(project.repo)) throw new Error('Each project requires key, host and repo');
    return {key: project.key,host: project.host,repo: project.repo};
  });
  if (!/^[A-Z][A-Z0-9]*-\d+$/.test(raw.readingIssue) || !raw.wakeRole) throw new Error('Configuration has an invalid readingIssue or wakeRole');
  return {projects,readingIssue:raw.readingIssue,wakeRole:raw.wakeRole};
}
