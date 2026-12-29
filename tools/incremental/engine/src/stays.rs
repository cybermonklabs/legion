//! Whether a directory stayed in its place, as the kernel tells it.
//!
//! The times of a directory do not tell. A new name gives it a new time, and so does each entry that comes into it, and the
//! later one hides the earlier. So a directory that got an entry while a unit ran may have been away for a moment, with
//! another one in its place, and a unit that read through it may have read there. The kernel gives notice when a directory
//! itself gets another name or goes, and of nothing else, so this costs little.
//!
//! Where there is no such notice, nothing is said here, and the times are all that is known: on another system than Linux, for
//! a file system that another machine can change, and where no more notices are to be had.

use crate::world::{Moment, Stamp};
use std::collections::{HashMap, HashSet};
use std::fs::Metadata;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::time::SystemTime;

/// How many directories are looked after at most.
const MOST: usize = 8192;

/// A directory in its place, since its notices began.
struct Dir {
    /// Its number among the notices.
    number: i32,
    /// Which one it is, with its times when its notices had begun.
    stamp: Stamp,
    /// When they had.
    since: SystemTime,
}

/// The directories that are looked after.
#[derive(Default)]
pub struct Stays {
    dirs: HashMap<PathBuf, Dir>,
    /// The ways of which each directory is among them.
    ways: HashSet<PathBuf>,
    notices: Option<notices::Notices>,
    /// Whether the system gave no notices when it was asked for them.
    refused: bool,
}

impl Stays {
    /// Whether each directory on this way is looked after already.
    pub fn has_way(&self, way: &Path) -> bool {
        self.ways.contains(way)
    }

    /// Says that each directory on this way was given to [`Stays::put`].
    pub fn put_way(&mut self, way: &Path) {
        self.ways.insert(way.to_owned());
    }

    /// Looks after the directory at this place from now on.
    pub fn put(&mut self, at: &Path) {
        if self.dirs.contains_key(at) || self.dirs.len() >= MOST || self.refused {
            return;
        }
        self.hear();
        if self.notices.is_none() {
            self.notices = notices::Notices::begin();
            self.refused = self.notices.is_none();
        }
        let Some(number) = self.notices.as_ref().and_then(|notices| notices.of(at)) else { return };
        // Its times are read after the notices began. A name that it got before that shows in them.
        let Ok(there) = at.symlink_metadata() else { return };
        self.dirs.insert(at.to_owned(), Dir { number, stamp: Stamp::of(&there), since: SystemTime::now() });
    }

    /// Whether this directory, which is at this place now, was there all the time since that moment.
    pub fn stayed(&mut self, at: &Path, there: &Metadata, moment: &Moment) -> bool {
        self.hear();
        self.dirs.get(at).is_some_and(|dir| {
            dir.stamp.file == (there.dev(), there.ino())
                && (moment.is_after(dir.since) || !moment.is_changed(&dir.stamp))
        })
    }

    /// Takes in which ones left their place.
    fn hear(&mut self) {
        let Some(notices) = &self.notices else { return };
        match notices.left() {
            Some(left) if left.is_empty() => return,
            Some(left) => self.dirs.retain(|_, dir| !left.contains(&dir.number)),
            // Some of them are lost.
            None => {
                self.dirs.clear();
                self.notices = None;
            }
        }
        self.ways.clear();
    }
}

#[cfg(target_os = "linux")]
mod notices {
    use std::collections::HashSet;
    use std::ffi::CString;
    use std::fs::File;
    use std::io::{ErrorKind, Read};
    use std::mem::{ManuallyDrop, MaybeUninit};
    use std::os::fd::{AsRawFd, FromRawFd};
    use std::os::unix::ffi::OsStrExt;
    use std::path::Path;
    use std::thread;

    /// The file systems that no other machine changes behind this kernel: ext, xfs, btrfs, tmpfs and overlay.
    const LOCAL: [i64; 5] = [0xEF53, 0x5846_5342, 0x9123_683E, 0x0102_1994, 0x794C_7630];

    /// inotify(7), for directories that get another name or go.
    pub struct Notices {
        queue: ManuallyDrop<File>,
        /// The process that began it: a copy of it in another one would take notices away from this one.
        process: u32,
    }

    impl Notices {
        pub fn begin() -> Option<Self> {
            // SAFETY: no memory is passed.
            let queue = unsafe { libc::inotify_init1(libc::IN_CLOEXEC | libc::IN_NONBLOCK) };
            // SAFETY: it was opened right now, and nobody else has it.
            (queue >= 0).then(|| Self {
                queue: ManuallyDrop::new(unsafe { File::from_raw_fd(queue) }),
                process: std::process::id(),
            })
        }

        /// The number of the notices of this directory, which begin now.
        pub fn of(&self, at: &Path) -> Option<i32> {
            let name = CString::new(at.as_os_str().as_bytes()).ok()?;
            let mut system = MaybeUninit::<libc::statfs>::uninit();
            // SAFETY: the name ends with a zero, and the call writes no more than the struct.
            let is_known = unsafe { libc::statfs(name.as_ptr(), system.as_mut_ptr()) } == 0;
            // SAFETY: the call wrote it.
            #[allow(clippy::unnecessary_cast)]
            let is_local = is_known && LOCAL.contains(&(unsafe { system.assume_init() }.f_type as i64));
            let what = libc::IN_MOVE_SELF | libc::IN_DELETE_SELF | libc::IN_ONLYDIR | libc::IN_DONT_FOLLOW;
            let begin = || {
                // SAFETY: the name ends with a zero.
                unsafe { libc::inotify_add_watch(self.queue.as_raw_fd(), name.as_ptr(), what) }
            };
            is_local.then(begin).filter(|number| *number >= 0)
        }

        /// The numbers of those that left their place since the last call, or nothing where some of them are lost.
        pub fn left(&self) -> Option<HashSet<i32>> {
            const HEAD: usize = size_of::<libc::inotify_event>();
            let mut left = HashSet::new();
            if self.process != std::process::id() {
                return None;
            }
            let mut room = [0u8; 4096];
            loop {
                let got = match (&*self.queue).read(&mut room) {
                    Ok(got) => got,
                    Err(error) if error.kind() == ErrorKind::WouldBlock => return Some(left),
                    Err(error) if error.kind() == ErrorKind::Interrupted => continue,
                    Err(_) => return None,
                };
                let mut rest = room.get(..got)?;
                while !rest.is_empty() {
                    let number = |at: usize| <[u8; 4]>::try_from(rest.get(at..at + 4)?).ok();
                    let (of, what, name) = (number(0)?, number(4)?, number(12)?);
                    if u32::from_ne_bytes(what) & libc::IN_Q_OVERFLOW != 0 {
                        return None;
                    }
                    left.insert(i32::from_ne_bytes(of));
                    rest = rest.get(HEAD + u32::from_ne_bytes(name) as usize..)?;
                }
            }
        }
    }

    impl Drop for Notices {
        fn drop(&mut self) {
            // SAFETY: it is not used after this.
            let queue = unsafe { ManuallyDrop::take(&mut self.queue) };
            // The kernel takes some milliseconds to end all notices, for which nobody has to wait.
            drop(thread::Builder::new().spawn(move || drop(queue)));
        }
    }
}

#[cfg(not(target_os = "linux"))]
mod notices {
    use std::collections::HashSet;
    use std::path::Path;

    pub struct Notices(());

    impl Notices {
        pub fn begin() -> Option<Self> {
            None
        }

        pub fn of(&self, _: &Path) -> Option<i32> {
            None
        }

        pub fn left(&self) -> Option<HashSet<i32>> {
            None
        }
    }
}
