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
//! Only one can trace a thread, so the guard is also the one that reads what the kernel gave for a call ([`Guard::tells`]), and that says
//! for certain that a thread which runs has left its call ([`Guard::leaves`]).

use crate::filter::{ARCH_X86_64, Filter, RET_USER_NOTIF};
use crate::mem;
use crate::world;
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
const OPENS: [(c_long, Option<usize>, usize); 4] =
    [(SYS_open, None, 0), (SYS_creat, None, 0), (SYS_openat, Some(0), 1), (SYS_openat2, Some(0), 1)];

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
    /// Say when the thread of this call is behind it, and let it go on at once. Says whether it will.
    Leave(world::Call, Sender<()>),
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
    /// Held by the one that makes it.
    makes: Mutex<()>,
}

fn lock<T>(what: &Mutex<T>) -> MutexGuard<'_, T> {
    what.lock().unwrap_or_else(|held| held.into_inner())
}

impl Guard {
    pub fn new(filter: Filter) -> Self {
        let shared = Shared { filter, taken: Mutex::default(), held: Mutex::default(), is_on: AtomicBool::new(false) };
        Self { shared: Arc::new(shared), running: OnceLock::new(), makes: Mutex::default() }
    }

    /// Whether anything was ever traced.
    pub fn is_on(&self) -> bool {
        self.shared.is_on.load(SeqCst)
    }

    /// The process of this thread is about to set such a handler. Comes back once each thread of it is traced, or with false
    /// where the kernel refuses that, as where another process traces it, or gives no thread for it.
    pub fn holds(&self, tid: i32) -> bool {
        let pid = mem::group(tid);
        lock(&self.shared.held).contains(&pid) || self.ask(|| Order::Hold(pid), None)
    }

    /// Another process is about to trace this one, and only one can. Says whether the guard did until now. With `waits` it
    /// comes back once each thread is let go. The thread that asks can not wait for itself.
    pub fn lets_go(&self, pid: i32, waits: bool) -> bool {
        self.running.get().is_some() && self.ask(|| Order::LetGo(mem::group(pid), waits), Some(WITHIN))
    }

    /// What the kernel will give for this call, in which the recorder holds the thread. Nothing where the kernel refuses to
    /// trace the thread, as where another process does, or gives no thread for it.
    ///
    /// The thread has a signal from here to its stop, or what the kernel takes for one. So the call has to be one that
    /// waits for nothing, and on a hasty kernel the answer has to come after [`crate::notify`]'s `hold_fast`.
    pub fn tells(&self, tid: i32, nr: i32, next: u64) -> Option<Told> {
        let ((say, gave), (lets, goes_on)) = (channel(), channel());
        let asked = Asked { call: (nr, next), gave: say, goes_on };
        let is_told = self.ask(|| Order::Tell(tid, asked), None);
        self.running.get().filter(|_| is_told).map(|running| Told { gave, _goes_on: lets, tid, by: running.tid })
    }

    /// Says once the thread of this call is behind it, or ends. The kernel stops a thread only there, however long it takes for the call.
    /// Nothing where it refuses to trace the thread, as for [`Guard::tells`], and where the thread sleeps. Then the kernel says itself where
    /// it is, and the stop could cut short what it waits for, such as the end of a long `write` into a pipe.
    pub fn leaves(&self, call: &world::Call) -> Option<Receiver<()>> {
        let (say, said) = channel();
        self.ask(|| Order::Leave(*call, say), Some(WITHIN)).then_some(said)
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

    /// Nothing where the system gives no more threads. The next one who asks tries again.
    fn running(&self) -> Option<&Running> {
        let _alone = lock(&self.makes);
        if self.running.get().is_none() {
            let ((orders, ordered), (say, said), shared) = (channel(), channel(), self.shared.clone());
            let serves = move || {
                let _ = say.send(gettid());
                Tracer::new(shared).serve(&ordered);
            };
            let thread = std::thread::Builder::new().spawn(serves).ok()?;
            let _ = self.running.set(Running { orders, tid: said.recv().unwrap_or(0), thread: Some(thread) });
        }
        self.running.get()
    }

    fn ask(&self, order: impl FnOnce() -> Order, within: Option<Duration>) -> bool {
        let Some(running) = self.running() else { return false };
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
    /// Who waits until a thread is behind its call.
    left: HashMap<i32, Vec<Sender<()>>>,
}

impl Tracer {
    fn new(shared: Arc<Shared>) -> Self {
        Self { shared, leaving: HashSet::new(), awaited: Vec::new(), asked: HashMap::new(), left: HashMap::new() }
    }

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
                // One that is let go at its next stop is not held, and nothing that it starts until then is.
                let is_leaving = self.left.keys().any(|tid| mem::group(*tid) == pid);
                let is_held = !is_leaving && seize(pid);
                if is_held {
                    lock(&self.shared.held).insert(pid);
                    // One that was traced for its call alone stays so.
                    for tid in mem::threads(pid).into_iter().flatten().filter(|tid| self.asked.contains_key(tid)) {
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
            Order::Leave(call, left) => {
                let (tid, runs) = (call.tid, mem::is_in_call(&call).is_none());
                let is_held = runs && is_own(tid);
                // Nothing that it starts is traced. But with a new program it can get the number of another thread, and is let go then too.
                let options = c_ulong::from(PTRACE_O_TRACEEXEC as u32);
                let is_traced = is_held || runs && unsafe { ptrace(PTRACE_SEIZE, tid, 0, options) } == 0;
                if is_traced {
                    unsafe { ptrace(PTRACE_INTERRUPT, tid, 0, 0) };
                    self.left.entry(tid).or_default().push(left);
                    if !is_held {
                        self.leaving.insert(tid);
                    }
                }
                let _ = say.send(is_traced);
            }
            Order::LetGo(pid, waits) => {
                lock(&self.shared.held).remove(&pid);
                let own: HashSet<i32> = mem::threads(pid).into_iter().flatten().filter(|tid| is_own(*tid)).collect();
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
        // Each stop is behind the call in which the thread was, and its end is so too.
        let was_asked = self.is_behind(tid);
        if !WIFSTOPPED(status) {
            mem::heard(tid, status);
            lock(&self.shared.held).remove(&tid);
            lock(&self.shared.taken).remove(&tid);
            self.asked.remove(&tid);
            return self.left(tid);
        }
        if let Some(asked) = self.asked.remove(&tid) {
            let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
            let is_read = unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } == 0;
            if is_read && (regs.orig_rax as i32, regs.rip) == asked.call {
                let _ = asked.gave.send(regs.rax.cast_signed());
                let _ = asked.goes_on.recv(); // comes back once nobody has the other end
            }
        }
        let (signal, event) = (WSTOPSIG(status), status >> 16);
        let mut deliver = 0;
        if event == 0 {
            deliver = signal;
            spare(tid, signal, |regs| self.is_lost(tid, regs));
        } else if was_asked {
            waits_again(tid);
        }
        let is_stop = event == EVENT_STOP && [SIGSTOP, SIGTSTP, SIGTTIN, SIGTTOU].contains(&signal);
        let how = if event == EVENT_EXEC {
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
        if how == PTRACE_DETACH {
            self.left(tid);
        }
    }

    /// Tells those who wait for it that this thread is behind its call. Says whether anybody did.
    fn is_behind(&mut self, tid: i32) -> bool {
        let left = self.left.remove(&tid);
        for left in left.iter().flatten() {
            let _ = left.send(());
        }
        left.is_some()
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
    fn is_lost(&self, tid: i32, regs: &user_regs_struct) -> bool {
        let args = [regs.rdi, regs.rsi, regs.rdx, regs.r10, regs.r8, regs.r9];
        let nr = regs.orig_rax as c_long;
        if self.shared.filter.answer(nr as u32, ARCH_X86_64, args) != RET_USER_NOTIF {
            return false;
        }
        if lock(&self.shared.taken).get(&tid) != Some(&(nr as i32, args, regs.rip)) {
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
/// kernel makes that call again. `is_lost` says that of a call that ended before it began.
pub fn spare(tid: i32, signal: c_int, is_lost: impl Fn(&user_regs_struct) -> bool) {
    let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
    if unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } != 0 || (regs.orig_rax as i64) < 0 {
        return;
    }
    let is_again = match -(regs.rax as i64) {
        ERESTARTSYS => is_lost(&regs),
        // The kernel wakes a traced thread also for a signal that its process ignores, as for the end of a child, and else
        // never. Some waits do not begin again then, such as `epoll_wait`.
        said if said == i64::from(EINTR) => is_ignored(tid, signal),
        _ => false,
    };
    if is_again {
        regs.rax = -i64::from(ERESTARTNOINTR) as u64;
        unsafe { ptrace(PTRACE_SETREGS, tid, 0, &raw const regs) };
    }
}

/// This traced thread was stopped and has no signal. It can have begun to wait by then, and some waits end for good with each stop, such as
/// `epoll_wait`. So the kernel makes that call again, unless a signal comes for which the process has a handler.
pub fn waits_again(tid: i32) {
    let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
    let is_read = unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } == 0;
    if is_read && (regs.orig_rax as i64) >= 0 && regs.rax as i64 == -i64::from(EINTR) && has_no_handler_to_run(tid) {
        regs.rax = -i64::from(ERESTARTNOINTR) as u64;
        unsafe { ptrace(PTRACE_SETREGS, tid, 0, &raw const regs) };
    }
}

/// Whether no signal waits for this thread for which its process has a handler.
fn has_no_handler_to_run(tid: i32) -> bool {
    let Ok(said) = mem::text_of(format!("/proc/{tid}/status")) else { return false };
    let set = |key: &str| mem::set_in(&said, key).unwrap_or(0);
    (set("SigPnd") | set("ShdPnd")) & !set("SigBlk") & set("SigCgt") == 0
}

/// Whether what is at a path can let somebody wait who opens it.
fn can_wait(path: &[u8]) -> bool {
    let there = crate::answer::stat(path, true);
    there.is_ok_and(|there| ![S_IFREG, S_IFDIR].contains(&(there.st_mode & S_IFMT)))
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

/// Traces every thread of a process, also those that it makes meanwhile. Says no where nobody can tell which it has.
fn seize(pid: i32) -> bool {
    loop {
        let mut is_new = false;
        let Some(all) = mem::threads(pid) else { return false };
        for tid in all {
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

/// Whether the process ignores this signal, and no other one waits that it has a handler for.
fn is_ignored(tid: i32, signal: c_int) -> bool {
    let Ok(said) = mem::text_of(format!("/proc/{tid}/status")) else { return false };
    let set = |key: &str| mem::set_in(&said, key).unwrap_or(0);
    let bit = 1u64 << (signal - 1);
    let is_none = [SIGCHLD, SIGCONT, SIGURG, SIGWINCH].contains(&signal) || set("SigIgn") & bit != 0;
    set("SigCgt") & bit == 0 && is_none && has_no_handler_to_run(tid)
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use std::sync::atomic::AtomicI32;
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
                mem::threads(pid).is_some_and(|all| all.len() == 2) && stat.contains(") D ")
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
        let guard = Guard::new(crate::filter::build(RET_USER_NOTIF, &[], false));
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

    /// What a process that runs and waits in turn says of itself, in memory that it shares with the test.
    #[derive(Default)]
    struct Said {
        /// Its waits that ended with `EINTR`.
        cut_short: AtomicI32,
        turns: AtomicI32,
    }

    /// The thread of no other process can be stopped so often for a call that it left, and none of its waits ends by that.
    #[test]
    fn a_stop_behind_a_call_ends_no_wait_that_the_thread_began_since() {
        can_wake();
        let memory = unsafe {
            let (may, how) = (PROT_READ | PROT_WRITE, MAP_SHARED | MAP_ANONYMOUS);
            mmap(std::ptr::null_mut(), size_of::<Said>(), may, how, -1, 0)
        };
        assert_ne!(memory, MAP_FAILED);
        // SAFETY: new memory is all zero, and nobody takes it away before the end.
        let said: &Said = unsafe { &*memory.cast() };
        let alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let pid = unsafe { fork() };
        if pid == 0 {
            // SAFETY: the process has only this thread, and calls nothing that takes a lock or memory.
            unsafe {
                prctl(PR_SET_PDEATHSIG, SIGKILL);
                let waits = epoll_create1(0);
                loop {
                    for _ in 0..20_000 {
                        std::hint::spin_loop();
                    }
                    let mut event = epoll_event { events: 0, u64: 0 };
                    if epoll_wait(waits, &raw mut event, 1, 1) < 0 {
                        said.cut_short.fetch_add(1, SeqCst);
                    }
                    said.turns.fetch_add(1, SeqCst);
                }
            }
        }
        drop(alone);
        let guard = Guard::new(crate::filter::build(RET_USER_NOTIF, &[], false));
        let call = world::Call { tid: pid, nr: SYS_open as i32, arch: ARCH_X86_64, args: [0; 6] };
        let (began, mut stops, mut is_silent) = (Instant::now(), 0, false);
        while stops < 2000 && !is_silent && began.elapsed() < Duration::from_secs(20) {
            if let Some(left) = guard.leaves(&call) {
                is_silent = left.recv_timeout(Duration::from_secs(5)).is_err();
                stops += 1;
            }
        }
        let turns = said.turns.load(SeqCst);
        while said.turns.load(SeqCst) == turns && began.elapsed() < Duration::from_secs(40) {
            std::thread::sleep(Duration::from_millis(1));
        }
        let (goes_on, cut_short) = (said.turns.load(SeqCst) > turns, said.cut_short.load(SeqCst));
        let tracer = mem::status(pid, "TracerPid");
        unsafe {
            kill(pid, SIGKILL);
            waitpid(pid, std::ptr::null_mut(), __WALL);
            munmap(memory, size_of::<Said>());
        }
        assert!(!is_silent, "it runs outside of its call, and nobody says so");
        assert!(stops > 100, "UNKNOWN: it was stopped only {stops} times");
        assert!(goes_on, "it does not go on");
        assert_eq!(tracer, Some(0), "it is let go");
        assert_eq!(cut_short, 0, "of {stops} stops so many ended a wait");
    }

    /// The kernel says itself that it is in another call. A stop could cut short what it waits for.
    #[test]
    fn a_thread_that_sleeps_is_not_stopped() {
        let two = Two::new();
        can_wake();
        let guard = Guard::new(crate::filter::build(RET_USER_NOTIF, &[], false));
        let call = world::Call { tid: two.pid, nr: SYS_open as i32, arch: ARCH_X86_64, args: [0; 6] };
        assert!(guard.leaves(&call).is_none());
        assert_eq!(mem::status(two.pid, "TracerPid"), Some(0));
    }

    /// One that is let go at its next stop is not held, and would get a signal in the middle of a call.
    #[test]
    fn a_process_is_not_held_while_a_thread_of_it_is_about_to_be_let_go() {
        let two = Two::new();
        let filter = crate::filter::build(RET_USER_NOTIF, &[], false);
        let shared = Shared { filter, taken: Mutex::default(), held: Mutex::default(), is_on: AtomicBool::new(false) };
        let holds = || {
            let mut tracer = Tracer::new(Arc::new(shared));
            let holds = |tracer: &mut Tracer| {
                let (say, said) = channel();
                tracer.obey(Order::Hold(two.pid), say);
                said.recv().unwrap()
            };
            tracer.left.insert(two.pid, Vec::new());
            let while_it_leaves = holds(&mut tracer);
            tracer.left.clear();
            (while_it_leaves, holds(&mut tracer))
        };
        // With that thread all that it traces goes on.
        let held = std::thread::scope(|threads| threads.spawn(holds).join().unwrap());
        assert_eq!(held, (false, true));
    }
}
