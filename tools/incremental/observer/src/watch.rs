//! Names that come to a directory and go from it again while nobody looks.
//!
//! What a path holds has a stamp that never goes back. That nothing is at a path, and which names are in a directory, has none: a name
//! can come and go, and every later look finds what the first one found. So the kernel tells of each such name (`inotify`), in the
//! directories where the work met nothing or read the names.
//!
//! The kernel does not say who did it. Each change of the work itself is known before it is made ([`crate::own`]), so what is left is
//! somebody else's.

use crate::answer;
use crate::own::{below, join, split};
use libc::*;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::ffi::CString;
use std::io::Error;
use std::sync::Mutex;

const NAMES: u32 = IN_CREATE | IN_DELETE | IN_MOVED_FROM | IN_MOVED_TO | IN_DELETE_SELF | IN_MOVE_SELF | IN_ONLYDIR;

/// The lists of the kernel that no recorder of this program uses now. To close one waits for the whole kernel, and a user may have
/// only a few.
static FREE: Mutex<Vec<i32>> = Mutex::new(Vec::new());

#[derive(Default)]
struct Dir {
    /// The paths under which the work asked for it, and its real one.
    paths: Vec<Vec<u8>>,
    /// The answers that hold its names.
    listed: Vec<usize>,
    /// The answers that nothing is there, by the name in it on which that depends.
    absent: HashMap<Vec<u8>, Vec<usize>>,
    /// The directories in it through which a path of the work went.
    on_the_way: HashSet<Vec<u8>>,
    /// The units that made it and listed it.
    of: Vec<usize>,
}

/// A name that came or went.
pub struct Came {
    /// Every path that it has.
    pub paths: Vec<Vec<u8>>,
    pub name: Vec<u8>,
    pub listed: Vec<usize>,
    pub absent: Vec<usize>,
    /// The paths by which the work asked for something there, where it is a directory on the way.
    pub through: Vec<Vec<u8>>,
    pub of: Vec<usize>,
}

pub enum News {
    Name(Came),
    /// The kernel had no room for more, so any name can have come and gone. These units made and listed a directory themselves.
    Lost(Vec<usize>),
}

#[derive(Default)]
pub struct Counts {
    pub watches: u64,
    pub refused: u64,
    pub why: BTreeMap<i32, (u64, Vec<String>)>,
    pub ways: u64,
    pub reads: u64,
    pub events: u64,
    pub own: u64,
    pub others: u64,
    pub spent: std::time::Duration,
    pub names: Vec<String>,
}

#[derive(Default)]
pub struct Watch {
    list: Option<i32>,
    dirs: HashMap<i32, Dir>,
    /// The watch at each path.
    at: HashMap<Vec<u8>, i32>,
    /// The directories whose way is watched up to the root, each with the first one on it that is not.
    ways: HashMap<Vec<u8>, Option<Unwatched>>,
    /// Where a directory is that the work asked for by a link: the place, and the path by which it asked.
    led: HashSet<(Vec<u8>, Vec<u8>)>,
    pub counts: Counts,
}

/// A directory that the kernel does not watch, and why. It has no name where the kernel watches no other one either.
pub type Unwatched = (Vec<u8>, i32);

/// What the kernel makes up has rules of its own, and it tells of no name there.
fn unwatched(dir: &[u8], error: i32) -> Option<Unwatched> {
    let is_full = matches!(error, ENOSPC | EMFILE | ENFILE | ENOMEM);
    (error != ENOSYS).then(|| (if is_full { Vec::new() } else { dir.to_vec() }, error))
}

impl Watch {
    fn list(&mut self) -> Option<i32> {
        if self.list.is_none() {
            let free = FREE.lock().unwrap_or_else(|held| held.into_inner()).pop();
            let new = || unsafe { inotify_init1(IN_CLOEXEC | IN_NONBLOCK) };
            self.list = free.or_else(|| Some(new())).filter(|list| *list >= 0);
        }
        self.list
    }

    /// Watches a directory. Gives its number, or why the kernel does not.
    fn dir(&mut self, path: &[u8]) -> Result<i32, i32> {
        if let Some(known) = self.at.get(path) {
            return Ok(*known);
        }
        if answer::is_made_up(path) {
            return Err(ENOSYS);
        }
        let list = self.list().ok_or(EMFILE)?;
        let name = CString::new(path).map_err(|_| EINVAL)?;
        let number = unsafe { inotify_add_watch(list, name.as_ptr(), NAMES) };
        if number < 0 {
            let error = Error::last_os_error().raw_os_error().unwrap_or(EIO);
            self.counts.refused += u64::from(error != ENOENT);
            let (times, of) = self.counts.why.entry(error).or_default();
            *times += 1;
            if of.len() < 6 {
                of.push(answer::text(path));
            }
            return Err(error);
        }
        self.counts.watches += 1;
        let dir = self.dirs.entry(number).or_default();
        for path in [Some(path.to_vec()), crate::mem::realpath(path)].into_iter().flatten() {
            if !dir.paths.contains(&path) {
                dir.paths.push(path);
            }
        }
        self.at.insert(path.to_vec(), number);
        Ok(number)
    }

    /// The answer `place` holds the names of a directory. Whoever asked for them still waits. This and the next three give the first
    /// directory that the kernel does not watch.
    pub fn lists(&mut self, path: &[u8], place: usize) -> Option<Unwatched> {
        match self.dir(path) {
            Ok(number) => self.dirs.entry(number).or_default().listed.push(place),
            Err(error) => return unwatched(path, error),
        }
        self.goes_through(path)
    }

    /// A unit lists a directory that it made itself.
    pub fn lists_own(&mut self, path: &[u8], target: usize) -> Option<Unwatched> {
        match self.dir(path) {
            Ok(number) => {
                let of = &mut self.dirs.entry(number).or_default().of;
                if !of.contains(&target) {
                    of.push(target);
                }
                None
            }
            Err(error) => unwatched(path, error),
        }
    }

    /// The work asks for something in a directory that is there. Another one can be in its place for a while, or in that of one above
    /// it, or above the one to which a link on the way leads.
    pub fn goes_through(&mut self, dir: &[u8]) -> Option<Unwatched> {
        if let Some(known) = self.ways.get(dir) {
            return known.clone();
        }
        let real = crate::mem::realpath(dir).filter(|real| real != dir);
        self.led.extend(real.iter().map(|real| (real.clone(), dir.to_vec())));
        let there = real.and_then(|real| self.watches_way(&real));
        let lacks = self.watches_way(dir).or(there);
        self.ways.insert(dir.to_vec(), lacks.clone());
        lacks
    }

    /// Watches each directory from the root to this one, as a name in the one above it.
    fn watches_way(&mut self, dir: &[u8]) -> Option<Unwatched> {
        let mut new = Vec::new();
        let mut at = dir;
        while at.len() > 1 && !self.ways.contains_key(at) {
            new.push(at);
            at = split(at).0;
        }
        let mut lacks = self.ways.get(at).cloned().flatten();
        for at in new.into_iter().rev() {
            let (above, name) = split(at);
            match self.dir(above) {
                Ok(number) => {
                    self.counts.ways += 1;
                    self.dirs.entry(number).or_default().on_the_way.insert(name.to_vec());
                }
                Err(error) => lacks = lacks.or_else(|| unwatched(above, error)),
            }
            self.ways.insert(at.to_vec(), lacks.clone());
        }
        lacks
    }

    /// The answer `place` says that nothing is at a path. Whoever asked still waits. Where directories on the way are missing too, the
    /// first of them that comes says that this can be another answer.
    pub fn lacks(&mut self, path: &[u8], place: usize) -> Option<Unwatched> {
        let mut at = path;
        loop {
            let (dir, name) = split(at);
            match self.dir(dir) {
                // It came after the look for the one below it.
                Ok(_) if at.len() < path.len() && answer::stat(at, true).is_ok() => at = path,
                Ok(number) => {
                    if let Some(dir) = self.dirs.get_mut(&number) {
                        dir.absent.entry(name.to_vec()).or_default().push(place);
                    }
                    return self.goes_through(dir);
                }
                // Nothing is there, or a file is, and a directory can come in its place.
                Err(ENOENT | ENOTDIR) if dir.len() > 1 => at = dir,
                Err(error) => return unwatched(dir, error),
            }
        }
    }

    /// The paths can lead elsewhere from now on.
    pub fn forget_paths(&mut self) {
        self.at.clear();
        self.ways.clear();
    }

    /// The names that came or went since the last time.
    pub fn news(&mut self) -> Vec<News> {
        let Some(list) = self.list.filter(|_| !self.dirs.is_empty()) else { return Vec::new() };
        let mut found = Vec::new();
        let mut room = [0u64; 2048];
        loop {
            self.counts.reads += 1;
            let got = unsafe { read(list, room.as_mut_ptr().cast(), size_of_val(&room)) };
            let Ok(got) = usize::try_from(got) else { return found };
            let bytes = unsafe { std::slice::from_raw_parts(room.as_ptr().cast::<u8>(), got) };
            let mut from = 0;
            while from + size_of::<inotify_event>() <= got {
                let event = unsafe { bytes.as_ptr().add(from).cast::<inotify_event>().read_unaligned() };
                let name = &bytes[from + size_of::<inotify_event>()..][..event.len as usize];
                from += size_of::<inotify_event>() + event.len as usize;
                self.counts.events += 1;
                let name = name.split(|byte| *byte == 0).next().unwrap_or_default();
                found.extend(self.one(event.wd, event.mask, name));
            }
        }
    }

    fn one(&mut self, number: i32, mask: u32, name: &[u8]) -> Option<News> {
        if mask & IN_Q_OVERFLOW != 0 {
            self.forget_paths();
            return Some(News::Lost(self.dirs.values().flat_map(|dir| dir.of.iter().copied()).collect()));
        }
        if mask & (IN_IGNORED | IN_DELETE_SELF | IN_MOVE_SELF) != 0 {
            self.at.retain(|_, at| *at != number);
            if mask & IN_IGNORED != 0 {
                self.dirs.remove(&number);
            }
            return None;
        }
        let dir = self.dirs.get(&number)?;
        let absent = dir.absent.get(name).cloned().unwrap_or_default();
        let is_on_the_way = dir.on_the_way.contains(name);
        if dir.listed.is_empty() && absent.is_empty() && dir.of.is_empty() && !is_on_the_way {
            return None;
        }
        let paths: Vec<_> = dir.paths.iter().map(|dir| join(dir, name)).collect();
        let (listed, of) = (dir.listed.clone(), dir.of.clone());
        let mut through = Vec::new();
        if is_on_the_way {
            let is_there = |real: &[u8]| paths.iter().any(|path| below(real, path));
            through.extend(self.led.iter().filter(|(real, _)| is_there(real)).map(|(_, asked)| asked.clone()));
            through.extend(paths.iter().cloned());
            // Another directory can be there from now on, and what is watched below it is in the old one.
            self.forget_paths();
        }
        Some(News::Name(Came { paths, name: name.to_vec(), listed, absent, through, of }))
    }
}

/// The next recorder of this program takes the list, with nothing in it.
impl Drop for Watch {
    fn drop(&mut self) {
        let from = std::time::Instant::now();
        let Some(list) = self.list else { return };
        for number in self.dirs.keys() {
            unsafe { inotify_rm_watch(list, *number) };
        }
        let mut room = [0u8; 16384];
        while unsafe { read(list, room.as_mut_ptr().cast(), room.len()) } > 0 {}
        FREE.lock().unwrap_or_else(|held| held.into_inner()).push(list);
        self.counts.spent += from.elapsed();
        if let Some(at) = std::env::var_os("WATCH_COUNTS") {
            use std::io::Write;
            let all = &self.counts;
            let line = format!(
                "watches {} ways {} refused {} {:?} reads {} events {} own {} others {} us {} names {:?}\n",
                all.watches,
                all.ways,
                all.refused,
                all.why,
                all.reads,
                all.events,
                all.own,
                all.others,
                all.spent.as_micros(),
                all.names
            );
            if let Ok(mut file) = std::fs::OpenOptions::new().create(true).append(true).open(at) {
                let _ = file.write_all(line.as_bytes());
            }
        }
    }
}
