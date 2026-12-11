import type { Event } from './dispatch';

export interface DependencyHistory {key:string;events:readonly Event[]}
export interface DependencyWait {from:string;to:string | null;reason:string}
const issueEvents:Record<string,true> = {'issue.created':true,'issue.updated':true,'issue.closed':true,'issue.reopened':true};

export function dependencyKeys(events:readonly Event[],currentChildren:readonly string[]):string[] {
  const keys=new Set(currentChildren);
  for (const event of events) {
    const blocked=event.payload?.blocked_by;
    if (Array.isArray(blocked)) for (const key of blocked) if (typeof key === 'string') keys.add(key);
    if (event.type.startsWith('child.') && typeof event.payload?.child_key === 'string') keys.add(event.payload.child_key);
  }
  return [...keys].sort();
}

export function waitsFromEvents(issue:string,parentEvents:readonly Event[],histories:readonly DependencyHistory[],currentChildren:readonly string[]):DependencyWait[] {
  const keys=dependencyKeys(parentEvents,currentChildren);
  const parentCreation=parentEvents.find(event => event.type === 'issue.created');
  if (!parentCreation || !Array.isArray(parentCreation.payload?.blocked_by)) throw new Error('parent dependency history missing');
  const byKey=new Map(histories.map(history => [history.key,history.events]));
  const waits:DependencyWait[]=[];
  for (const key of keys) {
    const events=byKey.get(key);
    if (!events?.some(event => event.type === 'issue.created' && typeof event.payload?.status === 'string' && 'parent' in event.payload)) throw new Error(`dependency history missing for ${key}`);
    const changes=[...parentEvents.filter(event => issueEvents[event.type] || (event.type === 'child.status' && event.payload?.child_key === key)).map(event => ({event,parent:true})),...events.filter(event => issueEvents[event.type]).map(event => ({event,parent:false}))].sort((a,b) => Date.parse(a.event.created_at)-Date.parse(b.event.created_at));
    let blocked=false,status:string | null=null,parent:string | null=null;
    const active:{blocker:string | null;child:string | null}={blocker:null,child:null};
    for (let i=0;i<changes.length;) {
      const at=changes[i].event.created_at;
      const instant=Date.parse(at);
      while (i<changes.length && Date.parse(changes[i].event.created_at) === instant) {
        const {event,parent:isParent}=changes[i++];
        const payload=event.payload;
        if (isParent) {
          if (event.type === 'child.status' && typeof payload?.to === 'string') status=payload.to;
          if (Array.isArray(payload?.blocked_by)) blocked=payload.blocked_by.includes(key);
        } else if (payload) {
          if (typeof payload.status === 'string') status=payload.status;
          if ('parent' in payload) parent=typeof payload.parent === 'string' ? payload.parent : null;
        }
      }
      for (const kind of ['blocker','child'] as const) {
        const holds=kind === 'blocker' ? blocked && status !== 'done' : parent === issue && status !== 'done';
        if (holds && active[kind] === null) active[kind]=at;
        if (!holds && active[kind] !== null) { waits.push({from:active[kind]!,to:at,reason:`${kind}: ${key}`}); active[kind]=null; }
      }
    }
    for (const kind of ['blocker','child'] as const) if (active[kind] !== null) waits.push({from:active[kind]!,to:null,reason:`${kind}: ${key}`});
  }
  return waits.sort((a,b) => Date.parse(a.from)-Date.parse(b.from) || a.reason.localeCompare(b.reason));
}
