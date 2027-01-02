const admin=new Bun.SQL(process.env.ADMIN!,{max:1});
const name="infra8609_lookup_"+process.pid;
await admin.unsafe(`create database ${name}`);
const url=new URL(process.env.ADMIN!); url.pathname="/"+name;
const h=(id:string)=>`{"type":"title","v":1}\n{"type":"session","id":"${id}"}\n`;
try {
const sql=new Bun.SQL(url.toString(),{max:1});
await sql.unsafe(`create table public.omp_session_files (path text primary key, content text not null, mtime_ms bigint not null);
create table public.omp_session_files_parts (path text not null, start_offset bigint not null, content text not null, primary key (path,start_offset));
create table public.omp_session_files_ids (path text primary key, session_id text not null)`);
const put=(path:string,text:string,at:number)=>sql`insert into omp_session_files values (${path},${text},${at})`;
const list=(path:string,id:string)=>sql`insert into omp_session_files_ids values (${path},${id})`;
await put('/a/x_s1.jsonl',h('s1')+'old',1); await put('/b/x_s1.jsonl',h('S1')+'new ',5); await sql`insert into omp_session_files_parts values ('/b/x_s1.jsonl',90,'third'),('/b/x_s1.jsonl',60,'second ')`;
await list('/a/x_s1.jsonl','s1'); await list('/b/x_s1.jsonl','s1');
await put('/c/stale.jsonl',h('other')+'wrong',9); await put('/c/right.jsonl',h('s2')+'right',2); await list('/c/stale.jsonl','s2'); await list('/c/right.jsonl','s2');
await put('/d/y_s3.jsonl',h('s3')+'unlisted',1); await put('/d/y_s4.jsonl','no header',1); await list('/d/y_s4.jsonl','s4');
await put('/e/new.jsonl','{"type":"session",broken}\n',9); await put('/e/old.jsonl','{"type": "session", "id": "s5"}\nspaces',1); await list('/e/new.jsonl','s5'); await list('/e/old.jsonl','s5');
await put('/f/new.jsonl','{}\n{"type":"session","id":"s6"}\nlate header',9); await put('/f/z_s6.jsonl','{"type":"session","id":"s6"}\nfirst line',1); await list('/f/new.jsonl','s6');
await sql.close();
const run=(ask:string[],dsn:string|undefined)=>{ const r=Bun.spawnSync(["bun",import.meta.dir+"/stored.ts",JSON.stringify(ask)],{env:{PATH:process.env.PATH!,HOME:process.env.HOME!,...(dsn?{TEST_DSN:dsn}:{})}}); const e=r.stderr.toString(); return [r.exitCode,r.stdout.toString().trim().replaceAll(/\{.*?\}\\n/g,""),(e.match(/error: .*/)||[""])[0], /review|hunter2/i.test(e)?"SECRET SHOWN":"no secret"]; };
for (const ask of [["S1"],["s2"],["s3"],["s4"],["none"],["s1","s2","s3"],["s5"],["s6"]]) console.log(JSON.stringify(ask),JSON.stringify(run(ask,url.toString())));
console.log("no address",JSON.stringify(run(["s1"],undefined)));
console.log("broken address",JSON.stringify(run(["s1"],"postgres://u:hunter2@127.0.0.1:1/db?sslmode=postgres://review:hunter2@other/db")));
console.log("wrong port",JSON.stringify(run(["s1"],"postgres://u:hunter2@127.0.0.1:1/db")));
} finally { await admin.unsafe(`drop database ${name}`); await admin.close(); }