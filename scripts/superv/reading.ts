import type { Store } from './store';

interface AccountRow { issue:string; bucket:string; hours:number | null; rework_hours:number | null; rework_cause:string | null }
interface OutcomeRow { cohort:string; n:number; median_h:number | null; p90_h:number | null; adm_prod_median_h:number | null; adm_prod_p90_h:number | null }
const show = (value: number | null) => value === null ? 'unknown' : value.toFixed(2);

export function renderReading(db: Store, day: string, projects: readonly string[]): string {
  const lines = [`# Ledger reading: ${day}`,'',`Projects: ${projects.join(', ')}`,''];
  const getAccounts = db.query<AccountRow,[string,string]>('SELECT a.issue,a.bucket,a.hours,a.rework_hours,a.rework_cause FROM accounts a JOIN issues i ON i.key=a.issue WHERE a.day=? AND i.project=? ORDER BY a.issue,a.bucket');
  const getOutcomes = db.query<OutcomeRow,[string,string]>('SELECT cohort,n,median_h,p90_h,adm_prod_median_h,adm_prod_p90_h FROM outcome WHERE day=? AND project=? ORDER BY cohort');
  const getMembers = db.query<{cohort:string;issue:string;included:number;reason:string | null},[string,string]>('SELECT cohort,issue,included,reason FROM outcome_members WHERE day=? AND project=? ORDER BY issue');
  const getFailures = db.query<{issue:string;stage:string;reason:string},[string,string]>('SELECT f.issue,f.stage,f.reason FROM source_failures f JOIN issues i ON i.key=f.issue WHERE f.day=? AND i.project=? ORDER BY f.issue');
  const getOpenRework = db.query<{issue:string;since:string;role:string},[string,string]>('SELECT r.issue,r.since,r.role FROM open_rework r JOIN issues i ON i.key=r.issue WHERE r.day=? AND i.project=? ORDER BY r.issue,r.since');
  const getSlotUnknown = db.query<{issue:string;from:string;to:string;idle_wake:number},[string,string]>('SELECT s.issue,s."from",s."to",s.idle_wake FROM slot_unknown s JOIN issues i ON i.key=s.issue WHERE s.day=? AND i.project=? ORDER BY s.issue,s."from"');
  const getWaits = db.query<{issue:string;from:string;to:string | null;reason:string},[string,string]>('SELECT w.issue,w."from",w."to",w.reason FROM dependency_waits w JOIN issues i ON i.key=w.issue WHERE w.day=? AND i.project=? ORDER BY w.issue,w."from"');
  const getStarts = db.query<{issue:string;role:string;started_at:string},[string,string]>('SELECT t.issue,t.role,t.started_at FROM turns t JOIN issues i ON i.key=t.issue WHERE t.gated_start=1 AND i.project=? AND EXISTS (SELECT 1 FROM accounts a WHERE a.day=? AND a.issue=t.issue) ORDER BY t.issue,t.started_at');
  const getSlotCalls=db.query<{issue:string;call_id:string;from:string;to:string;class:string},[string,string]>('SELECT e.issue,e.call_id,e."from",e."to",e.class FROM slot_call_evidence e JOIN issues i ON i.key=e.issue WHERE e.day=? AND i.project=? ORDER BY e.issue,e."from"');
  for (const project of projects) {
    const accounts = getAccounts.all(day,project);
    const outcomes = getOutcomes.all(day,project);
    const members = getMembers.all(day,project);
    const failures = getFailures.all(day,project);
    const openRework = getOpenRework.all(day,project);
    const slotUnknown = getSlotUnknown.all(day,project);
    const waits = getWaits.all(day,project);
    const starts = getStarts.all(project,day);
    const slotCalls=getSlotCalls.all(day,project);
    lines.push(`## ${project}`,'','### Outcome','','| Cohort | Issues | Median hours | 90th percentile hours | Admission to production median | Admission to production 90th percentile |','| --- | ---: | ---: | ---: | ---: | ---: |');
    for (const row of outcomes) {
      const anchor = `#outcome-${project}-${row.cohort}`;
      lines.push(`| ${row.cohort} | [${row.n}](${anchor}) | [${show(row.median_h)}](${anchor}) | [${show(row.p90_h)}](${anchor}) | [${show(row.adm_prod_median_h)}](${anchor}) | [${show(row.adm_prod_p90_h)}](${anchor}) |`);
    }
    for (const row of outcomes) {
      const omitted = members.filter(member => member.cohort === row.cohort && !member.included);
      if (omitted.length) lines.push(`${row.cohort}: ${omitted.length} left out: ${[...new Set(omitted.map(item => item.reason ?? 'unknown'))].join(', ')}.`);
    }
    if (!outcomes.length) lines.push('| unknown | unknown | unknown | unknown | unknown | unknown |');
    const total = accounts.reduce((sum,row) => sum+(row.hours ?? 0),0);
    lines.push('','### Buckets','','| Bucket | Hours | Share |','| --- | ---: | ---: |');
    for (const bucket of [...new Set(accounts.map(row => row.bucket))].sort()) {
      const rows = accounts.filter(row => row.bucket === bucket);
      const unknown = rows.some(row => row.hours === null);
      const hours = rows.reduce((sum,row) => sum+(row.hours ?? 0),0);
      const anchor = `#bucket-${project}-${bucket}`;
      lines.push(`| ${bucket} | [${unknown ? 'unknown' : show(hours)}](${anchor}) | [${unknown || total === 0 ? 'unknown' : `${(hours/total*100).toFixed(1)}%`}](${anchor}) |`);
    }
    if (!accounts.length) lines.push('| unknown | unknown | unknown |');
    lines.push('','Unknown slot-state hours are not counted in another bucket. Idle-wake evidence is shown beside those intervals.','','### Rows','');
    if (failures.length) {
      lines.push('### Unread sources','');
      for (const failure of failures) lines.push(`- ${failure.issue}: ${failure.stage} — ${failure.reason}`);
      lines.push('');
    }
    for (const row of outcomes) {
      const included = members.filter(member => member.cohort === row.cohort && member.included);
      lines.push(`<a id="outcome-${project}-${row.cohort}"></a>`,`${row.cohort}: ${included.length ? included.map(member => `[${member.issue}](#row-${member.issue})`).join(', ') : 'unknown'}`,'');
    }
    for (const bucket of [...new Set(accounts.map(row => row.bucket))].sort()) {
      lines.push(`<a id="bucket-${project}-${bucket}"></a>`,`${bucket}: ${accounts.filter(row => row.bucket === bucket).map(row => `[${row.issue}](#row-${row.issue})`).join(', ')}`,'');
    }
    for (const issue of [...new Set(accounts.map(row => row.issue))]) {
      lines.push(`<a id="row-${issue}"></a>`,`**${issue}**`);
      for (const row of accounts.filter(item => item.issue === issue)) lines.push(`- ${row.bucket}: ${show(row.hours)}${row.rework_cause ? ` (${row.rework_cause})` : ''}`);
      for (const interval of openRework.filter(item => item.issue === issue)) lines.push(`- rework, open since ${interval.since}, waiting on ${interval.role}'s next step`);
      for (const interval of slotUnknown.filter(item => item.issue === issue)) lines.push(`- unknown (slot state): ${interval.from} to ${interval.to}${interval.idle_wake ? ' (idle-wake evidence)' : ''}`);
      for (const wait of waits.filter(item => item.issue === issue)) lines.push(`- dependency ${wait.reason}: ${wait.from} to ${wait.to ?? 'open'}`);
      for (const start of starts.filter(item => item.issue === issue)) lines.push(`- gated start (${start.role}): ${start.started_at}`);
      for (const call of slotCalls.filter(item => item.issue === issue)) lines.push(`- ${call.class} evidence, call ${call.call_id}: ${call.from} to ${call.to}`);
      lines.push('');
    }
  }
  return lines.join('\n');
}
