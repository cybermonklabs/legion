//! Watches through ptrace: the same filter, but each stopped call wakes a tracer. One thread serves all, because the kernel
//! answers only the thread that traces. It is the only way under gVisor.

use crate::child;
use crate::guard::Waits;
use crate::world::{Asks, Call, World};
use libc::*;
use std::collections::HashMap;
use std::io::{Error, Result};
use std::sync::Arc;
use std::sync::mpsc::channel;
use std::thread::JoinHandle;
use std::time::{Duration, Instant};

const GET_SYSCALL_INFO: c_uint = 0x420e;
const EVENT_EXEC: i32 = 4;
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
    let thread = std::thread::Builder::new().spawn(move || {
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
    })?;
    said.recv().unwrap_or_else(|_| Err(Error::from_raw_os_error(EIO)))?;
    Ok(thread)
}

/// Serves in rounds: all that have stopped, and only then any of them again. The kernel names the newest thread first, so
/// threads that ask all the time would else leave an older one no turn.
fn serve(first: i32, world: &World) -> (i32, bool) {
    let mut ended: Option<(i32, Instant)> = None;
    let mut round = Vec::new();
    let (mut behind, mut waits) = (HashMap::new(), Waits::default());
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
                stopped(tid, status, world, &mut behind, &mut waits);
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

/// What the kernel gave for this call, behind which a thread is stopped. Nothing where the thread is in another one: that has
/// begun a program and has the number of the one that was in this call.
fn gave(tid: i32, call: &Call) -> Option<i64> {
    let mut regs: user_regs_struct = unsafe { std::mem::zeroed() };
    let is_read = unsafe { ptrace(PTRACE_GETREGS, tid, 0, &raw mut regs) } == 0;
    (is_read && regs.orig_rax as i32 == call.nr).then_some(regs.rax.cast_signed())
}

/// A call behind which its thread is to stop, since it counts whether the kernel makes it, or what it gives.
struct Behind {
    call: Call,
    asks: Option<Asks>,
    does: Option<u64>,
}

impl Behind {
    /// The thread has ended, or begun a program, and did not stop behind the call. Nobody saw what the call gave, or whether there was one.
    fn lose(self, world: &World) {
        if let Some(asks) = self.asks {
            world.ended(&asks, None);
        }
        // This comes last, since the record waits for it alone.
        if let Some(number) = self.does {
            world.doings.ends(number, &self.call, false);
        }
    }
}

/// Lets a stopped thread go on. One that has ended needs nothing, but nobody saw what the call gave that it was in. `behind` has
/// the calls of which that counts, by their threads.
fn stopped(tid: i32, status: i32, world: &World, behind: &mut HashMap<i32, Behind>, waits: &mut Waits) {
    if !WIFSTOPPED(status) {
        waits.forget(tid);
        if let Some(lost) = behind.remove(&tid) {
            lost.lose(world);
        }
        return;
    }
    let (signal, event) = (WSTOPSIG(status), status >> 16);
    let (mut how, mut deliver) = (PTRACE_CONT, 0);
    match event {
        EVENT_SECCOMP => match stopped_call(tid) {
            Ok(call) => {
                world.take(&call);
                let asks = world.awaits(tid, call.nr);
                let does = world.doings.number();
                if does.is_some() || asks.is_some() {
                    behind.insert(tid, Behind { call, asks, does });
                    how = PTRACE_SYSCALL;
                }
                #[cfg(test)]
                crate::killed::kills(&call);
            }
            // The kernel skips the call of a thread that is killed while it is stopped at it.
            Err(error) if error.raw_os_error() == Some(ESRCH) => {}
            Err(_) => world.blind("a stopped call could not be read".to_owned()),
        },
        EVENT_STOP if [SIGSTOP, SIGTSTP, SIGTTIN, SIGTTOU].contains(&signal) => how = PTRACE_LISTEN,
        0 if signal == SIGTRAP | 0x80 => {
            waits.passes(tid);
            if let Some(one) = behind.remove(&tid) {
                match gave(tid, &one.call) {
                    // This stands there where a call begins. An old kernel stops there too.
                    Some(gave) if gave == -i64::from(ENOSYS) => {
                        behind.insert(tid, one);
                        how = PTRACE_SYSCALL;
                    }
                    None => one.lose(world),
                    gave => {
                        one.asks.iter().for_each(|asks| world.ended(asks, gave));
                        if let Some(number) = one.does {
                            world.doings.ends(number, &one.call, true);
                        }
                    }
                }
            }
        }
        // The first thread of the process had this number until now. The kernel ended it and says nothing of that.
        EVENT_EXEC => {
            waits.forget(tid);
            if let Some(lost) = behind.remove(&tid) {
                lost.lose(world);
            }
        }
        0 => {
            deliver = signal;
            waits.spare(tid, signal, |_| false);
        }
        _ => {}
    }
    if how == PTRACE_CONT && waits.has(tid) {
        how = PTRACE_SYSCALL;
    }
    // It fails for a thread that was killed while it stood there, and the kernel skips the call of that one.
    if unsafe { ptrace(how, tid, 0, deliver as c_ulong) } != 0
        && let Some(Behind { call, does: Some(number), .. }) = behind.remove(&tid)
    {
        world.doings.ends(number, &call, false);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::Settings;
    use crate::guard::tests::Two;
    use std::net::SocketAddr;

    /// What the first thread asked for is not what the program gets that begins under its number.
    #[test]
    fn a_program_has_nothing_of_the_call_of_the_thread_whose_number_it_gets() {
        let (two, world) = (Two::new(), World::new(Settings::default(), &[], String::new()));
        let options = (PTRACE_O_TRACEEXEC | PTRACE_O_TRACESYSGOOD) as c_ulong;
        for tid in crate::mem::threads(two.pid).unwrap() {
            assert_eq!(unsafe { ptrace(PTRACE_SEIZE, tid, 0, options) }, 0);
        }
        let at = SocketAddr::from(([127, 0, 0, 1], 7001));
        let asks = world.asks_for(two.pid, at);
        let call = *asks.call();
        let mut behind = HashMap::from([(two.pid, Behind { call, asks: Some(asks), does: None })]);
        two.starts_now();
        let mut status = 0;
        assert_eq!(unsafe { waitpid(two.pid, &raw mut status, __WALL) }, two.pid);
        assert_eq!((WSTOPSIG(status), status >> 16), (SIGTRAP, EVENT_EXEC), "it says that a program began");
        assert_eq!(gave(two.pid, &call), None, "that is no answer for the call of the other thread");
        stopped(two.pid, status, &world, &mut behind, &mut Waits::default());
        assert!(behind.is_empty());
        let gaps = world.gaps_of_all();
        assert!(gaps.len() == 1 && gaps[0].contains("nobody could see whether the work got the address"), "{gaps:?}");
    }
}
