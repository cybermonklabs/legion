//! Watches through seccomp user notification: the kernel holds each stopped call, the recorder reads what it asks for and
//! tells the kernel to go on. Nothing traces the work, so the work can trace.

use crate::world::{Call, World};
use crate::{child, mem};
use libc::*;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering::*};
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

/// The threads that serve the stops of one process and of all that it starts.
pub struct Watching {
    listener: i32,
    done: Arc<AtomicBool>,
    threads: Vec<(i32, JoinHandle<()>)>,
}

/// The signal that gets a thread of the recorder out of its wait. It does nothing else.
fn wake() -> c_int {
    SIGRTMIN() + 11
}

extern "C" fn nothing(_: c_int) {}

/// Serves the stops at this listener. With `hand_over`, a stopped thread gives its processor to the one that serves it, and
/// gets it back (Linux 6.6). An older kernel refuses that, and the stops only cost more.
pub fn watch(listener: i32, world: &Arc<World>, threads: usize, hand_over: bool) -> Watching {
    if hand_over {
        unsafe { ioctl(listener, SET_FLAGS as _, SYNC_WAKE_UP) };
    }
    unsafe {
        let mut action: sigaction = std::mem::zeroed();
        action.sa_sigaction = nothing as extern "C" fn(c_int) as usize;
        sigaction(wake(), &raw const action, std::ptr::null_mut());
    }
    let done = Arc::new(AtomicBool::new(false));
    let one = |_| {
        let (world, done) = (world.clone(), done.clone());
        let (say, said) = std::sync::mpsc::channel();
        let thread = std::thread::spawn(move || {
            let _ = say.send(unsafe { gettid() });
            serve(listener, &world, &done);
        });
        (said.recv().unwrap_or(0), thread)
    };
    Watching { listener, threads: (0..threads.max(1)).map(one).collect(), done }
}

fn serve(listener: i32, world: &World, done: &AtomicBool) {
    while !done.load(Relaxed) {
        let mut call: Notif = unsafe { std::mem::zeroed() };
        if unsafe { ioctl(listener, RECV as _, &raw mut call) } != 0 {
            // EINTR: the end, or nothing.
            if std::io::Error::last_os_error().raw_os_error() == Some(ENOENT) {
                world.lost();
            }
            continue;
        }
        world.take(&Call { tid: call.pid.cast_signed(), nr: call.nr, arch: call.arch, args: call.args });
        let answer = Answer { id: call.id, val: 0, error: 0, flags: CONTINUE };
        // ENOENT here: the caller died in the meantime, so its call never ran.
        unsafe { ioctl(listener, SEND as _, &raw const answer) };
    }
}

impl Watching {
    /// Waits for the first process. Gives how it ended, and whether another one lives on.
    pub fn wait(&self, pid: i32) -> (i32, bool) {
        let mut status = 0;
        while unsafe { waitpid(pid, &raw mut status, 0) } < 0
            && std::io::Error::last_os_error().raw_os_error() == Some(EINTR)
        {}
        // The listener hangs up when no process has the filter any more, and one that nobody buried still has it.
        let by = Instant::now() + LINGER;
        loop {
            mem::bury();
            let mut poll = pollfd { fd: self.listener, events: 0, revents: 0 };
            if unsafe { libc::poll(&raw mut poll, 1, 1) } == 1 && poll.revents & POLLHUP != 0 {
                return (child::code(status), false);
            }
            if Instant::now() > by {
                return (child::code(status), true);
            }
        }
    }

    /// Ends the threads. A process that still has the filter gets an error at its next stop.
    pub fn end(self) {
        self.done.store(true, SeqCst);
        while !self.threads.iter().all(|(_, thread)| thread.is_finished()) {
            for (tid, _) in &self.threads {
                unsafe { syscall(SYS_tgkill, getpid(), *tid, wake()) };
            }
            std::thread::sleep(Duration::from_micros(200));
        }
        unsafe { close(self.listener) };
    }
}
