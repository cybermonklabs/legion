//! Watches through seccomp user notification: the kernel holds each stopped call, the recorder reads what it asks for and
//! tells the kernel to go on. Nothing traces the work for that, so the work can trace.

use crate::child::{self, Keeper};
use crate::guard::{self, ERESTARTNOINTR, Guard, Told, wake};
use crate::mem;
use crate::world::{Call, World};
use libc::*;
use std::io::Error;
use std::os::fd::{AsRawFd, OwnedFd};
use std::sync::atomic::{AtomicBool, AtomicI32, AtomicU32, AtomicUsize, Ordering::*};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, OnceLock, PoisonError};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

const GET_NOTIF_SIZES: c_ulong = 3;
const RECV: c_ulong = 0xc050_2100;
const SEND: c_ulong = 0xc018_2101;
const ADD_FD: c_ulong = 0x4018_2103;
const SET_FLAGS: c_ulong = 0x4008_2104;
const SYNC_WAKE_UP: c_ulong = 1;
const CONTINUE: u32 = 1;
/// The descriptor has to get the number that was asked for.
const SET_FD: u32 = 1;
/// How long a process of the work may still take to end once the first one ended.
const LINGER: Duration = Duration::from_millis(500);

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

/// A descriptor that the thread is to get whose call is held.
#[repr(C)]
struct AddFd {
    id: u64,
    flags: u32,
    from: u32,
    to: u32,
    to_flags: u32,
}

/// Whether this kernel can hold a call for somebody else, as the recorder needs it: with a wait that only a fatal
/// signal ends (Linux 5.19). gVisor can not.
pub fn works() -> bool {
    let mut sizes = [0u16; 3];
    let asked = unsafe { syscall(SYS_seccomp, GET_NOTIF_SIZES, 0, sizes.as_mut_ptr()) };
    asked == 0
        && usize::from(sizes[0]) == size_of::<Notif>()
        && usize::from(sizes[1]) == size_of::<Answer>()
        && child::can_listen()
}

/// What the threads that serve wait for. None in it where the work did not start.
type Begin = Arc<OnceLock<Option<Shared>>>;

/// The threads that serve the stops of one process and of all that it starts.
pub struct Watching {
    pub keeper: Keeper,
    shared: Begin,
    threads: Arc<Threads>,
}

/// One of them at a time waits for the next call, and the others sleep: the kernel wakes all that wait there for each call, and with 16
/// of them it did little else. Whoever gets a call wakes the next one before it serves that, since a look can take until another call of
/// the work is made. Where all serve another one comes, so work that asks one call at a time has [`FIRST`] of them.
struct Threads {
    /// Each with its number, once it runs.
    all: Mutex<Vec<(Arc<AtomicI32>, JoinHandle<()>)>>,
    turn: Mutex<Turn>,
    is_free: Condvar,
    most: AtomicUsize,
}

#[derive(Default)]
struct Turn {
    /// Somebody waits for the next call.
    is_taken: bool,
    /// How many sleep until they are to do that.
    asleep: usize,
    is_over: bool,
}

const FIRST: usize = 2;

impl Threads {
    fn turn(&self) -> MutexGuard<'_, Turn> {
        self.turn.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// This thread is the next one that waits for a call. Not where the watch is over.
    fn takes_turn(&self) -> bool {
        let mut turn = self.turn();
        turn.asleep += 1;
        turn = self
            .is_free
            .wait_while(turn, |turn| turn.is_taken && !turn.is_over)
            .unwrap_or_else(PoisonError::into_inner);
        turn.asleep -= 1;
        turn.is_taken = true;
        !turn.is_over
    }

    /// It does not wait any more.
    fn gives_turn(&self) {
        let mut turn = self.turn();
        turn.is_taken = false;
        let has_next = turn.asleep > 0;
        drop(turn);
        if has_next {
            self.is_free.notify_one();
        }
    }

    /// Nobody waits any more, and nobody comes.
    fn ends(&self) {
        self.turn().is_over = true;
        self.is_free.notify_all();
    }

    /// Adds one where so many that serve a call are all. Where the system gives no more threads, that is an error, and those that are
    /// there go on.
    fn add(self: &Arc<Self>, begin: &Begin, served: usize) -> std::io::Result<()> {
        // One is added at a time.
        let Ok(mut all) = self.all.try_lock() else { return Ok(()) };
        if served < all.len() {
            return Ok(());
        }
        if all.len() == FIRST && self.most.load(Relaxed) > FIRST {
            // What this process may use of them, by its cgroup too. That takes some looks, so only who needs it asks.
            let processors = std::thread::available_parallelism().map_or(1, usize::from);
            self.most.fetch_min(processors.max(FIRST), Relaxed);
        }
        if all.len() >= self.most.load(Relaxed) || self.turn().is_over {
            return Ok(());
        }
        let (threads, shared, tid) = (self.clone(), begin.clone(), Arc::new(AtomicI32::new(0)));
        let own = tid.clone();
        let thread = std::thread::Builder::new().spawn(move || {
            own.store(unsafe { gettid() }, SeqCst);
            if let Some(serving) = shared.wait() {
                serving.serve(&threads, &shared);
            }
        })?;
        all.push((tid, thread));
        Ok(())
    }
}

struct Shared {
    listener: i32,
    /// That one, which the others here know by its number.
    _listener: OwnedFd,
    hand_over: HandOver,
    world: Arc<World>,
    is_hasty: bool,
    done: AtomicBool,
}

/// Whether a stopped thread gives its processor to the one that serves it, and gets it back (Linux 6.6; an older kernel
/// refuses that, and the stops only cost more). Where the work asks one call at a time, such a stop costs little more than half.
/// Where several threads ask at once, the one that serves takes the next call instead of a pause, and the one that it let go
/// waits behind it for the same processor. So this follows how often of late a call came while another one was served.
struct HandOver {
    listener: i32,
    is_on: AtomicBool,
    changes: Mutex<()>,
    /// How many calls are served now.
    served: AtomicU32,
    /// How many of the last calls came beside another one, of [`ALL`].
    beside: AtomicU32,
}

const ALL: u32 = 1024;

impl HandOver {
    fn new(listener: i32) -> Self {
        let new = Self { listener, is_on: false.into(), changes: Mutex::new(()), served: 0.into(), beside: 0.into() };
        new.change(true);
        new
    }

    fn change(&self, is_on: bool) {
        // One that finds another one at it leaves this to the next call.
        if let Ok(_alone) = self.changes.try_lock() {
            self.is_on.store(is_on, Relaxed);
            unsafe { ioctl(self.listener, SET_FLAGS as _, if is_on { SYNC_WAKE_UP } else { 0 }) };
        }
    }

    /// A thread that serves took a call. Gives how many are served now.
    fn takes(&self) -> u32 {
        let others = self.served.fetch_add(1, Relaxed);
        let is_beside = others > 0;
        // Two can write this at the same moment, and then one call does not count.
        let old = self.beside.load(Relaxed);
        let beside = old - old / 32 + if is_beside { ALL / 32 } else { 0 };
        self.beside.store(beside, Relaxed);
        let is_on = self.is_on.load(Relaxed);
        if is_on != (beside < if is_on { ALL / 4 } else { ALL / 8 }) {
            self.change(!is_on);
        }
        others + 1
    }

    /// It is about to answer it. After the answer the same thread of the work could make its next call at once.
    fn answers(&self) {
        self.served.fetch_sub(1, Relaxed);
    }
}

/// Whether no thread has the filter any more, or none has it within this time. It answers at once when the last one lets go.
fn is_over(listener: i32, within: Duration) -> bool {
    let mut poll = pollfd { fd: listener, events: 0, revents: 0 };
    let within = timespec { tv_sec: within.as_secs().cast_signed(), tv_nsec: within.subsec_nanos().into() };
    unsafe { ppoll(&raw mut poll, 1, &raw const within, std::ptr::null()) == 1 && poll.revents & POLLHUP != 0 }
}

impl Shared {
    fn serve(&self, threads: &Arc<Threads>, begin: &Begin) {
        while threads.takes_turn() {
            let mut call: Notif = unsafe { std::mem::zeroed() };
            crate::span::waits();
            let failed = (unsafe { ioctl(self.listener, RECV as _, &raw mut call) } != 0).then(Error::last_os_error);
            threads.gives_turn();
            if failed.is_none() {
                let served = self.hand_over.takes();
                let _ = threads.add(begin, served as usize);
                self.answer(&call);
            } else if failed.and_then(|error| error.raw_os_error()) == Some(ENOENT)
                && is_over(self.listener, Duration::ZERO)
            {
                return threads.ends(); // Since Linux 6.11 each try fails so from now on.
            }
            // Else EINTR, which is the end or nothing, or ENOENT for a call that a signal ended. The kernel makes that one again
            // ([`crate::guard`]).
        }
    }

    fn answer(&self, call: &Notif) {
        let tid = call.pid.cast_signed();
        let mut answer = Answer { id: call.id, val: 0, error: 0, flags: CONTINUE };
        let taken = Call { tid, nr: call.nr, arch: call.arch, args: call.args };
        let (mut asks, mut told, mut waits) = (None, None, false);
        // Whatever fails here, the call gets its answer. Else its thread would stand still for good.
        self.world.surely(&taken, || {
            self.world.take(&taken);
            #[cfg(test)]
            tests::fail(call);
            if let Some(guard) = self.world.guard.get().filter(|guard| guard.is_on()) {
                self.lets_go(guard, call, &mut answer);
                waits = guard.takes(tid, call.nr, call.args, call.ip);
            }
            // Before the answer, so that the thread stops behind its call and before its program goes on.
            asks = self.world.awaits(tid, call.nr);
            let guard = self.world.guard.get().filter(|_| asks.is_some());
            told = guard.and_then(|guard| guard.tells(tid, call.nr, call.ip));
        });
        let does = self.world.doings.number();
        if self.is_hasty && (waits || does.is_some() || told.is_some()) {
            self.hold_fast(call.id);
        }
        crate::span::answers();
        self.hand_over.answers();
        // ENOENT here: the caller died in the meantime, or a signal ended its wait, so its call never ran.
        let is_made = unsafe { ioctl(self.listener, SEND as _, &raw const answer) } == 0;
        #[cfg(test)]
        tests::is_late();
        // Before that word, for which the record waits.
        if let Some(asks) = asks.filter(|_| is_made) {
            self.world.ended(&asks, told.as_ref().and_then(Told::gave));
        }
        if let Some(number) = does {
            // A hasty kernel can take the answer for a thread that was killed before it, and gives the call up then. From that kill on the
            // thread says that it was killed until it is gone. If it is gone and did not say itself that it ends, it was killed too: a
            // thread that did had another call here, and then nothing is left under this number.
            let is_killed = || mem::is_killed(tid) || mem::is_gone(tid);
            self.world.doings.ends(number, &taken, is_made && !(self.is_hasty && is_killed()));
        }
    }

    /// Only one can trace a process. So the guard lets it go before one of the work traces it.
    fn lets_go(&self, guard: &Guard, call: &Notif, answer: &mut Answer) {
        #[allow(clippy::unnecessary_cast)] // musl gives these another type than glibc
        let (own, attach, seize) = (PTRACE_TRACEME as u64, PTRACE_ATTACH as u64, PTRACE_SEIZE as u64);
        if c_long::from(call.nr) != SYS_ptrace {
            return;
        }
        let tid = call.pid.cast_signed();
        if call.args[0] == own && guard.lets_go(tid, false) {
            // It is let go once it stops, and that is after this call. So the kernel makes the call again then.
            (answer.error, answer.flags) = (-ERESTARTNOINTR, 0);
        } else if [attach, seize].contains(&call.args[0]) && guard.lets_go(call.args[1] as i32, true) {
            self.world.is_unguarded(call.args[1] as i32);
        }
    }

    /// Comes back when only a fatal signal can end this call.
    ///
    /// A thread waits so from its first look at its state after the recorder took the call. Where the kernel is hasty,
    /// the answer can be quicker than a thread that a signal woke, and then the kernel ends the call for the signal,
    /// though it took the answer. So the thread gets something to do first, and that is over when it waits again: to
    /// take a descriptor with a number that no process can have, which fails with no other effect.
    fn hold_fast(&self, id: u64) {
        let nothing = AddFd { id, flags: SET_FD, from: self.listener as u32, to: u32::MAX, to_flags: 0 };
        while unsafe { ioctl(self.listener, ADD_FD as _, &raw const nothing) } != 0
            && Error::last_os_error().raw_os_error() == Some(EINTR)
            && !self.done.load(Relaxed)
        {}
    }
}

/// Whether the kernel can end a call for a signal although it took the answer. Linux 6.17 repaired that
/// (`cce436aafc2`), and what was tried is 6.18.
pub fn is_hasty() -> bool {
    let mut about: utsname = unsafe { std::mem::zeroed() };
    unsafe { uname(&raw mut about) };
    let release = unsafe { std::ffi::CStr::from_ptr(about.release.as_ptr()) }.to_string_lossy();
    let mut numbers = release.split(['.', '-', '+']).map(|part| part.parse::<u32>().unwrap_or(0));
    (numbers.next().unwrap_or(0), numbers.next().unwrap_or(0)) < (6, 18)
}

impl Watching {
    /// Makes the threads, before the work is there. Where the work is to have what this process has open, it has a copy of all from
    /// its start on, and until its program begins nobody can start a program that another thread was just writing. So nothing that
    /// takes time may come in between.
    ///
    /// Where the system gives no more threads, those that are there already end with what this began.
    pub fn new(most: usize) -> std::io::Result<Self> {
        guard::can_wake();
        let most = most.max(1);
        let threads =
            Threads { all: Mutex::default(), turn: Mutex::default(), is_free: Condvar::new(), most: most.into() };
        let watching = Self { keeper: Keeper::new()?, shared: Arc::default(), threads: Arc::new(threads) };
        for number in 0..FIRST.min(most) {
            watching.threads.add(&watching.shared, number)?;
        }
        Ok(watching)
    }

    /// Serves the stops that come to this listener, from now on.
    pub fn serve(&self, owned: OwnedFd, world: &Arc<World>) {
        let listener = owned.as_raw_fd();
        let _ = self.shared.set(Some(Shared {
            listener,
            _listener: owned,
            hand_over: HandOver::new(listener),
            world: world.clone(),
            is_hasty: is_hasty(),
            done: AtomicBool::new(false),
        }));
    }

    /// Waits for the first process. Gives how it ended, and whether another one lives on.
    pub fn wait(&mut self, pid: i32) -> (i32, bool) {
        let ended = child::wait(pid);
        // Nothing is started from the keeper any more.
        self.keeper.end();
        let Some(Some(shared)) = self.shared.get() else { return (ended, false) };
        // Only processes of the work hold the filter: on Linux 6.6 also one that has ended and that nobody buried, on 6.18 not.
        // Those that were given to this process are buried before each look, also where the filter is let go at once: else they
        // stay here.
        let by = Instant::now() + LINGER;
        let mut pause = Duration::from_micros(50);
        // The kernel lets go of the filter a moment after a thread has ended.
        loop {
            mem::bury();
            if is_over(shared.listener, pause) || Instant::now() > by {
                break;
            }
            pause = (pause * 2).min(Duration::from_millis(5));
        }
        let lives_on = !is_over(shared.listener, Duration::from_millis(100));
        (ended, lives_on)
    }
}

/// Ends the threads. A process that still has the filter gets an error at its next stop.
impl Drop for Watching {
    fn drop(&mut self) {
        self.keeper.end();
        if let Some(shared) = self.shared.get_or_init(|| None) {
            shared.done.store(true, SeqCst);
        }
        self.threads.ends();
        // Whoever adds one has this lock, and from now on nobody adds one.
        let all = std::mem::take(&mut *self.threads.all.lock().unwrap_or_else(PoisonError::into_inner));
        while !all.iter().all(|(_, thread)| thread.is_finished()) {
            for (tid, thread) in &all {
                // One that does not run yet sees that it is over before it waits for a call.
                let tid = tid.load(SeqCst);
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
    use crate::{Settings, Way};
    use std::io::{BufRead, Write};
    use std::sync::atomic::AtomicU64;

    /// The process of which the recorder fails at a call of `chdir`.
    static FAILS: AtomicI32 = AtomicI32::new(0);
    /// The process of which the recorder is late with its word about each `rmdir` by those that it starts, and for how many milliseconds.
    static LATE: AtomicI32 = AtomicI32::new(0);
    static LATE_FOR: AtomicU64 = AtomicU64::new(0);
    static WAS_LATE: AtomicI32 = AtomicI32::new(0);
    /// The process of which those that it starts have their calls of `chdir` served only once so many are at it, how many, and how many are.
    static MEETS: AtomicI32 = AtomicI32::new(0);
    static MEETS_AT: AtomicU32 = AtomicU32::new(0);
    static MET: AtomicU32 = AtomicU32::new(0);

    thread_local! {
        static IS_LATE: std::cell::Cell<bool> = const { std::cell::Cell::new(false) };
    }

    /// The thread that has just answered gets no processor for a while.
    pub fn is_late() {
        if IS_LATE.take() {
            std::thread::sleep(Duration::from_millis(LATE_FOR.load(SeqCst)));
            WAS_LATE.fetch_add(1, SeqCst);
        }
    }

    pub fn fail(call: &Notif) {
        let (tid, late) = (call.pid.cast_signed(), LATE.load(SeqCst));
        IS_LATE.set(late != 0 && c_long::from(call.nr) == SYS_rmdir && mem::status(tid, "PPid") == Some(late));
        let is_it = c_long::from(call.nr) == SYS_chdir && call.pid.cast_signed() == FAILS.load(SeqCst);
        assert!(!is_it, "planted");
        let meets = MEETS.load(SeqCst);
        if meets != 0 && c_long::from(call.nr) == SYS_chdir && mem::status(tid, "PPid") == Some(meets) {
            MET.fetch_add(1, SeqCst);
            let by = Instant::now() + Duration::from_secs(10);
            while MET.load(SeqCst) < MEETS_AT.load(SeqCst) && Instant::now() < by {
                std::thread::sleep(Duration::from_millis(1));
            }
        }
    }

    /// Each call here is served only once as many are at it as threads may serve. With fewer threads that would never be.
    #[test]
    fn more_threads_serve_only_where_more_calls_come_at_once() {
        if !works() {
            return;
        }
        let root = std::env::temp_dir();
        let settings = Settings { root: root.clone(), way: Way::Notify, threads: 5, ..Settings::default() };
        // How many threads serve once that is done, and how long it took.
        let after = |line: &str, meets: u32| {
            let line = format!("read x; {line}; echo on; read x");
            let line = ["/bin/sh", "-c", &line].map(Into::into);
            let mut watched = crate::start(&line, &root, &[], &settings, true).unwrap();
            let (mut to, from) = watched.pipes().unwrap();
            MET.store(0, SeqCst);
            MEETS_AT.store(meets, SeqCst);
            MEETS.store(watched.pid(), SeqCst);
            let began = Instant::now();
            to.write_all(b"\n").unwrap();
            std::io::BufReader::new(from).read_line(&mut String::new()).unwrap();
            let (took, number) =
                (began.elapsed(), watched.watching.as_ref().unwrap().threads.all.lock().unwrap().len());
            to.write_all(b"\n").unwrap();
            assert_eq!(watched.wait().unwrap(), 0);
            (number, took)
        };
        assert_eq!(
            after("for x in 1 2 3 4 5 6 7 8 9; do [ -e /tmp ]; (cd /; exit); done", 1).0,
            2,
            "one call at a time"
        );
        let most = std::thread::available_parallelism().map_or(1, usize::from).clamp(2, 5);
        let (number, took) = after("for x in 1 2 3 4 5 6 7 8 9; do (cd /; exit) & done; wait", most as u32);
        assert!(took < Duration::from_secs(9), "{number} threads never served {most} calls at once");
        assert_eq!(number, most);
    }

    /// Only one thread serves here, and it has to be there for the calls after that one too.
    #[test]
    fn a_call_at_which_the_recorder_fails_goes_on_and_the_record_says_so() {
        if !works() {
            return;
        }
        let root = std::env::temp_dir();
        let line = ["/bin/sh", "-c", "read x; cd /; [ -e /tmp ] && echo on"].map(Into::into);
        let settings = Settings { root: root.clone(), way: Way::Notify, threads: 1, ..Settings::default() };
        let mut watched = crate::start(&line, &root, &[], &settings, true).unwrap();
        let (mut to, from) = watched.pipes().unwrap();
        FAILS.store(watched.pid(), SeqCst);
        to.write_all(b"\n").unwrap();
        let mut poll = pollfd { fd: from.as_raw_fd(), events: POLLIN, revents: 0 };
        assert_eq!(unsafe { libc::poll(&raw mut poll, 1, 20_000) }, 1, "the work stands still");
        assert_eq!(watched.wait().unwrap(), 0);
        let gaps = watched.whole(&[]).gaps;
        assert!(gaps.contains(&format!("recorder: the recorder failed at call {SYS_chdir}")), "{gaps:?}");
    }

    /// The recorder says how a call ended only after its answer, and by then the program can be gone and the record be asked for. A kernel
    /// of before 6.18 has the end of a program heard too, so there this holds without the wait of [`crate::doings::Doings::lost_of`].
    /// Where the recorder is later than that wait, nobody knows whether the call was made, and the record has to say so.
    #[test]
    fn a_record_waits_for_the_recorder_where_the_last_call_of_a_program_changed_something() {
        if !works() {
            return;
        }
        let root = std::env::temp_dir().join(format!("observer-late-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        let root = std::fs::canonicalize(root).unwrap();
        let mut settings = Settings { root: root.clone(), way: Way::Notify, ..Settings::default() };
        settings.mark = Some(root.join("marks"));
        let unit =
            |name| format!("read x; test -e marks/begin/{name}; mkdir d; rmdir d; test -e marks/end/{name}; echo on; ");
        let line = unit("one") + &unit("two") + "read x";
        let mut watched = crate::start(&["/bin/sh", "-c", &line].map(Into::into), &root, &[], &settings, true).unwrap();
        let (mut to, from) = watched.pipes().unwrap();
        LATE.store(watched.pid(), SeqCst);
        let mut from = std::io::BufReader::new(from);
        for (at, (unit, late, is_known)) in [("one", 2000, true), ("two", 7000, is_hasty())].into_iter().enumerate() {
            LATE_FOR.store(late, SeqCst);
            to.write_all(b"\n").unwrap();
            from.read_line(&mut String::new()).unwrap();
            assert_eq!(WAS_LATE.load(SeqCst), at as i32, "the recorder was not late, so this shows nothing");
            let gaps = watched.seen(unit, &[], &[]).gaps;
            let is_named =
                gaps.iter().any(|gap| gap.starts_with("process: ") && gap.contains("nobody saw the kernel make"));
            assert_eq!(is_named, !is_known, "{late} ms: {gaps:?}");
            while WAS_LATE.load(SeqCst) == at as i32 {
                std::thread::sleep(Duration::from_millis(10));
            }
        }
        to.write_all(b"\n").unwrap();
        assert_eq!(watched.wait().unwrap(), 0);
        std::fs::remove_dir_all(root).unwrap();
    }

    #[test]
    fn a_processor_is_handed_over_only_while_the_work_asks_one_call_at_a_time() {
        let hand_over = HandOver::new(-1);
        let is_on = || hand_over.is_on.load(Relaxed);
        let one = || {
            hand_over.takes();
            hand_over.answers();
        };
        (0..1000).for_each(|_| one());
        assert!(is_on(), "one call at a time");
        // One in eight comes beside another one, as where a program starts a second one.
        for _ in 0..200 {
            (0..6).for_each(|_| one());
            hand_over.takes();
            one();
            hand_over.answers();
        }
        assert!(is_on(), "seldom two");
        hand_over.takes();
        (0..100).for_each(|_| one());
        assert!(!is_on(), "always two");
        hand_over.answers();
        (0..100).for_each(|_| one());
        assert!(is_on(), "one call at a time again");
    }
}
