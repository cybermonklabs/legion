// node daemon.mjs serve <key file> <port>          the stand-in for the broker: a token says what it is
// node daemon.mjs confirm <key file> <base> <PROJECT>           the session database confirms the project's newest switch, as its service account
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
  const rsa=await c.subtle.generateKey({name:'RSASSA-PKCS1-v1_5',modulusLength:2048,publicExponent:new Uint8Array([1,0,1]),hash:'SHA-256'},true,['sign','verify']);
  writeFileSync(file+'.store',JSON.stringify({key:await c.subtle.exportKey('jwk',rsa.privateKey),issuer:'http://127.0.0.1:'+rest[0]}));
  const open=await c.subtle.exportKey('jwk',rsa.publicKey);
  createServer((q,s)=>{let body='';q.on('data',d=>body+=d).on('end',()=>{
    s.setHeader('Content-Type','application/json');
    const at=new URL(q.url,'http://x').pathname,issuer='http://127.0.0.1:'+rest[0];
    if(at==='/.well-known/openid-configuration')return s.end(JSON.stringify({issuer,jwks_uri:issuer+'/keys',id_token_signing_alg_values_supported:['RS256'],response_types_supported:['id_token'],subject_types_supported:['public']}));
    if(at==='/keys')return s.end(JSON.stringify({keys:[{kty:open.kty,n:open.n,e:open.e,alg:'RS256',use:'sig',kid:'stores-key'}]}));
    if(q.method!=='POST'||new URL(q.url,'http://x').pathname!=='/v1/oauth/introspect'){s.statusCode=404;return s.end('{}')}
    const [kind,project,person]=(new URLSearchParams(body).get('token')??'').split('~');asked++;
    if(kind!=='daemon')return s.end('{"active":false}');
    s.end(JSON.stringify({active:true,session:'legion-daemon:'+project,person,project_scope:'named',projects:[project],scope:'legion-status',exp:Math.floor(Date.now()/1000)+3600,valid_for:8,client_id:'dispatch-token-exchange',jkt}));
  })}).listen(Number(rest[0]),'127.0.0.1',()=>console.log('the stand-in broker listens'));
}else if(mode==='confirm'){
  const [base,project]=rest,{key:jwk,issuer}=JSON.parse(readFileSync(file+'.store','utf8')),now=Math.floor(Date.now()/1000);
  const key=await c.subtle.importKey('jwk',{kty:jwk.kty,n:jwk.n,e:jwk.e,d:jwk.d,p:jwk.p,q:jwk.q,dp:jwk.dp,dq:jwk.dq,qi:jwk.qi},{name:'RSASSA-PKCS1-v1_5',hash:'SHA-256'},false,['sign']);
  const head=b64(JSON.stringify({alg:'RS256',typ:'JWT',kid:'stores-key'})),body=b64(JSON.stringify({iss:issuer,sub:'system:serviceaccount:stores:session-databases',aud:'dispatch',iat:now-60,nbf:now-60,exp:now+600}));
  const Authorization='Bearer '+head+'.'+body+'.'+b64(await c.subtle.sign('RSASSA-PKCS1-v1_5',key,Buffer.from(head+'.'+body)));
  const state=await fetch(`${base}/api/v2/projects/${project}/privacy-state`,{headers:{Authorization}}),read=await state.text();
  const revision=state.status===200?JSON.parse(read).revision:0;
  const put=await fetch(`${base}/api/v2/projects/${project}/privacy-state/acks/session-databases`,{method:'PUT',headers:{Authorization,'Content-Type':'application/json'},body:JSON.stringify({revision,held:'held'})});
  console.log(`CONFIRM|${project}|${state.status} ${read.slice(0,160)}|${put.status} ${(await put.text()).replace(/\s+/g,' ').slice(0,160)}`);process.exitCode=put.status===200?0:1;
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
