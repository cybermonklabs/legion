import { isDeepStrictEqual } from 'node:util';
let bad=0;
const same=(n:string,g:unknown,w:unknown)=>{ if(!isDeepStrictEqual(g,w)){bad=1;console.log('NOT',n,JSON.stringify(g));} else console.log('ok',n); };
type Process = {
  pid: number;
  parent: number;
  name: string;
  word: string;
  role: string;
  generation: number | null;
  agent: string;
  claude: boolean;
  hidden: boolean;
};
function programsIn(processes: Process[]) {
  const agents = new Map<string, Process[]>();
  for (const each of processes)
    if (each.agent !== "") agents.set(each.agent, [...(agents.get(each.agent) ?? []), each]);
  return [...agents].map(([agent, own]) => {
    const below = (parent: number): Process[] => own.filter((each) => each.parent === parent);
    const tops = own.filter(
      (each) => each.name !== "envoy-agent" && !own.some(({ pid }) => pid === each.parent)
    );
    const claude = own.some((each) => each.claude);
    const leadsToOmp = (each: Process): boolean =>
      each.name === "omp" || below(each.pid).some(leadsToOmp);
    const omp = claude ? [] : tops.filter(leadsToOmp);
    const program = omp.length > 0 ? omp : [...tops];
    
    if (claude && !tops.some(({ name }) => name === "claude"))
      for (const each of program)
        if (each.name !== "claude")
          program.push(...below(each.pid).filter(({ name }) => name === "claude"));
    const known = own.find((each) => each.role !== "") ?? own[0];
    return {
      role: known.role,
      agent,
      program: claude
        ? "claude-code"
        : omp.length > 0
          ? "omp"
          : [...new Set(tops.map(({ name }) => name))].sort().join(", "),
      pids: program.map(({ pid }) => pid),
      generation: known.generation,
      processes: own.length,
    };
  });
}
{
  const tree = (
    pid: number,
    parent: number,
    name: string,
    more: Partial<Process> = {}
  ): Process => ({
    pid,
    parent,
    name,
    word: "",
    role: "implementer",
    generation: 3,
    agent: "task-1f",
    claude: true,
    hidden: false,
    ...more,
  });
  const pidsOf = (...processes: Process[]) => programsIn(processes).map((each) => each.pids);
  const plain = { claude: false };
  const underLegion = [
    tree(8, 1, "legion", plain),
    tree(9, 8, "omp", plain),
    tree(10, 9, "omp", plain),
    tree(11, 1, "omp daemon brok", plain),
  ];
  same(
    "the program without what it started",
    [
      pidsOf(tree(5, 1, "bun"), tree(6, 5, "claude"), tree(7, 6, "bash"), tree(8, 7, "claude")),
      pidsOf(tree(6, 1, "claude"), tree(7, 6, "sleep"), tree(8, 1, "envoy-agent")),
      pidsOf(...underLegion),
      programsIn(underLegion)[0].program,
      programsIn([tree(6, 1, "claude")])[0].program,
    ],
    [[[5, 6]], [[6]], [[8, 9]], "omp", "claude-code"]
  );

}
process.exit(bad);
