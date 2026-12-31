//! Keeps a signal from ending a call that the recorder has not taken yet.
//!
//! Until the recorder has taken a call, the kernel holds it in a wait that any signal ends. It then does nothing of what was
//! asked. After a handler with `SA_RESTART`, or where there is no handler, it makes the call again and nobody notices. After
//! another handler the call says `EINTR`, which a look at a path never says when nobody watches, and programs take it for an
//! answer: `[ -e FILE ]` in `dash` says then that a file is not there which is.
//!
//! So a process that sets such a handler is traced from before the handler is there, with all that it forks, until it starts
//! another program, which has no handler. Between the end of the call and the handler the process stops, and the kernel has
//! noted why the call ended (`ERESTARTSYS`). The guard changes that into the note for a call that the kernel makes again
//! after each handler (`ERESTARTNOINTR`). For the program the signal then came just before its call. Beside its signals and its
//! forks nothing of such a process stops for the guard.
//!
//! Only one can trace a thread, so the guard is also the one that reads what the kernel gave for a call ([`Guard::tells`]).

use crate::filter::{Filter, RET_USER_NOTIF};
use crate::mem;
use crate::regs::{self, Back, Frame, Regs};
use libc::*;
use std::collections::{HashMap, HashSet};
use std::io::Error;
use std::sync::atomic::{AtomicBool, Ordering::*};
use std::sync::mpsc::{Receiver, RecvTimeoutError, Sender, TryRecvError, channel};
use std::sync::{Arc, Mutex, MutexGuard, OnceLock};
use std::thread::JoinHandle;
use std::time::Duration;

const ERESTARTSYS: i64 = 512;
pub const ERESTARTNOINTR: i32 = 513;
const EVENT_EXEC: i32 = 4;
const EVENT_STOP: i32 = 128;
/// How long a process may take to stop, so that another one can trace it.
const WITHIN: Duration = Duration::from_secs(1);

/// The calls that wait for something also when nobody watches, so that a signal can end them for good.
const WAITS: [c_long; 6] = [SYS_connect, SYS_flock, SYS_fcntl, SYS_sendto, SYS_sendmsg, SYS_sendmmsg];
/// Those that open a path, by the places of the directory and of the path among their arguments. They wait only for what is
/// no file and no directory, such as a named pipe.
#[cfg(target_arch = "x86_64")]
const OPENS: &[(c_long, Option<usize>, usize)] =
    &[(SYS_open, None, 0), (SYS_creat, None, 0), (SYS_openat, Some(0), 1), (SYS_openat2, Some(0), 1)];
/// aarch64 has no `open` and no `creat`, only the calls with a directory.
#[cfg(target_arch = "aarch64")]
const OPENS: &[(c_long, Option<usize>, usize)] = &[(SYS_openat, Some(0), 1), (SYS_openat2, Some(0), 1)];

/// The signal that gets a thread of the recorder out of its wait. It does nothing else.
pub fn wake() -> c_int {
    SIGRTMIN() + 11
}

/// Has to be called once before anybody sends it.
pub fn can_wake() {
    extern "C" fn nothing(_: c_int) {}
    unsafe {
        let mut action: sigaction = std::mem::zeroed();
        action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
        sigaction(wake(), &raw const action, std::ptr::null_mut());
    }
}

/// The calling thread's id, by the system call: glibc has the function `gettid` from 2.30 on, and the module is built to load
/// with glibc 2.28.
pub fn gettid() -> pid_t {
    unsafe { syscall(SYS_gettid) as pid_t }
}

/// A call: its number, its arguments, and where the program goes on after it.
type Call = (i32, [u64; 6], u64);

enum Order {
    /// Trace every thread of this process. Says whether it does.
    Hold(i32),
    /// Trace this process no more. Says whether it did. The answer comes at once, or once each thread is let go.
    LetGo(i32, bool),
    /// Stop this thread when its call has ended. Says whether it will.
    Tell(i32, Asked),
}

/// Who waits for what the kernel gives for a call.
struct Asked {
    /// The number of the call, and where the program goes on after it.
    call: (i32, u64),
    gave: Sender<i64>,
    goes_on: Receiver<()>,
}

/// What the kernel gives for a call. The thread stands still behind that call until this is dropped.
pub struct Told {
    gave: Receiver<i64>,
    _goes_on: Sender<()>,
    tid: i32,
    /// The thread of the guard.
    by: i32,
}

impl Told {
    /// Waits for it. There is none where the thread died in the call.
    ///
    /// The kernel tells the guard of each such end but one. Where another thread of the process starts a program, that one gets
    /// the number of the first thread, and the first thread is gone without a word. So whoever waits long asks whether the
    /// guard still traces the thread, which it does for as long as this is there.
    pub fn gave(&self) -> Option<i64> {
        loop {
            match self.gave.recv_timeout(Duration::from_millis(20)) {
                Ok(gave) => return Some(gave),
                Err(RecvTimeoutError::Timeout) if is_traced_by(self.tid, self.by) => {}
                Err(_) => return self.gave.try_recv().ok(),
            }
        }
    }
}

struct Shared {
    filter: Filter,
    /// The last call of a thread that the recorder took, where that call can wait.
    taken: Mutex<HashMap<i32, Call>>,
    /// The processes of which every thread is traced, and that set a handler themselves.
    held: Mutex<HashSet<i32>>,
    /// Whether anything was ever traced.
    is_on: AtomicBool,
}

struct Running {
    orders: Sender<(Order, Sender<bool>)>,
    tid: i32,
    thread: Option<JoinHandle<()>>,
}

/// The one thread that traces. It is there once a process sets such a handler.
pub struct Guard {
    shared: Arc<Shared>,
    running: OnceLock<Running>,
}

fn lock<T>(what: &Mutex<T>) -> MutexGuard<'_, T> {
    what.lock().unwrap_or_else(|held| held.into_inner())
}

impl Guard {
    pub fn new(filter: Filter) -> Self {
        let shared = Shared { filter, taken: Mutex::default(), held: Mutex::default(), is_on: AtomicBool::new(false) };
        Self { shared: Arc::new(shared), running: OnceLock::new() }
    }

    /// Whether anything was ever traced.
    pub fn is_on(&self) -> bool {
        self.shared.is_on.load(SeqCst)
    }

    /// The process of this thread is about to set such a handler. Comes back once each thread of it is traced, or with false
    /// where the kernel refuses that, as where another process traces it.
    pub fn holds(&self, tid: i32) -> bool {
        let pid = mem::group(tid);
        lock(&self.shared.held).contains(&pid) || self.ask(|| Order::Hold(pid), None)
    }

    /// Another process is about to trace this one, and only one can. Says whether the guard did until now. With `waits` it
    /// comes back once each thread is let go. The thread that asks can not wait for itself.
    pub fn lets_go(&self, pid: i32, waits: bool) -> bool {
        self.is_on() && self.ask(|| Order::LetGo(mem::group(pid), waits), Some(WITHIN))
    }

    /// What the kernel will give for this call, in which the recorder holds the thread. Nothing where the kernel refuses to
    /// trace the thread, as where another process does.
    ///
    /// The thread has a signal from here to its stop, or what the kernel takes for one. So the call has to be one that
    /// waits for nothing, and on a hasty kernel the answer has to come after [`crate::notify`]'s `hold_fast`.
    pub fn tells(&self, tid: i32, nr: i32, next: u64) -> Option<Told> {
        let ((say, gave), (lets, goes_on)) = (channel(), channel());
        let asked = Asked { call: (nr, next), gave: say, goes_on };
        let is_told = self.ask(|| Order::Tell(tid, asked), None);
        is_told.then(|| Told { gave, _goes_on: lets, tid, by: self.running().tid })
    }

    /// The recorder has taken this call and lets it go on. Says whether it can wait.
    pub fn takes(&self, tid: i32, nr: i32, args: [u64; 6], next: u64) -> bool {
        let nr_ = c_long::from(nr);
        let can_wait = WAITS.contains(&nr_) || OPENS.iter().any(|(open, ..)| *open == nr_);
        let mut taken = lock(&self.shared.taken);
        if can_wait {
            taken.insert(tid, (nr, args, next));
        } else {
            taken.remove(&tid);
        }
        can_wait
    }

    fn running(&self) -> &Running {
        self.running.get_or_init(|| {
            let ((orders, ordered), (say, said), shared) = (channel(), channel(), self.shared.clone());
            let thread = std::thread::spawn(move || {
                let _ = say.send(gettid());
                let (leaving, awaited, asked, stepping) = (HashSet::new(), Vec::new(), HashMap::new(), HashMap::new());
                Tracer { shared, leaving, awaited, asked, stepping }.serve(&ordered);
            });
            Running { orders, tid: said.recv().unwrap_or(0), thread: Some(thread) }
        })
    }

    fn ask(&self, order: impl FnOnce() -> Order, within: Option<Duration>) -> bool {
        let running = self.running();
        let (say, said) = channel();
        if running.orders.send((order(), say)).is_err() {
            return false;
        }
        let until = within.map(|within| std::time::Instant::now() + within);
        loop {
            // It can be just before its wait, and then the signal gets it out of nothing. So it is sent again.
            unsafe { syscall(SYS_tgkill, getpid(), running.tid, wake()) };
            match said.recv_timeout(Duration::from_micros(200)) {
                Ok(answer) => return answer,
                Err(RecvTimeoutError::Timeout) if until.is_none_or(|until| std::time::Instant::now() < until) => {}
                Err(_) => return false,
            }
        }
    }
}

/// What it still traces goes on without it.
impl Drop for Guard {
    fn drop(&mut self) {
        let Some(Running { orders, tid, thread: Some(thread) }) = self.running.take() else { return };
        drop(orders);
        while !thread.is_finished() {
            unsafe { syscall(SYS_tgkill, getpid(), tid, wake()) };
            std::thread::sleep(Duration::from_micros(200));
        }
        let _ = thread.join();
    }
}

struct Tracer {
    shared: Arc<Shared>,
    /// The threads that are let go at their next stop.
    leaving: HashSet<i32>,
    /// Who waits for that, each with the threads.
    awaited: Vec<(HashSet<i32>, Sender<bool>)>,
    /// The threads whose next stop is behind a call that counts.
    asked: HashMap<i32, Asked>,
    /// The threads that step into a handler, each with what its frame has to hold so that the call is made again.
    stepping: HashMap<i32, Frame>,
}

impl Tracer {
    fn serve(&mut self, orders: &Receiver<(Order, Sender<bool>)>) {
        let mut has_any = false;
        loop {
            let next = if has_any { orders.try_recv() } else { orders.recv().map_err(|_| TryRecvError::Disconnected) };
            match next {
                Ok((order, say)) => {
                    self.obey(order, say);
                    has_any = true;
                    continue;
                }
                Err(TryRecvError::Disconnected) => return,
                Err(TryRecvError::Empty) => {}
            }
            let mut status = 0;
            let tid = unsafe { waitpid(-1, &raw mut status, __WALL | __WNOTHREAD) };
            if tid > 0 {
                self.stopped(tid, status);
            } else {
                // Else a signal, since there is an order.
                has_any = Error::last_os_error().raw_os_error() != Some(ECHILD);
            }
        }
    }

    fn obey(&mut self, order: Order, say: Sender<bool>) {
        match order {
            Order::Hold(pid) => {
                self.shared.is_on.store(true, SeqCst);
                let is_held = seize(pid);
                if is_held {
                    lock(&self.shared.held).insert(pid);
                    // One that was traced for its call alone stays so.
                    for tid in mem::threads(pid).filter(|tid| self.asked.contains_key(tid)) {
                        self.leaving.remove(&tid);
                    }
                }
                let _ = say.send(is_held);
            }
            Order::Tell(tid, asked) => {
                let is_held = is_own(tid);
                let is_traced = is_held || trace(tid);
                if is_traced {
                    unsafe { ptrace(PTRACE_INTERRUPT, tid, 0, 0) };
                    self.asked.insert(tid, asked);
                    if !is_held {
                        self.leaving.insert(tid);
                    }
                }
                let _ = say.send(is_traced);
            }
            Order::LetGo(pid, waits) => {
                lock(&self.shared.held).remove(&pid);
                let own: HashSet<i32> = mem::threads(pid).filter(|tid| is_own(*tid)).collect();
                for tid in &own {
                    unsafe { ptrace(PTRACE_INTERRUPT, *tid, 0, 0) };
                }
                self.leaving.extend(&own);
                if waits && !own.is_empty() {
                    self.awaited.push((own, say));
                } else {
                    let _ = say.send(!own.is_empty());
                }
            }
        }
    }

    fn stopped(&mut self, tid: i32, status: i32) {
        if !WIFSTOPPED(status) {
            mem::heard(tid, status);
            lock(&self.shared.held).remove(&tid);
            lock(&self.shared.taken).remove(&tid);
            self.asked.remove(&tid);
            self.stepping.remove(&tid);
            return self.left(tid);
        }
        if let Some(asked) = self.asked.remove(&tid)
            && let Some(back) = Regs::of(tid).ok().and_then(|regs| regs.back(tid))
            && (back.nr as i32, back.next) == asked.call
        {
            let _ = asked.gave.send(back.gave);
            let _ = asked.goes_on.recv(); // comes back once nobody has the other end
        }
        let (signal, event) = (WSTOPSIG(status), status >> 16);
        let (mut deliver, mut step) = (0, None);
        if event == 0 {
            if let Some(frame) = self.stepping.remove(&tid)
                && signal == SIGTRAP
            {
                // It stands at the start of its handler, and the frame is there.
                frame.put(tid);
            } else {
                deliver = signal;
                let taken = lock(&self.shared.taken).get(&tid).copied();
                step = spare(tid, signal, taken, |back| self.is_lost(tid, back));
            }
        }
        let is_stop = event == EVENT_STOP && [SIGSTOP, SIGTSTP, SIGTTIN, SIGTTOU].contains(&signal);
        let how = if step.is_some() {
            PTRACE_SINGLESTEP
        } else if event == EVENT_EXEC {
            // The new program has no handler.
            lock(&self.shared.held).remove(&tid);
            PTRACE_DETACH
        } else if self.leaving.contains(&tid) {
            PTRACE_DETACH
        } else if is_stop {
            PTRACE_LISTEN
        } else {
            PTRACE_CONT
        };
        unsafe { ptrace(how, tid, 0, deliver as c_ulong) };
        if let Some(frame) = step {
            self.stepping.insert(tid, frame);
        }
        if how == PTRACE_DETACH {
            self.left(tid);
        }
    }

    /// This thread is not traced any more.
    fn left(&mut self, tid: i32) {
        self.leaving.remove(&tid);
        self.awaited.retain_mut(|(threads, say)| {
            threads.remove(&tid);
            if threads.is_empty() {
                let _ = say.send(true);
            }
            !threads.is_empty()
        });
    }

    /// Whether the call that ended is one that the recorder has not taken. One that it took ends so only where it waits
    /// itself.
    fn is_lost(&self, tid: i32, back: &Back) -> bool {
        let (nr, args) = (back.nr as c_long, back.args);
        let taken = lock(&self.shared.taken).get(&tid).copied();
        if self.shared.filter.answer(nr as u32, regs::ARCH, args) != RET_USER_NOTIF {
            return false;
        }
        if taken != Some((nr as i32, args, back.next)) {
            return true;
        }
        // The same call once more, or that one.
        match OPENS.iter().find(|(open, ..)| *open == nr) {
            Some((_, dir, path)) => {
                let dir = dir.map_or(AT_FDCWD, |at| args[at] as i32);
                !mem::path(tid, dir, args[*path]).is_ok_and(|(path, ..)| can_wait(&path))
            }
            None => false,
        }
    }
}

/// A signal is about to come to this traced thread. If it ended a call that it would not have ended when nobody watches, the
/// kernel makes that call again. `is_lost` says that of a call that ended before it began. `taken` is the last call of the
/// thread that the recorder took. Where the thread has to step into its handler for that, this says what its frame has to
/// hold ([`Regs::again`]).
pub fn spare(tid: i32, signal: c_int, taken: Option<Call>, is_lost: impl Fn(&Back) -> bool) -> Option<Frame> {
    let Ok(mut regs) = Regs::of(tid) else { return None };
    let mut back = regs.back(tid)?;
    // Where what the call gave took the place of its first argument, the call that the recorder took gives that.
    if !back.has_first
        && let Some((nr, given, next)) = taken
        && (i64::from(nr), next, &given[1..]) == (back.nr, back.next, &back.args[1..])
    {
        (back.args[0], back.has_first) = (given[0], true);
    }
    let is_again = match -back.gave {
        ERESTARTSYS => is_lost(&back),
        // The kernel wakes a traced thread also for a signal that its process ignores, as for the end of a child, and else
        // never. Some waits do not begin again then, such as `epoll_wait`.
        said if said == i64::from(EINTR) => is_ignored(tid, signal),
        _ => false,
    };
    if !is_again {
        return None;
    }
    regs.again(tid, &back, || is_caught(tid, signal))
}

/// Whether what is at a path can let somebody wait who opens it.
fn can_wait(path: &[u8]) -> bool {
    use std::os::unix::ffi::OsStrExt;
    let there = std::fs::metadata(std::ffi::OsStr::from_bytes(path));
    there.is_ok_and(|there| !there.is_file() && !there.is_dir())
}

/// Whether this thread is traced by the one that asks.
fn is_own(tid: i32) -> bool {
    is_traced_by(tid, gettid())
}

fn is_traced_by(tid: i32, by: i32) -> bool {
    mem::status(tid, "TracerPid") == Some(by)
}

/// Traces a thread, with all that it starts. Says whether the kernel lets it.
fn trace(tid: i32) -> bool {
    let options = PTRACE_O_TRACECLONE | PTRACE_O_TRACEFORK | PTRACE_O_TRACEVFORK | PTRACE_O_TRACEEXEC;
    unsafe { ptrace(PTRACE_SEIZE, tid, 0, c_ulong::from(options as u32)) == 0 }
}

/// Traces every thread of a process, also those that it makes meanwhile.
fn seize(pid: i32) -> bool {
    loop {
        let mut is_new = false;
        for tid in mem::threads(pid) {
            if trace(tid) {
                is_new = true;
            } else if !is_own(tid) && !mem::is_dead(tid) {
                return false;
            }
        }
        // One that a thread made before it was traced is there by now.
        if !is_new {
            return true;
        }
    }
}

/// Whether the process has a handler for this signal.
fn is_caught(tid: i32, signal: c_int) -> bool {
    let Ok(said) = mem::text_of(format!("/proc/{tid}/status")) else { return false };
    mem::set_in(&said, "SigCgt").unwrap_or(0) & 1u64 << (signal - 1) != 0
}

/// Whether the process ignores this signal, and no other one waits that it has a handler for.
fn is_ignored(tid: i32, signal: c_int) -> bool {
    let Ok(said) = mem::text_of(format!("/proc/{tid}/status")) else { return false };
    let set = |key: &str| mem::set_in(&said, key).unwrap_or(0);
    let bit = 1u64 << (signal - 1);
    let caught = set("SigCgt");
    let is_none = [SIGCHLD, SIGCONT, SIGURG, SIGWINCH].contains(&signal) || set("SigIgn") & bit != 0;
    caught & bit == 0 && is_none && (set("SigPnd") | set("ShdPnd")) & !set("SigBlk") & caught == 0
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use std::time::Instant;

    /// A process whose first thread is in a call that only a fatal signal ends, and whose other thread waits to start a program.
    pub struct Two {
        pub pid: i32,
        ends: [i32; 2],
        _stack: Vec<u8>,
        _alone: MutexGuard<'static, ()>,
    }

    impl Two {
        pub fn new() -> Self {
            /// Starts a program once somebody says so.
            extern "C" fn starts(said: *mut c_void) -> c_int {
                let mut byte = 0_u8;
                unsafe {
                    read(said as c_int, (&raw mut byte).cast(), 1);
                    let words = [c"sleep".as_ptr(), c"60".as_ptr(), std::ptr::null()];
                    execve(c"/bin/sleep".as_ptr(), words.as_ptr(), std::ptr::null());
                    _exit(1)
                }
            }
            let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
            let mut ends = [0; 2];
            assert_eq!(unsafe { pipe(ends.as_mut_ptr()) }, 0);
            let mut stack = vec![0_u8; 1 << 16];
            let top = unsafe { stack.as_mut_ptr().add(stack.len()) };
            let pid = unsafe { fork() };
            if pid == 0 {
                // SAFETY: the process has only this thread, and calls nothing that takes a lock or memory.
                unsafe {
                    let beside = CLONE_VM | CLONE_FS | CLONE_FILES | CLONE_SIGHAND | CLONE_THREAD | CLONE_SYSVSEM;
                    clone(starts, top.cast(), beside, ends[0] as *mut c_void);
                    // It waits here until this child ends.
                    if syscall(SYS_clone, CLONE_VFORK | SIGCHLD, 0, 0, 0, 0) == 0 {
                        prctl(PR_SET_PDEATHSIG, SIGKILL);
                        sleep(60);
                    }
                    _exit(0)
                }
            }
            let two = Self { pid, ends, _stack: stack, _alone };
            two.within("the first thread waits for its child", &|stat| {
                mem::threads(pid).count() == 2 && stat.contains(") D ")
            });
            two
        }

        fn within(&self, what: &str, is_so: &dyn Fn(&str) -> bool) {
            let begun = Instant::now();
            while !is_so(&std::fs::read_to_string(format!("/proc/{}/stat", self.pid)).unwrap_or_default()) {
                assert!(begun.elapsed() < Duration::from_secs(10), "{what}");
                std::thread::sleep(Duration::from_millis(1));
            }
        }

        /// The other thread starts its program. With that the kernel ends the first thread and gives its number to the other one,
        /// and says nothing of that to who traces the first one.
        pub fn starts(&self) {
            self.starts_now();
            self.within("the other thread starts its program", &|stat| stat.contains("(sleep)"));
        }
    }

    impl Two {
        /// The same, and nobody waits for it.
        pub fn starts_now(&self) {
            assert_eq!(unsafe { write(self.ends[1], c"x".as_ptr().cast(), 1) }, 1);
        }
    }

    impl Drop for Two {
        fn drop(&mut self) {
            unsafe {
                kill(self.pid, SIGKILL);
                waitpid(self.pid, std::ptr::null_mut(), __WALL);
                self.ends.iter().for_each(|end| assert_eq!(close(*end), 0));
            }
        }
    }

    #[test]
    fn nobody_waits_for_a_first_thread_that_went_without_a_word() {
        let two = Two::new();
        can_wake();
        let guard = Guard::new(crate::filter::build(RET_USER_NOTIF, &[]));
        let told = guard.tells(two.pid, SYS_bind as i32, 0).expect("the kernel lets it trace the thread");
        let (say, said) = channel();
        let waits = std::thread::spawn(move || say.send(told.gave()));
        assert_eq!(said.recv_timeout(Duration::from_millis(50)), Err(RecvTimeoutError::Timeout), "it is in its call");
        two.starts();
        let gave = said.recv_timeout(Duration::from_secs(5));
        drop(guard); // also lets go whoever still waits
        waits.join().unwrap().ok();
        assert_eq!(gave, Ok(None), "the thread is gone, and nobody can say what the kernel gave for its call");
    }
}
