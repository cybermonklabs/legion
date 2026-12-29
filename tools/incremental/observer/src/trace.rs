//! Watches through ptrace: the same filter, but each stopped call wakes a tracer. One thread serves all, because the kernel
//! answers only the thread that traces. It is the only way under gVisor.

use crate::child;
use crate::world::{Call, World};
use libc::*;
use std::io::{Error, Result};
use std::sync::Arc;
use std::sync::mpsc::channel;
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

const GET_SYSCALL_INFO: c_uint = 0x420e;
const EVENT_SECCOMP: i32 = 7;
/// What the kernel says of a thread that is stopped at a call by a filter.
const AT_SECCOMP: u8 = 3;
const EVENT_STOP: i32 = 128;
/// How long a process of the work may still take to end once the first one ended.
const LINGER: Duration = Duration::from_millis(500);

#[repr(C)]
#[derive(Default)]
struct Info {
    op: u8,
    pad: [u8; 3],
    arch: u32,
    ip: u64,
    sp: u64,
    nr: u64,
    args: [u64; 6],
    data: u32,
    pad2: u32,
}

/// The call at which a process is stopped. The first way is Linux 5.3; gVisor has only the second. The error is ESRCH where
/// the thread is no longer stopped, and that only its death does.
fn stopped_call(tid: i32) -> Result<Call> {
    let mut info = Info::default();
    if unsafe { ptrace(GET_SYSCALL_INFO as _, tid, size_of::<Info>(), &raw mut info) } > 0 {
        if info.op != AT_SECCOMP {
            // Another thread began a program. That ended this one and took its number.
            return Err(Error::from_raw_os_error(ESRCH));
        }
        return Ok(Call { tid, nr: info.nr as i32, arch: info.arch, args: info.args });
    }
    let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
    if unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } != 0 {
        return Err(Error::last_os_error());
    }
    let arch = if regs.cs == 0x33 { 0xc000_003e } else { 0 };
    let args = [regs.rdi, regs.rsi, regs.rdx, regs.r10, regs.r8, regs.r9];
    Ok(Call { tid, nr: regs.orig_rax as i32, arch, args })
}

/// Serves the stops of this process and of all that it starts. The thread gives how the first process ended, and whether
/// another one lived on.
pub fn watch(pid: i32, world: Arc<World>) -> Result<JoinHandle<(i32, bool)>> {
    let (say, said) = channel();
    let thread = std::thread::spawn(move || {
        let options = PTRACE_O_TRACESECCOMP
            | PTRACE_O_TRACESYSGOOD
            | PTRACE_O_TRACECLONE
            | PTRACE_O_TRACEFORK
            | PTRACE_O_TRACEVFORK
            | PTRACE_O_TRACEEXEC
            | PTRACE_O_EXITKILL;
        let seized = unsafe { ptrace(PTRACE_SEIZE, pid, 0, options as c_ulong) };
        let _ = say.send(if seized == 0 { Ok(()) } else { Err(Error::last_os_error()) });
        if seized == 0 { serve(pid, &world) } else { (126, false) }
    });
    said.recv().unwrap_or_else(|_| Err(Error::from_raw_os_error(EIO)))?;
    Ok(thread)
}

/// Serves in rounds: all that have stopped, and only then any of them again. The kernel names the newest thread first, so
/// threads that ask all the time would else leave an older one no turn.
fn serve(first: i32, world: &World) -> (i32, bool) {
    let mut ended: Option<(i32, Instant)> = None;
    let mut round = Vec::new();
    loop {
        let mut status = 0;
        let is_quick = ended.is_some() || !round.is_empty();
        let flags = __WALL | __WNOTHREAD | if is_quick { WNOHANG } else { 0 };
        let tid = unsafe { waitpid(-1, &raw mut status, flags) };
        if tid > 0 {
            round.push((tid, status));
        } else if !round.is_empty() {
            round.drain(..).for_each(|(tid, status)| {
                if !WIFSTOPPED(status) && tid == first {
                    ended = Some((child::code(status), Instant::now()));
                    crate::mem::disown(first);
                }
                stopped(tid, status, world);
            });
        } else {
            match (tid, ended) {
                (0, Some((code, at))) if at.elapsed() > LINGER => return (code, true),
                (0, _) => std::thread::sleep(Duration::from_micros(200)),
                _ if Error::last_os_error().raw_os_error() == Some(EINTR) => {}
                (_, ended) => return (ended.map_or(125, |(code, _)| code), false), // no process is left
            }
        }
    }
}

/// What the kernel gave for the call behind which a thread is stopped.
fn gave(tid: i32) -> Option<i64> {
    let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
    (unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } == 0).then_some(regs.rax.cast_signed())
}

/// Lets a stopped thread go on. One that has ended needs nothing, but nobody saw what the call gave that it was in.
fn stopped(tid: i32, status: i32, world: &World) {
    if !WIFSTOPPED(status) {
        return world.ended(tid, None);
    }
    let (signal, event) = (WSTOPSIG(status), status >> 16);
    let (mut how, mut deliver) = (PTRACE_CONT, 0);
    match event {
        EVENT_SECCOMP => match stopped_call(tid) {
            Ok(call) => {
                world.take(&call);
                if world.awaits(tid, call.nr) {
                    how = PTRACE_SYSCALL;
                }
            }
            // The kernel skips the call of a thread that is killed while it is stopped at it.
            Err(error) if error.raw_os_error() == Some(ESRCH) => {}
            Err(_) => world.blind("a stopped call could not be read".to_owned()),
        },
        EVENT_STOP if [SIGSTOP, SIGTSTP, SIGTTIN, SIGTTOU].contains(&signal) => how = PTRACE_LISTEN,
        0 if signal == SIGTRAP | 0x80 => match gave(tid) {
            // This stands there where a call begins. An old kernel stops there too.
            Some(gave) if gave == -i64::from(ENOSYS) => how = PTRACE_SYSCALL,
            gave => world.ended(tid, gave),
        },
        0 => {
            deliver = signal;
            crate::guard::spare(tid, signal, |_| false);
        }
        _ => {}
    }
    // It fails for a thread that was killed while it stood there, and the kernel skips the call of that one.
    if unsafe { ptrace(how, tid, 0, deliver as c_ulong) } != 0 {
        world.never_made(tid);
    }
}
