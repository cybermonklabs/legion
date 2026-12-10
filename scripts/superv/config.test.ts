import { expect, test } from 'bun:test';
import { parseConfig, readConfig } from './config';

test('rejects a missing config with its path', async () => {
  await expect(readConfig('/not-a-directory/superv-test.json')).rejects.toThrow('Cannot read configuration');
});

test('rejects malformed projects and accepts a complete configuration', () => {
  expect(() => parseConfig({projects:[{key:'ACME',host:'bad host',repo:'example/app'}],readingIssue:'ACME-1',wakeRole:'operator'})).toThrow();
  expect(parseConfig({projects:[{key:'ACME',host:'host-one',repo:'example/app'}],readingIssue:'ACME-1',wakeRole:'operator'})).toEqual({projects:[{key:'ACME',host:'host-one',repo:'example/app'}],readingIssue:'ACME-1',wakeRole:'operator'});
});
