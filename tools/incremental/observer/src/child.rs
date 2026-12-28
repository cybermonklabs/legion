//! Starts the work with the filter on it, and holds it until the recorder is ready.
//!
//! The child shares the recorder's table of descriptors until it is let go, so the listener that the filter gives it is the
//! recorder's too, under the same number. The usual ways to hand it over do not serve here: `pidfd_getfd` is refused by the
//! default profile of a container, and to send it over a socket is a call that the new filter already stops.

use crate::filter::Filter;
use libc::*;
use std::ffi::{CStr, CString, OsString};
use std::fs::File;
use std::io::{Error, Read, Result};
use std::os::fd::{AsRawFd, FromRawFd, IntoRawFd, OwnedFd};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::path::Path;

const SECCOMP_SET_MODE_FILTER: c_ulong = 1;
/// A listener for the filter's stops, and a wait that only a fatal signal ends. Without the second, a signal at the wrong
/// moment makes the call start again, and Go sends such signals all the time.
const NEW_LISTENER: c_ulong = 1 << 3;
const WAIT_KILLABLE: c_ulong = 1 << 5;

const CLOSE_RANGE_UNSHARE: c_uint = 2;
const CLOSE_RANGE_CLOEXEC: c_uint = 4;
/// Linux takes any greater number too. gVisor does not, and with one it can give a table that has nothing in it.
const LAST_DESCRIPTOR: c_uint = c_int::MAX as c_uint;

/// The child looks for this just before its program starts. A recorder that does not see that look sees nothing.
pub const CANARY: &CStr = c"/incremental-observer-canary";

/// A process that waits to be let go.
pub struct Child {
    pub pid: i32,
    /// The listener, where the filter has one.
    pub listener: Option<OwnedFd>,
    /// Its input and its output.
    pub pipes: Option<(File, File)>,
    go: OwnedFd,
    said: File,
    /// The child's own ends, which close here once it has a table of its own.
    ends: Vec<OwnedFd>,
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

/// Starts `command` in `dir` with exactly this environment. It waits until [`Child::go`]. `piped` gives it an input and an
/// output of its own, and beside them only the standard error of this process; else it has all that this process has open.
///
/// It ends with the thread that calls this.
pub fn start(
    command: &[OsString],
    dir: &Path,
    env: &[(String, OsString)],
    filter: Option<&Filter>,
    listens: bool,
    piped: bool,
) -> Result<Child> {
    let text = |bytes: Vec<u8>| CString::new(bytes).map_err(|_| Error::from_raw_os_error(EINVAL));
    let arguments = command.iter().map(|word| text(word.as_bytes().to_vec())).collect::<Result<Vec<_>>>()?;
    let given = env.iter().map(|(name, value)| text([name.as_bytes(), b"=", value.as_bytes()].concat()));
    let given = given.collect::<Result<Vec<_>>>()?;
    let dir = text(dir.as_os_str().to_owned().into_vec())?;
    let program = arguments.first().ok_or_else(|| Error::from_raw_os_error(EINVAL))?.as_ptr();
    let (arguments, given) = (pointers(&arguments), pointers(&given));
    let ((said, say), (hold, go)) = (pipe()?, pipe()?);
    let own = if piped { Some((pipe()?, pipe()?)) } else { None };
    let own_ends = own.as_ref().map(|((input, _), (_, output))| (input.as_raw_fd(), output.as_raw_fd()));
    let (say_to, wait_at) = (say.as_raw_fd(), hold.as_raw_fd());
    // SAFETY: a fork, but for the shared table. The child calls nothing that takes a lock or memory until its exec.
    let pid = unsafe { syscall(SYS_clone, CLONE_FILES | SIGCHLD, 0, 0, 0, 0) } as i32;
    if pid == 0 {
        unsafe {
            prctl(PR_SET_PDEATHSIG, SIGKILL);
            // The recorder's own program may ignore it, as each one written in Rust does.
            signal(SIGPIPE, SIG_DFL);
            let mut answer = if chdir(dir.as_ptr()) == 0 { 0 } else { -errno() };
            if let Some(filter) = filter
                && answer == 0
            {
                answer = install(filter, listens);
            }
            write(say_to, (&raw const answer).cast(), 4);
            let mut byte = 0u8;
            if answer < 0 || read(wait_at, (&raw mut byte).cast(), 1) != 1 {
                _exit(126);
            }
            // From here on the table is its own, so that its input and output are not those of the recorder. The profile of
            // a container can refuse `unshare`, whatever is asked of it. The second call closes nothing, since no descriptor
            // has that number, and it comes with a table of its own (Linux 5.9).
            let has_table = unshare(CLONE_FILES) == 0
                || syscall(SYS_close_range, LAST_DESCRIPTOR, LAST_DESCRIPTOR, CLOSE_RANGE_UNSHARE) == 0;
            let has_ends = |(input, output)| dup2(input, 0) >= 0 && dup2(output, 1) >= 0;
            if !has_table || !own_ends.is_none_or(has_ends) || (own_ends.is_some() && !close_the_rest()) {
                answer = -errno();
            }
            write(say_to, (&raw const answer).cast(), 4);
            if answer < 0 {
                _exit(126);
            }
            // By a call that hardly any program makes, so that hiding a common one does not hide this.
            syscall(SYS_faccessat, AT_FDCWD, CANARY.as_ptr(), F_OK);
            execvpe(program, arguments.as_ptr(), given.as_ptr());
            _exit(127);
        }
    }
    if pid < 0 {
        return Err(Error::last_os_error());
    }
    crate::mem::own(pid);
    let mut said = File::from(said);
    let answer = match hear(&mut said, pid) {
        Ok(answer) => answer,
        Err(error) => {
            wait(pid);
            return Err(error);
        }
    };
    // SAFETY: the filter made this descriptor in the table that both share, and nothing else has it.
    let listener = (listens && filter.is_some()).then(|| unsafe { OwnedFd::from_raw_fd(answer) });
    let mut ends = vec![say, hold];
    let pipes = own.map(|((input, to), (from, output))| {
        ends.extend([input, output]);
        (File::from(to), File::from(from))
    });
    Ok(Child { pid, listener, pipes, go, said, ends })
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

/// Waits for the next number that the child says: an error, if it is below zero. The pipe does not end with the child, since
/// this process has the other end too, so a child that is dead is asked for as well.
fn hear(said: &mut File, pid: i32) -> Result<i32> {
    loop {
        let mut poll = pollfd { fd: said.as_raw_fd(), events: POLLIN, revents: 0 };
        if unsafe { libc::poll(&raw mut poll, 1, 50) } == 1 {
            let mut answer = [0; 4];
            said.read_exact(&mut answer)?;
            let answer = i32::from_ne_bytes(answer);
            return if answer < 0 { Err(Error::from_raw_os_error(-answer)) } else { Ok(answer) };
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
        let mut answer = syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, flags, &raw const program) as i32;
        if answer < 0 && errno() == EINVAL && listens {
            // Linux before 5.19 does not know the second flag.
            answer = syscall(SYS_seccomp, SECCOMP_SET_MODE_FILTER, NEW_LISTENER, &raw const program) as i32;
        }
        if answer < 0 { -errno() } else { answer }
    }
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
        hear(&mut self.said, self.pid)?;
        self.ends.clear();
        Ok(())
    }

    /// Takes the listener out, for the threads that serve it.
    pub fn listener(&mut self) -> Option<i32> {
        self.listener.take().map(IntoRawFd::into_raw_fd)
    }
}

impl Child {
    /// Ends the process and all that is below it.
    pub fn kill(&mut self) {
        if self.pid > 0 {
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
    loop {
        let mut status = 0;
        let ended = unsafe { waitpid(pid, &raw mut status, 0) };
        if ended == pid {
            crate::mem::disown(pid);
            return code(status);
        }
        if ended < 0 && Error::last_os_error().raw_os_error() != Some(EINTR) {
            crate::mem::disown(pid);
            return 125;
        }
    }
}

/// How a process ended, as a shell says it.
pub fn code(status: i32) -> i32 {
    if WIFEXITED(status) { WEXITSTATUS(status) } else { 128 + WTERMSIG(status) }
}
