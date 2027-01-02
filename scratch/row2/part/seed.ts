const admin=new Bun.SQL(process.env.ADMIN!,{max:1});
const name="infra8609_reader_"+process.pid;
await admin.unsafe(`create database ${name}`);
const url=new URL(process.env.ADMIN!); url.pathname="/"+name;
const sql=new Bun.SQL(url.toString(),{max:1});
await sql.unsafe(`create table public.omp_session_files (path text primary key, content text not null, mtime_ms bigint not null);
create table public.omp_session_files_parts (path text not null, start_offset bigint not null, content text not null, primary key (path,start_offset));
create table public.omp_session_files_ids (path text primary key, session_id text not null)`);
await sql`insert into omp_session_files values ('/a/x_S1.jsonl','one ',1),('/b/x_S1.jsonl','new ',5),('/c/y_s2.jsonl','alone',2)`;
await sql`insert into omp_session_files_parts values ('/b/x_S1.jsonl',20,'third'),('/b/x_S1.jsonl',4,'second ')`;
await sql`insert into omp_session_files_ids values ('/a/x_S1.jsonl','s1'),('/b/x_S1.jsonl','s1'),('/c/y_s2.jsonl','s2')`;
await sql.close();
for (const ask of [["S1","s2"],["none"],[]]) {
  const r=Bun.spawnSync(["bun",import.meta.dir+"/stored.ts",JSON.stringify(ask)],{env:{...process.env,TEST_DSN:url.toString()}});
  console.log(JSON.stringify(ask),"->",r.stdout.toString().trim(),r.stderr.toString().slice(0,200));
}
const bad=new URL(url); bad.pathname="/nowhere_8609";
const r=Bun.spawnSync(["bun",import.meta.dir+"/stored.ts",'["s1"]'],{env:{...process.env,TEST_DSN:bad.toString()}});
console.log("a database that is not there -> exit",r.exitCode,(r.stderr.toString().match(/error: .*/)||[""])[0]);
await admin.unsafe(`drop database ${name}`); await admin.close();