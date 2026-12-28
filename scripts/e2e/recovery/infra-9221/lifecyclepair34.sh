set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' 7190017b12b7e36176cd10d1a0dc88852555d90eaac9dba4aa59518aa73b56b3 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cat >"$report/exit.c" <<'ENDC'
#define _GNU_SOURCE
#include <pthread.h>
#include <stdatomic.h>
#include <stdint.h>
#include <stdlib.h>
#include <unistd.h>
#include <sys/syscall.h>
static atomic_int begin, started;
static void *end_now(void *unused){return NULL;}
static void *create_threads(void *unused){
    atomic_fetch_add(&started,1);
    while(!atomic_load(&begin)) sched_yield();
    for(int i=0;i<5;i++){
        pthread_t t;
        if (pthread_create(&t,NULL,end_now,NULL)) _exit(2);
        pthread_join(t,NULL);
    }
    return NULL;
}
int main(int argc, char**argv){
    pthread_t t[6];
    for(int i=0;i<6;i++)if(pthread_create(&t[i],NULL,create_threads,NULL))return 3;
    while(atomic_load(&started)!=6)sched_yield();
    atomic_store(&begin,1);
    for(int i=0;i<atoi(argv[1]);i++)sched_yield();
    syscall(SYS_exit_group,0);
}
ENDC
cat >"$report/check.py" <<'ENDPY'
import subprocess,sys,re
from pathlib import Path
old,new,fixture=sys.argv[1:]
if len(sys.argv)==4 and fixture.isdigit():
    module={'issue':'CONTROL'}
    source=Path(old).read_text().split('issue = sys.argv[1]')[0]
    exec(compile(source,old,'exec'),module)
    module['check_ordering']()
    module['observe']([new,fixture])
    sys.exit(0)
def exercise(path):
    cases=0; failures=0; deferrals=0; starts=0
    for i in range(24):
        p=subprocess.run([sys.executable,__file__,path,fixture,str([0,1,2,3,4,8,12,16][i%8])],capture_output=True,text=True,timeout=5)
        if p.returncode:
            print(Path(path).name,'failed',i,p.stderr[-590:].strip(),flush=True)
            if path==old and ('unpaired lifecycle' in p.stderr or 'UNKNOWN process observation: No such process' in p.stderr):
                failures+=1
                continue
            raise RuntimeError('unexpected process failure')
        match=re.search(r'task starts=(\d+) terminal waits=(\d+)',p.stdout)
        assert match and int(match[1])>=7 and match[1]==match[2],p.stdout
        d=re.search(r'deferred exits=(\d+)',p.stdout)
        deferrals+=int(d[1]) if d else 0
        starts+=int(match[1]);cases+=1
    print('observer',Path(path).name,'clean',cases,'incomplete',failures,'paired starts',starts,'deferred exits',deferrals,flush=True)
    if path==new:assert cases==24 and failures==0 and deferrals>0
    else:assert failures>0
exercise(old)
exercise(new)
ENDPY
cat >"$report/previous.py" <<'ENDPREV'
# Observe only this fixture's own child tree. No attach to existing processes.
import ctypes, errno, os, signal, sys
libc = ctypes.CDLL(None, use_errno=True)
def ptrace(op, pid, data=0):
    if libc.ptrace(op, pid, 0, data) == -1:
        code = ctypes.get_errno()
        raise OSError(code, 'UNKNOWN process observation: ' + os.strerror(code))

def require(cond, why):
    if not cond:
        raise RuntimeError('UNKNOWN process observation: ' + why)

class Tasks:
    # A thread can be killed while its first SIGSTOP and its parent's
    # creation event are both pending. Account for the two wait queues
    # separately. No exit or failed continue suffices without its pair.
    def __init__(self, root):
        self.live = {root}
        self.stopped = set()
        self.ended = set()
        self.disappearing = set()
        self.starts = 1
        self.exits = 0

    def created(self, pid):
        require(pid > 0 and pid not in self.live, 'duplicate creation %d' % pid)
        self.starts += 1
        if pid in self.ended:
            self.ended.remove(pid)
            return False
        self.live.add(pid)
        if pid in self.stopped:
            self.stopped.remove(pid)
            return True
        return False

    def exited(self, pid):
        require(pid not in self.ended, 'duplicate unpaired exit %d' % pid)
        self.exits += 1
        if pid in self.live:
            self.live.remove(pid)
            self.disappearing.discard(pid)
        else:
            self.stopped.discard(pid)
            self.ended.add(pid)

    def resume(self, pid, sig=0, request=ptrace):
        require(pid in self.live and pid not in self.disappearing, 'invalid continue %d' % pid)
        try:
            request(7, pid, sig)
        except ProcessLookupError as exc:
            if exc.errno != errno.ESRCH:
                raise
            # PTRACE_CONT can lose a race to group exit. Only an observed
            # terminal wait status for this exact task resolves that race.
            self.disappearing.add(pid)

    def complete(self):
        require(not (self.live or self.stopped or self.ended or self.disappearing) and self.starts == self.exits,
                'unpaired lifecycle: live=%r initial=%r exits=%r lost=%r' %
                (self.live, self.stopped, self.ended, self.disappearing))

def check_ordering():
    def disappeared(*_):
        raise ProcessLookupError(errno.ESRCH, 'task exiting')
    tasks = Tasks(1)
    tasks.stopped.add(2)
    tasks.exited(2)
    tasks.exited(1)
    try:
        tasks.complete()
    except RuntimeError:
        pass
    else:
        raise RuntimeError('unmatched child exit accepted')
    require(not tasks.created(2), 'resumed an already dead child')
    tasks.complete()
    tasks = Tasks(1)
    tasks.resume(1, request=disappeared)
    try:
        tasks.complete()
    except RuntimeError:
        pass
    else:
        raise RuntimeError('missing wait after ESRCH accepted')
    tasks.exited(1)
    tasks.complete()

def observe(argv):
    child = os.fork()
    if not child:
        ptrace(0, 0) # PTRACE_TRACEME
        os.execv(argv[0], argv)
    pid, status = os.waitpid(child, 0)
    require(os.WIFSTOPPED(status) and os.WSTOPSIG(status)==signal.SIGTRAP, 'initial exec')
    # Follow forks, vforks, clones and execs continuously until every child exits.
    ptrace(0x4200, pid, 2|4|8|16|0x100000)
    trace, tasks, end = [], Tasks(pid), None
    def read_exec(pid):
        with open('/proc/%d/cmdline' % pid,'rb') as f:
            args = f.read().rstrip(b'\0').split(b'\0')
        require(bool(args[0]), 'empty exec record')
        # Record the executable class and PID only. Never save the argument list.
        base = os.path.basename(args[0])
        if args[1:] == [b'begin-architect-delivery', os.fsencode(issue)]:
            kind = 'begin'
        elif len(args)==3 and args[1]==b'completed-architect-answer':
            trace.append(('answered',int(args[2])))
            return
        elif b'worker-shim' in args or b'worker-launcher' in args or base in (b'tmux', b'worker-shim'):
            kind = 'worker'
        elif b'--mode' in args and b'rpc' in args:
            kind = 'rpc'
        else:
            kind = 'other'
        trace.append((kind,pid))
    read_exec(pid)
    tasks.resume(pid)
    while tasks.live:
        pid, status = os.waitpid(-1, 0x40000000)
        if not os.WIFSTOPPED(status):
            require(os.WIFEXITED(status) or os.WIFSIGNALED(status), 'missing terminal status %d' % pid)
            tasks.exited(pid)
            if pid == child:
                end = os.waitstatus_to_exitcode(status)
            continue
        event, sig = status >> 16, os.WSTOPSIG(status)
        if pid not in tasks.live:
            require(sig == signal.SIGSTOP and not event and pid not in tasks.stopped and pid not in tasks.ended,
                    'unpaired stop pid=%d signal=%d event=%d' % (pid, sig, event))
            tasks.stopped.add(pid)
            continue
        require(pid not in tasks.disappearing, 'nonterminal stop after failed continue %d' % pid)
        if event in (1,2,3):
            new = ctypes.c_ulong()
            ptrace(0x4201, pid, ctypes.byref(new))
            if tasks.created(new.value):
                tasks.resume(new.value)
        elif event == 4:
            read_exec(pid)
        elif event:
            raise RuntimeError('UNKNOWN process event %d' % event)
        tasks.resume(pid, 0 if event or sig==signal.SIGSTOP else sig)
    tasks.complete()
    print('A04 %s task starts=%d terminal waits=%d' % (issue,tasks.starts,tasks.exits),flush=True)
    require(end==0, 'traced fixture exit %s' % end)
    return trace

def audit(trace):
    require(trace and trace[0][0]=='begin', 'missing delivery boundary')
    completed = [p for k,p in trace if k=='answered']
    rpc = {p for k,p in trace if k=='rpc'}
    require(len(completed)==1 and completed[0] in rpc, 'missing answer RPC process: %r' % trace)
    if rpc != set(completed):
        raise ValueError('another RPC process started: %r' % trace)
    if any(k=='worker' for k,p in trace):
        raise ValueError('worker started')

issue = sys.argv[1]
check_ordering()
# The short-lived worker double is gone by the time the positive fixture starts.
short = observe(['/bin/true', 'worker-shim', '--tree', issue])
all_execs = observe(sys.argv[2:])
boundaries = [i for i, (kind,_) in enumerate(all_execs) if kind == 'begin']
require(len(boundaries)==1, 'expected one pre-submission boundary')
trace = all_execs[boundaries[0]:]
try:
    audit(trace[:1]+short+trace[1:])
except ValueError:
    print('A04 %s process short-lived start rejected pid=%d' % (issue,short[0][1]),flush=True)
else:
    raise RuntimeError('short worker escaped the exec reader')
try:
    audit([])
except RuntimeError:
    pass
else:
    raise RuntimeError('absent process watch passed')
audit(trace)
print('A04 %s exec classes and PIDs: %r' % (issue,trace),flush=True)
print('A04 %s process execs=%d native_rpc=%d worker starts=0 all descendants exited' % (issue,len(trace),sum(k=='rpc' for k,p in trace)),flush=True)
ENDPREV
printf '%s  %s\n' 4648618d486c9ec5b196e5459be3bd4ebf7f7768e1b44ede87f93b95c4d354ba "$report/previous.py" | sha256sum --check
cc -O1 -pthread -o "$TMPDIR/thread-exit" "$report/exit.c"
status=0
timeout 100s python3 "$report/check.py" "$report/previous.py" packages/daemon/internal/daemon/testdata/observe_answer_process.py "$TMPDIR/thread-exit" >"$report/positive.log" 2>&1 || status=$?
cat "$report/positive.log"
exit "$status"
