import { expect, test } from 'bun:test';
import { outcome } from './outcome';

test('splits merged issues into start cohorts and reports missing production data', () => {
  const rows = outcome('ACME',[
    {project:'ACME',issue:'ACME-1',started_at:'2026-12-08T00:00:00Z',merged_at:'2026-12-10T00:00:00Z',clock:48,admission_to_production:null},
    {project:'ACME',issue:'ACME-2',started_at:'2026-11-20T00:00:00Z',merged_at:'2026-12-09T00:00:00Z',clock:120,admission_to_production:130},
    {project:'OTHER',issue:'OTHER-1',started_at:'2026-12-08T00:00:00Z',merged_at:'2026-12-10T00:00:00Z',clock:99,admission_to_production:null},
  ],'2026-12-10');
  expect(rows).toEqual([
    {cohort:'started_in_window',n:1,median_h:48,p90_h:48,adm_prod_median_h:'unknown',adm_prod_p90_h:'unknown',left_out:{}},
    {cohort:'started_before',n:1,median_h:120,p90_h:120,adm_prod_median_h:130,adm_prod_p90_h:130,left_out:{}},
  ]);
});


test('unknown pull requests are left out of the median and counted with their reason', () => {
  const rows = outcome('ACME',[
    {project:'ACME',issue:'ACME-1',started_at:'2026-12-08T00:00:00Z',merged_at:'2026-12-10T00:00:00Z',clock:2,admission_to_production:null},
    {project:'ACME',issue:'ACME-2',started_at:'2026-12-09T00:00:00Z',merged_at:null,clock:'unknown',admission_to_production:null,unknownReason:'pull requests not read (GitHub budget)'},
  ],'2026-12-10');
  expect(rows[0].median_h).toBe(2);
  expect(rows[0].left_out).toEqual({'pull requests not read (GitHub budget)':1});
});