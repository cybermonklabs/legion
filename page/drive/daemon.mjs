// node daemon.mjs serve <key file> <port>          the stand-in for the broker: a token says what it is
// node daemon.mjs signin <key file> <base> <PROJECT> <person>   the project's daemon reads what it reads at its start
import {createServer} from 'node:http';
import {webcrypto as c,createHash,randomUUID} from 'node:crypto';
import {readFileSync,writeFileSync} from 'node:fs';
const [mode,file,...rest]=process.argv.slice(2);
const b64=bytes=>Buffer.from(bytes).toString('base64url');
const thumb=k=>createHash('sha256').update(JSON.stringify({crv:k.crv,kty:k.kty,x:k.x,y:k.y})).digest('base64url');
if(mode==='serve'){
  const pair=await c.subtle.generateKey({name:'ECDSA',namedCurve:'P-256'},true,['sign','verify']);
  const jwk=await c.subtle.exportKey('jwk',pair.privateKey);writeFileSync(file,JSON.stringify(jwk));
  const jkt=thumb(jwk);let asked=0;
  createServer((q,s)=>{let body='';q.on('data',d=>body+=d).on('end',()=>{
    s.setHeader('Content-Type','application/json');
    if(q.method!=='POST'||new URL(q.url,'http://x').pathname!=='/v1/oauth/introspect'){s.statusCode=404;return s.end('{}')}
    const [kind,project,person]=(new URLSearchParams(body).get('token')??'').split('~');asked++;
    if(kind!=='daemon')return s.end('{"active":false}');
    s.end(JSON.stringify({active:true,session:'legion-daemon:'+project,person,project_scope:'named',projects:[project],scope:'legion-status',exp:Math.floor(Date.now()/1000)+3600,valid_for:8,client_id:'dispatch-token-exchange',jkt}));
  })}).listen(Number(rest[0]),'127.0.0.1',()=>console.log('the stand-in broker listens'));
}else{
  const [base,project,person]=rest,jwk=JSON.parse(readFileSync(file,'utf8'));
  const key=await c.subtle.importKey('jwk',{...jwk,key_ops:['sign']},{name:'ECDSA',namedCurve:'P-256'},false,['sign']);
  const token=`daemon~${project}~${person}`;let bad=0;
  for(const path of ['/api/v1/whoami',`/api/v1/projects/${project}/legion/daemon`,`/api/v1/issues?project=${project}`,`/api/v2/projects/${project}/rank-order`]){
    const head=b64(JSON.stringify({typ:'dpop+jwt',alg:'ES256',jwk:{crv:jwk.crv,kty:jwk.kty,x:jwk.x,y:jwk.y}}));
    const claims=b64(JSON.stringify({jti:randomUUID(),htm:'GET',htu:base+path.split('?')[0],iat:Math.floor(Date.now()/1000),ath:createHash('sha256').update(token).digest('base64url')}));
    const sign=b64(await c.subtle.sign({name:'ECDSA',hash:'SHA-256'},key,Buffer.from(head+'.'+claims)));
    const answer=await fetch(base+path,{headers:{Authorization:'DPoP '+token,DPoP:`${head}.${claims}.${sign}`}});
    const text=(await answer.text()).replace(/\s+/g,' ').slice(0,160);if(answer.status!==200)bad++;
    console.log(`DAEMON|${project}|${person}|GET ${path}|${answer.status} ${text}`);
  }
  process.exitCode=bad?1:0;
}
