//! The digests of files that many compiles use, such as the shared libraries that they load. Reading such a file for each
//! compile costs more than all else that this program does for it.

use crate::toolchain::{Stamp, stamp_of};
use incremental::clock::TICK;
use incremental::world::copy;
use std::collections::HashMap;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::SystemTime;

/// What is known of one file. Who holds it reads the file, and the others wait for that.
type One<T> = Arc<Mutex<Option<(Stamp, T)>>>;

/// What was found in files, each read once for as long as it has the same stamp.
pub(crate) struct Found<T> {
    of: Mutex<HashMap<PathBuf, One<T>>>,
    #[cfg(test)]
    reads: std::sync::atomic::AtomicUsize,
}

impl<T> Default for Found<T> {
    fn default() -> Self {
        Self {
            of: Mutex::default(),
            #[cfg(test)]
            reads: std::sync::atomic::AtomicUsize::default(),
        }
    }
}

/// The SHA-256 of files.
pub(crate) type Digests = Found<String>;

impl Digests {
    /// The SHA-256 of the bytes of this file as it is now.
    pub(crate) fn of(&self, path: &Path) -> io::Result<String> {
        self.found(path, |path| copy(path, None))
    }
}

impl<T: Clone> Found<T> {
    /// What `read` finds in this file as it is now.
    pub(crate) fn found(&self, path: &Path, read: impl Fn(&Path) -> io::Result<T>) -> io::Result<T> {
        let one = {
            let mut of = self.of.lock().unwrap_or_else(PoisonError::into_inner);
            match of.get(path) {
                Some(one) => one.clone(),
                None => of.entry(path.to_owned()).or_default().clone(),
            }
        };
        let mut one = one.lock().unwrap_or_else(PoisonError::into_inner);
        let looked = SystemTime::now();
        let stamp = stamp_of(path);
        if let Some((then, found)) = &*one
            && Some(*then) == stamp
        {
            return Ok(found.clone());
        }
        *one = None;
        #[cfg(test)]
        self.reads.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let found = read(path)?;
        // As in `World::file`: a file that changed within a tick of the look can change again and keep its stamp.
        if let Some(stamp) = stamp.filter(|stamp| stamp_of(path) == Some(*stamp) && !is_since(stamp, looked - TICK)) {
            *one = Some((stamp, found.clone()));
        }
        Ok(found)
    }
}

/// Whether anything of a file with this stamp changed at this time or later. Who writes it can set the time of its bytes, and
/// not that of its state.
fn is_since(stamp: &Stamp, time: SystemTime) -> bool {
    let since = time.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    (stamp[5], stamp[6]) >= (since.as_secs().cast_signed(), i64::from(since.subsec_nanos()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::project::sha256;
    use std::fs::{self, File, FileTimes};

    fn scratch(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("leanplug-digests-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    /// How many times these read a file.
    fn reads(digests: &Digests) -> usize {
        digests.reads.load(std::sync::atomic::Ordering::Relaxed)
    }

    /// Writes a file and waits until its time is older than a tick.
    fn write(path: &Path, bytes: &[u8]) {
        fs::write(path, bytes).unwrap();
        std::thread::sleep(3 * TICK);
    }

    #[test]
    fn many_compiles_at_once_read_a_file_once() {
        let dir = scratch("once");
        let file = dir.join("lib.so");
        write(&file, b"code");
        let digests = Digests::default();
        std::thread::scope(|scope| {
            for _ in 0..8 {
                scope.spawn(|| (0..100).for_each(|_| assert_eq!(digests.of(&file).unwrap(), sha256(b"code"))));
            }
        });
        fs::remove_dir_all(&dir).unwrap();
        assert_eq!(reads(&digests), 1);
    }

    /// Another content of the same size, whose writer puts the time of its bytes back, in the same file and in a new one.
    #[test]
    fn a_file_that_changed_is_read_again() {
        let dir = scratch("again");
        let file = dir.join("lib.so");
        let digests = Digests::default();
        write(&file, b"one");
        let then = fs::metadata(&file).unwrap().modified().unwrap();
        assert_eq!(digests.of(&file).unwrap(), sha256(b"one"));
        write(&file, b"two");
        File::options().append(true).open(&file).unwrap().set_times(FileTimes::new().set_modified(then)).unwrap();
        assert_eq!(digests.of(&file).unwrap(), sha256(b"two"));
        write(&dir.join("new"), b"six");
        fs::rename(dir.join("new"), &file).unwrap();
        assert_eq!(digests.of(&file).unwrap(), sha256(b"six"));
        fs::remove_file(&file).unwrap();
        assert!(digests.of(&file).is_err(), "it is gone");
        write(&file, b"one");
        assert_eq!(digests.of(&file).unwrap(), sha256(b"one"));
        fs::remove_dir_all(&dir).unwrap();
    }

    /// A step makes a library again in the run in which it was read before: other bytes of the same size, with the same time of
    /// its bytes, in a new file or in the same one. Who asks right after that gets the new ones, whether what was read before
    /// was kept or was as new as this.
    #[test]
    fn a_library_that_is_built_again_is_read_again() {
        let dir = scratch("built");
        let (file, new) = (dir.join("lib.so"), dir.join("lib.so.tmp"));
        let digests = Digests::default();
        for round in 0..40_u32 {
            let (is_kept, is_new_file) = (round % 4 < 2, round % 2 == 0);
            let bytes = [round.to_le_bytes(), (!round).to_le_bytes()];
            fs::write(&file, bytes[0]).unwrap();
            if is_kept {
                std::thread::sleep(3 * TICK);
            }
            assert_eq!(digests.of(&file).unwrap(), sha256(&bytes[0]), "round {round}");
            let before = reads(&digests);
            assert_eq!(digests.of(&file).unwrap(), sha256(&bytes[0]), "round {round}");
            assert!(!is_kept || reads(&digests) == before, "round {round}: it is kept");
            let then = FileTimes::new().set_modified(fs::metadata(&file).unwrap().modified().unwrap());
            let to = if is_new_file { &new } else { &file };
            fs::write(to, bytes[1]).unwrap();
            File::options().append(true).open(to).unwrap().set_times(then).unwrap();
            if is_new_file {
                fs::rename(&new, &file).unwrap();
            }
            assert_eq!(digests.of(&file).unwrap(), sha256(&bytes[1]), "round {round}");
        }
        fs::remove_dir_all(&dir).unwrap();
    }

    /// Two contents of one size, written right after each other in the same file, can have one stamp. So what was read right
    /// after a write is not kept.
    #[test]
    fn what_was_read_right_after_a_write_is_read_again() {
        let dir = scratch("tick");
        let file = dir.join("lib.so");
        let digests = Digests::default();
        for round in 0..400_u32 {
            let bytes = [round.to_le_bytes(), (!round).to_le_bytes()];
            for bytes in &bytes {
                fs::write(&file, bytes).unwrap();
                assert_eq!(digests.of(&file).unwrap(), sha256(bytes), "round {round}");
            }
        }
        fs::remove_dir_all(&dir).unwrap();
    }
}
