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
  for (const project of projects) {
    const accounts = getAccounts.all(day,project);
    const outcomes = getOutcomes.all(day,project);
    const members = getMembers.all(day,project);
    const failures = getFailures.all(day,project);
    const openRework = getOpenRework.all(day,project);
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
    lines.push('','Hand-off wait may include slot wait when the slot source is missing.','','### Rows','');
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
      lines.push('');
    }
  }
  return lines.join('\n');
}
