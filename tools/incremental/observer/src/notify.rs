//! Watches through seccomp user notification: the kernel holds each stopped call, the recorder reads what it asks for and
//! tells the kernel to go on. Nothing traces the work, so the work can trace.

use crate::child::{self, Keeper};
use crate::mem;
use crate::world::{Call, World};
use libc::*;
use std::io::Error;
use std::os::fd::AsRawFd;
use std::sync::atomic::{AtomicBool, Ordering::*};
use std::sync::{Arc, Mutex};
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

const GET_NOTIF_SIZES: c_ulong = 3;
const RECV: c_ulong = 0xc050_2100;
const SEND: c_ulong = 0xc018_2101;
const IS_VALID: c_ulong = 0x4008_2102;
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
/// signal ends, and numbers in the order in which it hands the calls out (Linux 5.19). gVisor can not.
pub fn works() -> bool {
    let mut sizes = [0u16; 3];
    let asked = unsafe { syscall(SYS_seccomp, GET_NOTIF_SIZES, 0, sizes.as_mut_ptr()) };
    asked == 0
        && usize::from(sizes[0]) == size_of::<Notif>()
        && usize::from(sizes[1]) == size_of::<Answer>()
        && child::has_flags()
}

/// The threads that serve the stops of one process and of all that it starts.
pub struct Watching {
    pub keeper: Keeper,
    shared: Arc<Shared>,
    threads: Vec<(i32, JoinHandle<()>)>,
}

struct Shared {
    listener: i32,
    /// The thread whose calls are the recorder's own.
    own: i32,
    world: Arc<World>,
    /// The number after the highest that was taken.
    next: Mutex<Option<u64>>,
    is_hasty: bool,
    done: AtomicBool,
}

/// The signal that gets a thread of the recorder out of its wait. It does nothing else.
fn wake() -> c_int {
    SIGRTMIN() + 11
}

extern "C" fn nothing(_: c_int) {}

/// Serves the stops of a filter. With `hand_over`, a stopped thread gives its processor to the one that serves it, and
/// gets it back (Linux 6.6). An older kernel refuses that, and the stops only cost more.
pub fn watch(keeper: Keeper, world: &Arc<World>, threads: usize, hand_over: bool) -> Watching {
    let listener = keeper.listener.as_raw_fd();
    if hand_over {
        unsafe { ioctl(listener, SET_FLAGS as _, SYNC_WAKE_UP) };
    }
    unsafe {
        let mut action: sigaction = std::mem::zeroed();
        action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
        sigaction(wake(), &raw const action, std::ptr::null_mut());
    }
    let (next, done) = (Mutex::default(), AtomicBool::new(false));
    let shared = Arc::new(Shared { listener, own: keeper.tid, world: world.clone(), next, is_hasty: is_hasty(), done });
    let one = |_| {
        let shared = shared.clone();
        let (say, said) = std::sync::mpsc::channel();
        let thread = std::thread::spawn(move || {
            let _ = say.send(unsafe { gettid() });
            shared.serve();
        });
        (said.recv().unwrap_or(0), thread)
    };
    let threads = (0..threads.max(1)).map(one).collect();
    Watching { keeper, shared, threads }
}

/// Whether no thread has the filter any more, or none has it within this time.
fn is_over(listener: i32, within: Duration) -> bool {
    let mut poll = pollfd { fd: listener, events: 0, revents: 0 };
    unsafe { libc::poll(&raw mut poll, 1, within.as_millis() as c_int) == 1 && poll.revents & POLLHUP != 0 }
}

impl Shared {
    fn serve(&self) {
        while !self.done.load(Relaxed) {
            let mut call: Notif = unsafe { std::mem::zeroed() };
            if unsafe { ioctl(self.listener, RECV as _, &raw mut call) } == 0 {
                self.comes(call.id);
                self.answer(&call);
            } else if Error::last_os_error().raw_os_error() == Some(ENOENT) && is_over(self.listener, Duration::ZERO) {
                return; // Since Linux 6.11 each try fails so from now on.
            }
            // Else EINTR, which is the end or nothing, or ENOENT for a call that left the queue. The next number tells
            // that.
        }
    }

    /// A call with this number was taken. The kernel numbers the calls that it holds in the order in which it hands
    /// them out, also those that a signal ends before anybody took them. So a number that was passed over is that of
    /// such a call, or of one that another thread has taken and did not come here with yet.
    ///
    /// The lock is held until a loss is in the record. So the mark that ends a unit never overtakes the news that the
    /// unit lost a call before it.
    fn comes(&self, id: u64) {
        let mut next = self.next.lock().unwrap_or_else(|held| held.into_inner());
        let first = next.unwrap_or(id);
        if id < first {
            return;
        }
        let is_taken = |id: u64| unsafe { ioctl(self.listener, IS_VALID as _, &raw const id) } == 0;
        if !(first..id).all(is_taken) {
            self.world.lost();
        }
        *next = Some(id + 1);
    }

    fn answer(&self, call: &Notif) {
        let tid = call.pid.cast_signed();
        let before = self.world.changes();
        let mut can_end =
            tid != self.own && self.world.take(&Call { tid, nr: call.nr, arch: call.arch, args: call.args });
        // Another thread of it can have set a handler meanwhile.
        can_end |= self.world.changes() != before;
        if self.is_hasty && can_end {
            self.hold_fast(call.id);
        }
        let answer = Answer { id: call.id, val: 0, error: 0, flags: CONTINUE };
        // ENOENT here: the caller died in the meantime, so its call never ran.
        unsafe { ioctl(self.listener, SEND as _, &raw const answer) };
        if self.is_hasty && !can_end && self.world.changes() != before {
            self.world.lost();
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
fn is_hasty() -> bool {
    let mut about: utsname = unsafe { std::mem::zeroed() };
    unsafe { uname(&raw mut about) };
    let release = unsafe { std::ffi::CStr::from_ptr(about.release.as_ptr()) }.to_string_lossy();
    let mut numbers = release.split(['.', '-', '+']).map(|part| part.parse::<u32>().unwrap_or(0));
    (numbers.next().unwrap_or(0), numbers.next().unwrap_or(0)) < (6, 18)
}

impl Watching {
    /// Waits for the first process, and until each call is known that a signal ended. Gives how the process ended, and
    /// whether another one lives on.
    pub fn wait(&mut self, pid: i32) -> (i32, bool) {
        let ended = child::wait(pid);
        let by = Instant::now() + LINGER;
        let mut pause = Duration::from_micros(50);
        loop {
            mem::bury();
            if !mem::is_work_left() || Instant::now() > by {
                break;
            }
            std::thread::sleep(pause);
            pause = (pause * 2).min(Duration::from_millis(5));
        }
        self.keeper.end(true);
        // The kernel lets go of the filter a moment after a thread has ended.
        let lives_on = !is_over(self.shared.listener, Duration::from_millis(100));
        (ended, lives_on)
    }
}

/// Ends the threads. A process that still has the filter gets an error at its next stop.
impl Drop for Watching {
    fn drop(&mut self) {
        self.keeper.end(false);
        self.shared.done.store(true, SeqCst);
        while !self.threads.iter().all(|(_, thread)| thread.is_finished()) {
            for (tid, thread) in &self.threads {
                if !thread.is_finished() {
                    unsafe { syscall(SYS_tgkill, getpid(), *tid, wake()) };
                }
            }
            std::thread::sleep(Duration::from_micros(200));
        }
    }
}
