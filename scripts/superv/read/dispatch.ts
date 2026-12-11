import { fetchIssueEvents } from '../../dispatch/ask-census';
import type { DispatchClient } from '../../../packages/envoy-client/src/dispatch-http';

export interface Event {
  type: string;
  created_at: string;
  actor?: { kind: string; id: string };
  payload?: { status?: string; changed?: string[]; [key: string]: unknown };
}
export interface Step { id: string; task: string; step: number; role: string; returned_to: number | null; [key: string]: unknown }
interface StepsResponse { issue: string; tasks: { steps: Step[] }[] }
export interface AskRecord { id:string; created_at:string; asked_of:string | null; answer:{at:string} | null; resolution:{at:string} | null }
export function asksFromResponse(issue: string, asks: readonly AskRecord[]) {
  return asks.map(ask => ({issue,id:ask.id,opened_at:ask.created_at,answered_at:ask.answer?.at ?? ask.resolution?.at ?? null,asked_of:ask.asked_of ?? null}));
}


export function stepsFromResponse(response: StepsResponse): Step[] {
  return response.tasks.flatMap(task => task.steps);
}
export function statusSpansFromEvents(issue: string, events: readonly Event[]): { issue: string; status: string; from: string; to: string | null }[] {
  const spans: { issue: string; status: string; from: string; to: string | null }[] = [];
  for (const event of events) {
    const status = event.payload?.status;
    if (!status || (event.type !== 'issue.created' && !event.payload?.changed?.includes('status'))) continue;
    if (spans.at(-1)?.status === status) continue;
    const previous = spans.at(-1);
    if (previous) previous.to = event.created_at;
    spans.push({ issue, status, from: event.created_at, to: null });
  }
  return spans;
}
const resultLink=/https?:\/\/github\.com\/[^\s/()]+\/[^\s/()]+\/(?:commit\/[0-9a-f]{7,40}\b|pull\/\d+\b|actions\/runs\/\d+\b|runs\/\d+\b)|dispatch:\/\/[A-Za-z0-9-]+\/(?:result\/[^\s)]+|artifact\/[^\s)@]+@v\d+\b)|https?:\/\/[^\s)]+\/api\/v1\/results\/[^\s)]+/i;

export function changesFromEvents(issue: string, events: readonly Event[], sessions: readonly string[], reportIds:readonly string[] = []) {
  const workers = new Set(sessions);
  const reports = new Set(reportIds);
  return events.filter(event => {
    if (event.type === 'artifact.version') return true;
    if (event.type === 'handoff.recorded' && typeof event.payload?.handoff_id === 'string' && reports.has(event.payload.handoff_id)) return true;
    if (event.actor?.kind !== 'session' || !workers.has(event.actor.id)) return false;
    if (event.type === 'result.recorded') return true;
    if (event.type !== 'comment.created' && event.type !== 'message.created') return false;
    if (typeof event.payload?.id === 'string' && reports.has(event.payload.id)) return true;
    return typeof event.payload?.body === 'string' && resultLink.test(event.payload.body);
  }).map(event => ({ issue, at: event.created_at, kind: event.type, actor: event.actor?.id ?? null, event }));
}
async function api<T>(path: string): Promise<T> {
  const process = Bun.spawn(['dispatch', 'api', '--path', path], { stdout: 'pipe', stderr: 'pipe' });
  const [out, err, status] = await Promise.all([new Response(process.stdout).text(), new Response(process.stderr).text(), process.exited]);
  if (status !== 0) throw new Error(`dispatch api ${path}: ${err}`);
  return JSON.parse(out) as T;
}
export async function readSteps(key: string): Promise<Step[]> {
  return stepsFromResponse(await api<StepsResponse>(`/api/v1/issues/${encodeURIComponent(key)}/steps`));
}
export async function readEvents(client: DispatchClient, key: string): Promise<Event[]> {
  return await fetchIssueEvents(client, key) as unknown as Event[];
}
export async function readStatusSpans(client: DispatchClient, key: string) {
  return statusSpansFromEvents(key, await readEvents(client, key));
}
export async function readChanges(client: DispatchClient, key: string, sessions: readonly string[], reportIds:readonly string[] = []) {
  return changesFromEvents(key, await readEvents(client, key), sessions, reportIds);
}
export async function readAsks(key: string) {
  return asksFromResponse(key,await api<AskRecord[]>(`/api/v1/issues/${encodeURIComponent(key)}/asks`));
}
