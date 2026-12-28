//! Watches through seccomp user notification: the kernel holds each stopped call, the recorder reads what it asks for and
//! tells the kernel to go on. Nothing traces the work, so the work can trace.

use crate::child::{self, Keeper};
use crate::mem;
use crate::world::{Call, World};
use libc::*;
use std::collections::{BTreeMap, VecDeque};
use std::os::fd::AsRawFd;
use std::sync::atomic::{AtomicBool, AtomicI32, AtomicU64, Ordering::*};
use std::sync::{Arc, Condvar, Mutex};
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

/// How many threads take the next call when there is little to do, so that one is there while the other one answers.
const STAY: usize = 2;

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

/// Holds a call until it is known of each call before it that somebody took it, or that it is lost. So the mark that ends a unit
/// never overtakes the news that the unit lost a call.
fn settle(all: &Mutex<Numbers>, id: u64, world: &World, servers: &[Server]) {
    let mut numbers = all.lock().unwrap();
    let mut lost = 0;
    // While the other threads wait at the lock.
    let name = |lost: &mut u64| match std::mem::take(lost) {
        0 => {}
        times => world.lost(times),
    };
    while let Some((other, since)) = numbers.missing.first_key_value().map(|(other, since)| (*other, *since))
        && other < id
    {
        let matters = world.can_lose();
        if matters && since.elapsed() < PATIENCE && servers.iter().any(|one| one.can_have(other)) {
            name(&mut lost);
            drop(numbers);
            std::thread::sleep(Duration::from_micros(50));
            numbers = all.lock().unwrap();
            continue;
        }
        numbers.missing.remove(&other);
        lost += u64::from(matters);
    }
    name(&mut lost);
}

/// Whether no thread has the filter any more, or none has it within this time.
fn is_over(listener: i32, within: Duration) -> bool {
    let mut poll = pollfd { fd: listener, events: 0, revents: 0 };
    unsafe { libc::poll(&raw mut poll, 1, within.as_millis() as c_int) == 1 && poll.revents & POLLHUP != 0 }
}

/// The threads that serve the stops of one process and of all that it starts.
///
/// One of them always takes the next call at once. Where all others are at work and there may be no more threads, it leaves the
/// call to the first one that is done. For any signal ends a call that nobody has taken, and the kernel makes it again. Go sends
/// itself one every 10 ms, so with calls that waited longer than that, the queue only grew. One that was taken waits until it is
/// answered.
pub struct Watching {
    pub keeper: Keeper,
    all: Arc<Servers>,
}

struct Servers {
    listener: i32,
    /// The thread whose calls are the recorder's own.
    own: i32,
    world: Arc<World>,
    numbers: Mutex<Numbers>,
    /// As many as there may be.
    each: Vec<Server>,
    team: Mutex<Team>,
    is_called: Condvar,
    done: AtomicBool,
}

/// What the threads do.
#[derive(Default)]
struct Team {
    threads: Vec<JoinHandle<()>>,
    /// How many take the next call, how many answer one, and how many sleep.
    takes: usize,
    answers: usize,
    sleeps: usize,
    /// How many of those that sleep were called. They count as ones that take the next call already.
    called: usize,
    /// The calls that were taken and that nobody answers yet.
    left: VecDeque<Notif>,
}

/// The signal that gets a thread of the recorder out of its wait. It does nothing else.
fn wake() -> c_int {
    SIGRTMIN() + 11
}

extern "C" fn nothing(_: c_int) {}

/// Serves the stops of a filter, with at most so many threads. With `hand_over`, a stopped thread gives its processor to the one
/// that serves it, and gets it back (Linux 6.6). An older kernel refuses that, and the stops only cost more.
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
    let all = Arc::new(Servers {
        listener,
        own,
        world: world.clone(),
        numbers: Mutex::default(),
        each: (0..threads.max(1)).map(|_| Server::default()).collect(),
        team: Mutex::default(),
        is_called: Condvar::new(),
        done: AtomicBool::new(false),
    });
    for _ in 0..STAY {
        all.call(&mut all.team.lock().unwrap());
    }
    Watching { keeper, all }
}

impl Servers {
    /// Gets one more thread to take the next call. Says whether there is one.
    fn call(self: &Arc<Self>, team: &mut Team) -> bool {
        let which = team.threads.len();
        if team.sleeps > team.called {
            team.called += 1;
            self.is_called.notify_one();
        } else if which < self.each.len() && !self.done.load(SeqCst) {
            let all = self.clone();
            team.threads.push(std::thread::spawn(move || all.serve(which)));
        } else {
            return false;
        }
        team.takes += 1;
        true
    }

    /// This thread took a call. Gives it back where this thread is the one to answer it.
    fn took(self: &Arc<Self>, call: Notif) -> Option<Notif> {
        let mut team = self.team.lock().unwrap();
        team.takes -= 1;
        if team.takes == 0 && !self.call(&mut team) && team.answers > 0 {
            team.left.push_back(call);
            team.takes += 1;
            return None;
        }
        team.answers += 1;
        Some(call)
    }

    /// This thread has answered a call. Gives the next one that is left, or comes back when this thread is to take one.
    fn answered(&self) -> Option<Notif> {
        let mut team = self.team.lock().unwrap();
        if let Some(call) = team.left.pop_front() {
            return Some(call);
        }
        team.answers -= 1;
        if team.takes < STAY {
            team.takes += 1;
            return None;
        }
        team.sleeps += 1;
        while team.called == 0 && !self.done.load(SeqCst) {
            team = self.is_called.wait(team).unwrap();
        }
        team.sleeps -= 1;
        team.called = team.called.saturating_sub(1);
        None
    }

    /// Serves the stops until it is told to end.
    fn serve(self: &Arc<Self>, which: usize) {
        let me = &self.each[which];
        me.tid.store(unsafe { gettid() }, SeqCst);
        while !self.done.load(SeqCst) {
            let mut call: Notif = unsafe { std::mem::zeroed() };
            me.asks.store(true, SeqCst);
            let got = unsafe { ioctl(self.listener, RECV as _, &raw mut call) } == 0;
            if got {
                me.has.store(call.id, SeqCst);
            }
            me.asks.store(false, SeqCst);
            if !got {
                // EINTR: the end, or nothing. ENOENT: a signal ended the call, which its number tells, or nobody is left.
                if std::io::Error::last_os_error().raw_os_error() == Some(ENOENT)
                    && is_over(self.listener, Duration::ZERO)
                {
                    return;
                }
                continue;
            }
            self.numbers.lock().unwrap().comes(call.id);
            let mut next = self.took(call);
            while let Some(call) = next {
                self.answer(&call);
                next = self.answered();
            }
        }
    }

    /// Answers a call. One of the thread `own` is the recorder's, and only its number counts.
    fn answer(&self, call: &Notif) {
        settle(&self.numbers, call.id, &self.world, &self.each);
        let tid = call.pid.cast_signed();
        if tid != self.own {
            self.world.take(&Call { tid, nr: call.nr, arch: call.arch, args: call.args });
        }
        let answer = Answer { id: call.id, val: 0, error: 0, flags: CONTINUE };
        // ENOENT here: the caller died in the meantime, so its call never ran.
        unsafe { ioctl(self.listener, SEND as _, &raw const answer) };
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
        // With the lock, so that no thread is made after this, and none misses it before it sleeps.
        let mut team = self.all.team.lock().unwrap();
        self.all.done.store(true, SeqCst);
        self.all.is_called.notify_all();
        let threads = std::mem::take(&mut team.threads);
        drop(team);
        while !threads.iter().all(JoinHandle::is_finished) {
            for (thread, one) in threads.iter().zip(&self.all.each) {
                let tid = one.tid.load(SeqCst);
                if tid != 0 && !thread.is_finished() {
                    unsafe { syscall(SYS_tgkill, getpid(), tid, wake()) };
                }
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

    /// Else a signal ends a call that nobody has taken, the kernel makes it again, and the queue only grows.
    #[test]
    fn a_call_is_taken_also_while_many_others_wait_for_their_answer() {
        if !works() {
            return println!("not tried: this kernel holds no call for somebody else");
        }
        let dir = std::env::temp_dir().join(format!("many-at-once-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let gate = dir.join("gate");
        let name = std::ffi::CString::new(gate.as_os_str().as_encoded_bytes()).unwrap();
        assert_eq!(unsafe { mkfifo(name.as_ptr(), 0o600) }, 0);
        const MANY: usize = 6;
        let threads = 3; // fewer than there are calls
        let line = format!("for i in $(seq {MANY}); do {{ : > at$i; read x; test -e /none/$i; }} < gate & done; wait");
        let command = ["/bin/sh", "-c", &line].map(std::ffi::OsString::from);
        let settings =
            crate::Settings { root: dir.clone(), way: crate::Way::Notify, threads, ..crate::Settings::default() };
        let mut watched = crate::start(&command, &dir, &[], &settings, false).unwrap();
        let opened = std::fs::File::options().write(true).open(&gate).unwrap();
        let by = Instant::now() + Duration::from_secs(20);
        let until = |what: &str, is_so: &dyn Fn() -> bool| {
            while !is_so() {
                assert!(Instant::now() < by, "{what}");
                std::thread::sleep(Duration::from_millis(1));
            }
        };
        until("all are there", &|| (1..=MANY).all(|at| dir.join(format!("at{at}")).exists()));
        let all = watched.watching.as_ref().unwrap().all.clone();
        // Nobody gets an answer as long as this is held.
        let held = watched.world.holds_back();
        drop(opened);
        until("each call is taken, and one more thread waits for the next", &|| {
            let team = all.team.lock().unwrap();
            team.takes > 0 && team.answers + team.left.len() == MANY
        });
        drop(held);
        assert_eq!(watched.wait().unwrap(), 0);
        std::fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn calls_that_were_lost_together_are_all_counted() {
        if !works() {
            return println!("not tried: this kernel holds no call for somebody else");
        }
        let dir = std::env::temp_dir().join(format!("lost-together-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let gate = dir.join("gate");
        let name = std::ffi::CString::new(gate.as_os_str().as_encoded_bytes()).unwrap();
        assert_eq!(unsafe { mkfifo(name.as_ptr(), 0o600) }, 0);
        // The shell gets a handler after which the kernel does not make a call again.
        let command = ["/bin/sh", "-c", "trap : USR1; read x < gate; test -e /none"].map(std::ffi::OsString::from);
        let settings = crate::Settings { root: dir.clone(), way: crate::Way::Notify, ..crate::Settings::default() };
        let mut watched = crate::start(&command, &dir, &[], &settings, false).unwrap();
        let opened = std::fs::File::options().write(true).open(&gate).unwrap();
        // As if the last three calls had never come.
        let all = watched.watching.as_ref().unwrap().all.clone();
        all.numbers.lock().unwrap().next.as_mut().map(|next| *next -= 3).unwrap();
        drop(opened);
        watched.wait().unwrap();
        let gaps = watched.seen("all", &[], &[], &[]).gaps;
        let lost: Vec<&String> = gaps.iter().filter(|gap| gap.starts_with("signal: ")).collect();
        assert!(matches!(&lost[..], [gap] if gap.ends_with(" (3 times)")), "{gaps:?}");
        std::fs::remove_dir_all(dir).unwrap();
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
