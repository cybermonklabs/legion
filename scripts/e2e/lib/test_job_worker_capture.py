#!/usr/bin/env python3
"""Worker capture against a stand-in client. The tests signal and reap processes, so an issue pod cannot run them."""
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parents[3]
IMAGE = "example/worker@sha256:" + "a" * 64
WORKLOAD = "job-fixture-job-manager-uid"


CLIENT = r'''#!/usr/bin/env python3
import json, os, signal, subprocess, sys, time
from pathlib import Path
s = Path(os.environ["CAPTURE_CONTROL_STATE"])
a = sys.argv[1:]
mode = (s / "mode").read_text()
family = os.environ.get("CAPTURE_TEST_FAMILY", "cache")
observe = os.environ.get("CAPTURE_CONTROL_OBSERVE", "")
image = "example/worker@sha256:" + "a" * 64
wl = "job-fixture-job-manager-uid"
worker = "--context" in a
context = a[a.index("--context")+1] if worker else "manager"
ns = a[a.index("-n")+1] if "-n" in a else ""
verb = next((x for x in a if x in ("create", "get", "wait", "logs", "delete", "describe", "config")), "")
resource = next((x for x in a if x in ("jobs", "job", "pod", "pods", "workloads.kueue.x-k8s.io") or x.startswith("pod/")), "")
kind = "watch" if "--watch" in a else "logs" if verb == "logs" else "config" if verb == "config" else "delete" if verb == "delete" else "manager" if not worker else "worker"
record = {"pid":os.getpid(), "kind":kind, "argv":a, "context":context, "namespace":ns, "time":time.monotonic()}
with (s / "calls").open("a") as f:
    f.write(json.dumps(record)+"\n")

def hold_until(path, bound=8):
    end = time.monotonic()+bound
    while time.monotonic()<end and not path.exists() and not (s/"dispose").exists():
        time.sleep(.005)
    return path.exists()

def wait_dispose(bound=8):
    hold_until(s/"dispose", bound)

def pod(uid="one", phase="Running", controller="worker-job-uid", mark=wl):
    if mode=="wrong-pod-mark":
        mark="other-workload"
    elif mode=="missing-pod-mark":
        mark=None
    state = {"running":{}} if phase=="Running" else {"waiting":{"reason":"PodInitializing"}} if phase=="Pending" else {"terminated":{"reason":"Completed" if phase=="Succeeded" else "Error","exitCode":0 if phase=="Succeeded" else 1}}
    names = ["probe"] if family=="pack" else ["double","cache","fetchers"]
    regular = [{"name":n,"imageID":image,"state":state} for n in names]
    inits = [] if family=="pack" else [{"name":n,"imageID":image,"state":{"terminated":{"reason":"Completed","exitCode":0}}} for n in ("stage-double","stage-probe")]
    if mode=="extra-image":
        regular.append({"name":"admission-extra","imageID":"example/sidecar@sha256:"+"b"*64,"state":{"terminated":{"reason":"Completed","exitCode":0}}})
    if mode=="wrong-digest":
        regular[0]["imageID"]="example/wrong@sha256:"+"b"*64
    if mode=="missing-image":
        inits = [row for row in inits if row["name"]!="stage-probe"]
    return {"kind":"Pod","metadata":{"name":"pod-"+uid,"uid":uid,"creationTimestamp":"2026-01-01T00:00:"+("01Z" if uid=="two" else "00Z"),"annotations":({"kueue.x-k8s.io/workload":mark} if mark is not None else {}),"ownerReferences":[{"kind":"Job","name":"fixture-job","uid":controller,"controller":True}]},"status":{"phase":phase,"initContainerStatuses":inits,"containerStatuses":regular}}

def emit(uid="one", phase="Running", event="MODIFIED", controller="worker-job-uid", mark=wl):
    print(json.dumps({"type":event,"object":pod(uid,phase,controller,mark)}),flush=True)

def run():
    if kind != "config" and (ns!="fixture-builds" or (kind in ("watch","logs","worker") and context!="worker" and mode!="direct")):
        (s/"wrong-route").touch()
        print("wrong context or namespace",file=sys.stderr)
        if mode!="record-route":
            raise SystemExit(17)
    if kind=="config":
        print("manager\nworker" if "get-contexts" in a else "manager")
    elif verb=="create":
        managed="kubernetes.io/job-controller" if mode=="direct" else "kueue.x-k8s.io/multikueue"
        if family=="cache":
            print(json.dumps({"metadata":{"name":"fixture-job","uid":"manager-job-uid"},"spec":{"managedBy":managed}}))
        else:
            print("fixture-job manager-job-uid "+managed)
    elif kind=="delete":
        rows=[json.loads(line) for line in (s/"calls").read_text().splitlines()]
        active=[]
        for row in rows:
            if row["kind"] not in ("watch","logs","descendant"):
                continue
            try:
                fields=Path("/proc",str(row["pid"]),"stat").read_bytes().rsplit(b") ",1)[1].split()
                if fields[0] not in (b"Z",b"X"):
                    active.append(row["pid"])
            except (FileNotFoundError,ProcessLookupError):
                pass
        (s/"delete-active").write_text(json.dumps(active))
        (s/"deleted").touch()
    elif resource=="workloads.kueue.x-k8s.io":
        if verb=="get":
            output=a[a.index("-o")+1]
            print(wl if "metadata.name" in output else "worker")
    elif kind=="watch":
        count_file=s/"watch-count"
        count=int(count_file.read_text())+1 if count_file.exists() else 1
        count_file.write_text(str(count))
        if mode=="watch-refusal":
            print("fixture Forbidden: cannot watch pods",file=sys.stderr)
            if count >= 3:
                (s/"terminal").touch()
            raise SystemExit(23)
        if mode=="clean-expiry" and count==1:
            emit(phase="Pending",event="ADDED")
            raise SystemExit(0)
        if mode in ("conflicting-controller","newest-fail"):
            (s/"running-one").touch()
            emit(event="ADDED")
            hold_until(s/"opened-one")
            emit(phase="Failed")
            (s/"running-two").touch()
            replacement="replacement-worker-uid" if mode=="conflicting-controller" else "worker-job-uid"
            emit(uid="two",event="ADDED",controller=replacement)
            hold_until(s/"opened-two",bound=2)
            emit(uid="two",phase="Succeeded",controller=replacement)
            emit(uid="two",phase="Succeeded",event="DELETED",controller=replacement)
            (s/"retired-two").touch()
            (s/"terminal").touch()
            wait_dispose()
        elif mode=="count-mismatch":
            (s/"running-one").touch()
            emit(event="ADDED")
            hold_until(s/"opened-one")
            emit(phase="Succeeded")
            emit(phase="Succeeded",event="DELETED")
            (s/"retired-one").touch()
            (s/"terminal").touch()
            wait_dispose()
        elif mode=="delayed-retry":
            emit(phase="Failed",event="DELETED")
            (s/"terminal").touch()
            end=time.monotonic()+8
            while not (s/"counts-read").exists() and time.monotonic()<end and not (s/"dispose").exists():
                time.sleep(.005)
            time.sleep(.15)
            (s/"running-two").touch()
            emit(uid="two",event="ADDED")
            hold_until(s/"opened-two")
            emit(uid="two",phase="Succeeded")
            emit(uid="two",phase="Succeeded",event="DELETED")
            (s/"retired-two").touch()
            wait_dispose()
        elif mode in ("retired-before-open","deadline-empty"):
            (s/"retired-one").touch()
            emit(phase="Failed" if mode=="deadline-empty" else "Succeeded",event="ADDED")
            emit(phase="Failed" if mode=="deadline-empty" else "Succeeded",event="DELETED")
            (s/"terminal").touch()
            wait_dispose()
        else:
            emit(phase="Pending",event="ADDED")
            end=time.monotonic()+.15
            while time.monotonic()<end and not (s/"dispose").exists():
                time.sleep(.005)
            (s/"running-one").touch()
            emit(event="MODIFIED")
            hold_until(s/"opened-one")
            if mode in ("stop","ignore-term","collector-killed","finish-stop","acquire-stop","escaped-grandchild"):
                (s/"active").touch()
                if mode=="finish-stop":
                    (s/"terminal").touch()
                wait_dispose(40 if mode=="finish-stop" else 8)
            elif mode=="retire-after-poll":
                hold_until(s/"retire-trigger")
                if observe=="retirement":
                    (s/"evidence-held").touch()
                    if not hold_until(s/"release-evidence"):
                        raise RuntimeError("terminal evidence was not released")
                    (s/"evidence-released").touch()
                emit(phase="Succeeded")
                emit(phase="Succeeded",event="DELETED")
                (s/"retired-one").touch()
                wait_dispose()
            else:
                if mode in ("aux-hang","aux-failure"):
                    hold_until(s/"aux-double")
                    hold_until(s/"aux-fetchers")
                phase="Failed" if mode=="deadline-pass" else "Succeeded"
                emit(phase=phase)
                if mode not in ("kept-pod","aux-hang","reader-failure"):
                    emit(phase=phase,event="DELETED")
                    (s/"retired-one").touch()
                (s/"terminal").touch()
                wait_dispose()
    elif kind=="logs":
        uid=next(x[4:] for x in a if x.startswith("pod/")).split("-",1)[1]
        name=a[a.index("-c")+1] if "-c" in a else "probe"
        if not (s/("running-"+uid)).exists() and mode not in ("retired-before-open","deadline-empty","direct"):
            (s/"pre-running-log").touch()
            raise SystemExit(19)
        retired=(s/("retired-"+uid)).exists()
        if mode in ("ignore-term","aux-hang","finish-stop"):
            def ignore_term(_number,_frame):
                (s/"reader-term").touch()
            signal.signal(signal.SIGTERM,ignore_term)
        if mode in ("escaped-grandchild","group-descendant") and name in ("cache","probe"):
            descendant=subprocess.Popen([sys.executable,"-c",
                "import sys,time; from pathlib import Path; end=time.monotonic()+8; p=Path(sys.argv[1]); "
                "exec('while time.monotonic()<end and not p.exists():\\n time.sleep(.01)')",
                str(s/"dispose")],stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,start_new_session=mode=="escaped-grandchild")
            with (s/"calls").open("a") as f:
                f.write(json.dumps({"pid":descendant.pid,"kind":"descendant","argv":[],"context":context,"namespace":ns,"time":time.monotonic()})+"\n")
        if mode=="acquire-stop":
            def acquired_term(_number,_frame):
                (s/"acquire-child-term").touch()
            signal.signal(signal.SIGTERM,acquired_term)
            ready=s/"acquire-ready"
            ready.with_suffix(".tmp").write_text(str(os.getpid()))
            ready.with_suffix(".tmp").replace(ready)
        if name in ("cache","probe"):
            (s/("opened-"+uid)).touch()
        if mode=="aux-failure" and name in ("double","fetchers"):
            (s/("aux-"+name)).touch()
            print("fixture diagnostic refused",file=sys.stderr)
            raise SystemExit(7)
        if mode=="aux-hang" and name in ("double","fetchers"):
            (s/("aux-"+name)).touch()
            print("fixture diagnostic still streaming",flush=True)
            wait_dispose()
        elif mode in ("stop","ignore-term","collector-killed","finish-stop","acquire-stop","escaped-grandchild"):
            wait_dispose(40 if mode=="finish-stop" else 8)
        elif retired:
            print("fixture NotFound: pod retired",file=sys.stderr)
            raise SystemExit(1)
        elif mode=="reader-failure":
            print("JOB-RESULT pass",flush=True)
            raise SystemExit(9)
        elif mode=="kept-pod" and "--follow" in a:
            print("incomplete pre-terminal stream",flush=True)
        else:
            print("attempt="+uid,flush=True)
            print("JOB-RESULT "+("fail" if mode=="newest-fail" and uid=="two" else "pass"),flush=True)
            if mode=="retire-after-poll":
                hold_until(s/"retire-trigger")
        if "--follow" not in a:
            (s/"final-log-read").touch()
    elif resource in ("pod","pods") or resource.startswith("pod/"):
        if verb=="get" and not (s/"retire-trigger").exists():
            output=a[a.index("-o")+1] if "-o" in a else ""
            if resource=="pods":
                print("pod-one=Running/ " if "status.phase" in output else "pod-one fixture=1" if "--show-labels" in a else "pod-one")
            else:
                print("Completed" if "terminated.reason" in output else image)
    elif resource in ("job","jobs") and verb=="get":
        output=a[a.index("-o")+1] if "-o" in a else ""
        if ".status.succeeded" in output and observe=="retirement" and (s/"collector-argv").exists():
            if not hold_until(s/"evidence-held"):
                raise RuntimeError("the watch did not hold terminal evidence")
        if ".status.succeeded" in output:
            (s/"counts-read").touch()
            failed=mode in ("deadline-pass","deadline-empty","delayed-retry","newest-fail","count-mismatch")
            if output.startswith("jsonpath=succeeded="):
                print("succeeded="+("" if mode in ("deadline-pass","deadline-empty") else "1")+" failed="+("1" if failed else "")+" active= uncounted_s= uncounted_f=")
            else:
                print(" 1   " if mode in ("deadline-pass","deadline-empty") else "1 1 0  " if failed else "1 0 0  ")
        elif mode=="conflicting-controller" and (s/"terminal").exists():
            print("Complete:CompletionsReached ")
        elif mode=="retire-after-poll":
            counter=s/"poll-count"
            n=int(counter.read_text())+1 if counter.exists() else 1
            counter.write_text(str(n))
            if n>=3:
                (s/"retire-trigger").touch()
                print("Complete:CompletionsReached ")
        elif mode=="direct":
            print("Complete:CompletionsReached ")
        elif (s/"terminal").exists():
            print("Failed:DeadlineExceeded " if mode.startswith("deadline-") else "Complete:CompletionsReached ")

run()
'''


WRAPPER = r'''#!/usr/bin/env python3
import ctypes, errno, json, os, runpy, signal, subprocess, sys, time
from pathlib import Path
s=Path(os.environ["CAPTURE_CONTROL_STATE"])
(s/"collector-pid.tmp").write_text(str(os.getpid()))
(s/"collector-pid.tmp").replace(s/"collector-pid")
collector=sys.argv[1]
sys.argv=sys.argv[1:]
(s/"collector-argv").write_text(json.dumps(sys.argv))
mode=(s/"mode").read_text()
observe=os.environ.get("CAPTURE_CONTROL_OBSERVE","")
if observe:
    real_read=os.read
    control=b""
    finish_read=False
    stop_read=False

    def record(name, **facts):
        path=s/name
        if not path.exists():
            pending=path.with_suffix(".tmp")
            pending.write_text(json.dumps(facts))
            pending.replace(path)

    def control_read(fd,size):
        global control,finish_read,stop_read
        stop_wait=fd==0 and (s/"stop-wait").exists()
        try:
            chunk=real_read(fd,size)
        except BlockingIOError:
            if fd==0:
                if observe=="finish-refused" and (s/"finish-wait").exists() and not finish_read and not stop_read:
                    record("finish-blocked",finish_refused=(s/"finish-refused").exists(),
                           writer=(s/"finish-writer").read_text().strip(),finish_read=finish_read,stop_read=stop_read)
                if observe=="finish-stop" and finish_read:
                    if stop_wait and not stop_read:
                        record("stop-blocked",finish_read=finish_read,stop_read=stop_read,
                               writer_at_finish=(s/"finish-writer").read_text().strip())
                    elif (s/"finish-wait").exists():
                        (s/"finish-read-ready").touch()
                if observe=="retirement" and finish_read and (s/"finish-wait").exists() and (s/"evidence-held").exists():
                    if (s/"finish-writer").read_text().strip()=="open":
                        (s/"release-evidence").touch()
            raise
        if fd==0:
            control+=chunk
            while b"\n" in control:
                line,control=control.split(b"\n",1)
                finish_read=finish_read or line.startswith(b"finish ")
                stop_read=stop_read or line==b"stop"
            if not chunk and observe=="retirement" and finish_read:
                record("early-eof",finish_read=finish_read,evidence_held=(s/"evidence-held").exists(),
                       evidence_released=(s/"evidence-released").exists())
        return chunk

    os.read=control_read
if mode=="startup-refusal":
    class Refused:
        def prctl(self,*args):
            return -1
    ctypes.CDLL=lambda *a,**k: Refused()
refused={}
def audit(event,args):
    if mode=="owned-tree" and event in ("os.listdir","os.scandir") and isinstance(args[0],(str,bytes,os.PathLike)) and os.fsdecode(args[0])=="/proc":
        (s/"whole-proc-scan").touch()
        raise PermissionError(errno.EACCES,"whole-machine process discovery is refused")
    if event=="open" and isinstance(args[0],(str,bytes,os.PathLike)):
        path=os.fsdecode(args[0])
        if path in refused:
            raise OSError(refused[path],"owned process read refused",path)
sys.addaudithook(audit)
real_popen=subprocess.Popen
class Boundary(real_popen):
    def __init__(self,args,*rest,**kw):
        super().__init__(args,*rest,**kw)
        with (s/"owned-readers").open("a") as out:
            out.write(str(self.pid)+"\n")
        if "logs" in args and mode in ("unreadable-owned-stat","missing-owned-stat",
                                       "unreadable-owned-children","missing-owned-children"):
            pid=self.pid if mode.endswith("-stat") else os.getpid()
            suffix="stat" if mode.endswith("-stat") else "task/"+str(pid)+"/children"
            refused["/proc/"+str(pid)+"/"+suffix]=errno.ENOENT if mode.startswith("missing-") else errno.EACCES
            os.kill(os.getpid(),signal.SIGTERM)
        if mode=="acquire-stop" and "logs" in args:
            end=time.monotonic()+4
            while not (s/"acquire-ready").exists() and time.monotonic()<end:
                time.sleep(.005)
            if not (s/"acquire-ready").exists() or int((s/"acquire-ready").read_text())!=self.pid:
                raise RuntimeError("acquisition child handshake failed")
            (s/"signal-during-acquire").touch()
            os.kill(os.getpid(),signal.SIGTERM)

    def wait(self,*args,**kw):
        if mode=="group-descendant" and "logs" in self.args:
            for line in (s/"calls").read_text().splitlines():
                row=json.loads(line)
                if row["kind"]!="descendant":
                    continue
                try:
                    fields=Path("/proc",str(row["pid"]),"stat").read_bytes().rsplit(b") ",1)[1].split()
                except (FileNotFoundError,ProcessLookupError):
                    continue
                if int(fields[2])==self.pid and fields[0] not in (b"Z",b"X"):
                    (s/"leader-reaped-active").touch()
        return super().wait(*args,**kw)
subprocess.Popen=Boundary
runpy.run_path(collector,run_name="__main__")
'''

WAITS = r'''
wait() {
  local entry writer=closed
  case "${FUNCNAME[1]:-}" in
    capture_finish)
      for entry in /proc/$BASHPID/fd/*; do
        [ ! "$entry" -ef "$work/capture/control" ] || writer=open
      done
      printf '%s\n' "$writer" > "$CAPTURE_CONTROL_STATE/finish-writer"
      : > "$CAPTURE_CONTROL_STATE/finish-wait"
      ;;
    capture_stop) : > "$CAPTURE_CONTROL_STATE/stop-wait" ;;
  esac
  builtin wait "$@"
}
'''


LIVENESS = r'''
sleep() {
  if [ -e "$CAPTURE_CONTROL_STATE/active" ]; then
    if [ ! -e "$CAPTURE_CONTROL_STATE/liveness-gate" ]; then
      : > "$CAPTURE_CONTROL_STATE/liveness-gate"
      local bound=$((SECONDS + 5))
      while [ ! -e "$CAPTURE_CONTROL_STATE/collector-dead" ] && [ ! -e "$CAPTURE_CONTROL_STATE/dispose" ]; do
        [ "$SECONDS" -lt "$bound" ] || return 97
        command sleep .005
      done
    elif [ -e "$CAPTURE_CONTROL_STATE/collector-dead" ]; then
      : > "$CAPTURE_CONTROL_STATE/liveness-missed"
    fi
  fi
  command sleep "$@"
}
'''


class SetupProblem(Exception):
    pass


def extract(path):
    lines = path.read_text().splitlines(keepends=True)
    output = []
    copying = False
    for line in lines:
        if line.startswith("# shellcheck disable=SC2317,SC2329"):
            copying = True
        if copying:
            output.append(line)
            if line.startswith("trap 'exit 129' HUP"):
                copying = False
    copying = False
    for line in lines:
        if line == "run_label=$(run_id)\n":
            copying = True
        if copying:
            output.append(line)
    return "".join(output)


def collector_pid(state, parent):
    pid=int((state/"collector-pid").read_text())
    fields=Path("/proc",str(pid),"stat").read_bytes().rsplit(b") ",1)[1].split()
    if int(fields[1])!=parent:
        raise SetupProblem(f"recorded collector {pid} is not a child of {parent}")
    return pid


class CaptureRig(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="capture-"))
        self.bin = self.root / "bin"
        self.bin.mkdir()
        self.children = []
        self.states = []
        self.writers = []
        client = self.bin / "kubectl"
        client.write_text("#!" + sys.executable + "\n" + CLIENT.split("\n", 1)[1])
        client.chmod(0o755)
        wrapper = self.root / "wrapper.py"
        self.disposed = False
        wrapper.write_text(WRAPPER)
        self.wrapper = wrapper
        python = self.bin / "python3"
        python.write_text("#!/bin/bash\nexec " + repr(sys.executable) + " -B " + repr(str(wrapper)) + ' "${@:2}"\n')
        python.chmod(0o755)
        self.addCleanup(self.dispose)

    def state(self, mode):
        path = self.root / ("state-" + str(len(self.states)))
        path.mkdir()
        (path / "mode").write_text(mode)
        self.states.append(path)
        return path

    def env(self, state, family):
        return dict(os.environ, PATH=str(self.bin)+os.pathsep+os.environ["PATH"],
                    CAPTURE_CONTROL_STATE=str(state), CAPTURE_TEST_FAMILY=family)

    def own(self, command, **kwargs):
        child = subprocess.Popen(command, **kwargs)
        self.children.append(child)
        return child

    def wait_marker(self, state, name, seconds=5):
        end = time.monotonic()+seconds
        while not (state/name).exists() and time.monotonic()<end:
            time.sleep(.005)
        self.assertTrue((state/name).exists(), str(state/name))

    def reached(self, state, name, seconds=5):
        end = time.monotonic()+seconds
        while not (state/name).exists() and time.monotonic()<end:
            time.sleep(.005)
        if not (state/name).exists():
            raise SetupProblem(f"{name} did not appear within {seconds} s; the state holds {sorted(path.name for path in state.iterdir())}")

    def blocked(self, child, state, name, seconds=5):
        end=time.monotonic()+seconds
        while True:
            if (state/name).exists():
                if child.poll() is not None:
                    raise SetupProblem(f"{name} was recorded, but the consumer is no longer waiting")
                return True
            if child.poll() is not None:
                return False
            if time.monotonic()>=end:
                raise SetupProblem(f"neither {name} nor consumer exit was observed within {seconds} s")
            time.sleep(.005)

    def dispose(self):
        if self.disposed:
            return
        self.disposed = True
        failures = []
        for state in self.states:
            (state/"dispose").touch()
        for writer in self.writers:
            try:
                if not writer.closed:
                    writer.close()
            except OSError as err:
                failures.append(str(err))
        for child in reversed(self.children):
            try:
                if child.stdin is not None:
                    child.stdin.close()
            except OSError as err:
                failures.append(str(err))
            child.stdin = None
            try:
                if child.returncode is None:
                    child.terminate()
                try:
                    child.communicate(timeout=5)
                except subprocess.TimeoutExpired:
                    child.kill()
                    child.communicate(timeout=3)
            except (OSError, subprocess.TimeoutExpired) as err:
                failures.append(str(err))
        active = []
        end = time.monotonic()+10
        while time.monotonic()<end:
            owned={child.pid for child in self.children}
            for state in self.states:
                for name in ("collector-pid","owned-readers"):
                    path=state/name
                    if path.exists():
                        owned.update(int(pid) for pid in path.read_text().split())
                calls=state/"calls"
                if calls.exists():
                    owned.update(json.loads(line)["pid"] for line in calls.read_text().splitlines())
            active = []
            for pid in owned:
                try:
                    fields=Path("/proc",str(pid),"stat").read_bytes().rsplit(b") ",1)[1].split()
                    if fields[0] not in (b"Z",b"X"):
                        active.append(pid)
                except (FileNotFoundError,ProcessLookupError):
                    pass
                except (OSError,IndexError) as err:
                    failures.append(f"owned process {pid}: {err}")
            if not active:
                break
            time.sleep(.01)
        self.assertFalse(failures, failures)
        self.assertFalse(active, "test-owned process remains after bounded disposal")

    def start_consumer(self, mode, family="cache", term=2, fault="", poll=.25, observe=""):
        state = self.state(mode)
        work = self.root / ("work-"+state.name)
        work.mkdir()
        script = "pack-memory-job.sh" if family=="pack" else "repository-cache-burst-job.sh"
        source = '. '+repr(str(ROOT/"scripts/e2e/lib/job-worker-capture.sh"))+'\n'
        hook = """
set -T
observe_boundary() {
  if [[ ${FUNCNAME[1]:-} = capture_finish && "$1" = 'wait "$capture_pid"' ]]; then
    : > "$CAPTURE_CONTROL_STATE/finish-wait"
  fi
}
trap 'observe_boundary "$BASH_COMMAND"' DEBUG
"""
        if observe in ("finish-refused","finish-stop","retirement"):
            hook=WAITS
        if mode=="collector-killed":
            hook+=LIVENESS
        if fault=="fifo-open":
            hook += "mkfifo() { mkdir \"$1\"; }\n"
        if fault=="finish-write":
            hook += """
printf() {
  if [[ $1 = 'finish '* ]]; then
    : > "$CAPTURE_CONTROL_STATE/finish-refused"
    return 1
  fi
  builtin printf "$@"
}
"""
        driver = work/"driver.sh"
        driver.write_text("#!/bin/bash\nset -euo pipefail\n"+
            'here='+repr(str(ROOT/"scripts/e2e"))+'\nwork='+repr(str(work))+'\n'+
            f'namespace=fixture-builds workload_wait=2 pod_wait=2 terminated_wait={term} deadline=12 poll={poll}\n'+
            'image='+repr(IMAGE)+'\n'+
            "tested_revision=fixture-revision cache_cpu=1 run_label_key=fixture-run\nworkload='' run_label='' worker_context=''\n"+
            source+hook+
            "run_id() { printf 'fixture-run\\n'; }\nrender_manifest() { printf 'kind: Job\\n' > \"$2\"; }\n"+
            "cache_cpu_read() { printf '1 1\\n'; }\ncache_cpu_holds() { [ \"$1 $2\" = '1 1' ]; }\n"+
            extract(ROOT/"scripts/e2e"/script))
        env=dict(self.env(state,family),CAPTURE_CONTROL_OBSERVE=observe)
        child = self.own(["/bin/bash","--noprofile","--norc",str(driver)],
                         env=env,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
        return child,state,work

    def finish_consumer(self, child, state, timeout=15):
        out,err = child.communicate(timeout=timeout)
        return child.returncode,out,err

    def consumer(self, mode, family="cache", **kw):
        child,state,work = self.start_consumer(mode,family,**kw)
        return (*self.finish_consumer(child,state),state,work)

    def start_collector(self, mode, family="cache", term=2):
        state = self.state(mode)
        output = self.root/('evidence-'+state.name)
        output.mkdir()
        command = [sys.executable,"-B",str(self.wrapper),str(ROOT/"scripts/e2e/lib/job-worker-capture.py"),
                   "--worker-context","worker","--namespace","fixture-builds","--job","fixture-job",
                   "--manager-workload",WORKLOAD,"--directory",str(output),"--poll","0.1",
                   "--terminated-wait",str(term),"--authoritative","cache" if family=="cache" else "probe"]
        if family=="cache":
            command += ["--auxiliary","double","--auxiliary","fetchers"]
            for name in ("stage-double","stage-probe","double","cache","fetchers"):
                command += ["--expected-image",name]
        child = self.own(command,env=self.env(state,family),stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
        return child,state,output

    def assert_deleted_settled(self,state,work):
        self.assertTrue((state/"deleted").exists())
        self.assertEqual(json.loads((state/"delete-active").read_text()),[])
        self.assertFalse(work.exists())


class EvidenceTests(CaptureRig):
    def test_pending_gate_observes_no_log_request(self):
        code,out,err,state,work = self.consumer("success")
        self.assertEqual(code,0,(out,err))
        self.assertFalse((state/"pre-running-log").exists())
        self.assert_deleted_settled(state,work)

    def test_omitted_failed_counters_keep_captured_deadline_pass(self):
        for family in ("pack","cache"):
            with self.subTest(family=family):
                code,out,err,state,work = self.consumer("deadline-pass",family)
                self.assertEqual(code,0,(out,err))
                self.assertIn("pass:",out)
                self.assert_deleted_settled(state,work)

    def test_conflicting_controller_is_refused(self):
        code,out,err,state,work = self.consumer("conflicting-controller")
        self.assertEqual(code,2,(out,err))
        self.assertIn("conflicting remote controller UID",err)
        self.assert_deleted_settled(state,work)

    def test_wrong_manager_association_is_refused(self):
        for mode in ("wrong-pod-mark","missing-pod-mark"):
            with self.subTest(mode=mode):
                code,out,err,state,work = self.consumer(mode)
                self.assertEqual(code,2,(out,err))
                self.assertTrue("manager invocation" in err,(out,err))
                self.assert_deleted_settled(state,work)

    def test_actual_cache_rejects_added_image_digest(self):
        code,out,err,state,work = self.consumer("extra-image")
        self.assertEqual(code,2,(out,err))
        self.assertIn("admission-extra=example/sidecar@sha256:",out)
        self.assertIn("does not name the digest",out)
        self.assert_deleted_settled(state,work)

    def test_actual_cache_records_context_namespace_and_all_images(self):
        code,out,err,state,work = self.consumer("record-route")
        self.assertEqual(code,0,(out,err))
        argv=json.loads((state/"collector-argv").read_text())
        self.assertEqual(argv[argv.index("--worker-context")+1],"worker")
        self.assertEqual(argv[argv.index("--namespace")+1],"fixture-builds")
        self.assertEqual(argv[argv.index("--manager-workload")+1],WORKLOAD)
        self.assertEqual([argv[i+1] for i,x in enumerate(argv) if x=="--expected-image"],
                         ["stage-double","stage-probe","double","cache","fetchers"])
        for name in ("stage-double","stage-probe","double","cache","fetchers"):
            self.assertIn(name+"="+IMAGE,out)
        rows=[json.loads(line) for line in (state/"calls").read_text().splitlines()]
        for row in rows:
            if row["kind"] in ("watch","logs"):
                self.assertEqual((row["context"],row["namespace"]),("worker","fixture-builds"))
        self.assertFalse((state/"wrong-route").exists())
        self.assert_deleted_settled(state,work)

    def test_actual_cache_rejects_wrong_digest_and_missing_required_image(self):
        for mode in ("wrong-digest","missing-image"):
            code,out,err,state,work=self.consumer(mode)
            self.assertEqual(code,2,(out,err))
            if mode=="wrong-digest":
                self.assertIn("does not name the digest",out)
            else:
                self.assertIn("missing container imageID",err)
            self.assert_deleted_settled(state,work)


class AttemptTests(CaptureRig):
    def test_missing_retry_accounting_waits_for_delayed_watch(self):
        code,out,err,state,work=self.consumer("delayed-retry")
        self.assertEqual(code,0,(out,err))
        self.assertIn("the newest attempt: pod-two",out)
        self.assertIn("attempt=two",out)
        self.assert_deleted_settled(state,work)

    def test_deadline_without_result_reports_retired_evidence(self):
        code,out,err,state,work=self.consumer("deadline-empty","pack")
        self.assertEqual(code,3,(out,err))
        self.assertIn("retired before authoritative evidence",err)
        self.assert_deleted_settled(state,work)

    def test_kept_pod_post_termination_read_decides(self):
        code,out,err,state,work=self.consumer("kept-pod")
        self.assertEqual(code,0,(out,err))
        self.assertIn("JOB-RESULT pass",out)
        self.assertTrue((state/"final-log-read").exists())
        self.assertNotIn("incomplete pre-terminal stream",out)
        self.assert_deleted_settled(state,work)

    def test_same_controller_retry_uses_newest_failing_log(self):
        code,out,err,state,work=self.consumer("newest-fail")
        self.assertEqual(code,1,(out,err))
        self.assertIn("the newest attempt: pod-two",out)
        self.assertIn("JOB-RESULT fail",out)
        self.assertNotIn("attempt=one",out)
        self.assert_deleted_settled(state,work)

    def test_retired_before_stream_open_cannot_pass(self):
        code,out,err,state,work=self.consumer("retired-before-open")
        self.assertEqual(code,2,(out,err))
        self.assertIn("retired before authoritative evidence",err)
        self.assert_deleted_settled(state,work)

    def test_direct_job_does_not_start_capture(self):
        code,out,err,state,work=self.consumer("direct","pack")
        self.assertEqual(code,0,(out,err))
        self.assertFalse((state/"collector-argv").exists())
        self.assertIn("pass:",out)
        self.assert_deleted_settled(state,work)

    def test_manager_count_mismatch_cannot_select_stale_pass(self):
        code,out,err,state,work=self.consumer("count-mismatch")
        self.assertEqual(code,2,(out,err))
        self.assertIn("not yet accounted for",err)
        self.assert_deleted_settled(state,work)

    def test_authoritative_reader_failure_cannot_pass(self):
        code,out,err,state,work=self.consumer("reader-failure")
        self.assertEqual(code,2,(out,err))
        self.assertNotIn("pass: every check held",out)
        self.assert_deleted_settled(state,work)


class LifetimeTests(CaptureRig):
    def test_actual_cache_hanging_diagnostic_is_settled_not_required(self):
        code,out,err,state,work = self.consumer("aux-hang",term=2)
        self.assertEqual(code,0,(out,err))
        self.assertIn("pass: every check held",out)
        self.assertIn("diagnostic still streaming",out)
        self.assertIn("could not be read",out)
        self.assert_deleted_settled(state,work)

    def test_actual_startup_refusal_exits_autonomously(self):
        code,out,err,state,work=self.consumer("startup-refusal")
        self.assertEqual(code,2,(out,err))
        self.assertIn("prctl",err)
        self.assertFalse((state/"deleted").exists())
        self.assertTrue(work.exists())

    def test_actual_collector_death_exits_autonomously_and_retains(self):
        child,state,work=self.start_consumer("collector-killed")
        self.reached(state,"active")
        self.reached(state,"liveness-gate")
        pid=collector_pid(state,child.pid)
        handle=os.pidfd_open(pid)
        try:
            if collector_pid(state,child.pid)!=pid:
                raise SetupProblem("the collector changed between its selection and the kill")
            signal.pidfd_send_signal(handle,signal.SIGKILL)
            if not select.select([handle],[],[],5)[0]:
                raise SetupProblem("the collector's pidfd reported no exit within 5 s of SIGKILL")
        finally:
            os.close(handle)
        (state/"collector-dead").touch()
        blocked=self.blocked(child,state,"liveness-missed")
        self.assertFalse(blocked,"collector-dead: pidfd confirmed exit; the consumer passed its next liveness check and resumed polling instead of exiting")
        code,out,err=self.finish_consumer(child,state,timeout=5)
        self.assertEqual(code,2,(out,err))
        self.assertFalse((state/"deleted").exists())
        self.assertTrue((work/"capture/unsettled").exists())
        self.assertIn("settlement is unproved",err)

    def test_watch_refusal_is_reported_without_tight_retry(self):
        code,out,err,state,work=self.consumer("watch-refusal",poll=1)
        self.assertEqual(code,2,(out,err))
        self.assertIn("worker pod watch exited 23",err)
        self.assertIn("Forbidden",err)
        rows=[json.loads(line) for line in (state/"calls").read_text().splitlines()]
        times=[row["time"] for row in rows if row["kind"]=="watch"]
        self.assertGreaterEqual(len(times),3)
        self.assertLess(len(times),20)
        self.assertTrue(all(b-a >= .95 for a,b in zip(times,times[1:])),times)
        self.assert_deleted_settled(state,work)

    def test_fifo_open_failure_does_not_launch_collector(self):
        code,out,err,state,work=self.consumer("success",fault="fifo-open")
        self.assertNotEqual(code,0,(out,err))
        self.assertIn("could not open control FIFO",err)
        self.assertFalse((state/"collector-argv").exists())
        self.assertTrue((state/"deleted").exists())

    def test_failed_finish_delivery_stops_and_settles(self):
        child,state,work=self.start_consumer("kept-pod",fault="finish-write",term=30,observe="finish-refused")
        self.reached(state,"finish-refused",10)
        blocked=self.blocked(child,state,"finish-blocked")
        facts=json.loads((state/"finish-blocked").read_text()) if blocked else {}
        if blocked and facts!={"finish_refused":True,"writer":"open","finish_read":False,"stop_read":False}:
            raise SetupProblem("the observed wait is not the refused-finish state: "+json.dumps(facts,sort_keys=True))
        self.assertFalse(blocked,"finish refused but consumer waits with no finish or stop delivered: "+json.dumps(facts,sort_keys=True))
        code,out,err=self.finish_consumer(child,state,timeout=5)
        self.assertEqual(code,2,(out,err))
        self.assertIn("finish delivery failed",err)
        self.assert_deleted_settled(state,work)

    def test_repeated_signals_preserve_first_outcome(self):
        child,state,work=self.start_consumer("ignore-term")
        self.wait_marker(state,"active")
        child.send_signal(signal.SIGTERM)
        self.wait_marker(state,"reader-term")
        child.send_signal(signal.SIGHUP)
        child.send_signal(signal.SIGINT)
        code,out,err=self.finish_consumer(child,state,timeout=6)
        self.assertEqual(code,143,(out,err))
        self.assert_deleted_settled(state,work)

    def test_clean_watch_expiry_observes_second_watch(self):
        code,out,err,state,work=self.consumer("clean-expiry")
        self.assertEqual(code,0,(out,err))
        self.assertGreaterEqual(int((state/"watch-count").read_text()),2)
        self.assert_deleted_settled(state,work)


class SettlementTests(CaptureRig):
    def test_stop_settles_normal_and_escaped_readers(self):
        for mode in ("stop","escaped-grandchild"):
            child,state,work=self.start_consumer(mode,"pack")
            self.wait_marker(state,"active")
            child.send_signal(signal.SIGTERM)
            code,out,err=self.finish_consumer(child,state,timeout=6)
            self.assertEqual(code,143,(out,err))
            self.assert_deleted_settled(state,work)

    def test_acquisition_stop_publishes_reader_before_unwind(self):
        child,state,output=self.start_collector("acquire-stop","pack")
        writer=child.stdin
        self.writers.append(writer)
        child.stdin = None
        out,err=child.communicate(timeout=8)
        writer.close()
        self.assertEqual(child.returncode,2,(out,err))
        self.assertTrue((state/"signal-during-acquire").exists())
        self.assertTrue((state/"acquire-child-term").exists())
        self.assertTrue((output/"settled").exists())
        self.assertFalse((output/"unsettled").exists())

    def test_stop_during_finish_keeps_control_writer(self):
        child,state,work=self.start_consumer("finish-stop","pack",term=30,observe="finish-stop")
        self.reached(state,"finish-read-ready")
        start=time.monotonic()
        child.send_signal(signal.SIGTERM)
        blocked=self.blocked(child,state,"stop-blocked")
        facts=json.loads((state/"stop-blocked").read_text()) if blocked else {}
        if blocked and facts!={"finish_read":True,"stop_read":False,"writer_at_finish":"closed"}:
            raise SetupProblem("the observed wait is not the lost-stop state: "+json.dumps(facts,sort_keys=True))
        self.assertFalse(blocked,"SIGTERM reached cleanup during the finish wait, but its stop was lost: "+json.dumps(facts,sort_keys=True))
        code,out,err=self.finish_consumer(child,state,timeout=5)
        self.assertEqual(code,143,(out,err))
        self.assertLess(time.monotonic()-start,5)
        self.assert_deleted_settled(state,work)

    def test_retirement_waits_for_the_terminal_evidence(self):
        for family in ("pack","cache"):
            with self.subTest(family=family):
                child,state,work=self.start_consumer("retire-after-poll",family,term=3,poll=.5,observe="retirement")
                self.assertFalse((state/"retire-trigger").exists())
                code,out,err=self.finish_consumer(child,state)
                early=(state/"early-eof").exists()
                facts=json.loads((state/"early-eof").read_text()) if early else {}
                if early and facts!={"finish_read":True,"evidence_held":True,"evidence_released":False}:
                    raise SetupProblem("the observed EOF does not precede held terminal evidence: "+json.dumps(facts,sort_keys=True))
                self.assertFalse(early,"control EOF arrived before terminal evidence was released for selection: "+json.dumps(facts,sort_keys=True))
                self.assertEqual(code,0,(out,err))
                self.assertEqual((state/"finish-writer").read_text().strip(),"open",(code,out,err))
                self.assertTrue((state/"evidence-released").exists())
                self.assertTrue((state/"retire-trigger").exists())
                self.assert_deleted_settled(state,work)

    def test_auxiliary_failure_is_diagnostic(self):
        code,out,err,state,work=self.consumer("aux-failure")
        self.assertEqual(code,0,(out,err))
        self.assertIn("diagnostic refused",out)
        self.assert_deleted_settled(state,work)

    def test_failed_assertion_still_disposes_owned_children(self):
        class FailsAfterStarting(CaptureRig):
            def runTest(inner):
                inner.child,inner.run_state,_=inner.start_consumer("ignore-term")
                inner.wait_marker(inner.run_state,"active")
                inner.fail("intentional assertion to exercise registered cleanup")

        case=FailsAfterStarting()
        result=unittest.TestResult()
        case.run(result)
        self.assertEqual(len(result.failures),1,result.failures)
        self.assertFalse(result.errors,result.errors)
        self.assertIsNotNone(case.child.returncode)
        self.assertTrue((case.run_state/"dispose").exists())

    def test_controlled_failure_disposes_owned_children(self):
        child,state,work=self.start_consumer("ignore-term")
        self.own(["/bin/sleep","30"],stdout=subprocess.PIPE,stderr=subprocess.PIPE)
        self.wait_marker(state,"active")
        self.dispose()
        self.assertIsNotNone(child.returncode)


class OwnershipTests(CaptureRig):
    def test_owned_tree_discovery_requires_no_machine_scan(self):
        code,out,err,state,work=self.consumer("owned-tree","pack")
        self.assertEqual(code,0,(out,err))
        self.assertFalse((state/"whole-proc-scan").exists())
        self.assert_deleted_settled(state,work)

    def test_exited_leader_retains_its_group_until_descendant_settles(self):
        code,out,err,state,work=self.consumer("group-descendant","pack")
        self.assertEqual(code,0,(out,err))
        rows=[json.loads(line) for line in (state/"calls").read_text().splitlines()]
        self.assertTrue(any(row["kind"]=="descendant" for row in rows),rows)
        self.assertFalse((state/"leader-reaped-active").exists())
        self.assert_deleted_settled(state,work)

    def test_unreadable_owned_process_retains_job_and_work(self):
        runs=[(mode,*self.start_consumer(mode,"pack"))
              for mode in ("unreadable-owned-stat","missing-owned-stat",
                           "unreadable-owned-children","missing-owned-children")]
        for mode,child,state,work in runs:
            with self.subTest(mode=mode):
                code,out,err=self.finish_consumer(child,state)
                self.assertEqual(code,2,(out,err))
                self.assertIn("reader settlement unproved",err)
                self.assertFalse((state/"deleted").exists())
                self.assertTrue((work/"capture/unsettled").exists())
                self.assertFalse((work/"capture/settled").exists())
                self.assertFalse((work/"capture/probe.log").exists())


if __name__ == "__main__":
    unittest.main()
