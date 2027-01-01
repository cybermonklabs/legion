//! Lake's locks on what a build writes in a build directory, so that two builds that share one, as two checkouts that require
//! one package by its path do, and a `lake build` beside them, write the files of a module or of a native file one after the
//! other, never parts of two results.
//!
//! - A module's lock is `<build dir of its package>/stage/<module>.lock` (Lake's `Module.publicationLockFile`).
//! - A native file's lock is `<build dir>/stage/native/<path of the file in the build dir>.lock`, or `<file>.lock` where the
//!   file is in no package's build directory (`Internal.outputLockFile`).
//!
//! Each is an exclusive `flock` of a file that is opened to append, never written and never removed. The kernel frees it when the
//! process ends, and a child process does not get it (the standard library opens each file with close-on-exec). Only a writer
//! takes one: a compile or a step that puts its files in their places, a put-back, and what brings or takes files. This
//! process holds a lock until the engine lets the unit go ([`incremental::plugin::Plugin::let_go`]): what the store reads of the
//! files comes before that. The engine's thread only tries a lock, and a thread that waits for one holds none that is waited
//! for, so no two builds wait for each other. A compile that another build disturbed once holds the locks of its imports too, for
//! reading ([`Reading`]), and gives them back where it has to wait too long for one.

use crate::project::{Lib, Project};
use incremental::{Error, Result};
use std::collections::HashMap;
use std::fs::{File, OpenOptions, TryLockError};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::time::{Duration, Instant};

/// How long a build waits for a lock before it says so, once for each lock.
const SAYS_AFTER: Duration = Duration::from_secs(5);

/// How long a compile waits for the locks of its imports before that counts as a try that failed ([`Reading::take`]). Who puts
/// files there holds one for moments.
pub(crate) const READS_AFTER: Duration = Duration::from_secs(5);

/// How often a wait tries the lock once more.
const TRIES_EVERY: Duration = Duration::from_millis(20);

fn say_waits(file: &Path) {
    eprintln!("leanplug: waits for the lock {}, which another build holds", file.display());
}

/// The build directory of a library's package: the one in which its compiles have their own directories (`stages`).
fn build_dir(lib: &Lib) -> &Path {
    lib.stages.parent().unwrap_or(&lib.stages)
}

/// The lock file of the module `name` of this library.
pub(crate) fn of_module(lib: &Lib, name: &str) -> PathBuf {
    build_dir(lib).join("stage").join(format!("{name}.lock"))
}

/// The lock file of a native file.
pub(crate) fn of_native(project: &Project, file: &Path) -> PathBuf {
    for lib in &project.libs {
        let dir = build_dir(lib);
        if let Ok(below) = file.strip_prefix(dir) {
            return dir.join("stage/native").join(format!("{}.lock", below.display()));
        }
    }
    PathBuf::from(format!("{}.lock", file.display()))
}

fn open(file: &Path) -> std::io::Result<File> {
    if let Some(dir) = file.parent() {
        std::fs::create_dir_all(dir)?;
    }
    OpenOptions::new().append(true).create(true).open(file)
}

/// Raises the number of files that this process may have open to the most that the system gives it: each lock that it holds is
/// an open file, and a build can put back many thousand modules at once.
pub(crate) fn raise_open_files() {
    let mut limit = libc::rlimit { rlim_cur: 0, rlim_max: 0 };
    // SAFETY: getrlimit(2) and setrlimit(2) only read and write the limit that they are given.
    unsafe {
        if libc::getrlimit(libc::RLIMIT_NOFILE, &raw mut limit) == 0 && limit.rlim_cur < limit.rlim_max {
            limit.rlim_cur = limit.rlim_max;
            libc::setrlimit(libc::RLIMIT_NOFILE, &raw const limit);
        }
    }
}

fn failed(file: &Path, error: impl std::fmt::Display) -> Error {
    Error::new(format!("the lock {}: {error}", file.display()))
}

/// The locks that this process holds, each by its file.
#[derive(Default)]
pub(crate) struct Locks {
    held: Mutex<HashMap<PathBuf, File>>,
    /// Since when each lock that the engine asked for was busy, and whether this was said ([`Locks::try_take`]).
    busy: Mutex<HashMap<PathBuf, (Instant, bool)>>,
}

impl Locks {
    fn held(&self) -> std::sync::MutexGuard<'_, HashMap<PathBuf, File>> {
        self.held.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Whether this process holds the lock.
    pub(crate) fn holds(&self, file: &Path) -> bool {
        self.held().contains_key(file)
    }

    /// Takes the lock, and waits while another process holds it, which it says after [`SAYS_AFTER`]. Where this process holds
    /// it already, that serves.
    pub(crate) fn wait(&self, file: &Path) -> Result<()> {
        if self.holds(file) {
            return Ok(());
        }
        let handle = open(file).map_err(|error| failed(file, error))?;
        let (start, mut is_said) = (Instant::now(), false);
        loop {
            match handle.try_lock() {
                Ok(()) => break,
                Err(TryLockError::WouldBlock) => {
                    if !is_said && start.elapsed() >= SAYS_AFTER {
                        say_waits(file);
                        is_said = true;
                    }
                    std::thread::sleep(TRIES_EVERY);
                }
                Err(TryLockError::Error(error)) => return Err(failed(file, error)),
            }
        }
        self.held().insert(file.to_owned(), handle);
        Ok(())
    }

    /// Takes the lock where nobody holds it: whether this process holds it now. It waits for nothing.
    pub(crate) fn try_take(&self, file: &Path) -> Result<bool> {
        if self.holds(file) {
            return Ok(true);
        }
        let handle = match open(file) {
            Ok(handle) => handle,
            // The system gives this process no more files: it waits until it lets others go, as for a lock that is busy.
            Err(error) if error.raw_os_error() == Some(libc::EMFILE) => return Ok(false),
            Err(error) => return Err(failed(file, error)),
        };
        match handle.try_lock() {
            Ok(()) => {
                self.busy.lock().unwrap_or_else(PoisonError::into_inner).remove(file);
                self.held().insert(file.to_owned(), handle);
                Ok(true)
            }
            Err(TryLockError::WouldBlock) => {
                // The engine asks again later; after a while that is said, once.
                let mut busy = self.busy.lock().unwrap_or_else(PoisonError::into_inner);
                let (since, is_said) = busy.entry(file.to_owned()).or_insert((Instant::now(), false));
                if !*is_said && since.elapsed() >= SAYS_AFTER {
                    say_waits(file);
                    *is_said = true;
                }
                Ok(false)
            }
            Err(TryLockError::Error(error)) => Err(failed(file, error)),
        }
    }

    /// Frees the lock, where this process holds it.
    pub(crate) fn free(&self, file: &Path) {
        if let Some(handle) = self.held().remove(file) {
            // Before the close, so that nothing that has the file open keeps it.
            let _ = handle.unlock();
        }
    }
}

/// Shared holds of locks, taken while a compile here reads the files of its imports: no writer takes one of them meanwhile. They
/// go with it.
pub(crate) struct Reading {
    held: Vec<File>,
}

impl Reading {
    /// Takes a shared hold of each of these locks, and waits up to `limit` in all while others write there. Where one is still
    /// busy then, it holds none, and names that one. A lock that this process holds is not taken once more: nobody else writes
    /// there while it does.
    pub(crate) fn take(
        locks: &Locks,
        files: &[PathBuf],
        limit: Duration,
    ) -> Result<std::result::Result<Self, PathBuf>> {
        let (start, mut held) = (Instant::now(), Self { held: Vec::with_capacity(files.len()) });
        for file in files.iter().filter(|file| !locks.holds(file)) {
            let handle = match open(file) {
                Ok(handle) => handle,
                Err(error) if error.raw_os_error() == Some(libc::EMFILE) => return Ok(Err(file.clone())),
                Err(error) => return Err(failed(file, error)),
            };
            loop {
                match handle.try_lock_shared() {
                    Ok(()) => break,
                    Err(TryLockError::WouldBlock) if start.elapsed() < limit => std::thread::sleep(TRIES_EVERY),
                    Err(TryLockError::WouldBlock) => return Ok(Err(file.clone())),
                    Err(TryLockError::Error(error)) => return Err(failed(file, error)),
                }
            }
            held.held.push(handle);
        }
        Ok(Ok(held))
    }
}

impl Drop for Reading {
    fn drop(&mut self) {
        for handle in &self.held {
            let _ = handle.unlock();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn dir(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("leanplug-lock-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    /// A lock that one holder has is busy for a second one, also for a shared hold, and free again once the first frees it.
    #[test]
    fn a_lock_is_busy_until_its_holder_frees_it() {
        let dir = dir("busy");
        let file = dir.join("stage/A.lock");
        let (one, two) = (Locks::default(), Locks::default());
        assert!(one.try_take(&file).unwrap());
        assert!(one.try_take(&file).unwrap(), "its holder has it");
        assert!(!two.try_take(&file).unwrap());
        let files = std::slice::from_ref(&file);
        assert_eq!(Reading::take(&two, files, Duration::ZERO).unwrap().err(), Some(file.clone()));
        assert!(Reading::take(&one, files, Duration::ZERO).unwrap().is_ok(), "its holder reads");
        one.free(&file);
        assert!(two.try_take(&file).unwrap());
        two.free(&file);
        let reading = Reading::take(&two, files, Duration::ZERO).unwrap().unwrap();
        assert!(Reading::take(&two, files, Duration::ZERO).unwrap().is_ok(), "shared holds go together");
        assert!(!one.try_take(&file).unwrap());
        drop(reading);
        assert!(one.try_take(&file).unwrap());
        assert!(file.exists());
        std::fs::remove_dir_all(&dir).unwrap();
    }

    /// One that waits gets the lock once its holder frees it.
    #[test]
    fn a_wait_ends_when_the_holder_frees_the_lock() {
        let dir = dir("wait");
        let file = dir.join("stage/A.lock");
        let (one, two) = (Locks::default(), std::sync::Arc::new(Locks::default()));
        assert!(one.try_take(&file).unwrap());
        let waits = {
            let (two, file) = (two.clone(), file.clone());
            std::thread::spawn(move || two.wait(&file).unwrap())
        };
        std::thread::sleep(Duration::from_millis(100));
        assert!(!waits.is_finished());
        one.free(&file);
        waits.join().unwrap();
        assert!(two.holds(&file));
        // So does one that reads, where the lock is free before its time is over.
        let reads = {
            let file = file.clone();
            std::thread::spawn(move || Reading::take(&Locks::default(), &[file], READS_AFTER).unwrap().is_ok())
        };
        std::thread::sleep(Duration::from_millis(100));
        assert!(!reads.is_finished());
        two.free(&file);
        assert!(reads.join().unwrap());
        std::fs::remove_dir_all(&dir).unwrap();
    }
}
