const Y = await import(process.argv[2]);
const sync=(a,b)=>Y.applyUpdate(b,Y.encodeStateAsUpdate(a,Y.encodeStateVector(b)),'remote');
const para=(d,i)=>d.getXmlFragment('p').get(i);
function start(){const a=new Y.Doc();const f=a.getXmlFragment('p');for(const s of['The red fox walks over the old bridge.','Second.']){const e=new Y.XmlElement('paragraph');e.insert(0,[new Y.XmlText(s)]);f.insert(f.length,[e]);}const page=new Y.Doc();sync(a,page);return{server:a,page}}
function watch(page,own,log){let named=null;
  page.on('afterTransaction',(tr)=>{ if(tr.local||!named) return; const lost=[],purpose=[];
    for(const [client,items] of tr.deleteSet.clients){ if(!own.has(client)) continue;
      for(const del of items) for(const s of page.store.clients.get(client)??[]){
        if(s.id.clock+s.length<=del.clock||s.id.clock>=del.clock+del.len||!(s.content instanceof Y.ContentString)) continue;
        (named.some(d=>d.client===client&&d.clock<=s.id.clock&&s.id.clock<d.clock+d.len)?purpose:lost).push(s.content.str);} }
    log.push({lostUnseen:lost,deletedSeen:purpose}); });
  return (u)=>{const dec=Y.decodeUpdate(u); named=[]; for(const [client,ds] of dec.ds.clients) for(const d of ds) named.push({client,clock:d.clock,len:d.len}); Y.applyUpdate(page,u,'remote'); named=null;};}
function run(name,{pageFirst,agent,seen}){const{server,page}=start();const own=new Set([page.clientID]);const log=[];const receive=watch(page,own,log);
  pageFirst(page); if(seen) sync(page,server); let out; server.once('update',u=>{out=u}); server.transact(()=>agent(server)); receive(out); sync(page,server);
  console.log(name.padEnd(50),JSON.stringify(log.at(-1)),'| page:',page.getXmlFragment('p').toString().slice(0,120));}
const type=(d)=>para(d,0).get(0).insert(8,'wooden ');
run('deletes the paragraph, letters unseen',{pageFirst:type,agent:d=>d.getXmlFragment('p').delete(0,1)});
run('deletes the paragraph, letters seen',{pageFirst:type,agent:d=>d.getXmlFragment('p').delete(0,1),seen:true});
run('retypes it (delete, write anew), unseen',{pageFirst:type,agent:d=>{const f=d.getXmlFragment('p');f.delete(0,1);const h=new Y.XmlElement('heading');h.insert(0,[new Y.XmlText('The red fox walks over the old bridge.')]);f.insert(0,[h]);}});
run('replaces the sentence, unseen',{pageFirst:type,agent:d=>{const t=para(d,0).get(0);t.delete(0,37);t.insert(0,'Seven grey boats');}});
run('replaces the sentence, seen',{pageFirst:type,agent:d=>{const t=para(d,0).get(0);t.delete(0,t.length-1);t.insert(0,'Seven grey boats');},seen:true});
run('deletes another paragraph',{pageFirst:type,agent:d=>d.getXmlFragment('p').delete(1,1)});
