//! Watches through seccomp user notification: the kernel holds each stopped call, the recorder reads what it asks for and
//! tells the kernel to go on. Nothing traces the work, so the work can trace.

use crate::child::{self, Keeper};
use crate::mem;
use crate::world::{Call, World};
use libc::*;
use std::collections::BTreeMap;
use std::os::fd::AsRawFd;
use std::sync::atomic::{AtomicBool, AtomicI32, AtomicU64, Ordering::*};
use std::sync::{Arc, Mutex};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

const GET_NOTIF_SIZES: c_ulong = 3;
const RECV: c_ulong = 0xc050_2100;
const SEND: c_ulong = 0xc018_2101;
const SET_FLAGS: c_ulong = 0x4008_2104;
const SYNC_WAKE_UP: c_ulong = 1;
const CONTINUE: u32 = 1;
/// How long a process of the work may still take to end once the first one ended.
const LINGER: Duration = Duration::from_millis(500);
/// How long the state of another thread may stay unclear before a call counts as lost. Nothing is known to reach it: a thread
/// that got a call says so with its next instruction, however long the machine keeps it from its processor.
const PATIENCE: Duration = Duration::from_secs(10);

#[repr(C)]
#[derive(Clone, Copy)]
struct Notif {
    id: u64,
    pid: u32,
    flags: u32,
    nr: i32,
    arch: u32,
    ip: u64,
    args: [u64; 6],
}

#[repr(C)]
struct Answer {
    id: u64,
    val: i64,
    error: i32,
    flags: u32,
}

/// Whether this kernel can hold a call for somebody else. gVisor can not.
pub fn works() -> bool {
    let mut sizes = [0u16; 3];
    let asked = unsafe { syscall(SYS_seccomp, GET_NOTIF_SIZES, 0, sizes.as_mut_ptr()) };
    asked == 0 && usize::from(sizes[0]) == size_of::<Notif>() && usize::from(sizes[1]) == size_of::<Answer>()
}

/// The numbers of the calls that the kernel held for one listener. It counts on with each, also with one that a signal ended
/// before the recorder took it, so a number that never comes is such a call. The error of the next take does not tell it: since
/// Linux 6.11 the same error comes when every process has ended.
///
/// The kernel gives them in their order since Linux 5.19. With an older one a call can look lost that is not. The last number is
/// that of a call of the recorder's own ([`Keeper::end`]).
#[derive(Default)]
struct Numbers {
    next: Option<u64>,
    /// Those that a later one overtook, and since when: another thread has it and did not say so yet, or it is lost.
    missing: BTreeMap<u64, Instant>,
}

impl Numbers {
    fn comes(&mut self, id: u64) {
        let next = self.next.unwrap_or(id);
        if id < next {
            self.missing.remove(&id);
            return;
        }
        self.missing.extend((next..id).map(|other| (other, Instant::now())));
        self.next = Some(id + 1);
    }
}

/// A thread that serves the stops, as the others see it.
#[derive(Default)]
struct Server {
    tid: AtomicI32,
    /// Whether it asks the kernel for a call and has not said yet that it got one.
    asks: AtomicBool,
    /// The last call that it got.
    has: AtomicU64,
}

impl Server {
    /// Whether it can have a call of which it has not said anything. The numbers have to be locked, so that it can say nothing
    /// meanwhile. The kernel gives it a call only after its sleep, and it says so before it can sleep again.
    fn can_have(&self, id: u64) -> bool {
        if !self.asks.load(SeqCst) {
            return self.has.load(SeqCst) == id;
        }
        let sleeps = mem::sleeps(self.tid.load(SeqCst));
        !(sleeps && self.asks.load(SeqCst))
    }
}

/// Holds a call until it is known of each call before it that a thread has it, or that it is lost. So the mark that ends a unit
/// never overtakes the news that the unit lost a call.
fn settle(all: &Mutex<Numbers>, id: u64, world: &World, servers: &[Server]) {
    let mut numbers = all.lock().unwrap();
    numbers.comes(id);
    while let Some((other, since)) = numbers.missing.first_key_value().map(|(other, since)| (*other, *since))
        && other < id
    {
        let matters = world.can_lose();
        if matters && since.elapsed() < PATIENCE && servers.iter().any(|one| one.can_have(other)) {
            drop(numbers);
            std::thread::sleep(Duration::from_micros(50));
            numbers = all.lock().unwrap();
            continue;
        }
        numbers.missing.remove(&other);
        if matters {
            world.lost(); // the other threads wait at the lock
        }
    }
}

/// Whether no thread has the filter any more, or none has it within this time.
fn is_over(listener: i32, within: Duration) -> bool {
    let mut poll = pollfd { fd: listener, events: 0, revents: 0 };
    unsafe { libc::poll(&raw mut poll, 1, within.as_millis() as c_int) == 1 && poll.revents & POLLHUP != 0 }
}

/// The threads that serve the stops of one process and of all that it starts.
pub struct Watching {
    pub keeper: Keeper,
    done: Arc<AtomicBool>,
    threads: Vec<(i32, JoinHandle<()>)>,
}

/// The signal that gets a thread of the recorder out of its wait. It does nothing else.
fn wake() -> c_int {
    SIGRTMIN() + 11
}

extern "C" fn nothing(_: c_int) {}

/// Serves the stops of a filter. With `hand_over`, a stopped thread gives its processor to the one that serves it, and gets it
/// back (Linux 6.6). An older kernel refuses that, and the stops only cost more.
pub fn watch(keeper: Keeper, world: &Arc<World>, threads: usize, hand_over: bool) -> Watching {
    let (listener, own) = (keeper.listener.as_raw_fd(), keeper.tid);
    if hand_over {
        unsafe { ioctl(listener, SET_FLAGS as _, SYNC_WAKE_UP) };
    }
    unsafe {
        let mut action: sigaction = std::mem::zeroed();
        action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
        sigaction(wake(), &raw const action, std::ptr::null_mut());
    }
    let done = Arc::new(AtomicBool::new(false));
    let numbers = Arc::new(Mutex::new(Numbers::default()));
    let servers: Arc<[Server]> = (0..threads.max(1)).map(|_| Server::default()).collect();
    let one = |which: usize| {
        let (world, done, numbers, servers) = (world.clone(), done.clone(), numbers.clone(), servers.clone());
        let (say, said) = std::sync::mpsc::channel();
        let thread = std::thread::spawn(move || {
            let tid = unsafe { gettid() };
            servers[which].tid.store(tid, SeqCst);
            let _ = say.send(tid);
            serve(listener, own, &world, &numbers, &servers, which, &done);
        });
        (said.recv().unwrap_or(0), thread)
    };
    Watching { keeper, threads: (0..servers.len()).map(one).collect(), done }
}

/// Serves the stops until it is told to end. A call of the thread `own` is the recorder's, and only its number counts.
fn serve(
    listener: i32,
    own: i32,
    world: &World,
    numbers: &Mutex<Numbers>,
    servers: &[Server],
    which: usize,
    done: &AtomicBool,
) {
    let me = &servers[which];
    while !done.load(Relaxed) {
        let mut call: Notif = unsafe { std::mem::zeroed() };
        me.asks.store(true, SeqCst);
        let got = unsafe { ioctl(listener, RECV as _, &raw mut call) } == 0;
        if got {
            me.has.store(call.id, SeqCst);
        }
        me.asks.store(false, SeqCst);
        if !got {
            // EINTR: the end, or nothing. ENOENT: a signal ended the call, which its number tells, or nobody is left.
            if std::io::Error::last_os_error().raw_os_error() == Some(ENOENT) && is_over(listener, Duration::ZERO) {
                return;
            }
            continue;
        }
        settle(numbers, call.id, world, servers);
        let tid = call.pid.cast_signed();
        if tid != own {
            world.take(&Call { tid, nr: call.nr, arch: call.arch, args: call.args });
        }
        let answer = Answer { id: call.id, val: 0, error: 0, flags: CONTINUE };
        // ENOENT here: the caller died in the meantime, so its call never ran.
        unsafe { ioctl(listener, SEND as _, &raw const answer) };
    }
}

impl Watching {
    /// Waits for the first process, and until it is known of each call of the work whether it was lost. Gives how the process
    /// ended, and whether another one lives on.
    pub fn wait(&mut self, pid: i32) -> (i32, bool) {
        let mut status = 0;
        while unsafe { waitpid(pid, &raw mut status, 0) } < 0
            && std::io::Error::last_os_error().raw_os_error() == Some(EINTR)
        {}
        let by = Instant::now() + LINGER;
        loop {
            mem::bury();
            if !mem::is_work_left() || Instant::now() > by {
                break;
            }
            std::thread::sleep(Duration::from_micros(200));
        }
        self.keeper.end(true);
        // The kernel lets go of the filter a moment after a thread has ended. One that nobody buried still has it.
        let lives_on = !is_over(self.keeper.listener.as_raw_fd(), Duration::from_millis(100));
        (child::code(status), lives_on)
    }
}

/// Ends the threads. A process that still has the filter gets an error at its next stop.
impl Drop for Watching {
    fn drop(&mut self) {
        self.keeper.end(false);
        self.done.store(true, SeqCst);
        while !self.threads.iter().all(|(_, thread)| thread.is_finished()) {
            for (tid, _) in &self.threads {
                unsafe { syscall(SYS_tgkill, getpid(), *tid, wake()) };
            }
            std::thread::sleep(Duration::from_micros(200));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_number_that_never_comes_is_missing_and_one_that_comes_late_is_not() {
        let mut numbers = Numbers::default();
        for id in [70, 71, 74, 72, 75] {
            numbers.comes(id);
        }
        assert_eq!(numbers.missing.keys().copied().collect::<Vec<_>>(), [73]);
    }

    #[test]
    fn only_a_thread_that_sleeps_in_its_question_or_has_said_what_it_got_can_have_no_other_call() {
        let (server, end) = (Arc::new(Server::default()), Arc::new(AtomicU64::new(0)));
        let thread = std::thread::spawn({
            let (server, end) = (server.clone(), end.clone());
            move || {
                server.tid.store(unsafe { gettid() }, SeqCst);
                // It is at work, as one that has just got a call and did not say so.
                while end.load(SeqCst) == 0 {
                    std::hint::spin_loop();
                }
                // It sleeps, as one that waits for a call.
                while end.load(SeqCst) == 1 {
                    std::thread::sleep(Duration::from_secs(1));
                }
            }
        });
        while server.tid.load(SeqCst) == 0 {
            std::thread::yield_now();
        }
        server.asks.store(true, SeqCst);
        assert!((0..100).all(|_| server.can_have(7)), "a thread at work");
        end.store(1, SeqCst);
        let by = Instant::now() + Duration::from_secs(10);
        while server.can_have(7) {
            assert!(Instant::now() < by, "it sleeps, and still can have it");
            std::thread::yield_now();
        }
        server.asks.store(false, SeqCst);
        server.has.store(7, SeqCst);
        assert!(server.can_have(7) && !server.can_have(6), "one that says what it got");
        end.store(2, SeqCst);
        thread.join().unwrap();
    }
}
