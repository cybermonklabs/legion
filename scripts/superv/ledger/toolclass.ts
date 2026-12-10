export type ToolClass = 'local_test_build' | 'remote_wait' | 'credential_wait' | 'git_merge' | 'other';

export const patterns: {class: ToolClass; expression: RegExp; match: string; nonmatch: string}[] = [
  {class:'local_test_build',expression:/^(?:bun (?:test|run (?:test|build))|npm (?:test|run (?:test|build))|cargo (?:test|build|check)|go (?:test|build|vet)|make(?:\s|$)|pytest(?:\s|$)|tsc(?:\s|$))/,match:'bun test scripts/superv',nonmatch:'bun run status'},
  {class:'remote_wait',expression:/^(?:gh (?:run watch|pr checks)|kubectl (?:wait|rollout status)|sleep)(?:\s|$)/,match:'gh run watch 123',nonmatch:'gh run view 123'},
  {class:'credential_wait',expression:/^(?:secret-run|dispatch login|gh auth login)(?:\s|$)/,match:'dispatch login',nonmatch:'dispatch read --issue ACME-1'},
  {class:'git_merge',expression:/^(?:git (?:merge|rebase|cherry-pick)|jj (?:rebase|resolve|squash))(?:\s|$)/,match:'git merge origin/main',nonmatch:'git show HEAD'},
];

export function segments(command: string): string[] {
  const result: string[] = [];
  let start = 0;
  let quote: "'" | '"' | null = null;
  let escaped = false;
  for (let i = 0; i < command.length; i++) {
    const ch = command[i];
    if (escaped) { escaped = false; continue; }
    if (ch === '\\' && quote !== "'") { escaped = true; continue; }
    if (quote) { if (ch === quote) quote = null; continue; }
    if (ch === "'" || ch === '"') { quote = ch; continue; }
    const pair = command.slice(i,i+2);
    if (ch === ';' || pair === '&&' || pair === '||') {
      const item = command.slice(start,i).trim();
      if (item) result.push(item);
      if (ch !== ';') i++;
      start = i+1;
    }
  }
  const last = command.slice(start).trim();
  if (last) result.push(last);
  return result;
}

export function classify(command: string): ToolClass {
  const first = segments(command).find(segment => !/^cd(?:\s|$)/.test(segment));
  if (!first) return 'other';
  return patterns.find(pattern => pattern.expression.test(first))?.class ?? 'other';
}
