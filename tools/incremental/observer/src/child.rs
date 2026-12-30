//! Starts the work with the filter on it, and holds it until the recorder is ready.
//!
//! With seccomp user notification a thread of the recorder has the filter, and the work is a fork of that thread. So
//! the listener is the recorder's own from the begin: the usual ways to hand one over do not serve here, since
//! `pidfd_getfd` is refused by the default profile of a container, and to send it over a socket is a call that the new
//! filter already stops. The thread lives until the work has ended ([`Keeper::end`]).

use crate::filter::Filter;
use libc::*;
use std::ffi::{CStr, CString, OsString};
use std::fs::File;
use std::io::{Error, Read, Result};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::path::Path;
use std::sync::mpsc::{Sender, channel};
use std::thread::JoinHandle;

const SECCOMP_SET_MODE_FILTER: c_ulong = 1;
/// A listener for the filter's stops, and a wait that only a fatal signal ends once the recorder has the call.
const NEW_LISTENER: c_ulong = 1 << 3;
const WAIT_KILLABLE: c_ulong = 1 << 5;

const CLOSE_RANGE_CLOEXEC: c_uint = 4;
/// Linux takes any greater number too. gVisor does not.
const LAST_DESCRIPTOR: c_uint = c_int::MAX as c_uint;

/// The child looks for this just before its program starts. A recorder that does not see that look sees nothing, and
/// what the child did before it is the recorder's own.
pub const CANARY: &CStr = c"/incremental-observer-canary";

/// A process that waits to be let go.
pub struct Child {
    pub pid: i32,
    /// Its input and its output.
    pub pipes: Option<(File, File)>,
    go: OwnedFd,
    said: File,
    /// Whether somebody waited for it. Its number can be another process's from then on.
    waited: bool,
}

/// All that the child needs. After the fork it may take no memory and no lock.
struct Plan {
    arguments: Vec<CString>,
    given: Vec<CString>,
    /// Where it tries to start the program, in order ([`places`]).
    places: Vec<CString>,
    dir: OwnedFd,
    /// The filter, where the child has to install it itself.
    filter: Option<Filter>,
    /// Where it says how it is, and where it waits to be let go.
    say: OwnedFd,
    hold: OwnedFd,
    /// The recorder's end of that, by its number.
    go: i32,
    /// Its input and its output.
    ends: Option<(OwnedFd, OwnedFd)>,
    /// Whether its standard error goes into its output as well.
    errors: bool,
    /// The signals that are blocked in the thread that asked for the start.
    mask: sigset_t,
}

fn pipe() -> Result<(OwnedFd, OwnedFd)> {
    let mut ends = [0; 2];
    if unsafe { pipe2(ends.as_mut_ptr(), O_CLOEXEC) } != 0 {
        return Err(Error::last_os_error());
    }
    // SAFETY: the kernel just made both, and nothing else has them.
    Ok(unsafe { (OwnedFd::from_raw_fd(ends[0]), OwnedFd::from_raw_fd(ends[1])) })
}

fn pointers(texts: &[CString]) -> Vec<*const c_char> {
    texts.iter().map(|text| text.as_ptr()).chain([std::ptr::null()]).collect()
}

/// Blocks these signals in this thread, and no others. Gives those that were blocked before.
fn block(mask: &sigset_t) -> sigset_t {
    let mut old: sigset_t = unsafe { std::mem::zeroed() };
    unsafe { pthread_sigmask(SIG_SETMASK, mask, &raw mut old) };
    old
}

fn all_signals() -> sigset_t {
    let mut all: sigset_t = unsafe { std::mem::zeroed() };
    unsafe { sigfillset(&raw mut all) };
    all
}

/// Starts `command` in `dir` with exactly this environment. It waits until [`Child::go`]. `piped` gives it an input and an
/// output of its own, and beside them only the standard error of this process, or with `errors` its own output there too;
/// else it has all that this process has open.
///
/// With a keeper it is a fork of that thread, has its filter, and ends with it. Else it ends with the thread that calls
/// this, and installs `filter` itself.
pub fn start(
    command: &[OsString],
    dir: &Path,
    env: &[(String, OsString)],
    keeper: Option<&Keeper>,
    filter: Option<Filter>,
    piped: bool,
    errors: bool,
) -> Result<Child> {
    let text = |bytes: Vec<u8>| CString::new(bytes).map_err(|_| Error::from_raw_os_error(EINVAL));
    let arguments = command.iter().map(|word| text(word.as_bytes().to_vec())).collect::<Result<Vec<_>>>()?;
    let given = env.iter().map(|(name, value)| text([name.as_bytes(), b"=", value.as_bytes()].concat()));
    let given = given.collect::<Result<Vec<_>>>()?;
    if arguments.is_empty() {
        return Err(Error::from_raw_os_error(EINVAL));
    }
    let places = places(arguments[0].as_bytes(), env)?;
    let dir = text(dir.as_os_str().to_owned().into_vec())?;
    let dir = match unsafe { open(dir.as_ptr(), O_PATH | O_DIRECTORY | O_CLOEXEC) } {
        fd if fd < 0 => return Err(Error::last_os_error()),
        // SAFETY: the kernel just made it, and nothing else has it.
        fd => unsafe { OwnedFd::from_raw_fd(fd) },
    };
    let ((said, say), (hold, go)) = (pipe()?, pipe()?);
    let (ends, pipes) = if piped {
        let ((input, to), (from, output)) = (pipe()?, pipe()?);
        (Some((input, output)), Some((File::from(to), File::from(from))))
    } else {
        (None, None)
    };
    let mask = block(&all_signals());
    let plan = Plan { arguments, given, places, dir, filter, say, hold, go: go.as_raw_fd(), ends, errors, mask };
    // The plan goes away with the call, and with it this process's copies of the child's ends.
    let pid = crate::mem::own(|| match keeper {
        Some(keeper) => keeper.fork(plan),
        None => fork(plan),
    });
    block(&mask);
    let pid = pid?;
    let mut said = File::from(said);
    if let Err(error) = hear(&mut said, pid) {
        wait(pid);
        return Err(error);
    }
    Ok(Child { pid, pipes, go, said, waited: false })
}

/// The paths at which the child tries to start `program`, in order, as `execvp` does in a process that has exactly the
/// environment `env`: the path itself where it has a slash, else the program in each directory of `PATH` there
/// (`/bin:/usr/bin` where it has none, as glibc takes), an empty one being this directory. `execvpe` of glibc would look
/// in the `PATH` of this process instead, and Lake looks in that of the step.
fn places(program: &[u8], env: &[(String, OsString)]) -> Result<Vec<CString>> {
    let text = |bytes: Vec<u8>| CString::new(bytes).map_err(|_| Error::from_raw_os_error(EINVAL));
    if program.is_empty() {
        return Err(Error::from_raw_os_error(ENOENT));
    }
    if program.contains(&b'/') {
        return Ok(vec![text(program.to_vec())?]);
    }
    let path = env.iter().find(|(name, _)| name == "PATH").map_or(&b"/bin:/usr/bin"[..], |(_, value)| value.as_bytes());
    let dirs = path.split(|byte| *byte == b':').map(|dir| if dir.is_empty() { &b"."[..] } else { dir });
    dirs.map(|dir| text([dir, b"/", program].concat())).collect()
}

/// Forks this thread, in which all signals have to be blocked. Gives the number of the child.
fn fork(plan: Plan) -> Result<i32> {
    let (arguments, given, places) = (pointers(&plan.arguments), pointers(&plan.given), pointers(&plan.places));
    // The words for `sh` where a program has no `#!`: its path comes in place of the second.
    let mut script = vec![c"/bin/sh".as_ptr(), std::ptr::null()];
    script.extend_from_slice(&arguments[1..]);
    // SAFETY: the child calls nothing that takes a lock or memory until its exec.
    match unsafe { syscall(SYS_clone, SIGCHLD, 0, 0, 0, 0) } as i32 {
        0 => unsafe { be_the_child(&plan, &arguments, &given, &places[..places.len() - 1], &mut script) },
        pid if pid < 0 => Err(Error::last_os_error()),
        pid => Ok(pid),
    }
}

/// What the child does until its program starts.
unsafe fn be_the_child(
    plan: &Plan,
    arguments: &[*const c_char],
    given: &[*const c_char],
    places: &[*const c_char],
    script: &mut [*const c_char],
) -> ! {
    unsafe {
        prctl(PR_SET_PDEATHSIG, SIGKILL);
        // Else the wait below never ends where the recorder ended before the last line.
        close(plan.go);
        // The recorder's own program may ignore it, as each one written in Rust does.
        signal(SIGPIPE, SIG_DFL);
        let say = |answer: i32| {
            write(plan.say.as_raw_fd(), (&raw const answer).cast(), 4);
            if answer < 0 {
                _exit(126);
            }
        };
        say(plan.filter.as_ref().map_or(0, |filter| install(filter, false)));
        let mut byte = 0u8;
        if read(plan.hold.as_raw_fd(), (&raw mut byte).cast(), 1) != 1 {
            _exit(126);
        }
        // The filter is there and a tracer too, so either way of watching sees this one. It asks whether the work may begin here.
        if fchdir(plan.dir.as_raw_fd()) != 0 {
            say(-errno());
        }
        let has_ends = plan.ends.as_ref().is_none_or(|(input, output)| {
            dup2(input.as_raw_fd(), 0) >= 0
                && dup2(output.as_raw_fd(), 1) >= 0
                && (!plan.errors || dup2(output.as_raw_fd(), 2) >= 0)
                && close_the_rest()
        });
        say(if has_ends { 0 } else { -errno() });
        // By a call that hardly any program makes, so that hiding a common one does not hide this.
        syscall(SYS_faccessat, AT_FDCWD, CANARY.as_ptr(), F_OK);
        block(&plan.mask);
        // Until its program starts it has the handlers of the recorder's own program, and one of them can end a call. As
        // `execvp` does: on to the next place where nothing is there or it may not run, and a program without `#!`
        // runs with `sh`.
        let mut denied = false;
        for place in places {
            while execve(*place, arguments.as_ptr(), given.as_ptr()) != 0 && errno() == EINTR {}
            match errno() {
                EACCES => denied = true,
                ENOEXEC => {
                    script[1] = *place;
                    while execve(c"/bin/sh".as_ptr(), script.as_ptr(), given.as_ptr()) != 0 && errno() == EINTR {}
                    break;
                }
                ENOENT | ENOTDIR | ESTALE | ENODEV | ETIMEDOUT => {}
                _ => break,
            }
        }
        _exit(if denied { 126 } else { 127 });
    }
}

/// Fork this thread, and say the number of the child there.
type Order = (Box<Plan>, Sender<Result<i32>>);

/// A thread of this process that has a filter with a listener. The work is a fork of it.
pub struct Keeper {
    pub listener: OwnedFd,
    orders: Option<Sender<Order>>,
    thread: Option<JoinHandle<()>>,
}

impl Keeper {
    pub fn new(filter: Filter) -> Result<Self> {
        let ((say, said), (orders, ordered)) = (channel(), channel::<Order>());
        let thread = std::thread::spawn(move || {
            // No signal may end one of its calls. None stops but those that an order names.
            block(&all_signals());
            let listener = unsafe { install(&filter, true) };
            if say.send(listener).is_err() || listener < 0 {
                return;
            }
            for (plan, say) in ordered {
                let _ = say.send(fork(*plan));
            }
        });
        match said.recv() {
            Ok(listener) if listener >= 0 => {
                // SAFETY: the filter made it in the table that all threads share, and nothing else has it.
                let listener = unsafe { OwnedFd::from_raw_fd(listener) };
                Ok(Self { listener, orders: Some(orders), thread: Some(thread) })
            }
            Ok(error) => Err(Error::from_raw_os_error(-error)),
            Err(_) => Err(Self::is_gone()),
        }
    }

    fn is_gone() -> Error {
        Error::other("the thread that starts the work has ended")
    }

    fn fork(&self, plan: Plan) -> Result<i32> {
        let (say, said) = channel();
        let orders = self.orders.as_ref().ok_or_else(Self::is_gone)?;
        orders.send((Box::new(plan), say)).map_err(|_| Self::is_gone())?;
        said.recv().map_err(|_| Self::is_gone())?
    }

    /// Ends it.
    pub fn end(&mut self) {
        self.orders = None;
        if let Some(thread) = self.thread.take() {
            let _ = thread.join();
        }
    }
}

/// Lets no descriptor but the first three outlive the start of the program. Whoever started this process can have left one open
/// by accident, and then the work would have it in one run and not in the next.
unsafe fn close_the_rest() -> bool {
    unsafe {
        if syscall(SYS_close_range, 3, LAST_DESCRIPTOR, CLOSE_RANGE_CLOEXEC) == 0 {
            return true;
        }
        // Linux before 5.11.
        for fd in 3..sysconf(_SC_OPEN_MAX).clamp(256, 1 << 16) as c_int {
            fcntl(fd, F_SETFD, FD_CLOEXEC);
        }
        true
    }
}

/// Waits for the next number that the child says: an error, if it is below zero. The pipe does not always end with the
/// child, since another process that this one started at the same moment has the other end too until its program
/// starts. So a child that is dead is asked for as well.
fn hear(said: &mut File, pid: i32) -> Result<()> {
    loop {
        let mut poll = pollfd { fd: said.as_raw_fd(), events: POLLIN, revents: 0 };
        let mut answer = [0; 4];
        if unsafe { libc::poll(&raw mut poll, 1, 50) } == 1 && said.read_exact(&mut answer).is_ok() {
            let answer = i32::from_ne_bytes(answer);
            return if answer < 0 { Err(Error::from_raw_os_error(-answer)) } else { Ok(()) };
        }
        if crate::mem::is_dead(pid) {
            return Err(Error::other("the process ended before its program could start"));
        }
    }
}

/// Installs the filter. Gives the listener or 0, or the error as a negative number.
unsafe fn install(filter: &Filter, listens: bool) -> i32 {
    unsafe {
        let program = filter.prog();
        if prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0 {
            return -errno();
        }
        let flags = if listens { NEW_LISTENER | WAIT_KILLABLE } else { 0 };
        let answer = syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, flags, &raw const program) as i32;
        if answer < 0 { -errno() } else { answer }
    }
}

/// Whether the kernel knows both flags of [`install`]: only then does it look for the filter, and here is none.
pub fn has_flags() -> bool {
    let nowhere = std::ptr::null::<c_void>();
    let answer = unsafe { syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, NEW_LISTENER | WAIT_KILLABLE, nowhere) };
    answer != 0 && errno() == EFAULT
}

fn errno() -> i32 {
    unsafe { *__errno_location() }
}

impl Child {
    /// Lets the work start, once somebody serves its stops.
    pub fn go(&mut self) -> Result<()> {
        if unsafe { write(self.go.as_raw_fd(), b"g".as_ptr().cast(), 1) } != 1 {
            return Err(Error::last_os_error());
        }
        hear(&mut self.said, self.pid)
    }

    /// The process has ended, and somebody waited for it. Its number can be another process's from now on, and what it
    /// started went to this process when it ended. So nothing is ended or waited for by that number any more.
    pub fn waited(&mut self) {
        self.waited = true;
    }

    /// Ends the process and all that is below it, unless somebody waited for it already.
    pub fn kill(&mut self) {
        if self.pid > 0 && !self.waited {
            // First each is stopped, so that none starts another one while this looks for them.
            let mut all = Vec::new();
            for _ in 0..100 {
                let new: Vec<i32> = crate::mem::below(self.pid).into_iter().filter(|pid| !all.contains(pid)).collect();
                if new.is_empty() {
                    break;
                }
                for pid in &new {
                    unsafe { libc::kill(*pid, SIGSTOP) };
                }
                all.extend(new);
            }
            all.push(self.pid);
            for pid in all {
                unsafe { libc::kill(pid, SIGKILL) };
            }
            wait(self.pid);
            self.pid = -1;
        }
    }
}

impl Drop for Child {
    fn drop(&mut self) {
        self.kill();
    }
}

/// Waits for this very process. Another recorder in the same program waits for its own.
pub fn wait(pid: i32) -> i32 {
    // A wait also shows each stop of a process that the guard traces, and would take it from the guard. So this one comes only
    // once the process has ended. There is no such descriptor where the guard has heard of the end already, nor before Linux
    // 5.3, where there is no guard.
    let end = unsafe { syscall(SYS_pidfd_open, pid, 0) } as c_int;
    if end >= 0 {
        let mut poll = pollfd { fd: end, events: POLLIN, revents: 0 };
        while unsafe { libc::poll(&raw mut poll, 1, -1) } < 0 && Error::last_os_error().raw_os_error() == Some(EINTR) {}
        unsafe { close(end) };
    }
    let mut tries = 0;
    let status = loop {
        let mut status = 0;
        let ended = unsafe { waitpid(pid, &raw mut status, 0) };
        let error = Error::last_os_error().raw_os_error();
        match crate::mem::ended(pid) {
            _ if ended == pid => break Some(status),
            Some(status) => break Some(status),
            None if error == Some(EINTR) => {}
            // The guard has it, and says it in a moment. Where somebody has heard of the end before, it is owned no more.
            None if error == Some(ECHILD) && crate::mem::is_owned(pid) && tries < 10_000 => {
                tries += 1;
                std::thread::sleep(std::time::Duration::from_micros(100));
            }
            None => break None,
        }
    };
    crate::mem::disown(pid);
    status.map_or(125, code)
}

/// How a process ended, as a shell says it.
pub fn code(status: i32) -> i32 {
    if WIFEXITED(status) { WEXITSTATUS(status) } else { 128 + WTERMSIG(status) }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// After the wait, the number of the process can be another process's. Nothing of that one is stopped, ended or
    /// waited for.
    #[test]
    fn a_process_that_was_waited_for_ends_nobody_at_its_number() {
        // A process that starts holds what this one has open until its program starts, so no other test may open then.
        let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let mut other = std::process::Command::new("sleep").arg("30").spawn().unwrap();
        let [go, said] = [File::open("/dev/null").unwrap(), File::open("/dev/null").unwrap()];
        let mut child = Child { pid: other.id().cast_signed(), pipes: None, go: go.into(), said, waited: false };
        child.waited();
        child.kill();
        drop(child);
        assert_eq!(other.try_wait().unwrap(), None, "the other process at that number runs on");
        other.kill().unwrap();
        other.wait().unwrap();
    }
}
