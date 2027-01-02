import base64,json,shlex,sys
muts=json.load(open(sys.argv[1])); path=sys.argv[2]; src=open(sys.argv[3]).read()
for n,(a,b) in muts.items():
    if src.count(a)!=1: sys.exit(f"{n}: found {src.count(a)} times")
js='''const m=JSON.parse(Buffer.from(process.argv[1],'base64').toString());const p=%s;const t=await Bun.file(p).text();let bad=0;
const run=async(x)=>{await Bun.write(p,x);const r=Bun.spawnSync([p.endsWith('.sh')?'bash':'bun',p,'--self-test'],{stdout:'pipe',stderr:'pipe',timeout:60000});await Bun.write(p,t);return [r.exitCode ?? 'hangs',(r.stdout.toString()+r.stderr.toString()).trim().slice(0,400)]};
const ok=await run(t);console.log('UNBROKEN',...ok);if(ok[0]!==0)bad=1;
for(const [n,[a,b]] of Object.entries(m)){const [c,o]=await run(t.replace(a,()=>b));console.log(c===0?'STAYS GREEN':'red',n,'|',o.replaceAll('\\n',' / '));if(c===0)bad=1;}
process.exit(bad);'''%json.dumps(path)
print("bun -e "+shlex.quote(js)+" "+base64.b64encode(json.dumps(muts).encode()).decode())
