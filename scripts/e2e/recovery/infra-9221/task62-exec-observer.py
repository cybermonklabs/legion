# Observe only this fixture's own child tree. No attach to existing processes.
import ctypes, os, signal, sys
libc = ctypes.CDLL(None, use_errno=True)
def ptrace(op, pid, data=0):
    if libc.ptrace(op, pid, 0, data) == -1:
        code = ctypes.get_errno()
        raise OSError(code, 'UNKNOWN process observation: ' + os.strerror(code))

def require(cond, why):
    if not cond:
        raise RuntimeError('UNKNOWN process observation: ' + why)

def observe(argv):
    child = os.fork()
    if not child:
        ptrace(0, 0) # PTRACE_TRACEME
        os.execv(argv[0], argv)
    pid, status = os.waitpid(child, 0)
    require(os.WIFSTOPPED(status) and os.WSTOPSIG(status)==signal.SIGTRAP, 'initial exec')
    # Follow forks, vforks, clones and execs continuously until every child exits.
    ptrace(0x4200, pid, 2|4|8|16|0x100000)
    trace, children, end = [], {pid}, None
    def read_exec(pid):
        with open('/proc/%d/cmdline' % pid,'rb') as f:
            args = f.read().rstrip(b'\0').split(b'\0')
        require(bool(args[0]), 'empty exec record')
        # Record the executable class and PID only. Never save the argument list.
        base = os.path.basename(args[0])
        if b'worker-shim' in args or b'worker-launcher' in args or base in (b'tmux', b'worker-shim'):
            kind = 'worker'
        elif b'--mode' in args and b'rpc' in args:
            kind = 'rpc'
        else:
            kind = 'other'
        trace.append((kind,pid))
    read_exec(pid)
    ptrace(7, pid)
    while children:
        pid, status = os.waitpid(-1, 0x40000000)
        if not os.WIFSTOPPED(status):
            require(pid in children, 'exit without tracked start')
            children.remove(pid)
            if pid == child:
                end = os.waitstatus_to_exitcode(status)
            continue
        event, sig = status >> 16, os.WSTOPSIG(status)
        if event in (1,2,3):
            new = ctypes.c_ulong()
            ptrace(0x4201, pid, ctypes.byref(new))
            children.add(new.value)
        elif event == 4:
            read_exec(pid)
        elif event:
            raise RuntimeError('UNKNOWN process event %d' % event)
        ptrace(7, pid, 0 if event or sig==signal.SIGSTOP else sig)
    require(end==0, 'traced fixture exit %s' % end)
    return trace

def audit(trace):
    require(trace and any(k=='rpc' for k,p in trace), 'no native RPC process')
    if any(k=='worker' for k,p in trace):
        raise ValueError('worker started')

issue = sys.argv[1]
# The short-lived worker double is gone by the time the positive fixture starts.
short = observe(['/bin/true', 'worker-shim', '--tree', issue])
trace = observe(sys.argv[2:])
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
print('A04 %s process execs=%d native_rpc=%d worker starts=0 all descendants exited' % (issue,len(trace),sum(k=='rpc' for k,p in trace)),flush=True)
