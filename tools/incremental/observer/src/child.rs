//! Starts the work with the filter on it, and holds it until the recorder is ready.
//!
//! The work installs the filter itself, and no thread of the recorder ever has it. The C library makes calls of its own while it
//! holds a lock: it opens a file when it gives memory back for the first time. Where the filter stopped that, the thread that has
//! to answer it could wait for the same lock, and then all stood still.
//!
//! With seccomp user notification the recorder needs the listener that comes with the filter. The usual ways to hand one over
//! do not serve here, since `pidfd_getfd` is refused by the default profile of a container, and to send it over a socket is a call
//! that the new filter already stops. So the work shares the recorder's table of descriptors until the listener is in it
//! ([`fork`]).

use crate::filter::Filter;
use libc::*;
use std::ffi::{CStr, CString, OsString};
use std::fs::File;
use std::io::{Error, Read, Result};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::path::Path;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering::Relaxed};
use std::sync::mpsc::{Sender, channel};
use std::thread::JoinHandle;

const SECCOMP_SET_MODE_FILTER: c_ulong = 1;
/// A listener for the filter's stops, and a wait that only a fatal signal ends once the recorder has the call.
const NEW_LISTENER: c_ulong = 1 << 3;
const WAIT_KILLABLE: c_ulong = 1 << 5;

const CLOSE_RANGE_UNSHARE: c_uint = 2;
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
    /// Where its stops come, if it was started with a keeper.
    pub listener: Option<OwnedFd>,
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
    /// The filter that it installs, and whether that gets a listener. It shares this process's table of descriptors until then.
    filter: Option<Filter>,
    listens: bool,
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

/// The same with another number, where it has one of the first three, as in a process that closed those. The child puts the ends of
/// the work there, and would close what it still needs itself.
fn above(fd: OwnedFd) -> Result<OwnedFd> {
    if fd.as_raw_fd() > 2 {
        return Ok(fd);
    }
    match unsafe { fcntl(fd.as_raw_fd(), F_DUPFD_CLOEXEC, 3) } {
        other if other < 0 => Err(Error::last_os_error()),
        // SAFETY: the kernel just made it, and nothing else has it.
        other => Ok(unsafe { OwnedFd::from_raw_fd(other) }),
    }
}

fn pipe() -> Result<(OwnedFd, OwnedFd)> {
    let mut ends = [0; 2];
    if unsafe { pipe2(ends.as_mut_ptr(), O_CLOEXEC) } != 0 {
        return Err(Error::last_os_error());
    }
    // SAFETY: the kernel just made both, and nothing else has them.
    let [from, to] = ends.map(|end| unsafe { OwnedFd::from_raw_fd(end) });
    Ok((above(from)?, above(to)?))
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
/// With a keeper it is a fork of that thread and ends with it, and its filter has a listener. Else it ends with the thread that
/// calls this.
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
        fd => above(unsafe { OwnedFd::from_raw_fd(fd) })?,
    };
    let ((said, say), (hold, go)) = (pipe()?, pipe()?);
    let (ends, pipes) = if piped {
        let ((input, to), (from, output)) = (pipe()?, pipe()?);
        (Some((input, output)), Some((File::from(to), File::from(from))))
    } else {
        (None, None)
    };
    let mask = block(&all_signals());
    let (go_is, listens) = (go.as_raw_fd(), keeper.is_some());
    let plan = Plan { arguments, given, places, dir, filter, listens, say, hold, go: go_is, ends, errors, mask };
    let plan = Arc::new(plan);
    let pid = crate::mem::own(|| match keeper {
        Some(keeper) => keeper.fork(&plan),
        None => fork(&plan),
    });
    block(&mask);
    let pid = pid?;
    let mut said = File::from(said);
    let heard = hear(&mut said, pid);
    // With it go this process's copies of the child's ends. Until the child has said something, they can be the child's own.
    drop(plan);
    let listener = match heard {
        // SAFETY: the filter of the child made it in the table that was this process's too, and nothing else has it.
        Ok(listener) => listens.then(|| unsafe { OwnedFd::from_raw_fd(listener) }),
        Err(error) => {
            wait(pid);
            return Err(Error::new(error.kind(), format!("the work can not be watched: {error}")));
        }
    };
    Ok(Child { pid, pipes, listener, go, said, waited: false })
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
///
/// Where the filter is to have a listener, the child has this process's table of descriptors, and nothing in the plan may be closed
/// until the child says that it has one of its own. Only where it is killed in that moment, the listener stays open here and
/// nobody knows its number: one descriptor, with nobody left whose stops could come there.
///
/// From its own table on it has a copy of all that is open here. A work with an input and an output of its own closes them a few
/// calls later ([`let_go_of_the_rest`]), any other one has them until its program starts.
fn fork(plan: &Plan) -> Result<i32> {
    let (arguments, given, places) = (pointers(&plan.arguments), pointers(&plan.given), pointers(&plan.places));
    // The words for `sh` where a program has no `#!`: its path comes in place of the second.
    let mut script = vec![c"/bin/sh".as_ptr(), std::ptr::null()];
    script.extend_from_slice(&arguments[1..]);
    let shares = if plan.listens { CLONE_FILES } else { 0 };
    // SAFETY: the child calls nothing that takes a lock or memory until its exec.
    match unsafe { syscall(SYS_clone, SIGCHLD | shares, 0, 0, 0, 0) } as i32 {
        0 => unsafe { be_the_child(plan, &arguments, &given, &places[..places.len() - 1], &mut script) },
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
        // The recorder's own program may ignore it, as each one written in Rust does.
        if !IGNORES_PIPES.load(Relaxed) {
            signal(SIGPIPE, SIG_DFL);
        }
        let say = |answer: i32| {
            write(plan.say.as_raw_fd(), (&raw const answer).cast(), 4);
            if answer < 0 {
                _exit(126);
            }
        };
        // Until the table is its own, each number in it is the recorder's too, and the child closes none but the listener that it made.
        let listener = plan.filter.as_ref().map_or(0, |filter| install(filter, plan.listens));
        if listener < 0 {
            say(listener);
        }
        if plan.listens && !has_own_table() {
            let error = errno();
            close(listener);
            say(-error);
        }
        // Else the wait below never ends where the recorder ended before the first line.
        close(plan.go);
        let_go_of_the_rest(plan);
        say(listener);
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
type Order = (Arc<Plan>, Sender<Result<i32>>);

/// A thread of this process that starts the work and lives until the work has ended ([`Keeper::end`]): the kernel ends the work
/// with the thread that forked it, and the one that asks for the start can end long before.
pub struct Keeper {
    orders: Option<Sender<Order>>,
    thread: Option<JoinHandle<()>>,
}

impl Keeper {
    pub fn new() -> Result<Self> {
        let (orders, ordered) = channel::<Order>();
        let thread = std::thread::Builder::new().spawn(move || {
            block(&all_signals());
            for (plan, say) in ordered {
                let pid = fork(&plan);
                // First, so that the one that hears the answer has the last one.
                drop(plan);
                let _ = say.send(pid);
            }
        })?;
        Ok(Self { orders: Some(orders), thread: Some(thread) })
    }

    fn is_gone() -> Error {
        Error::other("the thread that starts the work has ended")
    }

    fn fork(&self, plan: &Arc<Plan>) -> Result<i32> {
        let (say, said) = channel();
        let orders = self.orders.as_ref().ok_or_else(Self::is_gone)?;
        orders.send((plan.clone(), say)).map_err(|_| Self::is_gone())?;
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

/// Closes what the recorder's process had open at the fork, where the work gets none of it: all but the first three and those of the
/// plan. Else the child would hold each file until its program starts, though the thread that had it open has closed it: until then a
/// program that was just written could not be started, and a lock of `flock` would stay. Where the kernel does not know the call, it
/// is so. The table has to be this process's own.
unsafe fn let_go_of_the_rest(plan: &Plan) {
    let Some((input, output)) = &plan.ends else { return };
    let mut own = [&plan.dir, &plan.say, &plan.hold, input, output].map(|one| one.as_raw_fd().cast_unsigned());
    own.sort_unstable();
    let mut from = 3;
    for to in own.into_iter().chain([LAST_DESCRIPTOR]) {
        // The last gap has its end in it. No process has a descriptor of that number.
        if from < to {
            unsafe { syscall(SYS_close_range, from, to - 1, 0) };
        }
        from = from.max(to.saturating_add(1));
    }
}

/// Gives this process a table of descriptors of its own, as it is now. The call `unshare` would stop at the filter.
unsafe fn has_own_table() -> bool {
    unsafe { syscall(SYS_close_range, LAST_DESCRIPTOR, LAST_DESCRIPTOR, CLOSE_RANGE_UNSHARE) == 0 }
}

/// Waits for the next number that the child says: an error, if it is below zero. At the end of the pipe nothing comes any more. It
/// does not always end with the child, since another process that this one started at the same moment has the other end too until its
/// program starts, and before the first number this process has it itself. So the kernel is asked as well whether the child has ended,
/// which takes no free descriptor.
fn hear(said: &mut File, pid: i32) -> Result<i32> {
    let mut is_over = false;
    loop {
        let mut poll = pollfd { fd: said.as_raw_fd(), events: POLLIN, revents: 0 };
        let mut answer = [0; 4];
        if unsafe { libc::poll(&raw mut poll, 1, if is_over { 0 } else { 50 }) } == 1 {
            return match said.read_exact(&mut answer).map(|()| i32::from_ne_bytes(answer)) {
                Ok(answer) if answer < 0 => Err(Error::from_raw_os_error(-answer)),
                Ok(answer) => Ok(answer),
                Err(_) => break,
            };
        }
        if is_over {
            break;
        }
        #[cfg(test)]
        tests::comes_between();
        // It stays there for who waits for it. Where a thread of this process traces the child, the kernel also names one that only stopped.
        let mut how: siginfo_t = unsafe { std::mem::zeroed() };
        let asked = unsafe { waitid(P_PID, pid.cast_unsigned(), &raw mut how, WEXITED | WNOHANG | WNOWAIT) };
        let has_ended = [CLD_EXITED, CLD_KILLED, CLD_DUMPED].contains(&how.si_code);
        // It can have said its word after the wait above and before its end. That is there by now.
        is_over = asked != 0 && errno() == ECHILD || asked == 0 && has_ended;
    }
    Err(Error::other("the process ended before its program could start"))
}

/// Whether the work starts with `SIGPIPE` ignored.
static IGNORES_PIPES: AtomicBool = AtomicBool::new(false);

/// Each work that starts from now on ignores `SIGPIPE` if this process does so now. A program in Rust calls this before its `main`: the
/// runtime ignores the signal there, and then nobody can tell with what the program was started.
pub fn starts_with_pipes_as_now() {
    let mut now: sigaction = unsafe { std::mem::zeroed() };
    let is_told = unsafe { sigaction(SIGPIPE, std::ptr::null(), &raw mut now) } == 0;
    IGNORES_PIPES.store(is_told && now.sa_sigaction == SIG_IGN, Relaxed);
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

/// Whether the kernel knows both flags of [`install`]: only then does it look for the filter, and here is none. And whether it lets
/// a process make the call of [`has_own_table`], which the profile of a container can refuse. Here that closes nothing.
pub fn can_listen() -> bool {
    let nowhere = std::ptr::null::<c_void>();
    let answer = unsafe { syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, NEW_LISTENER | WAIT_KILLABLE, nowhere) };
    answer != 0 && errno() == EFAULT && unsafe { syscall(SYS_close_range, LAST_DESCRIPTOR, LAST_DESCRIPTOR, 0) } == 0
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
        hear(&mut self.said, self.pid).map(drop)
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

    thread_local! {
        /// What comes after the next wait for a word, before the kernel is asked whether the child has ended.
        static BETWEEN: std::cell::RefCell<Option<Box<dyn FnOnce()>>> = const { std::cell::RefCell::new(None) };
    }

    pub fn comes_between() {
        if let Some(comes) = BETWEEN.take() {
            comes();
        }
    }

    /// A program that ends at once can do so right after the child said that it starts.
    #[test]
    fn a_child_that_said_its_word_and_ended_after_the_wait_for_it_is_heard() {
        let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let (from, mut to) = std::io::pipe().unwrap();
        let pid = unsafe { libc::fork() };
        if pid == 0 {
            unsafe {
                pause();
                _exit(0);
            }
        }
        BETWEEN.set(Some(Box::new(move || {
            std::io::Write::write_all(&mut to, &7_i32.to_ne_bytes()).unwrap();
            unsafe { kill(pid, SIGKILL) };
            while !crate::mem::is_dead(pid) {
                std::thread::sleep(std::time::Duration::from_millis(1));
            }
        })));
        let heard = hear(&mut File::from(OwnedFd::from(from)), pid).map_err(|error| error.to_string());
        wait(pid);
        assert_eq!(heard, Ok(7));
    }

    /// The child is killed before it says anything, while this process has the other end of the pipe too and may open no file. Then the kernel
    /// is all that says it.
    #[test]
    fn a_child_that_was_killed_at_once_is_no_wait_without_a_free_descriptor() {
        if !crate::mem::tests::is_alone_in(
            "child",
            "a_child_that_was_killed_at_once_is_no_wait_without_a_free_descriptor",
        ) {
            return;
        }
        let (from, _other) = std::io::pipe().unwrap();
        let mut from = File::from(OwnedFd::from(from));
        let pid = unsafe { libc::fork() };
        if pid == 0 {
            unsafe {
                pause();
                _exit(0);
            }
        }
        let none = rlimit { rlim_cur: 0, rlim_max: 1024 };
        assert_eq!(unsafe { setrlimit(RLIMIT_NOFILE, &raw const none) }, 0);
        assert_eq!(unsafe { kill(pid, SIGKILL) }, 0);
        let (say, said) = std::sync::mpsc::channel();
        std::thread::spawn(move || say.send(hear(&mut from, pid).is_err()));
        assert_eq!(said.recv_timeout(std::time::Duration::from_secs(5)), Ok(true), "it waits for a child that is dead");
    }

    /// Where the recorder traces, its tracer can have the child stopped for longer than a look takes.
    #[test]
    fn a_child_that_its_tracer_has_stopped_has_not_ended() {
        let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let (from, to) = std::io::pipe().unwrap();
        let mut from = File::from(OwnedFd::from(from));
        let pid = unsafe { libc::fork() };
        if pid == 0 {
            unsafe {
                pause();
                _exit(0);
            }
        }
        let (say, said) = std::sync::mpsc::channel();
        let traces = std::thread::spawn(move || unsafe {
            assert_eq!(ptrace(PTRACE_SEIZE, pid, 0, 0), 0);
            assert_eq!(ptrace(PTRACE_INTERRUPT, pid, 0, 0), 0);
            say.send(()).unwrap();
            std::thread::sleep(std::time::Duration::from_millis(300));
            assert_eq!(write(to.as_raw_fd(), 7i32.to_ne_bytes().as_ptr().cast(), 4), 4);
            kill(pid, SIGKILL);
        });
        said.recv().unwrap();
        let heard = hear(&mut from, pid).map_err(|error| error.to_string());
        traces.join().unwrap();
        wait(pid);
        assert_eq!(heard, Ok(7));
    }

    /// A process that has closed its first three descriptors gets those numbers for what it opens next, and the child puts the ends of
    /// the work there. The harness writes to them, so it is another process that closes them.
    #[test]
    fn a_work_has_its_own_ends_where_this_process_has_closed_the_first_three_descriptors() {
        let name = "child::tests::a_work_has_its_own_ends_where_this_process_has_closed_the_first_three_descriptors";
        if let Some(at) = std::env::var_os("OBSERVER_CLOSED") {
            for fd in 0..3 {
                unsafe { close(fd) };
            }
            let line = ["/bin/sh", "-c", "echo out; echo error >&2"].map(OsString::from);
            let said = start(&line, &std::env::temp_dir(), &[], None, None, true, true).and_then(|mut work| {
                work.go()?;
                let (_, from) = work.pipes.take().ok_or(Error::other("it has no pipes"))?;
                std::io::read_to_string(from)
            });
            std::fs::write(at, said.unwrap_or_else(|error| error.to_string())).unwrap();
            std::process::exit(0);
        }
        let at = std::env::temp_dir().join(format!("observer-closed-{}", std::process::id()));
        let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let mut other = std::process::Command::new(std::env::current_exe().unwrap());
        let mut other = other.args(["--exact", name]).env("OBSERVER_CLOSED", &at).spawn().unwrap();
        let begin = std::time::Instant::now();
        while other.try_wait().unwrap().is_none() && begin.elapsed().as_secs() < 20 {
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        let _ = other.kill();
        other.wait().unwrap();
        assert_eq!(std::fs::read_to_string(&at).unwrap_or_default(), "out\nerror\n");
        std::fs::remove_file(&at).unwrap();
    }

    /// A thread of the recorder's process writes a program and starts it, while a work is there that has not begun yet. Linux starts
    /// no program that anybody has open for writing, and keeps a lock of `flock` until the last copy of its descriptor is closed. And
    /// the recorder reads no file that somebody may still write.
    #[test]
    fn what_was_open_at_the_start_of_a_work_is_closed_for_all_before_that_begins() {
        use std::io::Write;
        use std::os::unix::fs::OpenOptionsExt;
        let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let at = std::env::temp_dir().join(format!("observer-written-{}", std::process::id()));
        let mut ways = vec![None];
        ways.extend(crate::notify::works().then(|| Some(Keeper::new().unwrap())));
        let mut came = Vec::new();
        for keeper in &ways {
            let mut program = File::options().create(true).write(true).truncate(true).mode(0o755).open(&at).unwrap();
            program.write_all(b"#!/bin/sh\nexit 7\n").unwrap();
            assert_eq!(unsafe { flock(program.as_raw_fd(), LOCK_EX) }, 0);
            let filter = keeper.as_ref().map(|_| crate::filter::build(crate::filter::RET_USER_NOTIF, &[], false));
            let dir = std::env::temp_dir();
            let work = start(&["/bin/true".into()], &dir, &[], keeper.as_ref(), filter, true, false).unwrap();
            drop(program);
            // Another test of this program can start one at the same moment, and has a copy for an instant.
            let begin = std::time::Instant::now();
            let ended = loop {
                match std::process::Command::new(&at).status() {
                    Err(error) if error.raw_os_error() == Some(ETXTBSY) && begin.elapsed().as_secs() < 5 => {}
                    ended => break ended.map(|ended| ended.code()),
                }
            };
            let again = File::open(&at).unwrap();
            let mut is_held = [true; 2];
            while is_held.contains(&true) && begin.elapsed().as_secs() < 10 {
                let is_locked = unsafe { flock(again.as_raw_fd(), LOCK_EX | LOCK_NB) } != 0;
                is_held = [is_locked, crate::answer::is_open_for_writing(&again) == Ok(true)];
            }
            drop(work);
            came.push((ended.map_err(|error| error.kind()), is_held));
        }
        assert_eq!(came, vec![(Ok(Some(7)), [false; 2]); ways.len()], "program, lock and writer, by each way");
        std::fs::remove_file(&at).unwrap();
    }

    /// After the wait, the number of the process can be another process's. Nothing of that one is stopped, ended or
    /// waited for.
    #[test]
    fn a_process_that_was_waited_for_ends_nobody_at_its_number() {
        let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let mut other = std::process::Command::new("sleep").arg("30").spawn().unwrap();
        let [go, said] = [File::open("/dev/null").unwrap(), File::open("/dev/null").unwrap()];
        let mut child =
            Child { pid: other.id().cast_signed(), pipes: None, listener: None, go: go.into(), said, waited: false };
        child.waited();
        child.kill();
        drop(child);
        assert_eq!(other.try_wait().unwrap(), None, "the other process at that number runs on");
        other.kill().unwrap();
        other.wait().unwrap();
    }
}
