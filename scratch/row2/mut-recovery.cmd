bun -e 'const m=JSON.parse(Buffer.from(process.argv[1],'"'"'base64'"'"').toString());const p="scripts/e2e/agent-staging.ts";const t=await Bun.file(p).text();let bad=0;
const run=async(x)=>{await Bun.write(p,x);const r=Bun.spawnSync([p.endsWith('"'"'.sh'"'"')?'"'"'bash'"'"':'"'"'bun'"'"',p,'"'"'--self-test'"'"'],{stdout:'"'"'pipe'"'"',stderr:'"'"'pipe'"'"'});await Bun.write(p,t);return [r.exitCode,(r.stdout.toString()+r.stderr.toString()).trim().slice(0,400)]};
const ok=await run(t);console.log('"'"'UNBROKEN'"'"',...ok);if(ok[0]!==0)bad=1;
for(const [n,[a,b]] of Object.entries(m)){const [c,o]=await run(t.replace(a,()=>b));console.log(c===0?'"'"'STAYS GREEN'"'"':'"'"'red'"'"',n,'"'"'|'"'"',o.replaceAll('"'"'\n'"'"','"'"' / '"'"'));if(c===0)bad=1;}
process.exit(bad);' eyJhIGNvbW1pdCB0aGF0IGNhbm5vdCBiZSByZWFkIjogWyJbIFwiJGNvZGVcIiA9IDEgXSB8fCBleGl0IDEiLCAidHJ1ZSJdfQ==
