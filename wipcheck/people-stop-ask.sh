#!/usr/bin/env bash
# people-stop-ask.sh: does a NATS server answer a question that is asked after SIGSTOP was sent to it? With the signal alone, and with a wait until the whole process stands still, on a machine with far more work than processors
set -uo pipefail
(cd packages/envoy && go build -o /tmp/ns github.com/nats-io/nats-server/v2) || { echo "STOPASK no server"; exit 3; }
python3 -I - <<'P'
import os,signal,socket,subprocess,time,threading,multiprocessing,select
def burn():
    while True: pass
def flood(port,stop):
    s=socket.create_connection(('127.0.0.1',port)); s.recv(65536); s.sendall(b'CONNECT {"verbose":false}\r\nSUB a.> 1\r\n')
    s.settimeout(0.05)
    while not stop.is_set():
        try: s.sendall(b'PUB a.b 100\r\n'+b'x'*100+b'\r\n'); s.recv(1<<20)
        except OSError: pass
def states(pid):
    out=[]
    for t in os.listdir(f'/proc/{pid}/task'):
        try: out.append(open(f'/proc/{pid}/task/{t}/stat').read().rsplit(')',1)[1].split()[0])
        except OSError: pass
    return out
def line(s,want,secs):
    end=time.monotonic()+secs; got=b''
    while time.monotonic()<end:
        r,_,_=select.select([s],[],[],max(0,end-time.monotonic()))
        if r:
            got+=s.recv(65536)
            if want in got: return True
    return False
port=24222
srv=subprocess.Popen(['/tmp/ns','-a','127.0.0.1','-p',str(port)],stderr=subprocess.DEVNULL); time.sleep(2)
stop=multiprocessing.Event()
ps=[multiprocessing.Process(target=burn,daemon=True) for _ in range(60)]+[multiprocessing.Process(target=flood,args=(port,stop),daemon=True) for _ in range(8)]
for p in ps: p.start()
s=socket.create_connection(('127.0.0.1',port)); s.recv(65536); s.sendall(b'CONNECT {"verbose":false}\r\nPING\r\n'); assert line(s,b'PONG',30)
for how in ('signal','wait','signal','wait'):
    for delay in (0,0.005):
        n=answered=running=0; worst=0
        for _ in range(250):
            os.kill(srv.pid,signal.SIGSTOP); t0=time.monotonic()
            if how=='wait':
                pid,st=os.waitpid(srv.pid,os.WUNTRACED); assert os.WIFSTOPPED(st),st
            if delay: time.sleep(delay)
            st=states(srv.pid); n+=1
            if any(x!='T' for x in st):
                running+=1
            s.sendall(b'PING\r\n')
            a=line(s,b'PONG',0.15)
            answered+=a
            if a: worst=max(worst,time.monotonic()-t0)
            os.kill(srv.pid,signal.SIGCONT)
            if how=='signal':
                try: os.waitpid(srv.pid,os.WUNTRACED|os.WNOHANG)
                except ChildProcessError: pass
            if not a: assert line(s,b'PONG',30)
            time.sleep(0.01)
        print(f'STOPASK {how:6} asked {delay*1000:.0f} ms later: answered {answered} of {n}, a thread not yet stopped {running} of {n}, latest answer {worst*1000:.0f} ms after the signal',flush=True)
stop.set()
for p in ps: p.kill()
srv.kill()
P
echo "STOPASK_EXIT $?"
