import { expect, test } from 'bun:test';
import { openStore } from './store';
import { renderReading } from './reading';

test('renders project outcomes and bucket rows, with unknown distinct from zero and links to source rows', () => {
  const db = openStore(':memory:');
  db.run("INSERT INTO issues(key,project,repo,status) VALUES('ACME-1','ACME','example/app','done')");
  db.run("INSERT INTO accounts(day,issue,bucket,hours,rework_hours,rework_cause) VALUES('2026-12-10','ACME-1','agent_work',2,0,NULL),('2026-12-10','ACME-1','slot_wait',NULL,0,'no slot source')");
  db.run("INSERT INTO outcome(day,project,cohort,n,median_h,p90_h,adm_prod_median_h,adm_prod_p90_h) VALUES('2026-12-10','ACME','started_in_window',1,2,2,NULL,NULL)");
  const reading = renderReading(db,'2026-12-10',['ACME']);
  expect(reading).toContain('## ACME');
  expect(reading).toContain('Outcome');
  expect(reading).toContain('Buckets');
  expect(reading).toContain('unknown');
  expect(reading).toContain('no slot source');
  expect(reading).toContain('](#row-ACME-1)');
  expect(reading).toContain('id="row-ACME-1"');
  db.close();
});

test('shows the count and reason omitted from the outcome', () => {
  const db = openStore(':memory:');
  db.run("INSERT INTO issues(key,project) VALUES('ACME-1','ACME')");
  db.run("INSERT INTO outcome(day,project,cohort,n) VALUES('2026-12-10','ACME','started_in_window',0)");
  db.run("INSERT INTO outcome_members(day,project,cohort,issue,included,reason) VALUES('2026-12-10','ACME','started_in_window','ACME-1',0,'pull requests not read (GitHub budget)')");
  const reading = renderReading(db,'2026-12-10',['ACME']);
  expect(reading).toContain('1 left out');
  expect(reading).toContain('pull requests not read (GitHub budget)');
  db.close();
});

test('reports sources that could not be read instead of omitting their issues', () => {
  const db = openStore(':memory:');
  db.run("INSERT INTO issues(key,project) VALUES('ACME-1','ACME')");
  db.run("INSERT INTO source_failures(day,issue,stage,reason) VALUES('2026-12-10','ACME-1','steps','request failed')");
  const reading=renderReading(db,'2026-12-10',['ACME']);
  expect(reading).toContain('ACME-1');
  expect(reading).toContain('steps');
  expect(reading).toContain('request failed');
  db.close();
});

test('the reading marks an unfinished rework interval as open', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO issues(key,project) VALUES('ACME-1','ACME')");
  db.run("INSERT INTO accounts(day,issue,bucket,hours) VALUES('2026-12-10','ACME-1','agent_work',1)");
  db.run("INSERT INTO open_rework(day,issue,since,role) VALUES('2026-12-10','ACME-1','2026-12-09T12:00:00Z','reviewer')");
  const reading=renderReading(db,'2026-12-10',['ACME']);
  expect(reading).toContain("rework, open since 2026-12-09T12:00:00Z, waiting on reviewer's next step");
  db.close();
});

test('shows slot-state unknown time and idle-wake evidence without counting it as idle', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO issues(key,project) VALUES('ACME-1','ACME')");
  db.run("INSERT INTO accounts(day,issue,bucket,hours,rework_cause) VALUES('2026-12-10','ACME-1','unknown',2,'slot state')");
  db.run("INSERT INTO slot_unknown(day,issue,\"from\",\"to\",idle_wake) VALUES('2026-12-10','ACME-1','2026-12-10T01:00:00Z','2026-12-10T03:00:00Z',1)");
  const reading=renderReading(db,'2026-12-10',['ACME']);
  expect(reading).toContain('unknown (slot state)');
  expect(reading).toContain('idle-wake evidence');
  expect(reading).toContain('2026-12-10T01:00:00Z');
  db.close();
});

test('shows dependency windows and gated-start evidence beside slot uncertainty', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO issues(key,project) VALUES('ACME-1','ACME')");
  db.run("INSERT INTO accounts(day,issue,bucket,hours) VALUES('2026-12-10','ACME-1','unknown',1)");
  db.run("INSERT INTO dependency_waits(day,issue,\"from\",\"to\",reason) VALUES('2026-12-10','ACME-1','2026-12-10T01:00:00Z','2026-12-10T02:00:00Z','child: ACME-2')");
  db.run("INSERT INTO turns(issue,session,role,started_at,gated_start) VALUES('ACME-1','s','implementer','2026-12-10T03:00:00Z',1)");
  const reading=renderReading(db,'2026-12-10',['ACME']);
  expect(reading).toContain('child: ACME-2');
  expect(reading).toContain('gated start');
  expect(reading).toContain('2026-12-10T03:00:00Z');
  db.close();
});

test('shows a remote wait call as evidence beside unknown slot hours', () => {
  const db=openStore(':memory:');
  db.run("INSERT INTO issues(key,project) VALUES('ACME-1','ACME')");
  db.run("INSERT INTO accounts(day,issue,bucket,hours) VALUES('2026-12-10','ACME-1','unknown',1)");
  db.run("INSERT INTO slot_call_evidence(day,issue,call_id,\"from\",\"to\",class) VALUES('2026-12-10','ACME-1','call-one','2026-12-10T01:00:00Z','2026-12-10T01:30:00Z','remote_wait')");
  const reading=renderReading(db,'2026-12-10',['ACME']);
  expect(reading).toContain('remote_wait evidence');
  expect(reading).toContain('call-one');
  db.close();
});
