//! Reads files in the process of a host without a trace in it.
//!
//! A host can have the same file open and hold a lock of `fcntl(2)` on it, as each program with a database does. Such a lock
//! is gone as soon as the process closes *any* handle of the file, also one that was opened only to read. The next process
//! that opens the database then takes itself for the only one, and damages it.
//!
//! Linux keeps these locks by the table of open files, which the threads of a process share. So each thread that reads files
//! gets a companion with a table of its own, and waits while the companion opens, reads and closes there. What the host has
//! open is not in that table: a copy of a handle would keep a pipe from its end, and a lock of `flock(2)` or the space of a
//! removed file from being free after the host closed it.
//!
//! A host can start a thread for each piece of its work. A companion has nothing of the thread that it reads for, so the
//! next one gets it where that ended.
//!
//! Where the system gives a thread no table of its own, a file that the process has open has no answer, and no other thread
//! may open it in the moment between that look and the end of the reading.

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::fs::{self, File};
use std::io::{self, ErrorKind};
use std::mem::ManuallyDrop;
use std::os::fd::{FromRawFd, RawFd};
use std::os::unix::fs::MetadataExt;
use std::panic::{AssertUnwindSafe, catch_unwind, resume_unwind};
use std::path::Path;
use std::sync::Mutex;
use std::sync::mpsc::{Receiver, Sender, channel};

/// How a thread reads files.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Opens {
    /// In its companion, where the system allows one.
    Apart,
    /// Itself: for a process that is the engine's own.
    Here,
    /// Itself, and only what this process does not have open, as where the system allows no companion.
    NotOpen,
}

thread_local! {
    static OPENS: Cell<Opens> = const { Cell::new(Opens::Apart) };
    static COMPANION: RefCell<Option<Result<Lent, String>>> = const { RefCell::new(None) };
}

/// The companions of threads that ended.
static IDLE: Mutex<Vec<Companion>> = Mutex::new(Vec::new());

/// So many of them wait for the next thread. The others end.
const MOST_IDLE: usize = 16;

/// The companion of a thread for as long as that runs.
struct Lent(ManuallyDrop<Companion>);

impl Lent {
    /// One that waits, or a new one.
    fn get() -> io::Result<Self> {
        // The lock is only tried: in the copy after a `fork(2)` it can be held by a thread that is not there.
        while let Some(companion) = IDLE.try_lock().ok().and_then(|mut idle| idle.pop()) {
            // That copy has the list of its parent too, and not the threads.
            if companion.is_of_this_process() {
                return Ok(Self(ManuallyDrop::new(companion)));
            }
        }
        Companion::start().map(|companion| Self(ManuallyDrop::new(companion)))
    }
}

impl Drop for Lent {
    fn drop(&mut self) {
        // SAFETY: nothing uses it after this.
        let companion = unsafe { ManuallyDrop::take(&mut self.0) };
        if companion.is_of_this_process()
            && let Ok(mut idle) = IDLE.try_lock()
            && idle.len() < MOST_IDLE
        {
            idle.push(companion);
        }
    }
}

/// Says how this thread reads files from now on.
pub fn set(opens: Opens) {
    OPENS.set(opens);
}

/// Runs `read`, which opens the file at `path`, reads it and closes it, so that no lock of the host is lost by it. Nothing
/// that it opened may outlive it. Fails with [`ErrorKind::ResourceBusy`], and says why, where only a loss would be left.
pub fn apart<T: Send>(path: &Path, read: impl FnOnce() -> io::Result<T> + Send) -> io::Result<T> {
    let why = match OPENS.get() {
        Opens::Here => return read(),
        Opens::NotOpen => "it was told that there is no other way".to_owned(),
        // The companion is another thread, with other handles.
        Opens::Apart if path.starts_with("/proc/thread-self") => "the path names the thread that asks".to_owned(),
        Opens::Apart => {
            let mut read = Some(read);
            let found = COMPANION.with_borrow_mut(|companion| {
                if companion.as_ref().is_none_or(|one| one.as_ref().is_ok_and(|one| !one.0.is_of_this_process())) {
                    let why = |error| format!("the system gives no thread a table of open files of its own: {error}");
                    *companion = Some(Lent::get().map_err(why));
                }
                match companion.as_ref() {
                    Some(Ok(companion)) => Ok(companion.0.run(read.take())),
                    Some(Err(why)) => Err(why.clone()),
                    None => Err(String::new()),
                }
            });
            match (found, read) {
                (Ok(Some(done)), _) => return done.unwrap_or_else(|panic| resume_unwind(panic)),
                (Err(why), Some(read)) => return if_not_open(path, &why, read),
                _ => return Err(io::Error::other("the thread that reads files ended")),
            }
        }
    };
    if_not_open(path, &why, read)
}

fn if_not_open<T>(path: &Path, why: &str, read: impl FnOnce() -> io::Result<T>) -> io::Result<T> {
    if is_open_here(path)? {
        let what = "is open in the process that asks, and was not read, since that process would lose its locks on it";
        return Err(io::Error::new(ErrorKind::ResourceBusy, format!("{what}: {why}")));
    }
    read()
}

/// Whether this process has the file open. Fails where nobody can tell.
fn is_open_here(path: &Path) -> io::Result<bool> {
    let there = fs::metadata(path)?;
    let handles = if cfg!(target_os = "linux") { "/proc/self/fd" } else { "/dev/fd" };
    for entry in fs::read_dir(handles)? {
        let Some(number) = entry?.file_name().to_str().and_then(|name| name.parse::<RawFd>().ok()) else { continue };
        // SAFETY: it only asks what the handle is of, and never closes it. A handle that is gone meanwhile gives an error.
        let file = ManuallyDrop::new(unsafe { File::from_raw_fd(number) });
        if file.metadata().is_ok_and(|one| (one.dev(), one.ino()) == (there.dev(), there.ino())) {
            return Ok(true);
        }
    }
    Ok(false)
}

type Work = Box<dyn FnOnce() + Send>;

/// A thread with its own table of open files. It ends when this is dropped.
struct Companion {
    /// Another process has a copy of this after a `fork(2)`, and not the thread.
    process: u32,
    ends: ManuallyDrop<(Sender<Work>, Receiver<io::Result<()>>)>,
}

impl Companion {
    fn start() -> io::Result<Self> {
        let (work, to_do) = channel::<Work>();
        let (done, ended) = channel();
        // A signal for the process goes to any thread that does not block it. The handler of a host can write to a handle that
        // is not in this table, as that of a scripting language does, and its loop would never hear of the signal.
        let started = without_signals(|| {
            std::thread::Builder::new().name("reads-files".to_owned()).spawn(move || {
                let own = own_table();
                let is_refused = own.is_err();
                if done.send(own).is_err() || is_refused {
                    return;
                }
                for work in to_do {
                    work();
                    if done.send(Ok(())).is_err() {
                        return;
                    }
                }
            })
        });
        started?;
        ended.recv().map_err(io::Error::other)??;
        Ok(Self { process: std::process::id(), ends: ManuallyDrop::new((work, ended)) })
    }

    fn is_of_this_process(&self) -> bool {
        self.process == std::process::id()
    }

    /// What `read` gives there, or `None` where the thread is gone.
    fn run<T: Send>(
        &self,
        read: Option<impl FnOnce() -> io::Result<T> + Send>,
    ) -> Option<Result<io::Result<T>, Box<dyn Any + Send>>> {
        let read = read?;
        let mut found = None;
        let work: Box<dyn FnOnce() + Send + '_> = Box::new(|| found = Some(catch_unwind(AssertUnwindSafe(read))));
        // SAFETY: what the work borrows lives until this returns. This waits until the work was run, or until the thread
        // dropped its end of the channel, which it does after it dropped the work.
        let work = unsafe { std::mem::transmute::<Box<dyn FnOnce() + Send + '_>, Work>(work) };
        let is_run = self.ends.0.send(work).is_ok() && self.ends.1.recv().is_ok();
        found.filter(|_| is_run)
    }
}

impl Drop for Companion {
    fn drop(&mut self) {
        // In the copy after a `fork(2)` nobody is there who would let go of a lock within the channels.
        if self.is_of_this_process() {
            // SAFETY: nothing uses them after this.
            unsafe { ManuallyDrop::drop(&mut self.ends) }
        }
    }
}

/// Runs this while the thread blocks all signals, which the threads that it starts then do for as long as they live.
#[cfg(target_os = "linux")]
fn without_signals<T>(run: impl FnOnce() -> T) -> T {
    let mut before = std::mem::MaybeUninit::<libc::sigset_t>::uninit();
    // SAFETY: both sets are written before they are read, and live until the calls return.
    let is_set = unsafe {
        let mut all = std::mem::MaybeUninit::<libc::sigset_t>::uninit();
        libc::sigfillset(all.as_mut_ptr());
        libc::pthread_sigmask(libc::SIG_SETMASK, all.as_ptr(), before.as_mut_ptr()) == 0
    };
    let done = run();
    if is_set {
        // SAFETY: the call before wrote it.
        unsafe { libc::pthread_sigmask(libc::SIG_SETMASK, before.as_ptr(), std::ptr::null_mut()) };
    }
    done
}

#[cfg(not(target_os = "linux"))]
fn without_signals<T>(run: impl FnOnce() -> T) -> T {
    run()
}

/// Gives this thread a table of open files with nothing in it that the process has open.
#[cfg(target_os = "linux")]
fn own_table() -> io::Result<()> {
    let (first, last) = (0 as libc::c_uint, libc::c_uint::MAX);
    // SAFETY: from here on this thread has no handle that it did not open itself.
    if unsafe { libc::syscall(libc::SYS_close_range, first, last, libc::CLOSE_RANGE_UNSHARE) } != 0 {
        let error = io::Error::last_os_error();
        return Err(io::Error::new(error.kind(), format!("close_range: {error}")));
    }
    // What is printed here by mistake must not go into a file that gets the number of the error output.
    for _ in 0..3 {
        let _ = ManuallyDrop::new(File::options().read(true).write(true).open("/dev/null")?);
    }
    Ok(())
}

#[cfg(not(target_os = "linux"))]
fn own_table() -> io::Result<()> {
    Err(io::Error::new(ErrorKind::Unsupported, "only Linux does"))
}
