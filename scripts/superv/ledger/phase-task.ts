const phaseForRole:Record<string,string> = {planner:'planning',implementer:'implementing',tester:'testing',reviewer:'reviewing'};

export function isPhaseTask(inputRole:string,text:string | null | undefined,issue:string,stepRole:string):boolean {
  if (inputRole !== 'user' || !text || text.includes('Resume the existing phase work.')) return false;
  const expected=phaseForRole[stepRole];
  if (!expected) return false;
  const lines=text.split(/\r?\n/);
  const prefix=`Working copy: branch legion/${issue}`;
  if (!lines[0]?.startsWith(prefix)) return false;
  const suffix=lines[0].slice(prefix.length);
  if (!/^(?:\.[A-Za-z0-9_.-]+)?(?:, directory .+)?\.$/.test(suffix)) return false;
  const line=lines[1] ?? '';
  return line.startsWith('Continue ') && line.includes(`. Issue: ${issue}. Phase: ${expected}.`);
}
