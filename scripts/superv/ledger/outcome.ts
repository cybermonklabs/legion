export interface OutcomeAccount { project:string; issue:string; started_at:string; merged_at:string | null; clock:number | 'unknown'; admission_to_production:number | null; unknownReason?:string }
type Cohort = 'started_in_window' | 'started_before';
function stats(values: number[]): {median:number | 'unknown'; p90:number | 'unknown'} {
  const sorted = [...values].sort((a,b) => a-b);
  if (!sorted.length) return {median:'unknown',p90:'unknown'};
  const middle = Math.floor(sorted.length/2);
  const median = sorted.length % 2 ? sorted[middle] : (sorted[middle-1]+sorted[middle])/2;
  return {median,p90:sorted[Math.ceil(sorted.length*0.9)-1]};
}
export function outcome(project: string, accounts: readonly OutcomeAccount[], day: string) {
  const end = Date.parse(`${day}T00:00:00Z`) + 86_400_000;
  const start = end - 7*86_400_000;
  const inWindow = accounts.filter(row => row.project === project && row.merged_at !== null && Date.parse(row.merged_at) >= start && Date.parse(row.merged_at) < end);
  return (['started_in_window','started_before'] as Cohort[]).map(cohort => {
    const rows = inWindow.filter(row => (Date.parse(row.started_at) >= start) === (cohort === 'started_in_window') && row.clock !== 'unknown');
    const missing = accounts.filter(row => row.project === project && row.clock === 'unknown' && Date.parse(row.started_at) < end && (Date.parse(row.started_at) >= start) === (cohort === 'started_in_window'));
    const left_out: Record<string,number> = {};
    for (const row of missing) {
      const reason = row.unknownReason ?? 'unknown';
      left_out[reason] = (left_out[reason] ?? 0)+1;
    }
    const clock = stats(rows.flatMap(row => typeof row.clock === 'number' ? [row.clock] : []));
    const production = stats(rows.flatMap(row => row.admission_to_production === null ? [] : [row.admission_to_production]));
    return {cohort,n:rows.length,median_h:clock.median,p90_h:clock.p90,adm_prod_median_h:production.median,adm_prod_p90_h:production.p90,left_out};
  });
}
