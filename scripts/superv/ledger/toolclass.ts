export type ToolClass = 'local_test_build' | 'remote_wait' | 'credential_wait' | 'git_merge' | 'other';

export const patterns: {class: ToolClass; expression: RegExp; match: string; nonmatch: string}[] = [
  {class:'local_test_build',expression:/^(?:bun (?:test|run (?:test|build))|npm (?:test|run (?:test|build))|cargo (?:test|build|check)|go (?:test|build|vet)|make(?:\s|$)|pytest(?:\s|$)|tsc(?:\s|$))/,match:'bun test scripts/superv',nonmatch:'bun run status'},
  {class:'remote_wait',expression:/^(?:(?:[A-Za-z_][A-Za-z0-9_]*=\S+\s+)*kubectl(?:\s+\S+)*\s+(?:wait|rollout\s+status)|gh (?:run watch|pr checks)|sleep)(?:\s|$)/,match:'KUBECONFIG=/tmp/config kubectl --context demo -n jobs wait --for=condition=complete job/example',nonmatch:'KUBECONFIG=/tmp/config kubectl --context demo -n jobs get job/example'},
  {class:'credential_wait',expression:/^(?:secret-run|dispatch login|gh auth login)(?:\s|$)/,match:'dispatch login',nonmatch:'dispatch read --issue ACME-1'},
  {class:'git_merge',expression:/^(?:git|jj)(?:\s|$)/,match:'git merge origin/main',nonmatch:'gh pr view 123'},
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

function withoutHereDocs(command:string):string {
  const result:string[] = [];
  const pending:{end:string;stripTabs:boolean}[] = [];
  for (const line of command.split('\n')) {
    if (pending.length) {
      if ((pending[0].stripTabs ? line.replace(/^\t+/, '') : line) === pending[0].end) pending.shift();
      continue;
    }
    result.push(line);
    let quote:"'" | '"' | null = null;
    let escaped=false;
    for (let i=0;i<line.length;i++) {
      const ch=line[i];
      if (escaped) { escaped=false; continue; }
      if (ch === '\\' && quote !== "'") { escaped=true; continue; }
      if (quote) { if (ch === quote) quote=null; continue; }
      if (ch === "'" || ch === '"') { quote=ch; continue; }
      if (ch !== '<' || line[i+1] !== '<' || line[i+2] === '<') continue;
      const match=/^<<(-?)\s*(?:'([^']+)'|"([^"]+)"|([A-Za-z_][A-Za-z0-9_]*))/.exec(line.slice(i));
      if (match) { pending.push({end:match[2] ?? match[3] ?? match[4],stripTabs:match[1] === '-'}); i+=match[0].length-1; }
    }
  }
  return result.join('\n');
}

function shellCommands(command:string):string[] {
  const out:string[] = [];
  let current = '';
  let quote: "'" | '"' | null = null;
  let escaped = false;
  const flush = () => { if (current.trim()) out.push(current.trim()); current = ''; };
  for (let i=0;i<command.length;i++) {
    const ch=command[i];
    if (escaped) { current+=ch; escaped=false; continue; }
    if (ch === '\\' && quote !== "'") { current+=ch; escaped=true; continue; }
    if (ch === '$' && command[i+1] === '(' && quote !== "'") {
      let depth=1,j=i+2,innerQuote: "'" | '"' | null = null,innerEscape=false;
      for (;j<command.length && depth>0;j++) {
        const next=command[j];
        if (innerEscape) { innerEscape=false; continue; }
        if (next === '\\' && innerQuote !== "'") { innerEscape=true; continue; }
        if (innerQuote) { if (next === innerQuote) innerQuote=null; continue; }
        if (next === "'" || next === '"') { innerQuote=next; continue; }
        if (next === '(') depth++;
        if (next === ')') depth--;
      }
      if (depth === 0) { out.push(...shellCommands(command.slice(i+2,j-1))); current+='value'; i=j-1; continue; }
    }
    if (quote) { current+=ch; if (ch === quote) quote=null; continue; }
    if (ch === "'" || ch === '"') { quote=ch; current+=ch; continue; }
    if (ch === ';' || ch === '|' || ch === '\n' || ch === '(' || ch === ')' || (ch === '&' && command[i+1] === '&')) {
      flush();
      if ((ch === '|' || ch === '&') && command[i+1] === ch) i++;
      continue;
    }
    current+=ch;
  }
  flush();
  return out;
}

export function classify(command: string): ToolClass {
  const priority:ToolClass[] = ['remote_wait','credential_wait','local_test_build','git_merge','other'];
  const classes=shellCommands(withoutHereDocs(command)).map(part => {
    const executable=part.replace(/^(?:(?:do|then|else|if|while|!)\s+)*/, '').replace(/^(?:(?:export\s+)?[A-Za-z_][A-Za-z0-9_]*=(?:'[^']*'|"[^"]*"|\S+)\s+)*/, '');
    if (/^(?:cd|export)(?:\s|$)/.test(executable)) return 'other';
    return patterns.find(pattern => pattern.expression.test(executable))?.class ?? 'other';
  });
  return priority.find(kind => classes.includes(kind)) ?? 'other';
}
