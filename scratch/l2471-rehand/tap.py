#!/usr/bin/env python3
# Scratch candidate fence for LINUX-2471 E6, not production code. The real `legion claude-bridge`
# execs this file as its argv[0]; it runs the real Claude Code below it, forwards both streams,
# and on an experimental control (fence.sock) closes Claude Code's stdin at an idle point, confirms
# the exact pid/start exit, resumes with --resume in place of --session-id, and restores settings.
import os, sys, json, pathlib, time, threading, subprocess, socket, uuid, hashlib, traceback, signal
D=pathlib.Path(os.environ['E6_DIR']); LOCK=threading.RLock(); OUT=threading.RLock(); BRIDGE=threading.Lock()
FINAL={'completed','cancelled','failed','errored','rejected','dropped'}
def record(name,obj):
 with OUT:
  with (D/name).open('a') as f:
   f.write(json.dumps(dict(mono=time.monotonic(),wall=time.time(),**obj))+'\n'); f.flush(); os.fsync(f.fileno())
def identity(pid):
 try:
  fields=pathlib.Path(f'/proc/{pid}/stat').read_text().rsplit(')',1)[1].split()
  return {'pid':pid,'start':fields[19],'state':fields[0],'exe':os.readlink(f'/proc/{pid}/exe'),'argv':pathlib.Path(f'/proc/{pid}/cmdline').read_bytes().decode().split('\0')[:-1]}
 except OSError:return None
def snapshot(label):
 root=D/label;root.mkdir(exist_ok=True);found=[]
 for p in sorted(pathlib.Path(os.environ['CLAUDE_CONFIG_DIR']).rglob('*')):
  if not p.is_file() or p.suffix not in ('.jsonl','.json'):continue
  target=root/p.relative_to(os.environ['CLAUDE_CONFIG_DIR']);target.parent.mkdir(parents=True,exist_ok=True);data=p.read_bytes();target.write_bytes(data)
  found.append({'path':str(p),'bytes':len(data),'sha256':hashlib.sha256(data).hexdigest()})
 (root/'files.json').write_text(json.dumps(found,indent=2));return root
class Tap:
 def __init__(self):
  self.argv=sys.argv[1:];self.gen=0;self.p=None;self.rows=[];self.states={};self.last_result=False;self.responses={};self.drained={}
  self.model=None;self.mode=None;self.observed_mode=None;self.holding=False;self.held=[];self.pending=set();self.unnamed=0;self.armed=None;self.fencing=False;self.closing=False
  # hold_next_user (LINUX-2471 stop-queued row): the bridge's next user frame is held until the
  # bridge writes a cancel_async_message naming it, or an interrupt, and is written right after
  # that control, so Claude Code reads the stop's cancel before the frame's line.
  self.hold_user=False;self.held_user=None
  # hold_interrupt (LINUX-2471 re-handover row): the bridge's next interrupt is written to Claude
  # Code only `seconds` after the bridge wrote it, so the stop's step has no result by its bound.
  self.hold_interrupt=None
  for flag,attr in [('--model','model'),('--permission-mode','mode')]:
   if flag in self.argv:setattr(self,attr,self.argv[self.argv.index(flag)+1])
  self.launch(False)
 def launch(self,resume):
  args=list(self.argv)
  if os.environ.get('E6_DEBUG_FILE')=='1':args+=['--debug-file',str(D/f'claude.debug.{self.gen+1}.log')]
  if resume:args[args.index('--session-id')]='--resume'
  self.gen+=1;g=self.gen;self.drained[g]=threading.Event()
  self.p=subprocess.Popen(args,stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=None)
  record('process.jsonl',{'event':'spawn','gen':g,'identity':identity(self.p.pid),'argv':args,'resume':resume})
  (D/'tap.json').write_text(json.dumps({'inbox':os.environ['LEGION_CLAUDE_INBOX'],'pid':self.p.pid,'gen':g}))
  threading.Thread(target=self.stdout,args=(self.p,g),daemon=True).start()
 def idle(self):
  active={k:v for k,v in self.states.items() if v not in FINAL}
  return (not active and self.last_result and not self.pending and not self.unnamed),{'active':active,'last_result':self.last_result,'pending':sorted(self.pending),'unnamed':self.unnamed}
 def stdout(self,p,g):
  try:
   with (D/f'native.stdout.{g}.jsonl').open('ab',buffering=0) as rawfile:
    for raw in p.stdout:
     rawfile.write(raw);os.fsync(rawfile.fileno())
     try:obj=json.loads(raw)
     except ValueError:obj={}
     kind=obj.get('type');fence_now=False
     with LOCK:
      self.rows.append({'gen':g,'type':kind,'uuid':obj.get('uuid')})
      record('owned-stdout.jsonl',{'owner':'E6 scratch candidate (not native)','gen':g,'native_line_sha256':hashlib.sha256(raw).hexdigest(),'native_line':raw.decode(errors='replace')})
      if kind=='command_lifecycle':
       self.states[obj.get('command_uuid')]=obj.get('state')
       if obj.get('state') in FINAL:self.pending.discard(obj.get('command_uuid'))
      if kind=='system' and obj.get('subtype')=='init':
       self.last_result=False
       if obj.get('permissionMode'):self.observed_mode=obj['permissionMode']
      if kind=='result':
       self.last_result=True;self.unnamed=0
       for u in obj.get('user_message_uuids') or []:self.pending.discard(u)
       if self.armed and not self.fencing:
        self.holding=True;fence_now=True;record('fence.jsonl',{'event':'hold_after_result','gen':g,'result_uuid':obj.get('uuid'),'armed':self.armed})
        self.bridge_hold(True)
      if kind=='control_response':self.responses[obj.get('response',{}).get('request_id')]=obj
     if not (kind=='control_response' and str(obj.get('response',{}).get('request_id','')).startswith('e6-')):
      with BRIDGE:sys.stdout.buffer.write(raw);sys.stdout.buffer.flush()
     if fence_now:threading.Thread(target=self.armed_fence,daemon=True).start()
  finally:self.drained[g].set();record('process.jsonl',{'event':'stdout_drained','gen':g,'returncode':p.poll()})
 def bridge_hold(self,on):
  # A bridge built with the scratch e6-bridge-hold patch keeps its queue while this is set; the
  # product bridge ignores a line of this type.
  with BRIDGE:sys.stdout.buffer.write((json.dumps({'type':'e6_fence_hold','hold':on})+'\n').encode());sys.stdout.buffer.flush()
  record('fence.jsonl',{'event':'bridge_hold','hold':on})
 def send(self,obj,source):
  raw=(json.dumps(obj)+'\n').encode()
  with LOCK:
   if source=='real_bridge' and self.holding:
    self.held.append(obj);record('controls.jsonl',{'event':'held','gen':self.gen,'frame':obj});return
   if source=='real_bridge' and self.hold_user and self.held_user is None and obj.get('type')=='user':
    self.hold_user,self.held_user=False,obj;record('controls.jsonl',{'event':'held_user','gen':self.gen,'frame':obj});return
   if source=='real_bridge' and self.hold_interrupt is not None and obj.get('type')=='control_request' and obj.get('request',{}).get('subtype')=='interrupt':
    seconds,self.hold_interrupt=self.hold_interrupt,None
    record('controls.jsonl',{'event':'held_interrupt','gen':self.gen,'frame':obj,'seconds':seconds})
    threading.Timer(seconds,self.send,args=(obj,'released_held_interrupt')).start();return
   release=None
   if source in ('real_bridge','released_held_interrupt') and self.held_user is not None and obj.get('type')=='control_request':
    req=obj.get('request',{})
    if req.get('subtype')=='interrupt' or req.get('subtype')=='cancel_async_message' and req.get('message_uuid')==self.held_user.get('uuid'):
     release,self.held_user=self.held_user,None
   with (D/'native.stdin.jsonl').open('ab') as f:f.write(raw);f.flush();os.fsync(f.fileno())
   record('controls.jsonl',{'event':'write','source':source,'gen':self.gen,'frame':obj})
   if obj.get('type')=='user':
    if obj.get('uuid'):self.pending.add(obj['uuid'])
    else:self.unnamed+=1
   self.p.stdin.write(raw);self.p.stdin.flush()
   if release is not None:
    record('controls.jsonl',{'event':'released_user','gen':self.gen,'after':obj.get('request',{}).get('subtype')})
    self.send(release,'released_held_user')
 def control(self,subtype,**kwargs):
  rid='e6-'+str(uuid.uuid4());self.send({'type':'control_request','request_id':rid,'request':dict(subtype=subtype,**kwargs)},'candidate')
  deadline=time.monotonic()+15
  while time.monotonic()<deadline:
   if rid in self.responses:return self.responses[rid]
   time.sleep(.01)
  raise TimeoutError('native control '+subtype)
 def armed_fence(self):
  spec=self.armed;deadline=time.monotonic()+spec['hold']
  while time.monotonic()<deadline:
   with LOCK:ok,why=self.idle()
   if ok:
    self.armed=None;r=self.fence(spec.get('bound',15),spec.get('restore',True),already_holding=True);record('fence.jsonl',{'event':'armed_fence_done','outcome':r.get('outcome')});return
   time.sleep(.005)
  with LOCK:
   _,why=self.idle();self.release('hold bound passed without an idle point');self.bridge_hold(False);record('fence.jsonl',{'event':'hold_expired','why':why,'hold':spec['hold']})
 def release(self,why):
  self.holding=False;held=self.held;self.held=[]
  record('fence.jsonl',{'event':'release_held','count':len(held),'why':why})
  for obj in held:self.send(obj,'released_after_hold')
 def fence(self,bound,restore=True,already_holding=False):
  with LOCK:
   ok,why=self.idle()
   if not ok and not already_holding:return {'outcome':'not_idle',**why}
   self.fencing=True;self.holding=True;g=self.gen;old=identity(self.p.pid)
   if not already_holding:self.bridge_hold(True)
   record('fence.jsonl',{'event':'armed','old':old,'gen':g,'mode':self.mode,'observed_mode':self.observed_mode,'model':self.model,'restore':restore,'idle':why})
   snap=snapshot(f'before-close-{g}');transcript=set()
   for p in snap.rglob('*.jsonl'):
    for line in p.read_text().splitlines():
     try:u=json.loads(line).get('uuid')
     except ValueError:u=None
     if u:transcript.add(u)
   with OUT:
    shown=[r for r in self.rows if r['uuid']]
    missing=[r for r in shown if r['uuid'] not in transcript]
    record('fence.jsonl',{'event':'before_close','old':old,'gen':g,'stdout_rows':len(self.rows),'stdout_rows_with_uuid':len(shown),'in_transcript':len(shown)-len(missing),'owned_record_only':missing,'owned_record':'owned-stdout.jsonl (fsynced before each forward)','native_identities_written':0})
   t=time.monotonic();self.p.stdin.close();record('process.jsonl',{'event':'stdin_closed','gen':g,'identity':identity(self.p.pid)})
  try:code=self.p.wait(timeout=bound)
  except subprocess.TimeoutExpired:
   cur=identity(self.p.pid)
   result={'outcome':'no_exit','bound':bound,'elapsed':time.monotonic()-t,'old':old,'after':cur,'same_pid_start':bool(cur and old and cur['pid']==old['pid'] and cur['start']==old['start']),'replacement_started':False,'held_frames':len(self.held)}
   record('fence.jsonl',dict(event='outcome',**result))
   threading.Thread(target=self.late,args=(g,old,t,restore),daemon=True).start()
   return result
  return self.resume(g,old,t,code,restore)
 def late(self,g,old,t,restore):
  code=self.p.wait();record('fence.jsonl',{'event':'late_exit','gen':g,'old':old,'returncode':code,'after_close':time.monotonic()-t,'identity_after':identity(old['pid']),'harness_shutdown':self.closing})
  if self.closing:
   self.fencing=False;return
  self.resume(g,old,t,code,restore)
 def resume(self,g,old,t,code,restore):
  self.drained[g].wait(5);record('process.jsonl',{'event':'reaped','gen':g,'old':old,'returncode':code,'identity_after':identity(old['pid']),'elapsed':time.monotonic()-t})
  with LOCK:
   snapshot(f'after-exit-{g}');self.states={};self.last_result=True;self.pending=set();self.unnamed=0
   self.launch(True)
  ready=time.monotonic()
  init=self.control('initialize');restored={}
  if restore:
   restored['set_permission_mode']=self.control('set_permission_mode',mode=self.mode)
   restored['set_model']=self.control('set_model',model=self.model)
  self.fencing=False;held=len(self.held);self.release('resumed');self.bridge_hold(False)
  result={'outcome':'resumed','elapsed':time.monotonic()-t,'spawn_to_ready':time.monotonic()-ready,'old':old,'new':identity(self.p.pid),'initialize_response':init,'restored':restored,'restore':restore,'previous_returncode':code,'released_frames':held}
  record('fence.jsonl',dict(event='outcome',**result));return result
 def command(self,obj):
  op=obj.get('op')
  if op=='fence':return self.fence(obj.get('bound',15),obj.get('restore',True))
  if op=='arm':
   with LOCK:self.armed={'hold':obj['hold'],'bound':obj.get('bound',15),'restore':obj.get('restore',True)};record('fence.jsonl',{'event':'arm','spec':self.armed});return {'outcome':'armed','spec':self.armed}
  if op=='mode':
   r=self.control('set_permission_mode',mode=obj['mode'])
   if r.get('response',{}).get('subtype')=='success':self.mode=obj['mode']
   return r
  if op=='model':
   r=self.control('set_model',model=obj['model'])
   if r.get('response',{}).get('subtype')=='success':self.model=obj['model']
   return r
  if op=='freeze':
   os.kill(self.p.pid,signal.SIGSTOP);return {'outcome':'stopped','identity':identity(self.p.pid)}
  if op=='hold_next_user':
   with LOCK:self.hold_user=True;return {'outcome':'armed'}
  if op=='hold_interrupt':
   with LOCK:self.hold_interrupt=float(obj['seconds']);return {'outcome':'armed','seconds':self.hold_interrupt}
  if op=='state':
   with LOCK:ok,why=self.idle();return {'gen':self.gen,'identity':identity(self.p.pid),'idle':ok,**why,'mode':self.mode,'observed_mode':self.observed_mode,'model':self.model,'holding':self.holding,'held':len(self.held),'fencing':self.fencing}
  if op=='shutdown':
   self.closing=True
   if self.p.poll() is None:
    try:os.kill(self.p.pid,signal.SIGCONT)
    except OSError:pass
    self.p.terminate()
    try:self.p.wait(timeout=4)
    except subprocess.TimeoutExpired:self.p.kill();self.p.wait()
   return {'outcome':'shutdown','returncode':self.p.returncode}
  return {'error':'unsupported experimental control','op':op}
 def serve(self):
  sock=socket.socket(socket.AF_UNIX);sock.bind(str(D/'fence.sock'));sock.listen()
  while True:
   c,_=sock.accept()
   threading.Thread(target=self.answer,args=(c,),daemon=True).start()
 def answer(self,c):
  try:
   raw=b''
   while not raw.endswith(b'\n'):
    chunk=c.recv(65536)
    if not chunk:break
    raw+=chunk
   try:answer=self.command(json.loads(raw))
   except Exception:answer={'error':traceback.format_exc()};record('errors.jsonl',answer)
   c.sendall((json.dumps(answer)+'\n').encode())
  finally:c.close()
 def stdin(self):
  for raw in sys.stdin.buffer:
   try:self.send(json.loads(raw),'real_bridge')
   except Exception:record('errors.jsonl',{'stdin_error':traceback.format_exc()})
  record('process.jsonl',{'event':'bridge_stdin_ended'})
  with LOCK:
   if self.p.poll() is None and not self.fencing:
    try:self.p.stdin.close()
    except Exception:pass
 def run(self):
  threading.Thread(target=self.serve,daemon=True).start();threading.Thread(target=self.stdin,daemon=True).start()
  while True:
   time.sleep(.1)
   with LOCK:
    if not self.fencing and self.p.poll() is not None and self.drained[self.gen].is_set():
     record('process.jsonl',{'event':'tap_exit','returncode':self.p.returncode})
     # The stdin thread may hold the buffered reader's lock; os._exit skips the shutdown that
     # would wait for it, as the bridge sees the native exit status either way.
     with BRIDGE:sys.stdout.buffer.flush()
     code=self.p.returncode;os._exit(code if code>=0 else 128-code)
if __name__=='__main__':
 # The bridge probes `<argv0> --version` for the restart's version gate: answer it with the
 # Claude Code binary the case launched, named in launch.json (the restart's E6_DIR is a child).
 if sys.argv[1:]==['--version']:
  launch=next(json.loads((p/'launch.json').read_text()) for p in (D,D.parent) if (p/'launch.json').exists())
  binary=launch['argv'][launch['argv'].index('--')+2]
  os.execv(binary,[binary,'--version'])
 Tap().run()
