//! The digests of files that many compiles use, such as the shared libraries that they load. Reading such a file for each
//! compile costs more than all else that this program does for it.

use crate::toolchain::{Stamp, stamp_of};
use incremental::clock::read_for;
use incremental::world::{copy, digest_and_held, may_be_in_a_write};
use std::collections::HashMap;
use std::io;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::SystemTime;

/// What is known of one file. Who holds it reads the file, and the others wait for that.
type One = Arc<Mutex<Option<(Stamp, String)>>>;

/// The SHA-256 of files, each read once for as long as it has the same stamp.
#[derive(Default)]
pub(crate) struct Digests {
    of: Mutex<HashMap<PathBuf, One>>,
    #[cfg(test)]
    reads: std::sync::atomic::AtomicUsize,
}

impl Digests {
    /// The SHA-256 of the bytes of this file as it is now.
    pub(crate) fn of(&self, path: &Path) -> io::Result<String> {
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
        if let Some((then, digest)) = &*one
            && Some(*then) == stamp
        {
            return Ok(digest.clone());
        }
        *one = None;
        #[cfg(test)]
        self.reads.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
        let Some(stamp) = stamp else { return copy(path, None) };
        // Where nobody could look, nobody knows who writes. This is enough here on each file system: these files are read before the
        // tool starts, so a digest that is older than its file differs from the one that the next run takes, and the module or the
        // step only runs once more.
        let is_unsure = std::fs::metadata(path).map_or(true, |there| may_be_in_a_write(path, &there, looked));
        // Who writes a file can set the time of its bytes, and not that of its state.
        let (found, tells) = read_for(path, (stamp[5], stamp[6]), || digest_and_held(path));
        let (digest, is_held) = found?;
        if tells && !is_unsure && !is_held && stamp_of(path) == Some(stamp) {
            *one = Some((stamp, digest.clone()));
        }
        Ok(digest)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::project::sha256;
    use incremental::clock::TICK;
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
        std::thread::sleep(6 * TICK);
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
                std::thread::sleep(6 * TICK);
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

    /// Somebody has a library mapped for writing for long, and changes it once more: its stamp stays. So nothing is kept for the
    /// stamp until nobody has it any more. On a disk the kernel can write the page back in that time, and the next change moves the
    /// stamp then. In the memory of the machine it never does.
    #[test]
    fn a_file_that_somebody_has_mapped_is_read_each_time() {
        use std::os::fd::AsRawFd as _;
        let memory = Path::new("/dev/shm");
        let dir = if memory.is_dir() {
            memory.join(format!("leanplug-digests-mapped-{}", std::process::id()))
        } else {
            scratch("mapped")
        };
        fs::create_dir_all(&dir).unwrap();
        let path = dir.join("lib.so");
        fs::write(&path, b"a").unwrap();
        let file = File::options().read(true).write(true).open(&path).unwrap();
        let (rights, how) = (libc::PROT_READ | libc::PROT_WRITE, libc::MAP_SHARED);
        let map = unsafe { libc::mmap(std::ptr::null_mut(), 1, rights, how, file.as_raw_fd(), 0) };
        assert_ne!(map, libc::MAP_FAILED);
        drop(file);
        let put = |letter: u8| unsafe { map.cast::<u8>().write_volatile(letter) };
        put(b'b');
        // A file that has just changed is read each time for another reason.
        std::thread::sleep(std::time::Duration::from_secs(11));
        let digests = Digests::default();
        let before = stamp_of(&path);
        assert_eq!(digests.of(&path).unwrap(), sha256(b"b"));
        put(b'c');
        assert!(stamp_of(&path) == before, "the stamp moved, so this shows nothing");
        assert_eq!(digests.of(&path).unwrap(), sha256(b"c"), "what it held before");
        assert_eq!(unsafe { libc::munmap(map, 1) }, 0);
        assert_eq!(digests.of(&path).unwrap(), sha256(b"c"));
        let read = reads(&digests);
        assert_eq!(digests.of(&path).unwrap(), sha256(b"c"));
        assert_eq!(reads(&digests), read, "nobody has it any more, so one read is enough");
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
