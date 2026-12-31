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
use crate::keeper::{self, Both, Setup};
use libc::*;
use std::ffi::{CStr, CString, OsStr, OsString};
use std::fs::File;
use std::io::{Error, Read, Result};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::path::Path;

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

/// What the keeper and the child say to this process.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Word {
    /// One of them could not do its part.
    Failed(i32),
    /// The child is there, with its number and its listener or 0, and nobody but this process has anything open that this one had.
    Born(i32, i32),
    /// Its next step is the start of its program.
    Ready,
    /// It has ended, with this status.
    Ended(i32),
}

impl Word {
    pub fn bytes(self) -> [u8; 12] {
        let words = match self {
            Word::Failed(error) => [0, error, 0],
            Word::Born(pid, listener) => [1, pid, listener],
            Word::Ready => [2, 0, 0],
            Word::Ended(status) => [3, status, 0],
        };
        let mut all = [0; 12];
        for (place, word) in all.as_chunks_mut::<4>().0.iter_mut().zip(words) {
            *place = word.to_ne_bytes();
        }
        all
    }

    fn of(bytes: [u8; 12]) -> Self {
        let word = |at: usize| i32::from_ne_bytes([bytes[at], bytes[at + 1], bytes[at + 2], bytes[at + 3]]);
        match word(0) {
            0 => Word::Failed(word(4)),
            1 => Word::Born(word(4), word(8)),
            2 => Word::Ready,
            _ => Word::Ended(word(4)),
        }
    }
}

/// How the work is started, beside what it is.
#[derive(Clone, Copy, Debug)]
pub struct How<'a> {
    /// It gets an input and an output of its own. Else it has all that this process has open.
    pub piped: bool,
    /// Its standard error goes into its output too, where it is piped.
    pub errors_into_output: bool,
    /// It has the session of this process, with its terminal, and its standard error where nothing else is said. Else it has a session
    /// of its own, and where it is piped its standard error is a pipe too.
    pub terminal: bool,
    /// A file whose lock is held as long as anything of the work is there, also once this process is gone.
    pub lock: Option<&'a File>,
}

/// A process that waits to be let go, with its keeper.
pub struct Child {
    pub pid: i32,
    /// The process between this one and the work ([`keeper`]), until this process has waited for it.
    pub keeper: Option<i32>,
    /// Its input and its output.
    pub pipes: Option<(File, File)>,
    /// What it writes to its standard error, where that is a pipe of its own.
    pub errors: Option<File>,
    /// Where its stops come, if its filter has a listener.
    pub listener: Option<OwnedFd>,
    go: OwnedFd,
    said: File,
    /// Why something of the work can still be there though its keeper has ended ([`Child::lost`]).
    lost: Option<Lost>,
}

/// All that the child needs. After the fork it may take no memory and no lock.
struct Plan<'a> {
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
    /// Its input, its output, and its standard error where that is not this process's.
    ends: Option<(OwnedFd, OwnedFd)>,
    errors: Option<OwnedFd>,
    how: How<'a>,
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

/// Starts `command` in `dir` with exactly this environment, and with a keeper that ends with it. It waits until [`Child::go`]. With
/// `listens` its filter has a listener.
pub fn start(
    command: &[OsString],
    dir: &Path,
    env: &[(impl AsRef<OsStr>, OsString)],
    filter: Option<Filter>,
    listens: bool,
    how: How,
) -> Result<Child> {
    let text = |bytes: Vec<u8>| CString::new(bytes).map_err(|_| Error::from_raw_os_error(EINVAL));
    let arguments = command.iter().map(|word| text(word.as_bytes().to_vec())).collect::<Result<Vec<_>>>()?;
    let given = env.iter().map(|(name, value)| text([name.as_ref().as_bytes(), b"=", value.as_bytes()].concat()));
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
    let (mut ends, mut pipes, mut errors, mut its_errors) = (None, None, None, None);
    if how.piped {
        let ((input, to), (from, output)) = (pipe()?, pipe()?);
        if how.errors_into_output {
            its_errors = Some(output.try_clone()?);
        } else if !how.terminal {
            let (from, to) = pipe()?;
            (errors, its_errors) = (Some(File::from(from)), Some(to));
        }
        (ends, pipes) = (Some((input, output)), Some((File::from(to), File::from(from))));
    }
    let mask = block(&all_signals());
    let (go_is, said) = (go.as_raw_fd(), File::from(said));
    let plan = Plan {
        arguments,
        given,
        places,
        dir,
        filter,
        listens,
        say,
        hold,
        go: go_is,
        ends,
        errors: its_errors,
        how,
        mask,
    };
    let what = if plan.filter.is_some() { "watched" } else { "started" };
    let keeper = fork(&plan);
    block(&mask);
    let keeper = keeper?;
    crate::mem::keeps(keeper);
    let mut child = Child { pid: 0, keeper: Some(keeper), pipes, errors, listener: None, go, said, lost: None };
    let born = child.hear();
    // With it go this process's copies of the child's ends. Until the child has said something, they can be the child's own.
    drop(plan);
    let failed = match born {
        Ok(Word::Born(pid, listener)) => {
            child.pid = pid;
            // SAFETY: the filter of the child made it in the table that was this process's too, and nothing else has it.
            child.listener = listens.then(|| unsafe { OwnedFd::from_raw_fd(listener) });
            return Ok(child);
        }
        Ok(word) => ended_early(word),
        Err(error) => error,
    };
    Err(Error::new(failed.kind(), format!("the work can not be {what}: {failed}")))
}

const TOO_EARLY: &str = "the process ended before its program could start";

/// What a word means that comes in place of the one that the child says there.
fn ended_early(word: Word) -> Error {
    match word {
        Word::Failed(error) => Error::from_raw_os_error(error),
        _ => Error::other(TOO_EARLY),
    }
}

/// The paths at which the child tries to start `program`, in order, as `execvp` does in a process that has exactly the
/// environment `env`: the path itself where it has a slash, else the program in each directory of `PATH` there
/// (`/bin:/usr/bin` where it has none, as glibc takes), an empty one being this directory. `execvpe` of glibc would look
/// in the `PATH` of this process instead, and Lake looks in that of the step.
fn places(program: &[u8], env: &[(impl AsRef<OsStr>, OsString)]) -> Result<Vec<CString>> {
    let text = |bytes: Vec<u8>| CString::new(bytes).map_err(|_| Error::from_raw_os_error(EINVAL));
    if program.is_empty() {
        return Err(Error::from_raw_os_error(ENOENT));
    }
    if program.contains(&b'/') {
        return Ok(vec![text(program.to_vec())?]);
    }
    let path = env
        .iter()
        .find(|(name, _)| name.as_ref() == "PATH")
        .map_or(&b"/bin:/usr/bin"[..], |(_, value)| value.as_bytes());
    let dirs = path.split(|byte| *byte == b':').map(|dir| if dir.is_empty() { &b"."[..] } else { dir });
    dirs.map(|dir| text([dir, b"/", program].concat())).collect()
}

/// Says why the program of this command can not start in this directory, as far as that can be known before: its place is empty, or
/// nobody may run what is there. Else the one that starts it hears only that it has ended.
pub fn may_start(command: &[OsString], dir: &Path, env: &[(impl AsRef<OsStr>, OsString)]) -> Result<()> {
    let program = command.first().ok_or_else(|| Error::from_raw_os_error(EINVAL))?;
    let mut failed = Error::from_raw_os_error(ENOENT);
    for place in places(program.as_bytes(), env)? {
        // The work goes to that directory before it starts the program.
        let place = CString::new(dir.join(OsStr::from_bytes(place.as_bytes())).into_os_string().into_vec())?;
        if unsafe { faccessat(AT_FDCWD, place.as_ptr(), X_OK, AT_EACCESS) } == 0 {
            return Ok(());
        }
        let error = Error::last_os_error();
        if error.raw_os_error() == Some(EACCES) {
            failed = error;
        }
    }
    Err(failed)
}

/// Forks this thread, in which all signals have to be blocked. That is the keeper, which makes the child. Gives its number.
///
/// Where the filter is to have a listener, both have this process's table of descriptors, and nothing in the plan may be closed until
/// the child says that it and the keeper have one of their own. Only where it is killed in that moment, the listener stays open here
/// and nobody knows its number: one descriptor, with nobody left whose stops could come there.
///
/// From its own table on each has a copy of all that is open here. The keeper closes it at once, and so does a work with an input and
/// an output of its own ([`let_go_of_the_rest`]), before the child says that it is there. Any other work has it until its program
/// starts.
fn fork(plan: &Plan) -> Result<i32> {
    let (arguments, given, places) = (pointers(&plan.arguments), pointers(&plan.given), pointers(&plan.places));
    // The words for `sh` where a program has no `#!`: its path comes in place of the second.
    let script = std::cell::RefCell::new(vec![c"/bin/sh".as_ptr(), std::ptr::null()]);
    script.borrow_mut().extend_from_slice(&arguments[1..]);
    let (by, say) = (std::process::id().cast_signed(), plan.say.as_raw_fd());
    let How { terminal, lock, .. } = plan.how;
    let holds = lock.map_or(-1, AsRawFd::as_raw_fd);
    let setup = Setup { by, say, shares: plan.listens, terminal, watched: plan.filter.is_some(), holds };
    let shares = if plan.listens { CLONE_FILES } else { 0 };
    let places = &places[..places.len() - 1];
    // SAFETY: neither the keeper nor the child calls anything that takes a lock or memory.
    let work: &dyn Fn(&Both) =
        &|both| unsafe { be_the_child(plan, both, &arguments, &given, places, &mut script.borrow_mut()) };
    match unsafe { syscall(SYS_clone, SIGCHLD | shares, 0, 0, 0, 0) } as i32 {
        0 => unsafe { keeper::keep(&setup, work) },
        pid if pid < 0 => Err(Error::last_os_error()),
        pid => Ok(pid),
    }
}

/// What the child does until its program starts.
unsafe fn be_the_child(
    plan: &Plan,
    both: &Both,
    arguments: &[*const c_char],
    given: &[*const c_char],
    places: &[*const c_char],
    script: &mut [*const c_char],
) -> ! {
    unsafe {
        prctl(PR_SET_PDEATHSIG, SIGKILL);
        if getppid() != both.keeper {
            _exit(126);
        }
        // The recorder's own program may ignore it, as each one written in Rust does.
        signal(SIGPIPE, SIG_DFL);
        let say = |word: Word| {
            let bytes = word.bytes();
            write(plan.say.as_raw_fd(), bytes.as_ptr().cast(), bytes.len());
            if let Word::Failed(_) = word {
                _exit(126);
            }
        };
        // Until the table is its own, each number in it is the recorder's too, and the child closes none but the listener that it made.
        let listener = plan.filter.as_ref().map_or(0, |filter| install(filter, plan.listens));
        if listener < 0 {
            say(Word::Failed(-listener));
        }
        if plan.listens && !has_own_table() {
            let error = errno();
            close(listener);
            say(Word::Failed(error));
        }
        // Else the wait below never ends where the recorder ended before the first line.
        close(plan.go);
        let_go_of_the_rest(plan);
        both.alone();
        say(Word::Born(getpid(), listener));
        let mut byte = 0u8;
        if read(plan.hold.as_raw_fd(), (&raw mut byte).cast(), 1) != 1 {
            _exit(126);
        }
        // The filter is there and a tracer too, so either way of watching sees this one. It asks whether the work may begin here.
        if fchdir(plan.dir.as_raw_fd()) != 0 {
            say(Word::Failed(errno()));
        }
        let has_ends = plan.ends.as_ref().is_none_or(|(input, output)| {
            dup2(input.as_raw_fd(), 0) >= 0
                && dup2(output.as_raw_fd(), 1) >= 0
                && plan.errors.as_ref().is_none_or(|errors| dup2(errors.as_raw_fd(), 2) >= 0)
                && close_the_rest()
        });
        say(if has_ends { Word::Ready } else { Word::Failed(errno()) });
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
    let errors = plan.errors.as_ref().unwrap_or(output);
    let mut own = [&plan.dir, &plan.say, &plan.hold, input, output, errors].map(|one| one.as_raw_fd().cast_unsigned());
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

/// Why something that a work started can still be there though the work is over.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Lost {
    /// Somebody killed the process that watches over the work and ends all of it. The first process of the work ends with that one.
    /// What it had started can go on, and nobody can find all of it.
    Killed,
    /// That process was not allowed to end some of them.
    Refused,
}

impl std::fmt::Display for Lost {
    fn fmt(&self, to: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        to.write_str(match self {
            Self::Killed => "the process that watches over this one was killed, by it or from outside",
            Self::Refused => "the process that watches over this one may not end all that it started",
        })
    }
}

impl Child {
    /// Waits for the next word. The pipe ends with the keeper, but not always at once, since another process that this one started at
    /// the same moment has the other end too until its program starts. So a keeper that is dead is asked for as well, which takes a free
    /// descriptor: without one this goes on until the other process lets go too.
    fn hear(&mut self) -> Result<Word> {
        let (mut pause, mut is_dead) = (50, false);
        loop {
            let mut poll = pollfd { fd: self.said.as_raw_fd(), events: POLLIN, revents: 0 };
            let mut word = [0; 12];
            if unsafe { libc::poll(&raw mut poll, 1, pause) } == 1 {
                match self.said.read_exact(&mut word) {
                    Ok(()) => return Ok(Word::of(word)),
                    Err(_) => break,
                }
            }
            if is_dead {
                break;
            }
            // Its last word can have come since the look above.
            is_dead = self.keeper.is_none_or(crate::mem::is_dead);
            pause = if is_dead { 0 } else { (pause * 2).min(500) };
        }
        Err(Error::other(TOO_EARLY))
    }

    /// Lets the work start, once somebody serves its stops.
    pub fn go(&mut self) -> Result<()> {
        if unsafe { write(self.go.as_raw_fd(), b"g".as_ptr().cast(), 1) } != 1 {
            return Err(Error::last_os_error());
        }
        match self.hear()? {
            Word::Ready => Ok(()),
            word => Err(ended_early(word)),
        }
    }

    /// Waits for the first process of the work, and says how it ended. What it started can live on until [`Child::kill`]. It is to
    /// be asked once.
    pub fn wait(&mut self) -> i32 {
        match self.hear() {
            Ok(Word::Ended(status)) => code(status),
            // It ends with its keeper.
            _ => 128 + SIGKILL,
        }
    }

    /// Ends the process and all that is below it. Only the keeper is told, so no number is used that can be another process's by now.
    pub fn kill(&mut self) {
        self.end(keeper::END);
    }

    /// Asks the process and all that is below it to end, as Ctrl-C does, and ends what is still there a while later.
    pub fn interrupt(&mut self) {
        self.end(keeper::ASK);
    }

    fn end(&mut self, how: c_int) {
        let Some(keeper) = self.keeper.take() else { return };
        let mut status = 0;
        unsafe {
            // It is a child of this process that nobody else waits for, so the number is its own, also where it has ended.
            libc::kill(keeper, how);
            while waitpid(keeper, &raw mut status, 0) < 0 && errno() == EINTR {}
        }
        crate::mem::keeps_no_more(keeper);
        self.lost = if WIFSIGNALED(status) { Some(Lost::Killed) } else { (status != 0).then_some(Lost::Refused) };
    }

    /// Why nobody can say that all of the work is gone, once its keeper has ended.
    pub fn lost(&mut self) -> Option<Lost> {
        // SAFETY: zero is a value of each field, and the call writes only to this. The keeper stays unburied.
        let has_ended = |keeper: i32| unsafe {
            let mut about: siginfo_t = std::mem::zeroed();
            let how = WEXITED | WNOHANG | WNOWAIT;
            waitid(P_PID, keeper.cast_unsigned(), &raw mut about, how) == 0 && about.si_pid() != 0
        };
        if self.keeper.is_some_and(has_ended) {
            self.kill();
        }
        self.lost
    }
}

impl Drop for Child {
    fn drop(&mut self) {
        self.kill();
    }
}

/// How a process ended, as a shell says it.
pub fn code(status: i32) -> i32 {
    if WIFEXITED(status) { WEXITSTATUS(status) } else { 128 + WTERMSIG(status) }
}

#[cfg(test)]
mod tests {
    use super::*;

    const NOTHING: [(OsString, OsString); 0] = [];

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
            let said = |errors_into_output, terminal| {
                let how = How { piped: true, errors_into_output, terminal, lock: None };
                let mut work = start(&line, &std::env::temp_dir(), &NOTHING, None, false, how)?;
                work.go()?;
                let (_, from) = work.pipes.take().ok_or(Error::other("it has no pipes"))?;
                let errors = work.errors.take().map(std::io::read_to_string).transpose()?;
                Ok::<_, Error>(format!("{:?} {errors:?}\n", std::io::read_to_string(from)?))
            };
            let all = [said(true, true), said(false, false)].map(|said| said.unwrap_or_else(|error| error.to_string()));
            std::fs::write(at, all.concat()).unwrap();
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
        let said = std::fs::read_to_string(&at).unwrap_or_default();
        assert_eq!(said, "\"out\\nerror\\n\" None\n\"out\\n\" Some(\"error\\n\")\n");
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
        let ways = [false, true].into_iter().filter(|listens| !listens || crate::notify::works());
        let mut came = Vec::new();
        for listens in ways.clone() {
            let mut program = File::options().create(true).write(true).truncate(true).mode(0o755).open(&at).unwrap();
            program.write_all(b"#!/bin/sh\nexit 7\n").unwrap();
            assert_eq!(unsafe { flock(program.as_raw_fd(), LOCK_EX) }, 0);
            let filter = listens.then(|| crate::filter::build(crate::filter::RET_USER_NOTIF, &[], false));
            let how = How { piped: true, errors_into_output: false, terminal: false, lock: None };
            let work = start(&["/bin/true".into()], &std::env::temp_dir(), &NOTHING, filter, listens, how).unwrap();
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
        assert_eq!(came, vec![(Ok(Some(7)), [false; 2]); ways.count()], "program, lock and writer, by each way");
        std::fs::remove_file(&at).unwrap();
    }

    /// After the wait, the number of the process can be another process's. Nothing of that one is ended or waited for: only the
    /// keeper is told, and nobody once that was waited for.
    #[test]
    fn a_process_that_was_waited_for_ends_nobody_at_its_number() {
        let _alone = crate::mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let mut other = std::process::Command::new("sleep").arg("30").spawn().unwrap();
        let how = How { piped: true, errors_into_output: false, terminal: false, lock: None };
        let mut child = start(&["/bin/true".into()], &std::env::temp_dir(), &NOTHING, None, false, how).unwrap();
        child.kill();
        assert_eq!(child.keeper, None);
        child.pid = other.id().cast_signed();
        child.kill();
        drop(child);
        assert_eq!(other.try_wait().unwrap(), None, "the other process at that number runs on");
        other.kill().unwrap();
        other.wait().unwrap();
    }
}
