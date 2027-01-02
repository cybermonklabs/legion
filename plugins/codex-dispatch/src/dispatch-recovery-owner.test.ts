import {test,expect} from "bun:test"
import {appendFile,mkdir,mkdtemp,readFile,rm} from "node:fs/promises"
import {join,resolve} from "node:path"
import {tmpdir} from "node:os"
import {until} from "@legion/test-fixtures/wait"
import {HostAbiDeliveryError} from "@legion/host-abi"
import {hostRecord,projectRecords, type HostRecord, type HostRecordKind, type HostRecordPayloads} from "@legion/envoy-client/host/records"
import {startCodexHost, type CodexHost} from "../../../packages/claude-envoy/src/codex/codex-host"
import {codexPersonTurnGate} from "../../../packages/claude-envoy/src/codex/codex-person-turn"
import {createCodexUserTurnRouter,type CodexUserTurnOptions} from "../../../packages/claude-envoy/src/codex/codex-user-turns"

async function subscriber(home:string,dispatchUrl:string,owner:CodexHost) {
 const data=join(home,"dispatch")
 const child = Bun.spawn([process.execPath,"--no-install",resolve(import.meta.dir,"./dispatch-server.ts")],{
   cwd:resolve(import.meta.dir,".."),stdin:"pipe",stdout:"pipe",stderr:"pipe",
   env:{HOME:home, TMPDIR:home, PATH:"/usr/local/bin:/usr/bin:/bin", PLUGIN_DATA:data,DISPATCH_URL:dispatchUrl,DISPATCH_TOKEN:"only-a-local-fixture"},
 });
 const errors = new Response(child.stderr).text();
 const output=child.stdout.getReader();
 let replies="";
 const consume=(async()=>{const decoder=new TextDecoder();for(;;){const row=await output.read();if(row.done)return;replies+=decoder.decode(row.value,{stream:true});}})();
 async function request(id:number,method:string,params:unknown){
  child.stdin.write(JSON.stringify({jsonrpc:"2.0",id,method,params})+"\n");
  await child.stdin.flush();
  return until(`Dispatch replied to ${method}`,()=>{
    if(child.exitCode!==null)throw new Error(`entry exited with ${child.exitCode}`);
    for(const row of replies.split("\n").slice(0,-1)){
      const reply=JSON.parse(row); if(reply.id===id)return reply;
    }
    return undefined;
  });
 }
 async function probe(session:string) {
   const outcome=await until(`the Dispatch entry subscribed to ${session}`,async()=>{
     if(child.exitCode!==null)throw new Error(`entry exited with ${child.exitCode}`);
     try {return await owner.server.deliver(session,"probe",{type:"person-turn",session:"other"});}
     catch(e){if(e instanceof HostAbiDeliveryError && e.code==="NO_SUBSCRIBER")return undefined;throw e;}
   });
   expect(outcome.id).toBe("probe");
   expect(outcome.accepted).toBe(false);
   expect(outcome.result).toMatchObject({kind:"refused",messageId:"probe",reason:"wrong session"});
 }
 const close=async()=>{
   if(child.exitCode===null) child.kill("SIGKILL")
   await child.exited
   await consume
   await errors
 }
 try {
  const init=await request(1,"initialize",{protocolVersion:"2025-06-18",capabilities:{},clientInfo:{name:"test",version:"1.0"}});
  expect(init.result.serverInfo.name).toBe("codex-dispatch");
  child.stdin.write(JSON.stringify({jsonrpc:"2.0",method:"notifications/initialized"})+"\n");
  const list=await request(2,"tools/list",{});
  expect(list.result.tools.map((tool:{name:string})=>tool.name)).toContain("dispatch");
  await probe("thread")
  return close
 }catch(error){await close();throw error}
}

test("a lost acceptance reply survives replacement of the subscriber and the owner",async()=>{
 const home=await mkdtemp(join(tmpdir(),"saved-"))
 await mkdir(join(home,"dispatch"))
 const log=join(home,"attempts")
 const binding={sessionId:"thread",journalId:"journal"}
 const delivery={resource:"message",id:"post",attempt:4,mode:"steer",issueKey:null,body:"original",replyFields:{}} as const
 const identity={sessionId:"thread",source:"dispatch",eventId:"event",person:{...delivery,target:"session:thread"}}
 const rendered={skip:false,content:"shown",delivery,envelope:{source:"dispatch",event_id:"event"},dispatchActor:{kind:"user",id:"reader"}} as const
 const open=async()=>{
  const host=await startCodexHost(process.pid,join(home,"envoy"))
  host.register({session_id:"thread",cwd:home,codex_home:home,transcript_path:join(home,"log")},true,async()=>{})
  return host
 }
 let owner=await open()
 let stop:(()=>Promise<void>)|undefined
 const blocked=Promise.withResolvers<void>()
 const writes:{key:string|null,body:string}[]=[]
 const committed=new Map<string,string>()
 const key=crypto.randomUUID()
 const server=Bun.serve({hostname:"127.0.0.1",port:0,async fetch(req){
    const id=req.headers.get("Idempotency-Key")
    const body=await req.text()
    writes.push({key:id,body})
    if(id!==key || !new URL(req.url).pathname.endsWith("/messages/post/deliveries/4/accept"))return new Response(null,{status:400})
    if(!committed.has(id))committed.set(id,JSON.stringify({message_id:"post",session_id:"thread",attempt:4,accepted_at:new Date().toISOString(),accepted_as:"user_turn",body:"accepted",delivery:"steer"}))
    if(writes.length===1)await blocked.promise
    return new Response(committed.get(id),{headers:{"Content-Type":"application/json","Idempotency-Key":id}})
 }})
 const address=`http://127.0.0.1:${server.port}`
 const items:unknown[]=[]
 let claims=0,saves=0,native=0,starts=0
 const attempt=async(lines:string[])=>{
   const view=projectRecords(binding,lines)
   if(view.kind!=="found")throw new Error("cannot read the attempt")
   const options={
    records:{binding,now:()=>Date.now(),record:<K extends HostRecordKind>(kind:K,payload:HostRecordPayloads[K])=>hostRecord(binding,kind,payload,Date.now()),
      append:async(rows:HostRecord[])=>{saves++;await appendFile(log,rows.map(row=>JSON.stringify(row)+"\n").join(""),{mode:0o600})},
      rowsChanged:()=>{},row:async()=>({kind:"skipped"})},
    dispatch:async()=>({getMessageThread:async()=>({message:{id:"post",body:"accepted",deliveries:[{session_id:"thread",attempt:4,state:"accepted",accepted_at:new Date().toISOString()}]}}),
      acceptMessageDelivery:async()=>{native++;throw new Error("second native write")}}),
    sessionId:()=>"thread",runningSession:()=>"thread",warn:()=>{},deliver:async(item:unknown)=>{items.push(item)},
    personTurnGate:codexPersonTurnGate(owner.server,()=>"thread"),
   }
   return createCodexUserTurnRouter(options as unknown as CodexUserTurnOptions).prepareRecorded({
     identity,rendered,view:view.value,check(){},start(){starts++},guard:async write=>write(),stopped:Promise.resolve("not-known"),
     frame:{late:false,scopeSubject:"",storedAt:new Date().toISOString(),receivedAtMonotonicMs:performance.now(),claimFirstHandling(){claims++;return {key,token:"example-proof"}}},
   })
 }
 try{
   stop=await subscriber(home,address,owner)
   const lost=attempt([]).catch(error=>error)
   await until("the receiver saved the first write",()=>committed.size===1?true:undefined)
   const lines=(await readFile(log,"utf8")).trim().split("\n")
   expect(lines).toHaveLength(1)
   expect(JSON.parse(lines[0]!)).toMatchObject({kind:"acceptance-attempt",payload:{request:{key,proof:"example-proof"}}})
   expect(projectRecords({...binding,sessionId:"other"},lines).kind).toBe("unavailable")
   expect(projectRecords(binding,[lines[0]!.replace(key,"bad")]).kind).toBe("unavailable")
   await expect(attempt(lines)).rejects.toMatchObject({code:"DUPLICATE_DELIVERY"})
   expect([claims,saves,writes.length]).toEqual([1,1,1])
   await stop();stop=undefined
   expect(await lost).toMatchObject({code:"SUBSCRIBER_DISCONNECTED"})
   blocked.resolve()
   await owner.stop()
   owner=await open()
   await expect(attempt(lines)).rejects.toThrow("subscriber")
   expect([items.length,starts,claims,native]).toEqual([0,0,1,0])
   stop=await subscriber(home,address,owner)
   const turn=await attempt(lines)
   expect(turn?.kind).toBe("plain")
   const work=turn!.work()
   await work.admitted
   expect(await work.effect).toMatchObject({kind:"conversation",shown:true})
   expect([committed.size,claims,saves,native,starts,writes.length]).toEqual([1,1,1,0,1,2])
   expect(writes[1]).toEqual(writes[0])
   expect(items).toMatchObject([{content:"accepted",identity,dispatchAttempt:4,eventId:"event"}])
 }finally{
   blocked.resolve();await stop?.();await owner.stop();server.stop(true);await rm(home,{recursive:true,force:true})
 }
})
