//! What it is worth that the system says that nobody writes to a file.
//!
//! The question is a lease ([`crate::answer::is_open_for_writing`]). That somebody has a file open is so wherever the kernel says
//! it. That nobody has is a promise of the file system, and not each one keeps it: a layered one (overlayfs) does not count who
//! closed the file and goes on writing through a map, and one that asks another machine or another program for its files
//! (virtiofs, FUSE, NFS) knows only the writers of this side. Such a write gives the file no new time, so a digest that is kept
//! for the time would hold for good.

use crate::mem;
use libc::*;
use std::collections::BTreeMap;
use std::ffi::{CStr, CString};
use std::fs::File;
use std::io::Write;
use std::os::fd::AsRawFd;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU32, Ordering::Relaxed};
use std::sync::{LazyLock, Mutex, PoisonError};

/// So long lies between two reads of a file that say together what it holds where nobody tells who writes to it, in milliseconds.
pub const AGAIN_MS: i64 = 60_000;

/// How many milliseconds after its last change the answer "nobody has it open for writing" stands for the file at this path: 0 where it
/// does at once, and `None` where it never does.
///
/// The file systems on which it stands at once are named here, and one that is not named tells nothing. A layered one leaves out who
/// closed the file and writes on through a map. The kernel puts such a write on the disk by itself, and the first one after that gives
/// the file a new time. So a file that is old enough ([`on_the_disk_after`]) holds what it holds for as long as its time stays. That is
/// so where the layer that takes the writes is on a disk, and not where it is in memory. The file system does not say which it is, so
/// that is tried, once for each mount ([`is_on_a_disk`]).
pub fn stands_after(path: &[u8]) -> Option<i64> {
    // It has no name in `libc` for every target.
    const XFS: i64 = 0x5846_5342;
    #[cfg(test)]
    if let Some(planted) = tests::PLANTED.get() {
        return planted;
    }
    let path = CString::new(path).ok()?;
    let mut of: statfs64 = unsafe { std::mem::zeroed() };
    if unsafe { statfs64(path.as_ptr(), &raw mut of) } != 0 {
        return None;
    }
    match of.f_type {
        EXT4_SUPER_MAGIC | BTRFS_SUPER_MAGIC | TMPFS_MAGIC | XFS => Some(0),
        OVERLAYFS_SUPER_MAGIC => on_the_disk_after().filter(|_| is_on_a_disk(&path)),
        _ => None,
    }
}

/// The directories in which a file can be made for a moment.
static DIRS: Mutex<Vec<PathBuf>> = Mutex::new(Vec::new());

/// Names a directory in which a layered file system can be tried. A client does this for one of its own. The directory for temporary
/// files and `/var/tmp` are tried too.
pub fn try_in(dir: PathBuf) {
    let mut dirs = DIRS.lock().unwrap_or_else(PoisonError::into_inner);
    if !dirs.contains(&dir) {
        dirs.push(dir);
    }
}

/// After how many milliseconds the kernel has put on the disk what was written through a map. It looks once in each
/// `dirty_writeback_centisecs`, and takes what is older than `dirty_expire_centisecs`. The rest is for a disk that is behind. `None`
/// where the kernel does not say it, or never looks.
fn on_the_disk_after() -> Option<i64> {
    const BEHIND_MS: i64 = 25_000;
    static AFTER: LazyLock<Option<i64>> = LazyLock::new(|| {
        let of = |name: &str| {
            let text = std::fs::read_to_string(Path::new("/proc/sys/vm").join(name)).ok()?;
            text.trim().parse::<i64>().ok().filter(|number| *number > 0)
        };
        let (expire, writeback) = (of("dirty_expire_centisecs")?, of("dirty_writeback_centisecs")?);
        Some((expire + writeback).saturating_mul(10).saturating_add(BEHIND_MS))
    });
    *AFTER
}

/// Whether the mount that this path is on puts on a disk what is written there. Where no file can be made on that mount, nobody knows.
fn is_on_a_disk(path: &CStr) -> bool {
    static FOUND: Mutex<BTreeMap<u64, bool>> = Mutex::new(BTreeMap::new());
    let Some(mount) = mount_of(path) else { return false };
    let mut found = FOUND.lock().unwrap_or_else(PoisonError::into_inner);
    if let Some(is) = found.get(&mount) {
        return *is;
    }
    let mut dirs = DIRS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    dirs.extend([std::env::temp_dir(), "/var/tmp".into()]);
    let is_there = |dir: &PathBuf| {
        CString::new(dir.as_os_str().as_bytes()).is_ok_and(|dir| mount_of(&dir).is_some_and(|other| other == mount))
    };
    let tried = dirs.iter().filter(|dir| is_there(dir)).find_map(|dir| is_put_on_a_disk(dir));
    // A client can still name a directory there.
    if let Some(is) = tried {
        found.insert(mount, is);
    }
    tried.unwrap_or(false)
}

/// The number of the mount that this path is on. The kernel gives the number of a mount that is gone to another one, and since Linux
/// 6.8 it has one that it gives only once.
fn mount_of(path: &CStr) -> Option<u64> {
    let mut of: statx = unsafe { std::mem::zeroed() };
    let asked = STATX_MNT_ID | STATX_MNT_ID_UNIQUE;
    let done = unsafe { statx(AT_FDCWD, path.as_ptr(), AT_STATX_DONT_SYNC, asked, &raw mut of) };
    (done == 0 && of.stx_mask & asked != 0).then_some(of.stx_mnt_id)
}

/// Whether a write through a map gives a file in this directory a new time once the write before it was put on the disk. `None` where
/// nothing can be made there.
fn is_put_on_a_disk(dir: &Path) -> Option<bool> {
    static MADE: AtomicU32 = AtomicU32::new(0);
    let name = dir.join(format!(".incremental-map-{}-{}", std::process::id(), MADE.fetch_add(1, Relaxed)));
    let mut file = File::options().read(true).write(true).create_new(true).mode(0o600).open(&name).ok()?;
    let is = file.write_all(b"a").ok().and_then(|()| moves_its_time(&file));
    let _ = std::fs::remove_file(&name);
    is
}

fn moves_its_time(file: &File) -> Option<bool> {
    let zeros = File::open("/dev/zero").ok()?;
    let time = || file.metadata().ok().map(|there| (there.ctime(), there.ctime_nsec()));
    let map = unsafe { mmap(std::ptr::null_mut(), 1, PROT_READ | PROT_WRITE, MAP_SHARED, file.as_raw_fd(), 0) };
    if map == MAP_FAILED {
        return None;
    }
    // The kernel writes, and not this process: on a full disk that is an error here, and not a signal.
    let put = || (unsafe { read(zeros.as_raw_fd(), map, 1) } == 1).then_some(());
    let moves = put().and_then(|()| {
        // By the map, because a mount can be told to leave out `fsync`.
        let was = (unsafe { msync(map, 1, MS_SYNC) } == 0).then(time)??;
        mem::outlast(was);
        put()?;
        Some(time()? != was)
    });
    unsafe { munmap(map, 1) };
    moves
}

#[cfg(test)]
pub(crate) mod tests {
    use super::*;

    thread_local! {
        /// What [`stands_after`] gives in this thread, where a test says it.
        pub static PLANTED: std::cell::Cell<Option<Option<i64>>> = const { std::cell::Cell::new(None) };
    }

    /// Whether a write through a map moves the time of a file once it was put on the disk is so on a disk and not in memory.
    #[test]
    fn a_disk_tells_of_a_write_through_a_map_and_memory_does_not() {
        assert_eq!(is_put_on_a_disk(Path::new("/dev/shm")), Some(false));
        let dir = std::env::temp_dir();
        let path = CString::new(dir.as_os_str().as_bytes()).unwrap();
        let mut of: statfs64 = unsafe { std::mem::zeroed() };
        assert_eq!(unsafe { statfs64(path.as_ptr(), &raw mut of) }, 0);
        let is = is_put_on_a_disk(&dir);
        println!("{} is of the kind {:#x}: {is:?}", dir.display(), of.f_type);
        if of.f_type == EXT4_SUPER_MAGIC {
            assert_eq!(is, Some(true));
        }
        assert_eq!(is_put_on_a_disk(Path::new("/proc")), None, "nothing can be made there");
    }

    #[test]
    fn a_file_system_that_is_not_named_tells_nothing() {
        assert_eq!(stands_after(b"/proc/self/status"), None);
        assert_eq!(stands_after(b"/dev/shm"), Some(0));
        assert_eq!(stands_after(b"/nothing/is/here"), None);
    }
}
