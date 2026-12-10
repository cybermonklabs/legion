import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { replaceIssueFacts } from './replace';

test('replaces all issue rows atomically and leaves other issues alone', () => {
  const db = openStore(':memory:');
  db.run("INSERT INTO steps(issue,id) VALUES ('ACME-1','old'),('ACME-2','keep')");
  const facts = { steps:[{id:'new', task:'t',step:1,role:'implementer',session:'s',started_at:'2026-12-01',ended_at:null,result:'',returned_to:null,start_commit:null,end_commit:null}], spans:[], asks:[], prs:[], heads:[] };
  replaceIssueFacts(db,'ACME-1',facts);
  expect(db.query<{issue:string;id:string}, []>('SELECT issue,id FROM steps ORDER BY issue').all()).toEqual([{issue:'ACME-1',id:'new'},{issue:'ACME-2',id:'keep'}]);
  const bad = {...facts, steps:[null]};
  expect(() => replaceIssueFacts(db,'ACME-1',bad as unknown as typeof facts)).toThrow();
  expect(db.query<{id:string}, []>("SELECT id FROM steps WHERE issue='ACME-1'").get()?.id).toBe('new');
  db.close();
});
