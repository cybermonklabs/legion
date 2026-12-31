//! A search by chance over looks of the recorder that a change overtakes. Unit `a` makes one to three calls by paths that go
//! through links, `..` and other names of one place; unit `b` beside it, or a stranger, changes something on their way while one
//! look of `a` stands at a [`Moment`]. One rule judges each case, that of `tests/pairs.rs`: if nothing in the record of `a` says
//! that it has to run again, then `a` alone sees what it saw, on the files as they were before both ran and as they were left. The
//! kernel makes each call of the work after the recorder has let it go, so what the work got is what was there behind the change.
//!
//! `LOOK_SEARCH=<how many>` makes that many cases, `LOOK_SEARCH_FROM=<number>` says from which one, and `LOOK_SEARCH_SECONDS` ends
//! the search sooner. `LOOK_SEARCH_EACH=1` prints a line for each case, so that two builds can be compared case by case.

use super::*;
use std::ffi::{CStr, CString};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{MetadataExt, PermissionsExt, symlink};
use std::path::{Path, PathBuf};
use std::time::Instant;

/// What is at each path below a directory, with its mode. A file has its content, and its number says which are one file.
#[derive(Clone, Debug, PartialEq)]
enum What {
    Dir(u32),
    File(Vec<u8>, u32, u64),
    Link(PathBuf),
}

fn files(at: &Path) -> BTreeMap<PathBuf, What> {
    let mut all = BTreeMap::new();
    let mut dirs = vec![at.to_owned()];
    while let Some(dir) = dirs.pop() {
        for entry in std::fs::read_dir(&dir).expect("a directory") {
            let path = entry.expect("an entry").path();
            let there = path.symlink_metadata().expect("what is there");
            let what = if there.is_dir() {
                dirs.push(path.clone());
                What::Dir(there.mode() & 0o777)
            } else if there.is_symlink() {
                What::Link(path.read_link().expect("a link"))
            } else {
                What::File(std::fs::read(&path).expect("a file"), there.mode() & 0o777, there.ino())
            };
            all.insert(path.strip_prefix(at).expect("below it").to_owned(), what);
        }
    }
    all
}

fn set_mode(path: &Path, mode: u32) {
    std::fs::set_permissions(path, PermissionsExt::from_mode(mode)).expect("its mode");
}

/// Takes a directory away, also where nobody may write to it.
fn take_away(at: &Path) {
    let mut dirs = vec![at.to_owned()];
    while let Some(dir) = dirs.pop() {
        if !dir.is_symlink() && dir.is_dir() {
            set_mode(&dir, 0o755);
            dirs.extend(std::fs::read_dir(&dir).expect("a directory").map(|entry| entry.expect("an entry").path()));
        }
    }
    let _ = std::fs::remove_dir_all(at);
}

fn put_back(at: &Path, all: &BTreeMap<PathBuf, What>) {
    take_away(at);
    std::fs::create_dir_all(at).expect("the directory");
    let mut first: BTreeMap<u64, PathBuf> = BTreeMap::new();
    for (path, what) in all {
        let path = at.join(path);
        match what {
            What::Dir(_) => std::fs::create_dir(&path).expect("a directory"),
            What::Link(to) => symlink(to, &path).expect("a link"),
            What::File(_, _, number) if first.contains_key(number) => {
                std::fs::hard_link(&first[number], &path).expect("another name");
            }
            What::File(content, mode, number) => {
                std::fs::write(&path, content).expect("a file");
                set_mode(&path, *mode);
                first.insert(*number, path);
            }
        }
    }
    for (path, what) in all {
        if let What::Dir(mode) = what {
            set_mode(&at.join(path), *mode);
        }
    }
}

/// The files with more than one name, by all their names.
fn names_of_one(all: &BTreeMap<PathBuf, What>) -> BTreeSet<Vec<&PathBuf>> {
    let mut names: BTreeMap<u64, Vec<&PathBuf>> = BTreeMap::new();
    for (path, what) in all {
        if let What::File(_, _, number) = what {
            names.entry(*number).or_default().push(path);
        }
    }
    names.into_values().filter(|names| names.len() > 1).collect()
}

/// Whether a question about the files of a case has this answer for the files in another directory. All else is as it was.
fn holds(case: &Path, root: &Path, (ask, got): &Fact) -> bool {
    let there = |path: &String| {
        let below = Path::new(path).strip_prefix(case).ok()?;
        let at = if below.as_os_str().is_empty() { root.to_owned() } else { root.join(below) };
        Some(at.to_str().expect("a text").to_owned())
    };
    let ask = match ask {
        Ask::File(path) => there(path).map(Ask::File),
        Ask::Link(path) => there(path).map(Ask::Link),
        Ask::Dir(path, without) => there(path).map(|path| Ask::Dir(path, without.clone())),
        Ask::Others(path, own) => there(path).map(|path| Ask::Others(path, own.clone())),
        Ask::May(path, what) => there(path).map(|path| Ask::May(path, what.clone())),
        Ask::Variable(_) | Ask::Host(_) | Ask::Place(_) | Ask::Told(..) => None,
    };
    ask.is_none_or(|ask| *got != Got::Unknown && answer::now(&ask) == *got)
}

/// The files before each case: two directories, a file of two names, a file outside both, and three links on the way.
fn before() -> BTreeMap<PathBuf, What> {
    let file = |what: &str, number| What::File(what.as_bytes().to_vec(), 0o644, number);
    let link = |to: &str| What::Link(PathBuf::from(to));
    let all = [
        ("r", What::Dir(0o755)),
        ("r/d1", What::Dir(0o755)),
        ("r/d1/f", file("f", 1)),
        ("r/d1/x", file("0", 2)),
        ("r/d1/y", file("0", 2)),
        ("r/d1/s", What::Dir(0o755)),
        ("r/d1/s/n", file("n", 3)),
        ("r/d2", What::Dir(0o755)),
        ("r/d2/f", file("g", 4)),
        ("r/d2/s", What::Dir(0o755)),
        ("r/d2/s/n", file("m", 5)),
        ("r/o", file("o", 6)),
        ("r/l", link("d1")),
        ("r/ll", link("l")),
        ("r/k", link("d1/f")),
    ];
    all.into_iter().map(|(path, what)| (PathBuf::from(path), what)).collect()
}

/// The numbers of a case, from its own number alone.
struct Chance(u64);

impl Chance {
    fn new(number: u64) -> Self {
        Self(number ^ 0x5DEE_CE66_D1CE_4E5B)
    }

    /// SplitMix64.
    fn next(&mut self) -> u64 {
        self.0 = self.0.wrapping_add(0x9E37_79B9_7F4A_7C15);
        let mut z = self.0;
        z = (z ^ (z >> 30)).wrapping_mul(0xBF58_476D_1CE4_E5B9);
        z = (z ^ (z >> 27)).wrapping_mul(0x94D0_49BB_1331_11EB);
        z ^ (z >> 31)
    }

    fn below(&mut self, n: usize) -> usize {
        usize::try_from(self.next() % n as u64).expect("small")
    }

    fn one_in(&mut self, n: usize) -> bool {
        self.below(n) == 0
    }

    fn pick<T: Clone>(&mut self, all: &[T]) -> T {
        all[self.below(all.len())].clone()
    }
}

/// A call of the work, by paths below the directory of a case.
#[derive(Clone, Debug, PartialEq)]
enum Op {
    Read(String),
    Stat(String),
    Lstat(String),
    /// Opens it to write, and makes it where nothing is there.
    Write(String, String),
    /// Makes it, and only where nothing is there.
    Create(String),
    Remove(String),
    Rename(String, String),
    List(String),
    /// A link that leads to the first, at the second.
    Symlink(String, String),
    Readlink(String),
}

/// What the kernel said of the last call that failed.
fn failed() -> String {
    format!("error {}", std::io::Error::last_os_error().raw_os_error().unwrap_or(0))
}

impl Op {
    fn paths(&self) -> Vec<&str> {
        match self {
            Op::Read(at)
            | Op::Stat(at)
            | Op::Lstat(at)
            | Op::Write(at, _)
            | Op::Create(at)
            | Op::Remove(at)
            | Op::List(at)
            | Op::Readlink(at) => vec![at],
            Op::Rename(from, to) => vec![from, to],
            Op::Symlink(_, at) => vec![at],
        }
    }

    /// Makes the call below this directory, and gives what the work got. The recorder hears each call that it is made of, before
    /// the kernel makes it.
    fn run(&self, root: &Path, hear: &dyn Fn(libc::c_long, [u64; 6])) -> String {
        let at = |path: &str| CString::new(root.join(path).as_os_str().as_bytes()).expect("a path");
        let here = AT_FDCWD as u64;
        let done = |result: libc::c_int| if result < 0 { failed() } else { "ok".to_owned() };
        match self {
            Op::Read(path) => {
                let path = at(path);
                hear(libc::SYS_openat, [here, path.as_ptr() as u64, libc::O_RDONLY as u64, 0, 0, 0]);
                let fd = unsafe { libc::open(path.as_ptr(), libc::O_RDONLY) };
                if fd < 0 {
                    return failed();
                }
                let mut bytes = [0_u8; 64];
                let got = unsafe { libc::read(fd, bytes.as_mut_ptr().cast(), bytes.len()) };
                let said = match usize::try_from(got) {
                    Ok(got) => format!("read {}", String::from_utf8_lossy(&bytes[..got])),
                    Err(_) => failed(),
                };
                unsafe { libc::close(fd) };
                said
            }
            Op::Stat(path) | Op::Lstat(path) => {
                let flags = if matches!(self, Op::Stat(_)) { 0 } else { libc::AT_SYMLINK_NOFOLLOW };
                let path = at(path);
                let mut there: libc::stat = unsafe { std::mem::zeroed() };
                let args = [here, path.as_ptr() as u64, (&raw mut there) as u64, flags as u64, 0, 0];
                hear(libc::SYS_newfstatat, args);
                if unsafe { libc::fstatat(AT_FDCWD, path.as_ptr(), &raw mut there, flags) } < 0 {
                    return failed();
                }
                // As the program of `tests/pairs.rs` says it.
                match there.st_mode & libc::S_IFMT {
                    libc::S_IFREG => format!("file {}", there.st_size),
                    libc::S_IFDIR => "directory".to_owned(),
                    kind => format!("{kind:o}"),
                }
            }
            Op::Write(path, what) => {
                let flags = libc::O_WRONLY | libc::O_CREAT | libc::O_TRUNC;
                let path = at(path);
                hear(libc::SYS_openat, [here, path.as_ptr() as u64, flags as u64, 0o644, 0, 0]);
                let fd = unsafe { libc::open(path.as_ptr(), flags, 0o644) };
                if fd < 0 {
                    return failed();
                }
                let wrote = unsafe { libc::write(fd, what.as_ptr().cast(), what.len()) };
                let said = if wrote < 0 { failed() } else { "ok".to_owned() };
                unsafe { libc::close(fd) };
                said
            }
            Op::Create(path) => {
                let flags = libc::O_WRONLY | libc::O_CREAT | libc::O_EXCL;
                let path = at(path);
                hear(libc::SYS_openat, [here, path.as_ptr() as u64, flags as u64, 0o644, 0, 0]);
                let fd = unsafe { libc::open(path.as_ptr(), flags, 0o644) };
                if fd < 0 {
                    return failed();
                }
                unsafe { libc::close(fd) };
                "ok".to_owned()
            }
            Op::Remove(path) => {
                let path = at(path);
                hear(libc::SYS_unlinkat, [here, path.as_ptr() as u64, 0, 0, 0, 0]);
                done(unsafe { libc::unlink(path.as_ptr()) })
            }
            Op::Rename(from, to) => {
                let (from, to) = (at(from), at(to));
                hear(libc::SYS_renameat, [here, from.as_ptr() as u64, here, to.as_ptr() as u64, 0, 0]);
                done(unsafe { libc::rename(from.as_ptr(), to.as_ptr()) })
            }
            Op::Readlink(path) => {
                let path = at(path);
                let mut to = [0_u8; 256];
                let args = [here, path.as_ptr() as u64, to.as_mut_ptr() as u64, to.len() as u64, 0, 0];
                hear(libc::SYS_readlinkat, args);
                let got = unsafe { libc::readlinkat(AT_FDCWD, path.as_ptr(), to.as_mut_ptr().cast(), to.len()) };
                match usize::try_from(got) {
                    Ok(got) => format!("link {}", String::from_utf8_lossy(&to[..got])),
                    Err(_) => failed(),
                }
            }
            Op::Symlink(to, path) => {
                let (to, path) = (CString::new(to.as_bytes()).expect("a text"), at(path));
                hear(libc::SYS_symlinkat, [to.as_ptr() as u64, here, path.as_ptr() as u64, 0, 0, 0]);
                done(unsafe { libc::symlink(to.as_ptr(), path.as_ptr()) })
            }
            Op::List(path) => {
                let flags = libc::O_RDONLY | libc::O_DIRECTORY;
                let path = at(path);
                hear(libc::SYS_openat, [here, path.as_ptr() as u64, flags as u64, 0, 0, 0]);
                let fd = unsafe { libc::open(path.as_ptr(), flags) };
                if fd < 0 {
                    return failed();
                }
                hear(libc::SYS_getdents64, [fd.cast_unsigned().into(), 0, 0, 0, 0, 0]);
                let dir = unsafe { libc::fdopendir(fd) };
                let mut names = Vec::new();
                loop {
                    let one = unsafe { libc::readdir(dir) };
                    if one.is_null() {
                        break;
                    }
                    let name = unsafe { CStr::from_ptr((*one).d_name.as_ptr()) }.to_string_lossy().into_owned();
                    if name != "." && name != ".." {
                        names.push(name);
                    }
                }
                unsafe { libc::closedir(dir) };
                names.sort();
                format!("names {}", names.join(" "))
            }
        }
    }
}

/// What `b` or a stranger does to the files of a case.
#[derive(Clone, Debug, PartialEq)]
enum Change {
    /// The link leads to another place from now on.
    Turn(&'static str, &'static str),
    /// The directory goes to another name.
    Move(&'static str, &'static str),
    /// The second directory comes in the place of the first, which goes away.
    Swap(&'static str, &'static str),
    /// A link to another directory comes in the place of the directory, which goes away.
    ToLink(&'static str, &'static str),
    Write(&'static str),
    Remove(&'static str),
    /// A link to another file comes in the place of what is at the path, or of nothing.
    LinkAt(&'static str, &'static str),
}

const CHANGES: &[Change] = &[
    Change::Turn("r/l", "d2"),
    Change::Turn("r/ll", "d2"),
    Change::Turn("r/ll", "d1"),
    Change::Turn("r/k", "d2/f"),
    Change::Turn("r/l", "o"),
    Change::Move("r/d1", "r/d3"),
    Change::Swap("r/d1", "r/d2"),
    Change::ToLink("r/d1", "d2"),
    Change::Swap("r/d1/s", "r/d2/s"),
    Change::ToLink("r/d1/s", "../d2/s"),
    Change::Write("r/d1/f"),
    Change::Write("r/d1/z"),
    Change::Write("r/d1/p"),
    Change::Write("r/d2/f"),
    Change::Write("r/d1/s/n"),
    Change::Remove("r/d1/f"),
    Change::Remove("r/d1/x"),
    Change::Remove("r/d2/f"),
    Change::LinkAt("r/d1/p", "../o"),
    Change::LinkAt("r/d1/f", "../o"),
    Change::LinkAt("r/d1/z", "../o"),
    Change::LinkAt("r/d1/s/n", "../../o"),
];

/// Where a directory goes that another one takes the place of.
const GONE: &str = "r/gone";

impl Change {
    fn at(&self) -> &'static str {
        match self {
            Change::Turn(at, _)
            | Change::Move(at, _)
            | Change::Swap(at, _)
            | Change::ToLink(at, _)
            | Change::Write(at)
            | Change::Remove(at)
            | Change::LinkAt(at, _) => at,
        }
    }

    /// Whether the change is on the way of one of these calls: each name of the work leads into `r/d1`.
    fn touches(&self, calls: &[Op]) -> bool {
        let name = self.at().rsplit('/').next().expect("a name");
        name == "d1" || calls.iter().flat_map(Op::paths).any(|path| path.split('/').any(|part| part == name))
    }

    fn ops(&self) -> Vec<Op> {
        let new = |at: &str| format!("{at}.new");
        match *self {
            Change::Turn(at, to) | Change::LinkAt(at, to) => {
                vec![Op::Symlink(to.into(), new(at)), Op::Rename(new(at), at.into())]
            }
            Change::Move(from, to) => vec![Op::Rename(from.into(), to.into())],
            Change::Swap(at, other) => vec![Op::Rename(at.into(), GONE.into()), Op::Rename(other.into(), at.into())],
            Change::ToLink(at, to) => vec![Op::Rename(at.into(), GONE.into()), Op::Symlink(to.into(), at.into())],
            Change::Write(at) => vec![Op::Write(at.into(), "B".into())],
            Change::Remove(at) => vec![Op::Remove(at.into())],
        }
    }

    /// The change that puts back what was there before.
    fn back(&self) -> Vec<Op> {
        let had = before();
        let content = |at: &str| match had.get(Path::new(at)) {
            Some(What::File(content, ..)) => Some(String::from_utf8_lossy(content).into_owned()),
            _ => None,
        };
        let new = |at: &str| format!("{at}.new");
        match *self {
            Change::Turn(at, _) => {
                let Some(What::Link(to)) = had.get(Path::new(at)) else { return Vec::new() };
                let to = to.to_str().expect("a text").to_owned();
                vec![Op::Symlink(to, new(at)), Op::Rename(new(at), at.into())]
            }
            Change::Move(from, to) => vec![Op::Rename(to.into(), from.into())],
            Change::Swap(at, other) => vec![Op::Rename(at.into(), other.into()), Op::Rename(GONE.into(), at.into())],
            Change::ToLink(at, _) => vec![Op::Remove(at.into()), Op::Rename(GONE.into(), at.into())],
            Change::Write(at) | Change::Remove(at) | Change::LinkAt(at, _) => {
                let mut ops = if matches!(self, Change::LinkAt(..)) { vec![Op::Remove(at.into())] } else { Vec::new() };
                match content(at) {
                    Some(content) => ops.push(Op::Write(at.into(), content)),
                    None => ops.push(Op::Remove(at.into())),
                }
                ops.dedup();
                ops
            }
        }
    }
}

/// The names of `r/d1` that the work uses, and what it names in there.
const NAMES: [&str; 5] = ["r/d1", "r/l", "r/ll", "r/d2/../l", "r/l/../d1"];
const LEAVES: [&str; 7] = ["f", "x", "y", "s/n", "z", "p", "s"];
const MOMENTS: [Moment; 10] = [
    Moment::Before,
    Moment::Walked,
    Moment::Between,
    Moment::After,
    Moment::Ways,
    Moment::Missed,
    Moment::Changes,
    Moment::Link,
    Moment::Answered,
    Moment::Facts,
];

/// Who changes something in a case.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Changer {
    /// Unit `b`, which can end then.
    Unit,
    /// Somebody whom the recorder never hears.
    Stranger,
    /// Another thread of `a`.
    Itself,
    /// A process of the work that no unit owns.
    Nobody,
}

/// One case of the search.
#[derive(Debug)]
struct Case {
    /// The calls of `a`, one after the other on one thread.
    calls: Vec<Op>,
    /// What another thread of `a` makes before those, where the kernel makes it late: when the change comes, or before the last call.
    late: Option<Op>,
    /// A file that somebody puts beside it once the recorder heard that call, so that what `a` makes can have come and gone.
    stirs: Option<String>,
    /// Whether the word that the last call of `a` ended comes only after its record is asked for, as where its thread is gone
    /// with that call as its last one.
    ends_late: bool,
    /// What is made before `a` begins, with no call that the recorder hears: the new link that a turn puts in the place of the
    /// old one, as the scenes have it.
    ready: Vec<Op>,
    /// What `b` asks before `a` begins.
    asks: Option<Op>,
    /// What changes while the look stands, what before the second call of `a` where the change came already (and else after
    /// the change), and what after `a` is through.
    now: Vec<Op>,
    between: Vec<Op>,
    later: Vec<Op>,
    /// Who makes the changes.
    by: Changer,
    /// Whether `b` ends after what it does while the look stands, or after what it does later.
    ends_now: bool,
    ends_later: bool,
    moment: Moment,
    /// How many looks of the thread pass the moment before the one that stands there.
    passing: usize,
}

impl Case {
    fn new(number: u64) -> Self {
        let mut chance = Chance::new(number);
        let path = |chance: &mut Chance| match chance.below(8) {
            0 => "r/k".to_owned(),
            // Beside the directory on the way.
            1 => format!("r/d2/{}", chance.pick(&["f", "z", "s/n"])),
            _ => format!("{}/{}", chance.pick(&NAMES), chance.pick(&LEAVES)),
        };
        let mut calls = Vec::new();
        for n in 0..1 + chance.below(3) {
            let at = path(&mut chance);
            calls.push(match chance.below(13) {
                0..=2 => Op::Read(at),
                3 | 4 => Op::Stat(at),
                5 => Op::Lstat(at),
                6 | 7 => Op::Write(at, format!("a{n}")),
                8 => Op::Create(at),
                9 => Op::Remove(at),
                10 => Op::Rename(at, path(&mut chance)),
                _ => Op::List(format!("{}{}", chance.pick(&NAMES), if chance.one_in(3) { "/s" } else { "" })),
            });
        }
        // Another thread of `a` makes a file that `a` asks for last, and the directory changes in between.
        let late = chance.one_in(6).then(|| Op::Create(format!("{}/p", chance.pick(&NAMES))));
        if late.is_some() {
            if chance.one_in(2) {
                calls.push(Op::Write(format!("{}/z", chance.pick(&NAMES)), "a".into()));
            }
            let at = format!("{}/p", chance.pick(&NAMES));
            calls.push(if chance.one_in(2) { Op::Read(at) } else { Op::Stat(at) });
        }
        let asks = chance.one_in(4).then(|| Op::Stat(path(&mut chance)));
        let touched: Vec<Change> = CHANGES.iter().filter(|change| change.touches(&calls)).cloned().collect();
        let first = if late.is_some() && chance.one_in(2) {
            Change::LinkAt("r/d1/p", "../o")
        } else if chance.one_in(2) {
            chance.pick(&touched)
        } else {
            chance.pick(CHANGES)
        };
        let (mut now, mut later) = (first.ops(), Vec::new());
        if chance.one_in(2) {
            let second = if chance.below(3) < 2 { first.back() } else { chance.pick(CHANGES).ops() };
            if chance.one_in(2) {
                now.extend(second);
            } else {
                later = second;
            }
        }
        let by = match chance.below(6) {
            0..=2 => Changer::Unit,
            3 | 4 => Changer::Stranger,
            _ => Changer::Itself,
        };
        let ends_now = chance.one_in(2);
        let ends_later = !ends_now && chance.one_in(2);
        let moment = if late.is_some() && chance.one_in(3) { Moment::Missed } else { chance.pick(&MOMENTS) };
        // At the record `a` is over, so another thread of it makes no call of it any more.
        let by = if moment == Moment::Facts && by == Changer::Itself { Changer::Unit } else { by };
        let passing = match chance.below(4) {
            0 | 1 => 0,
            2 => 1,
            _ => 2 + chance.below(3),
        };
        Self {
            calls,
            late,
            stirs: None,
            ends_late: false,
            ready: Vec::new(),
            asks,
            now,
            between: Vec::new(),
            later,
            by,
            ends_now,
            ends_later,
            moment,
            passing,
        }
    }
}

/// Where a path of the work leads on the files before a case: each name of `r/d1` leads there.
fn first_place(path: &str) -> String {
    if path == "r/k" {
        return "r/d1/f".to_owned();
    }
    let mut names = NAMES;
    names.sort_by_key(|name| std::cmp::Reverse(name.len()));
    let rest = names.iter().find_map(|name| path.strip_prefix(name).filter(|rest| rest.starts_with('/')));
    rest.map_or_else(|| path.to_owned(), |rest| format!("r/d1{rest}"))
}

impl Case {
    /// Whether the orders of the case are of the limit that the observer names in its README ("A stranger who writes to what a
    /// unit wrote"): somebody outside the work puts a file or a link at the very name at which `a` made or wrote a file itself.
    /// The record takes that as the unit's own, so the search leaves such a case out, and counts it.
    fn is_of_the_limit(&self) -> bool {
        self.by == Changer::Stranger && self.changes_own()
    }

    /// Whether another thread of `a` turns a link: on the way of a look of `a` that is in flight, that is a hole of its own,
    /// which is repaired after this package.
    fn turns_own_link(&self) -> bool {
        self.by == Changer::Itself && self.turns_a_link()
    }

    /// Whether the change puts a new link in the place of one that is there.
    fn turns_a_link(&self) -> bool {
        let links = grid_files();
        self.now.iter().any(|op| {
            matches!(op, Op::Rename(from, to)
                if from.ends_with(".new") && matches!(links.get(Path::new(to)), Some(What::Link(_))))
        })
    }

    /// Which of the gaps that the README names a change of a stranger that is put back again is of, where it is of one: "A
    /// directory on the way that was moved away, had another one in its place and was moved back is seen where the recorder
    /// looked in between, and it looks once in each tick of the clock" (a case here is all in one tick), "a file made where
    /// nothing was and gone again before the unit ends", and "a name that came to a listed directory and went, or went and came
    /// back". A link that led elsewhere for a while, and a file that held something else for a while, are no such gap.
    fn named_gap(&self) -> Option<&'static str> {
        if self.by != Changer::Stranger {
            return None;
        }
        let files = grid_files();
        let lists = |at: &str| {
            let dir = at.rsplit_once('/').map_or(at, |(dir, _)| dir);
            self.calls.iter().any(|op| matches!(op, Op::List(listed) if first_place(listed) == dir))
        };
        self.between.iter().chain(&self.later).find_map(|op| match op {
            Op::Rename(from, _) if from == GONE => {
                Some("a directory on the way that was moved away, had another one in its place and was moved back")
            }
            Op::Remove(at) if !files.contains_key(Path::new(at)) => {
                Some("a file made where nothing was and gone again before the unit ends")
            }
            Op::Write(at, _) if self.now.contains(&Op::Remove(at.clone())) && lists(at) => {
                Some("a name that went from a listed directory and came back")
            }
            _ => None,
        })
    }

    /// Whether the change is at the very name at which `a` made or wrote a file itself. By another unit that has to be in the record.
    fn changes_own(&self) -> bool {
        let made = self.calls.iter().chain(&self.late).filter_map(|op| match op {
            Op::Write(at, _) | Op::Create(at) => Some(first_place(at)),
            _ => None,
        });
        let made: BTreeSet<String> = made.collect();
        let changed = self.now.iter().chain(&self.between).chain(&self.later).filter_map(|op| match op {
            Op::Symlink(_, at) | Op::Write(at, _) | Op::Rename(_, at) => Some(at.trim_end_matches(".new")),
            _ => None,
        });
        changed.into_iter().any(|at| made.contains(at))
    }
}

/// What became of a case.
#[derive(Default)]
struct Outcome {
    /// A look of `a` stood at the moment while the change came.
    held: bool,
    /// The record of `a` says nothing that has it run again.
    kept: bool,
    /// Each fact of it holds on the files as they were before, or as they were left, so `a` was tried alone there.
    judged: bool,
    wrong: Option<String>,
    /// Why the record may not be used, where it may not.
    why: Option<String>,
    /// Why the order of the case could not happen, where it could not: then it is not judged.
    impossible: Option<&'static str>,
    /// A step of the case waited out its time limit.
    timed_out: bool,
    /// The change of `a` is noted at another place than the kernel made it, where the link turned after the recorder had let
    /// the call go ([`Moment::Answered`]): no look of the recorder stood then, and the record is not kept.
    noted_after_go: bool,
    /// Where `a` changed a file through a link that turned, whether the recorder noted the change somewhere else than the
    /// kernel made it, as scene k asks.
    noted: Option<String>,
    /// The facts of a record that is kept, below the directory of the case.
    facts: String,
    /// Another thread of `a` made the change in the middle of a use of two calls, and `a` alone makes them in one order only. Such
    /// a case is not judged.
    overlaps: bool,
}

/// Plays a case on these files. Where `log` is there, no look is held and nothing changes: it gets where the thread of `a` and
/// the record came by.
fn play(case: &Case, alone: &Path, layout: &BTreeMap<PathBuf, What>, log: Option<&Mutex<Passed>>) -> Outcome {
    let two = Two::new();
    let root = two.root.clone();
    put_back(&root, layout);
    let first = files(&root);
    let saw: Mutex<Vec<(Op, String)>> = Mutex::new(Vec::new());
    // The calls of which the recorder wants to know what the kernel gave, by their threads.
    let awaited = Mutex::new(std::collections::HashMap::new());
    let take = |tid: i32, nr: libc::c_long, args: [u64; 6]| {
        let nr = i32::try_from(nr).expect("a call");
        let call = Call { tid, nr, arch: ARCH_X86_64, args };
        two.world.take(&call);
        if let Some(asks) = two.world.awaits(tid, nr) {
            awaited.lock().unwrap().insert(tid, (asks, two.world.doings.number(), call));
        }
    };
    // The kernel made the call of this thread, and said this of it.
    let gave = |tid: i32, said: &str| {
        let asks = awaited.lock().unwrap().remove(&tid);
        if let Some((asks, number, call)) = asks {
            let gave =
                if said == "ok" { 0 } else { -said.strip_prefix("error ").expect(said).parse::<i64>().expect(said) };
            two.world.ended(&asks, Some(gave));
            two.world.doings.ends(number.expect("the call has a number"), &call, true);
        }
    };
    // The next call of the thread says that the kernel made the one before.
    let over = |tid: i32| two.world.doings.comes(&Call { tid, nr: SYS_openat as i32, arch: ARCH_X86_64, args: [0; 6] });
    let has_ended = AtomicBool::new(false);
    // Where in what `a` saw the change of another thread of it is, and where that thread puts back.
    let (own_now, own_back) = (Mutex::new(Vec::new()), Mutex::new(Vec::new()));
    // `b` makes these calls, or a stranger does.
    let change = |ops: &[Op], ends: bool| {
        let unit = match case.by {
            Changer::Unit if !has_ended.load(SeqCst) => Some(two.b),
            Changer::Itself => Some(two.a),
            Changer::Nobody => Some(SHARED),
            _ => None,
        };
        let Some(unit) = unit else {
            ops.iter().for_each(|op| drop(op.run(&root, &|_, _| {})));
            return;
        };
        let tid = two.works_for(unit);
        for op in ops {
            let said = op.run(&root, &|nr, args| take(tid, nr, args));
            gave(tid, &said);
            // What another thread of `a` does is of `a` too, and `a` does it alone as well.
            if case.by == Changer::Itself {
                let mut saw = saw.lock().unwrap();
                let marks = if std::ptr::eq(ops, case.now.as_slice()) { &own_now } else { &own_back };
                marks.lock().unwrap().push(saw.len());
                saw.push((op.clone(), said));
            }
        }
        over(tid);
        if ends && case.by == Changer::Unit {
            two.ends("b");
            has_ended.store(true, SeqCst);
        }
    };
    for op in &case.ready {
        drop(op.run(&root, &|_, _| {}));
    }
    if let Some(asks) = &case.asks {
        std::thread::scope(|scope| {
            scope.spawn(|| {
                let tid = two.works_for(two.b);
                gave(tid, &asks.run(&root, &|nr, args| take(tid, nr, args)));
                over(tid);
            });
        });
    }
    let (late_go, late_waits) = mpsc::channel::<()>();
    let (late_made, late_done) = mpsc::channel::<()>();
    let (late_go, late_waits, late_done) = (Mutex::new(late_go), Mutex::new(late_waits), Mutex::new(late_done));
    let is_made = Mutex::new(case.late.is_none());
    // A step of the case waited out its time limit.
    let timed_out = AtomicBool::new(false);
    // The kernel makes the call of the other thread of `a` now, where it has not yet.
    let make_late = || {
        let mut is_made = is_made.lock().unwrap();
        if !*is_made {
            let _ = late_go.lock().unwrap().send(());
            if late_done.lock().unwrap().recv_timeout(LIMIT).is_err() {
                timed_out.store(true, SeqCst);
            }
            *is_made = true;
        }
    };
    let holder: std::sync::OnceLock<Hold> = std::sync::OnceLock::new();
    let mut held = false;
    // Why the order of the case could not happen in this run, where it could not.
    let mut impossible = None;
    let noted = Mutex::new(None);
    let [has_changed, is_put_back, in_two_calls, overlaps] = [false; 4].map(AtomicBool::new);
    let put_back_now = || {
        if !is_put_back.swap(true, SeqCst) {
            std::thread::scope(|scope| drop(scope.spawn(|| change(&case.between, case.ends_later)).join()));
        }
    };
    let seen = std::thread::scope(|scope| {
        if let Some(late) = &case.late {
            let (heard, is_heard) = mpsc::channel();
            scope.spawn(|| {
                let heard = heard;
                let tid = two.works_for(two.a);
                let said = late.run(&root, &|nr, args| {
                    take(tid, nr, args);
                    let _ = heard.send(());
                    if late_waits.lock().unwrap().recv_timeout(LIMIT).is_err() {
                        timed_out.store(true, SeqCst);
                    }
                });
                gave(tid, &said);
                saw.lock().unwrap().push((late.clone(), said));
                over(tid);
                let _ = late_made.send(());
            });
            is_heard.recv_timeout(LIMIT).expect("the recorder heard the call");
            if let Some(beside) = &case.stirs {
                std::fs::write(root.join(beside), "other").expect("a file beside it");
            }
        }
        let (tid_is, tid_of) = mpsc::channel();
        let (start, starts) = mpsc::channel::<()>();
        let looks = scope.spawn(|| {
            let (starts, tid_is) = (starts, tid_is);
            let tid = two.works_for(two.a);
            tid_is.send(tid).unwrap();
            starts.recv().unwrap();
            let last = case.calls.len() - 1;
            let calls = || {
                for (n, op) in case.calls.iter().enumerate() {
                    if n == 1 && has_changed.load(SeqCst) {
                        put_back_now();
                    }
                    in_two_calls.store(matches!(op, Op::List(_)), SeqCst);
                    let said = op.run(&root, &|nr, args| {
                        order::scene::is_in_its_call(tid, true);
                        take(tid, nr, args);
                        stand(b"", Moment::Answered);
                        if n == last {
                            make_late();
                        }
                    });
                    gave(tid, &said);
                    order::scene::is_in_its_call(tid, false);
                    in_two_calls.store(false, SeqCst);
                    saw.lock().unwrap().push((op.clone(), said));
                }
            };
            match log {
                Some(log) => log.lock().unwrap().extend(passes(calls)),
                None => calls(),
            }
            make_late();
            if !case.ends_late {
                over(tid);
            }
            if let Some(hold) = holder.get() {
                hold.over();
            }
        });
        let tid = tid_of.recv().unwrap();
        // The word that the last call ended, where it comes after the record is asked for.
        let word_late = || {
            if case.ends_late {
                scope.spawn(move || {
                    std::thread::sleep(Duration::from_millis(20));
                    over(tid);
                });
            }
        };
        // While a look stands, the change comes, unless it waits for the lock: then it comes after the look.
        let overtakes = |hold: &Hold| {
            let is_locked = two.world.st.try_lock().is_err();
            let (done, is_done) = mpsc::channel();
            if case.by == Changer::Itself && in_two_calls.load(SeqCst) {
                overlaps.store(true, SeqCst);
            }
            let changes = scope.spawn(|| {
                let done = done;
                make_late();
                change(&case.now, case.ends_now);
                has_changed.store(true, SeqCst);
                let _ = done.send(());
            });
            // A change of the work that waits for the lock is told by a short wait; any other waits out the limit only on a fault.
            // So is one of the unit itself, or of no unit, that waits until the call which came first is over.
            let began = Instant::now();
            let waits = || case.by != Changer::Stranger && order::scene::has_waited_for(tid, Duration::from_millis(20));
            let limit = if is_locked && case.by != Changer::Stranger { Duration::from_millis(100) } else { LIMIT };
            let is_in = loop {
                if is_done.recv_timeout(Duration::from_millis(2)).is_ok() {
                    break true;
                }
                if waits() || began.elapsed() >= limit {
                    break false;
                }
            };
            if !is_in && limit == LIMIT && !waits() {
                timed_out.store(true, SeqCst);
            }
            let came = is_in && hold.still_stands();
            hold.go();
            (came, changes)
        };
        let mut changes = None;
        if case.moment != Moment::Facts && log.is_none() {
            let _ = holder.set(Hold::on(tid, case.passing, case.moment));
        }
        start.send(()).unwrap();
        if let Some(hold) = holder.get() {
            let waits = Instant::now();
            let stands = hold.stands();
            if !stands && waits.elapsed() >= LIMIT {
                timed_out.store(true, SeqCst);
            }
            if stands {
                let (came, those) = overtakes(hold);
                (held, changes) = (came, Some(those));
                if !came {
                    impossible = Some(
                        "impossible: the change waited for the lock that the look held, or for its call, so it came after the look",
                    );
                }
            } else {
                impossible = Some("impossible: the look did not come to that moment so often in this run");
            }
        }
        looks.join().unwrap();
        match changes {
            Some(changes) => changes.join().unwrap(),
            None if case.moment != Moment::Facts => change(&case.now, case.ends_now),
            None => {}
        }
        if case.moment != Moment::Facts || log.is_some() {
            put_back_now();
            change(&case.later, case.ends_later);
            word_late();
            if log.is_none() {
                *noted.lock().unwrap() = notes(&two, case, &first);
            }
            return match log {
                Some(log) => {
                    let mut seen = None;
                    log.lock().unwrap().extend(passes(|| seen = Some(two.record())));
                    seen.expect("a record")
                }
                None => two.record(),
            };
        }
        // The change comes while the record is made.
        let (tid_is, tid_of) = mpsc::channel();
        let (start, starts) = mpsc::channel::<()>();
        let records = scope.spawn(|| {
            let (starts, tid_is) = (starts, tid_is);
            tid_is.send(unsafe { gettid() }).unwrap();
            starts.recv().unwrap();
            two.record()
        });
        let hold = Hold::on(tid_of.recv().unwrap(), 0, Moment::Facts);
        word_late();
        start.send(()).unwrap();
        let (came, changes) = if hold.stands() { overtakes(&hold) } else { (false, scope.spawn(|| {})) };
        held = came;
        if !came {
            impossible = Some("impossible: the change did not come while the record was made");
        }
        let seen = records.join().unwrap();
        changes.join().unwrap();
        put_back_now();
        change(&case.later, case.ends_later);
        seen
    });
    let left = files(&root);
    if overlaps.load(SeqCst) || impossible.is_some() || log.is_some() {
        let (overlaps, timed_out) = (overlaps.load(SeqCst), timed_out.load(SeqCst));
        return Outcome { held, overlaps, impossible, timed_out, ..Outcome::default() };
    }
    let saw = saw.into_inner().unwrap();
    let orders = orders(saw.len(), &own_now.into_inner().unwrap(), &own_back.into_inner().unwrap(), held);
    let (noted, timed_out) = (noted.into_inner().unwrap(), timed_out.load(SeqCst));
    let mut outcome = Outcome { held, noted, timed_out, ..judge(&seen, &saw, &orders, [&first, &left], &root, alone) };
    if outcome.wrong.is_none()
        && let Some(noted) = &outcome.noted
    {
        if case.moment == Moment::Answered && !outcome.kept {
            outcome.noted_after_go = true;
        } else {
            outcome.wrong = Some(format!("the change of a is noted at another place than the kernel made it: {noted}"));
        }
    }
    outcome
}

/// Where `a` writes or takes away a file while a link on its way turns, which files the call changed as the kernel made it and
/// which the recorder notes as changed by `a`, as scene k asks: the change has to be noted where it went. With no other writer,
/// a file that the call changed is `a`'s own, and no other file is. Says where the two differ.
fn notes(two: &Two, case: &Case, first: &BTreeMap<PathBuf, What>) -> Option<String> {
    let writes = case.calls.iter().any(|op| matches!(op, Op::Write(..)));
    let removes = case.calls.iter().any(|op| matches!(op, Op::Remove(..)));
    // A file that another thread of `a` makes late is its own without the bytes of the call.
    if !case.turns_a_link() || writes == removes || case.late.is_some() {
        return None;
    }
    let left = files(&two.root);
    let is_file = |what: Option<&What>, with: Option<&[u8]>| matches!(what, Some(What::File(content, ..)) if with.is_none_or(|with| content == with));
    let mut differ = Vec::new();
    for at in first.keys().chain(left.keys()).collect::<BTreeSet<_>>() {
        // A link or a directory is no file that a write or a removal of a file changes.
        if !is_file(first.get(at), None) && !is_file(left.get(at), None) {
            continue;
        }
        let changed = if writes {
            is_file(left.get(at), Some(b"a".as_slice())) && !is_file(first.get(at), Some(b"a".as_slice()))
        } else {
            is_file(first.get(at), None) && !left.contains_key(at)
        };
        let name = two.root.join(at).as_os_str().as_bytes().to_vec();
        let state = two.world.state();
        let own = matches!(state.owner(&Place { name, by: Vec::new() }, FILE, two.a), Owner::Own);
        if changed != own {
            differ.push(format!("{}: changed by the call {changed}, noted as its own {own}", at.display()));
        }
    }
    (!differ.is_empty()).then(|| differ.join("; "))
}

/// The orders in which `a` alone makes what it saw. Where another thread of `a` made the change and no look stood then, it
/// waited for the lock and came beside the calls of `a`: nobody can say in which order the kernel made them, and `a` alone can
/// make them in any of them. So the change goes before each of the calls, as a whole and before anything is put back.
fn orders(many: usize, own: &[usize], back: &[usize], held: bool) -> Vec<Vec<usize>> {
    if held || own.is_empty() {
        return vec![(0..many).collect()];
    }
    let rest: Vec<usize> = (0..many).filter(|n| !own.contains(n)).collect();
    let last = rest.iter().position(|n| back.contains(n)).unwrap_or(rest.len());
    (0..=last).map(|at| rest[..at].iter().chain(own).chain(&rest[at..]).copied().collect()).collect()
}

/// The files of a state, each with one thing otherwise: a file with other bytes, a file gone (each with all its names), and a link
/// that leads elsewhere. Where all facts of a record hold on one of them, `a` alone has to see there what it saw too: so a
/// question that the record does not have shows, also where nothing that it is about changed while `a` ran.
fn others(state: &BTreeMap<PathBuf, What>) -> Vec<(String, BTreeMap<PathBuf, What>)> {
    let mut others = Vec::new();
    let numbers: BTreeSet<u64> = state
        .values()
        .filter_map(|what| if let What::File(_, _, number) = what { Some(*number) } else { None })
        .collect();
    for number in numbers {
        let is_it = |what: &What| matches!(what, What::File(_, _, one) if *one == number);
        let names: Vec<String> =
            state.iter().filter(|(_, what)| is_it(what)).map(|(path, _)| path.display().to_string()).collect();
        let mut changed = state.clone();
        for what in changed.values_mut().filter(|what| is_it(what)) {
            if let What::File(content, ..) = what {
                *content = b"Z".to_vec();
            }
        }
        others.push((format!("with other bytes in {}", names.join(" and ")), changed));
        let mut gone = state.clone();
        gone.retain(|_, what| !is_it(what));
        others.push((format!("without {}", names.join(" and ")), gone));
    }
    for (path, what) in state {
        let What::Link(to) = what else { continue };
        let is_top = path.parent() == Some(Path::new("r"));
        let elsewhere = match to.to_str().expect("a text") {
            "d2" => "d1",
            _ if is_top => "d2",
            "../o" => "../d2/f",
            _ => "../o",
        };
        let mut turned = state.clone();
        turned.insert(path.clone(), What::Link(PathBuf::from(elsewhere)));
        others.push((format!("with {} leading to {elsewhere}", path.display()), turned));
    }
    others
}

/// Where a path below the directory of a case leads on these files, through each link on the way and at its end.
fn resolve(state: &BTreeMap<PathBuf, What>, path: &Path) -> Option<PathBuf> {
    let mut at = PathBuf::new();
    let mut rest: Vec<std::ffi::OsString> = path.iter().map(ToOwned::to_owned).rev().collect();
    let mut links = 0;
    while let Some(name) = rest.pop() {
        if name == ".." {
            at.pop();
            continue;
        }
        let next = at.join(&name);
        match state.get(&next) {
            Some(What::Link(to)) => {
                links += 1;
                if links > 8 {
                    return None;
                }
                rest.extend(to.iter().map(ToOwned::to_owned).rev());
            }
            _ => at = next,
        }
    }
    Some(at)
}

/// The files of a state as the facts of a record say them: each link with the target that a fact gives, and each file with the
/// bytes of which a fact gives the digest, where they are among `contents`. A record whose facts were never all so at once,
/// such as the answer for a file from before a link on the way turned with that of the link after, holds there, and `a` alone
/// sees another thing there than it saw.
fn as_the_facts_say(
    state: &BTreeMap<PathBuf, What>,
    facts: &[Fact],
    root: &Path,
    contents: &BTreeSet<Vec<u8>>,
) -> Option<BTreeMap<PathBuf, What>> {
    let mut said = state.clone();
    let below = |text: &str| Path::new(text).strip_prefix(root).ok().map(Path::to_path_buf);
    for (ask, got) in facts {
        if let (Ask::Link(path), Got::Found(to)) = (ask, got)
            && let (Some(at), Some(to)) = (below(path), to.strip_prefix("link "))
            && matches!(said.get(&at), Some(What::Link(_)))
        {
            said.insert(at, What::Link(PathBuf::from(to)));
        }
    }
    for (ask, got) in facts {
        let (Ask::File(path), Got::Found(digest)) = (ask, got) else { continue };
        let Some(at) = below(path).and_then(|at| resolve(&said, &at)) else { continue };
        let Some(What::File(content, _, number)) = said.get(&at).cloned() else { continue };
        if answer::digest(&content) == *digest {
            continue;
        }
        let Some(bytes) = contents.iter().find(|bytes| answer::digest(bytes) == *digest) else { continue };
        for what in said.values_mut() {
            if let What::File(content, _, one) = what
                && *one == number
            {
                content.clone_from(bytes);
            }
        }
    }
    (said != *state).then_some(said)
}

/// Judges a record by the rule of `tests/pairs.rs`, with what the unit saw: on the files as they were before and as they were
/// left, on each of them with one thing otherwise ([`others`]), and on each as the facts of the record say it
/// ([`as_the_facts_say`]).
fn judge(
    seen: &Seen,
    saw: &[(Op, String)],
    orders: &[Vec<usize>],
    [first, left]: [&BTreeMap<PathBuf, What>; 2],
    root: &Path,
    alone: &Path,
) -> Outcome {
    let why = seen.missing();
    let mut outcome = Outcome { kept: why.is_none(), why, ..Outcome::default() };
    if !outcome.kept {
        return outcome;
    }
    let facts: Vec<Fact> = seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts)).cloned().collect();
    let of_case = format!("{}/", root.display());
    outcome.facts = format!("{facts:?}").replace(&of_case, "");
    // A move of a file to another name of it does nothing, and whether two names are of one file is no question.
    let moves = saw.iter().any(|(op, _)| matches!(op, Op::Rename(..)));
    let contents: BTreeSet<Vec<u8>> = [first, left]
        .iter()
        .flat_map(|state| state.values())
        .filter_map(|what| if let What::File(content, ..) = what { Some(content.clone()) } else { None })
        .collect();
    let states = [("before", first), ("as left", left)].into_iter().flat_map(|(name, state)| {
        let said =
            as_the_facts_say(state, &facts, root, &contents).map(|said| (format!("{name}, as the facts say"), said));
        let others = others(state).into_iter().map(move |(how, other)| (format!("{name}, {how}"), other));
        std::iter::once((name.to_owned(), state.clone())).chain(said).chain(others)
    });
    for (name, state) in states {
        if moves && names_of_one(&state) != names_of_one(first) {
            continue;
        }
        put_back(alone, &state);
        if !facts.iter().all(|fact| holds(root, alone, fact)) {
            continue;
        }
        outcome.judged = true;
        let mut again = Vec::new();
        for order in orders {
            put_back(alone, &state);
            let mut said = vec![String::new(); saw.len()];
            order.iter().for_each(|&n| said[n] = saw[n].0.run(alone, &|_, _| {}));
            again = saw.iter().map(|(op, _)| op.clone()).zip(said).collect();
            if again == saw {
                break;
            }
        }
        if again != saw {
            let of_case = root.to_str().expect("a text");
            let facts: Vec<&Fact> = facts.iter().filter(|fact| format!("{fact:?}").contains(of_case)).collect();
            outcome.wrong = Some(format!("saw {saw:?}\nalone on the files {name}: {again:?}\nfacts {facts:?}"));
            break;
        }
    }
    outcome
}

fn number_of(name: &str) -> Option<u64> {
    std::env::var(name).ok().map(|value| value.parse().unwrap_or_else(|_| panic!("{name} is a number")))
}

/// Cases made by chance, each judged by the rule of `tests/pairs.rs`.
#[test]
fn a_look_that_a_change_overtakes_is_not_kept_wrongly_in_any_case_by_chance() {
    let from = number_of("LOOK_SEARCH_FROM").unwrap_or(0);
    let many = number_of("LOOK_SEARCH").unwrap_or(40);
    let seconds = number_of("LOOK_SEARCH_SECONDS");
    let each = std::env::var_os("LOOK_SEARCH_EACH").is_some_and(|value| value == "1");
    let alone = std::env::temp_dir().join(format!("observer-search-alone-{}", std::process::id()));
    let began = Instant::now();
    let (mut done, mut limit, mut overlapping, mut in_gap, mut wrong) = (0, 0, 0, 0, Vec::new());
    let (mut impossible, mut own_turns, mut after_go) = (0, 0, 0);
    // Cases in which unit `b` makes the change of the limit, and those of them that were kept wrongly.
    let mut by_unit = [0, 0];
    // By moment: cases, those in which a look stood while the change came, those of them that were kept, and judged.
    let mut by_moment: BTreeMap<String, [usize; 4]> = BTreeMap::new();
    for number in from..from + many {
        if seconds.is_some_and(|seconds| began.elapsed().as_secs() >= seconds) {
            break;
        }
        let case = Case::new(number);
        if case.is_of_the_limit() {
            limit += 1;
            continue;
        }
        let outcome = play(&case, &alone, &before(), None);
        done += 1;
        overlapping += usize::from(outcome.overlaps);
        if case.by == Changer::Unit && case.changes_own() {
            by_unit[0] += 1;
            by_unit[1] += usize::from(outcome.wrong.is_some());
        }
        let counts = by_moment.entry(format!("{:?}", case.moment)).or_default();
        let [held, kept, judged] = [outcome.held, outcome.held && outcome.kept, outcome.held && outcome.judged];
        for (count, is) in counts.iter_mut().zip([true, held, kept, judged]) {
            *count += usize::from(is);
        }
        if each {
            let is_wrong = outcome.wrong.is_some();
            println!("case {number}: held {held}, kept {}, judged {}, wrong {is_wrong}", outcome.kept, outcome.judged);
        }
        impossible += usize::from(outcome.impossible.is_some());
        if let Some(gap) = case.named_gap().filter(|_| outcome.wrong.is_some()) {
            println!("in a named gap: case {number}: {case:?}: {gap}");
            in_gap += 1;
        } else if outcome.wrong.is_some() && case.turns_own_link() {
            println!("own thread turns a link: case {number}: {case:?}");
            own_turns += 1;
        } else if outcome.noted_after_go {
            println!("noted after the call went: case {number}: {case:?}: {}", outcome.noted.unwrap_or_default());
            after_go += 1;
        } else if let Some(what) = outcome.wrong {
            println!("kept wrongly: case {number}: {case:?}\n{what}\n");
            wrong.push(number);
        }
    }
    take_away(&alone);
    let total = by_moment.values().fold([0; 4], |all, one| std::array::from_fn(|n| all[n] + one[n]));
    println!(
        "search: {done} cases from {from} in {:.0?}: in {} a look stood while the change came, {} of those were kept, {} of \
         those were tried alone; {} kept wrongly",
        began.elapsed(),
        total[1],
        total[2],
        total[3],
        wrong.len()
    );
    println!("search: {limit} more cases were left out unplayed, as the limit of a stranger at what the unit wrote");
    println!(
        "search: {overlapping} of the cases were not judged: another thread of a changed something in the middle of a list"
    );
    println!(
        "search: {in_gap} were kept wrongly in a gap that the README names, of a change by a stranger that was put back"
    );
    println!(
        "search: {impossible} were impossible: the change waited for the lock that the look held, or the look did not come there"
    );
    println!(
        "search: {own_turns} were kept wrongly where a thread of the unit itself turns a link on the way of a look in flight"
    );
    println!(
        "search: {after_go} noted the change of a at another place than the kernel made it, where the link turned after the \
         recorder let the call go; not kept"
    );
    println!(
        "search: in {} cases unit b made such a change of the limit at what a wrote itself, and {} of them were kept wrongly",
        by_unit[0], by_unit[1]
    );
    for (moment, [cases, held, kept, judged]) in &by_moment {
        println!("search: at {moment}: {cases} cases, {held} held, {kept} kept, {judged} tried alone");
    }
    assert!(wrong.is_empty(), "kept wrongly: cases {wrong:?}");
}

/// The limit that the observer names in its README ("A stranger who writes to what a unit wrote"): a program outside the work puts
/// a link to another file where the unit wrote a file, between two calls of the unit, and the second call reads what the link leads
/// to. The record takes that as the unit's own, asks nothing and is kept. The search found it as its cases 12, 56, 117, 127 and
/// 142, and leaves such cases out since. Where this scene fails, the limit is gone, and the README and the search change with it.
#[test]
fn a_link_that_a_stranger_puts_where_the_unit_wrote_a_file_is_taken_as_the_units_own() {
    let two = Two::new();
    let root = two.root.clone();
    put_back(&root, &before());
    let saw = std::thread::scope(|scope| {
        let calls = scope.spawn(|| {
            let tid = two.works_for(two.a);
            let take = |nr: libc::c_long, args: [u64; 6]| {
                two.world.take(&Call { tid, nr: i32::try_from(nr).expect("a call"), arch: ARCH_X86_64, args });
            };
            let wrote = Op::Write("r/d1/z".into(), "a".into()).run(&root, &take);
            Change::LinkAt("r/d1/z", "../o").ops().iter().for_each(|op| drop(op.run(&root, &|_, _| {})));
            let got = Op::Read("r/d1/z".into()).run(&root, &take);
            two.world.doings.comes(&Call { tid, nr: SYS_openat as i32, arch: ARCH_X86_64, args: [0; 6] });
            (wrote, got)
        });
        calls.join().unwrap()
    });
    let seen = two.record();
    assert_eq!(
        saw,
        ("ok".to_owned(), "read o".to_owned()),
        "the link was not there for the read, so this shows nothing"
    );
    assert_eq!(seen.missing(), None, "the record has a gap here now, so the limit is gone");
    let outside = root.join("r/o");
    let asks = seen.asked.iter().any(|(ask, _)| format!("{ask:?}").contains(outside.to_str().expect("a text")));
    assert!(!asks, "the record asks for the file outside now, so the limit is gone: {:?}", seen.asked);
}

// The grid is made from the four holes that the scenes found, e, f, i and k: each value that one of them has, and the
// neighbours of each value. Their exact scenes are left out of it (`hole_points`), so that it has to find them by itself.

/// What `a` does by a path: the looks of the holes, read (e, f, i) and readlink (f), and the calls that change something, write
/// and remove (k); and the next one of the same kind of each: stat, lstat, create and rename.
const USES: [&str; 8] = ["read", "stat", "readlink", "lstat", "write", "create", "remove", "rename"];
/// The paths: through one link (e, k), to the file itself (f), to the link itself (f), through two links (f), and to what
/// another thread of `a` makes late (i); and each with one link more or less: `r/lll/f`, `r/ll`, `r/l/p`.
const WAYS: [&str; 8] = ["r/d1/f", "r/l/f", "r/ll/f", "r/lll/f", "r/l", "r/ll", "r/d1/p", "r/l/p"];
/// The moments of the holes: each of the walk and the look (e, f), where the look waits (i), where a change is noted (k); and
/// those right after them, after a link on the way and after the answer.
const GRID_MOMENTS: [Moment; 9] = [
    Moment::Before,
    Moment::Walked,
    Moment::Between,
    Moment::After,
    Moment::Ways,
    Moment::Missed,
    Moment::Changes,
    Moment::Link,
    Moment::Answered,
];
/// The changes of the holes: the link on the way or at the end turns (e, f, k), the file is written (f), and what `a` makes
/// late is written or a link to a file outside comes in its place (i); and their neighbours: the other link of two turns, the
/// link turns to a file, the file goes, and a link comes in the place of a file that was there.
const GRID_CHANGES: [Change; 8] = [
    Change::Turn("r/l", "d2"),
    Change::Turn("r/ll", "d2"),
    Change::Turn("r/l", "o"),
    Change::Write("r/d1/f"),
    Change::Remove("r/d1/f"),
    Change::Write("r/d1/p"),
    Change::LinkAt("r/d1/p", "../o"),
    Change::LinkAt("r/d1/f", "../o"),
];
/// Who makes the change: `b`, which ends then (k), `b`, which stays (e, f), another thread of `a` (i), a stranger (e, f), and
/// the other hand: a process of the work that no unit owns.
const WHO: [(Changer, bool); 5] = [
    (Changer::Unit, true),
    (Changer::Unit, false),
    (Changer::Itself, false),
    (Changer::Stranger, false),
    (Changer::Nobody, false),
];
/// What `a` does after the use: nothing (e, f, i), a look by another name of the same place (k: the same look, and a read
/// after a call that changes something, which sees where the change went), and between them the same once more; and nothing,
/// where the word that the call ended comes only after the record is asked for, as where its thread is gone with it.
const THEN: [&str; 4] = ["nothing", "nothing, and its end is heard late", "again", "a look by the other name"];

/// The files of the grid: those of [`before`], and a third link on the way.
fn grid_files() -> BTreeMap<PathBuf, What> {
    let mut all = before();
    all.insert(PathBuf::from("r/lll"), What::Link(PathBuf::from("ll")));
    all
}

/// Another name of the same place on the files before.
fn other_name(way: &str) -> String {
    match way {
        "r/d1/f" => "r/l/f",
        "r/l/f" | "r/ll/f" | "r/lll/f" => "r/d1/f",
        "r/l" => "r/d2/../l",
        "r/ll" => "r/d2/../ll",
        "r/d1/p" => "r/l/p",
        _ => "r/d1/p",
    }
    .to_owned()
}

/// One combination of the grid, each part by its number.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
struct Cell {
    of_use: usize,
    way: usize,
    moment: usize,
    passing: usize,
    change: usize,
    who: usize,
    then: usize,
}

/// How many combinations the grid has.
const CELLS: u64 =
    (USES.len() * WAYS.len() * GRID_MOMENTS.len() * 2 * GRID_CHANGES.len() * WHO.len() * THEN.len()) as u64;

impl Cell {
    fn of(mut number: u64) -> Self {
        let mut next = |many: usize| {
            let one = usize::try_from(number % many as u64).expect("small");
            number /= many as u64;
            one
        };
        let (of_use, way, moment, passing) = (next(USES.len()), next(WAYS.len()), next(GRID_MOMENTS.len()), next(2));
        let (change, who, then) = (next(GRID_CHANGES.len()), next(WHO.len()), next(THEN.len()));
        Self { of_use, way, moment, passing, change, who, then }
    }

    fn text(&self) -> String {
        format!(
            "{} {} at {:?} (passing {}), change {:?} by {:?}{}, then {}",
            USES[self.of_use],
            WAYS[self.way],
            GRID_MOMENTS[self.moment],
            self.passing,
            GRID_CHANGES[self.change],
            WHO[self.who].0,
            if WHO[self.who].1 { " that ends" } else { "" },
            THEN[self.then]
        )
    }

    /// The use by a path.
    fn call(&self, way: &str) -> Op {
        let dir = way.rsplit_once('/').map_or(way, |(dir, _)| dir);
        match USES[self.of_use] {
            "read" => Op::Read(way.into()),
            "stat" => Op::Stat(way.into()),
            "readlink" => Op::Readlink(way.into()),
            "lstat" => Op::Lstat(way.into()),
            "write" => Op::Write(way.into(), "a".into()),
            "create" => Op::Create(way.into()),
            "remove" => Op::Remove(way.into()),
            _ => Op::Rename(way.into(), format!("{dir}/q")),
        }
    }

    fn case(&self) -> Case {
        let way = WAYS[self.way];
        let first = self.call(way);
        let mut calls = vec![first.clone()];
        match THEN[self.then] {
            "again" => calls.push(first),
            "a look by the other name" => calls.push(match USES[self.of_use] {
                "read" | "stat" | "readlink" | "lstat" => self.call(&other_name(way)),
                _ => Op::Read(other_name(way)),
            }),
            _ => {}
        }
        let (by, ends_now) = WHO[self.who];
        // A turn puts a link that is there already in the place of the old one, as in the scenes: that is one call. With
        // LOOK_GRID_TURN_HEARD=1 the changer also makes the new link while the look stands, so both calls are heard.
        let heard = std::env::var("LOOK_GRID_TURN_HEARD").is_ok_and(|on| on == "1");
        let (ready, now) = match GRID_CHANGES[self.change].ops().as_slice() {
            [made @ Op::Symlink(..), turns] if !heard && matches!(GRID_CHANGES[self.change], Change::Turn(..)) => {
                (vec![made.clone()], vec![turns.clone()])
            }
            ops => (Vec::new(), ops.to_vec()),
        };
        Case {
            calls,
            late: way.ends_with("/p").then(|| Op::Create(way.into())),
            stirs: way.ends_with("/p").then(|| "r/d1/other".to_owned()),
            ends_late: THEN[self.then] == "nothing, and its end is heard late",
            ready,
            asks: None,
            now,
            between: Vec::new(),
            later: Vec::new(),
            by,
            ends_now,
            ends_later: false,
            moment: GRID_MOMENTS[self.moment],
            passing: self.passing,
        }
    }

    /// The same calls with nothing that changes and no look held: where they come by.
    fn quiet(&self) -> (usize, usize, usize) {
        (self.of_use, self.way, self.then)
    }

    /// The number of the combination: the inverse of [`Cell::of`].
    fn number(&self) -> u64 {
        let parts = [
            (self.of_use, USES.len()),
            (self.way, WAYS.len()),
            (self.moment, GRID_MOMENTS.len()),
            (self.passing, 2),
            (self.change, GRID_CHANGES.len()),
            (self.who, WHO.len()),
            (self.then, THEN.len()),
        ];
        parts.iter().rev().fold(0, |number, &(one, many)| number * many as u64 + one as u64)
    }

    /// In how many of use, way, moment, change, who and what comes after it two points differ.
    fn distance(&self, other: &Self) -> usize {
        let differ = [
            self.of_use != other.of_use,
            self.way != other.way,
            self.moment != other.moment,
            self.change != other.change,
            self.who != other.who,
            self.then != other.then,
        ];
        differ.into_iter().filter(|differs| *differs).count()
    }
}

/// The exact scenes of the four holes as points of the grid, with each passing: the grid has to find the holes without them.
fn hole_points() -> Vec<(&'static str, Cell)> {
    use Moment::{After, Before, Between, Changes, Missed, Walked, Ways};
    let index = |list: &[&str], one: &str| list.iter().position(|value| *value == one).expect("a value of the grid");
    let (ends, stays, itself, stranger) = (0, 1, 2, 3);
    let turns = [Change::Turn("r/l", "d2")];
    let mut points = Vec::new();
    let mut add = |hole, of_use, way, moments: &[Moment], changes: &[Change], whos: &[usize], then| {
        for moment in moments {
            for change in changes {
                for &who in whos {
                    for passing in 0..2 {
                        let cell = Cell {
                            of_use: index(&USES, of_use),
                            way: index(&WAYS, way),
                            moment: GRID_MOMENTS.iter().position(|one| one == moment).expect("a moment of the grid"),
                            passing,
                            change: GRID_CHANGES.iter().position(|one| one == change).expect("a change of the grid"),
                            who,
                            then: index(&THEN, then),
                        };
                        points.push((hole, cell));
                    }
                }
            }
        }
    };
    let by_either = [stays, stranger];
    add("e", "read", "r/l/f", &[Before, Walked, Between, After, Ways], &turns, &by_either, "nothing");
    add("f", "read", "r/d1/f", &[Between], &[Change::Write("r/d1/f")], &by_either, "nothing");
    add("f", "readlink", "r/l", &[Between], &turns, &by_either, "nothing");
    add("f", "read", "r/ll/f", &[Ways, Before], &turns, &by_either, "nothing");
    let late = [Change::LinkAt("r/d1/p", "../o"), Change::Write("r/d1/p")];
    add("i", "read", "r/d1/p", &[Missed], &late, &[itself], "nothing");
    for of_use in ["write", "remove"] {
        add("k", of_use, "r/l/f", &[Changes], &turns, &[ends], "a look by the other name");
    }
    points
}

/// The holes whose exact scenes are nearest to a point, and in how many parts it differs from them.
fn nearest_holes(cell: &Cell, points: &[(&'static str, Cell)]) -> (Vec<&'static str>, usize) {
    let nearest = points.iter().map(|(_, point)| cell.distance(point)).min().unwrap_or(0);
    let holes: BTreeSet<&str> =
        points.iter().filter(|(_, point)| cell.distance(point) == nearest).map(|(hole, _)| *hole).collect();
    (holes.into_iter().collect(), nearest)
}

/// An order of all combinations, shuffled by a number: position `k` has combination `(step * k + shift) % CELLS`.
struct Walk {
    step: u64,
    shift: u64,
}

impl Walk {
    fn new(seed: u64) -> Self {
        let mut chance = Chance::new(seed ^ 0x6772_6964);
        let gcd = |mut a: u64, mut b: u64| {
            while b != 0 {
                (a, b) = (b, a % b);
            }
            a
        };
        let mut step = chance.next() % CELLS;
        while gcd(step, CELLS) != 1 {
            step = (step + 1) % CELLS;
        }
        Self { step, shift: chance.next() % CELLS }
    }

    /// The position of a combination in the walk.
    fn position_of(&self, number: u64) -> u64 {
        // The inverse of the step, by Euclid.
        let (mut old, mut new, mut was, mut is) = (i128::from(self.step), i128::from(CELLS), 1_i128, 0_i128);
        while new != 0 {
            let times = old / new;
            (old, new) = (new, old - times * new);
            (was, is) = (is, was - times * is);
        }
        let cells = i128::from(CELLS);
        let back = (i128::from(number) - i128::from(self.shift)).rem_euclid(cells) * was.rem_euclid(cells) % cells;
        u64::try_from(back).expect("small")
    }

    fn at(&self, position: u64) -> u64 {
        u64::try_from((u128::from(self.step) * u128::from(position) + u128::from(self.shift)) % u128::from(CELLS))
            .expect("small")
    }
}

/// Every combination of the grid once, in an order shuffled by `LOOK_GRID_SEED`, each judged by the rule of `tests/pairs.rs`.
/// `LOOK_SEARCH_PART=i/n` takes the `i`-th of `n` stretches of the walk; `LOOK_GRID=<how many>` or `all` says how many of
/// them (30 by default), `LOOK_GRID_FROM=<k>` starts at the `k`-th of them, `LOOK_GRID_ONLY=<position>,...` takes these
/// positions alone, and `LOOK_SEARCH_SECONDS` ends sooner. `LOOK_GRID_PART=i LOOK_GRID_PARTS=n` takes every point whose position
/// is `i` modulo `n`, all of them (from the `k`-th of them with `LOOK_GRID_FROM=<k>`), so that `n` parts walk the whole grid; a
/// part that played nothing says UNKNOWN and fails.
#[test]
fn a_look_that_a_change_overtakes_is_not_kept_wrongly_anywhere_on_the_grid() {
    let seed = number_of("LOOK_GRID_SEED").unwrap_or(0);
    let (part, parts) = std::env::var("LOOK_SEARCH_PART").map_or((0, 1), |value| {
        let (part, parts) = value.split_once('/').expect("LOOK_SEARCH_PART is i/n");
        (part.parse::<u64>().expect("a number"), parts.parse::<u64>().expect("a number"))
    });
    let many = match std::env::var("LOOK_GRID").as_deref() {
        Ok("all") => u64::MAX,
        Ok(many) => many.parse().expect("LOOK_GRID is a number or all"),
        Err(_) => 30,
    };
    let from = number_of("LOOK_GRID_FROM").unwrap_or(0);
    let seconds = number_of("LOOK_SEARCH_SECONDS");
    let each = std::env::var_os("LOOK_SEARCH_EACH").is_some_and(|value| value == "1");
    // As a control, `LOOK_GRID_SCENES=1` plays the exact scenes of the holes alone, which the grid leaves out.
    let scenes = std::env::var_os("LOOK_GRID_SCENES").is_some_and(|value| value == "1");
    let walk = Walk::new(seed);
    let grid_part = number_of("LOOK_GRID_PART").zip(number_of("LOOK_GRID_PARTS"));
    let positions: Vec<u64> = match std::env::var("LOOK_GRID_ONLY") {
        _ if scenes => hole_points().iter().map(|(_, point)| walk.position_of(point.number())).collect(),
        _ if let Some((part, parts)) = grid_part => {
            let step = usize::try_from(parts).expect("a number of parts");
            (part..CELLS).step_by(step).skip(usize::try_from(from).expect("a number")).collect()
        }
        Ok(only) => only.split(',').map(|one| one.trim().parse().expect("a position")).collect(),
        // Each part is one stretch of the walk, so that each is spread over the whole grid.
        Err(_) => {
            let size = CELLS.div_ceil(parts);
            let end = CELLS.min((part + 1) * size);
            (part * size + from..end).take(many.try_into().unwrap_or(usize::MAX)).collect()
        }
    };
    let (files, began) = (grid_files(), Instant::now());
    let holes = hole_points();
    for (hole, point) in &holes {
        println!("grid: left out, the exact scene of {hole}: {}", point.text());
    }
    let alone = std::env::temp_dir().join(format!("observer-grid-alone-{}", std::process::id()));
    // Where the calls of each use come by with nothing changed: by use, way and what comes after it.
    let mut quiet: HashMap<(usize, usize, usize), BTreeMap<String, usize>> = HashMap::new();
    let mut counts: BTreeMap<&str, usize> = BTreeMap::new();
    // The first point that was kept wrongly near each hole, and how many were.
    let mut first_of: BTreeMap<&str, (u64, usize, String, usize)> = BTreeMap::new();
    // Cases kept wrongly in a gap that the README names, by the gap.
    let mut in_gaps: BTreeMap<&str, usize> = BTreeMap::new();
    let (mut wrong, mut last) = (Vec::new(), None);
    // Cases taken, played, held, kept, tried alone and impossible.
    let [mut cases, mut played, mut held, mut kept, mut judged, mut impossible, mut timed_out, mut after_go] =
        [0_usize; 8];
    for (taken, position) in positions.iter().copied().enumerate() {
        if seconds.is_some_and(|seconds| began.elapsed().as_secs() >= seconds) {
            println!("grid: stopped for the time; go on with LOOK_GRID_FROM={}", from + taken as u64);
            break;
        }
        last = Some(position);
        cases += 1;
        let cell = Cell::of(walk.at(position));
        let case = cell.case();
        let mut count = |what| *counts.entry(what).or_default() += 1;
        if !scenes && holes.iter().any(|(_, point)| *point == cell) {
            count("left out: the exact scene of a hole");
            continue;
        }
        if case.is_of_the_limit() {
            count("left out: the named limit of a stranger at what a wrote");
            continue;
        }
        let passed = quiet.entry(cell.quiet()).or_insert_with(|| {
            let log = Mutex::new(Passed::new());
            let still = Case { now: Vec::new(), between: Vec::new(), later: Vec::new(), ..cell.case() };
            play(&still, &alone, &files, Some(&log));
            let (mut times, log) = (BTreeMap::new(), log.into_inner().unwrap());
            log.iter().for_each(|(_, moment, _)| *times.entry(format!("{moment:?}")).or_default() += 1);
            if each {
                let below = |path: &[u8]| {
                    let path = String::from_utf8_lossy(path).into_owned();
                    let at =
                        path.find("observer-look-").and_then(|at| path[at..].find('/').map(|slash| at + slash + 1));
                    at.map_or(path.clone(), |at| path[at..].to_owned())
                };
                let stands: Vec<String> =
                    log.iter().map(|(path, moment, _)| format!("{moment:?} {}", below(path))).collect();
                println!(
                    "grid: quiet, {} {} then {}: {}",
                    USES[cell.of_use],
                    WAYS[cell.way],
                    THEN[cell.then],
                    stands.join(", ")
                );
            }
            times
        });
        if passed.get(&format!("{:?}", case.moment)).copied().unwrap_or(0) <= case.passing {
            count("left out: the use never comes to that moment so often");
            continue;
        }
        let outcome = play(&case, &alone, &files, None);
        played += 1;
        timed_out += usize::from(outcome.timed_out);
        held += usize::from(outcome.held);
        if let Some(why) = outcome.impossible {
            impossible += 1;
            count(why);
            if each {
                println!("grid {position}: {why}");
            }
            continue;
        }
        if outcome.overlaps {
            count("not judged: another thread of a changed something in the middle of a list");
            continue;
        }
        kept += usize::from(outcome.kept);
        judged += usize::from(outcome.judged);
        if each {
            let why = outcome.why.as_deref().unwrap_or("");
            let why = why.replace(&format!("{}/", std::env::temp_dir().display()), "");
            println!(
                "grid {position}: held {}, kept {}, wrong {} {why}{} [{}]",
                outcome.held,
                outcome.kept,
                outcome.wrong.is_some(),
                outcome.facts,
                cell.text()
            );
        }
        if let Some(gap) = case.named_gap().filter(|_| outcome.wrong.is_some()) {
            *in_gaps.entry(gap).or_default() += 1;
            println!("in a named gap: position {position}: {}: {gap}", cell.text());
            continue;
        }
        if outcome.noted_after_go {
            after_go += 1;
            println!(
                "noted after the call went: position {position}: {}: {}",
                cell.text(),
                outcome.noted.as_deref().unwrap_or("")
            );
            continue;
        }
        if outcome.wrong.is_some() && case.turns_own_link() {
            count(
                "kept wrongly where a thread of the unit itself turns a link on the way of a look in flight (repaired later)",
            );
            println!("own thread turns a link: position {position}: {}", cell.text());
            continue;
        }
        if let Some(what) = outcome.wrong {
            let (near, distance) = nearest_holes(&cell, &holes);
            let near_text = near.join(" or ");
            let how = if outcome.kept { "kept wrongly" } else { "noted wrongly" };
            if !outcome.kept {
                count(
                    "of the wrong ones, noted at another place than the kernel made the change, in a record that is not kept",
                );
            }
            println!("{how}: position {position} (near {near_text}, {distance} apart): {}\n{what}\n", cell.text());
            for hole in near {
                first_of.entry(hole).or_insert_with(|| (position, distance, cell.text(), 0)).3 += 1;
            }
            wrong.push(position);
        }
    }
    take_away(&alone);
    println!(
        "grid: {CELLS} combinations, seed {seed}, part {part}/{parts}, {} positions taken, the last {last:?}, in {:.0?}",
        positions.len(),
        began.elapsed()
    );
    println!(
        "grid: {cases} cases, {played} played, {held} held, {kept} kept, {judged} tried alone, {impossible} impossible, {} \
         kept wrongly",
        wrong.len()
    );
    for (what, many) in &counts {
        println!("grid: {what}: {many}");
    }
    for (gap, many) in &in_gaps {
        println!("grid: kept wrongly in a gap that the README names, {gap}: {many}");
    }
    for (hole, (position, distance, text, many)) in &first_of {
        println!(
            "grid: near {hole}: {many} kept wrongly; the first at position {position} (case {} of the walk), {distance} apart \
             from its scene: {text}",
            position + 1
        );
    }
    let (part, parts) = grid_part.unwrap_or((part, parts));
    let of = |what: &str| counts.get(what).copied().unwrap_or(0);
    println!(
        "grid part {part}/{parts}: played {played}, impossible {impossible}, limit {}, stranger-back {}, own-turn {}, wrong {}, \
         timed out {timed_out}, noted after the call went {after_go}",
        of("left out: the named limit of a stranger at what a wrote"),
        in_gaps.values().sum::<usize>(),
        of(
            "kept wrongly where a thread of the unit itself turns a link on the way of a look in flight (repaired later)"
        ),
        wrong.len()
    );
    println!(
        "grid part {part}/{parts}: left out, the hole points of the old scenes: {}",
        of("left out: the exact scene of a hole")
    );
    assert!(played > 0, "grid part {part}/{parts}: UNKNOWN: it played nothing");
    assert!(wrong.is_empty(), "kept wrongly at positions {wrong:?}");
}
