import { expect, test } from 'bun:test';
import { openStore } from '../store';
import { reserveBudget, settleBudget, headsFromResponse, matchesIssue, readPrs } from './github';

test('refuses a reservation beyond 150 points and learns each call kind cost', () => {
  const db = openStore(':memory:');
  const at = new Date('2026-12-10T12:00:00Z');
  const first = reserveBudget(db,'heads',2,at);
  expect(first).not.toBeNull();
  settleBudget(db,first!,7);
  const second = reserveBudget(db,'heads',2,at);
  expect(second).not.toBeNull();
  const row = db.query<{note:string}, [string]>('SELECT note FROM runs WHERE id = ?').get(second!);
  expect(row?.note).toBe('7');
  expect(reserveBudget(db,'large',137,at)).toBeNull();
  db.close();
});

test('finds a pull request by the exact worker head', async () => {
  const reader = {
    graphql: async <T>(_kind: string, _estimate: number, query: string, variables: Record<string, string | number | null>): Promise<T> => {
      expect(query).toContain('headRefName:$head');
      expect(variables.head).toBe('legion/ACME-12');
      return {repository:{pullRequests:{nodes:[{number:42,headRefName:'legion/ACME-12',body:'',createdAt:'2026-12-01T00:00:00Z',mergedAt:null,closedAt:null}],pageInfo:{hasNextPage:false,endCursor:null}}}} as T;
    },
  };
  expect((await readPrs(reader,'example/app','ACME-12')).map(pr => pr.number)).toEqual([42]);
});

test('matches exact issue references', () => {
  expect(matchesIssue({headRefName:'legion/ACME-1',body:''},'ACME-1')).toBe(true);
  expect(matchesIssue({headRefName:'other',body:'Dispatch: ACME-1\n'},'ACME-1')).toBe(true);
  expect(matchesIssue({headRefName:'other',body:'Dispatch: ACME-12\n'},'ACME-1')).toBe(false);
});

test('force-push event takes precedence over first check creation', () => {
  const heads = headsFromResponse({commits:[{sha:'abc',suites:[{createdAt:'2026-12-10T01:00:00Z',completedAt:'2026-12-10T01:10:00Z',conclusion:'SUCCESS'}]}],forcePushes:[{sha:'abc',createdAt:'2026-12-10T00:50:00Z'}]}, []);
  expect(heads).toEqual([{sha:'abc',pushed_at:'2026-12-10T00:50:00Z',checks_started_at:'2026-12-10T01:00:00Z',checks_settled_at:'2026-12-10T01:10:00Z',conclusion:'SUCCESS'}]);
});
