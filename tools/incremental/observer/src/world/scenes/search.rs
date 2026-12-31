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
            | Op::List(at) => {
                vec![at]
            }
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
}

/// One case of the search.
#[derive(Debug)]
struct Case {
    /// The calls of `a`, one after the other on one thread.
    calls: Vec<Op>,
    /// What another thread of `a` makes before those, where the kernel makes it late: when the change comes, or before the last call.
    late: Option<Op>,
    /// What `b` asks before `a` begins.
    asks: Option<Op>,
    /// What changes while the look stands, and what after `a` is through.
    now: Vec<Op>,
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
        Self { calls, late, asks, now, later, by, ends_now, ends_later, moment, passing }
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

    /// Whether the change is at the very name at which `a` made or wrote a file itself. By another unit that has to be in the record.
    fn changes_own(&self) -> bool {
        let made = self.calls.iter().chain(&self.late).filter_map(|op| match op {
            Op::Write(at, _) | Op::Create(at) => Some(first_place(at)),
            _ => None,
        });
        let made: BTreeSet<String> = made.collect();
        let changed = self.now.iter().chain(&self.later).filter_map(|op| match op {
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
}

fn play(case: &Case, alone: &Path) -> Outcome {
    let two = Two::new();
    let root = two.root.clone();
    put_back(&root, &before());
    let first = files(&root);
    let saw: Mutex<Vec<(Op, String)>> = Mutex::new(Vec::new());
    let take = |tid: i32, nr: libc::c_long, args: [u64; 6]| {
        two.world.take(&Call { tid, nr: i32::try_from(nr).expect("a call"), arch: ARCH_X86_64, args });
    };
    // The next call of the thread says that the kernel made the one before.
    let over = |tid: i32| two.world.doings.comes(&Call { tid, nr: SYS_openat as i32, arch: ARCH_X86_64, args: [0; 6] });
    let has_ended = AtomicBool::new(false);
    // `b` makes these calls, or a stranger does.
    let change = |ops: &[Op], ends: bool| {
        let unit = match case.by {
            Changer::Unit if !has_ended.load(SeqCst) => Some(two.b),
            Changer::Itself => Some(two.a),
            _ => None,
        };
        let Some(unit) = unit else {
            ops.iter().for_each(|op| drop(op.run(&root, &|_, _| {})));
            return;
        };
        let tid = two.works_for(unit);
        for op in ops {
            let said = op.run(&root, &|nr, args| take(tid, nr, args));
            // What another thread of `a` does is of `a` too, and `a` does it alone as well.
            if case.by == Changer::Itself {
                saw.lock().unwrap().push((op.clone(), said));
            }
        }
        over(tid);
        if ends && case.by == Changer::Unit {
            two.ends("b");
            has_ended.store(true, SeqCst);
        }
    };
    if let Some(asks) = &case.asks {
        std::thread::scope(|scope| {
            scope.spawn(|| {
                let tid = two.works_for(two.b);
                drop(asks.run(&root, &|nr, args| take(tid, nr, args)));
                over(tid);
            });
        });
    }
    let (late_go, late_waits) = mpsc::channel::<()>();
    let (late_made, late_done) = mpsc::channel::<()>();
    let (late_go, late_waits, late_done) = (Mutex::new(late_go), Mutex::new(late_waits), Mutex::new(late_done));
    let is_made = Mutex::new(case.late.is_none());
    // The kernel makes the call of the other thread of `a` now, where it has not yet.
    let make_late = || {
        let mut is_made = is_made.lock().unwrap();
        if !*is_made {
            let _ = late_go.lock().unwrap().send(());
            let _ = late_done.lock().unwrap().recv_timeout(LIMIT);
            *is_made = true;
        }
    };
    let holder: std::sync::OnceLock<Hold> = std::sync::OnceLock::new();
    let mut held = false;
    let seen = std::thread::scope(|scope| {
        if let Some(late) = &case.late {
            let (heard, is_heard) = mpsc::channel();
            scope.spawn(|| {
                let heard = heard;
                let tid = two.works_for(two.a);
                let said = late.run(&root, &|nr, args| {
                    take(tid, nr, args);
                    let _ = heard.send(());
                    let _ = late_waits.lock().unwrap().recv_timeout(LIMIT);
                });
                saw.lock().unwrap().push((late.clone(), said));
                over(tid);
                let _ = late_made.send(());
            });
            is_heard.recv_timeout(LIMIT).expect("the recorder heard the call");
        }
        let (tid_is, tid_of) = mpsc::channel();
        let (start, starts) = mpsc::channel::<()>();
        let looks = scope.spawn(|| {
            let (starts, tid_is) = (starts, tid_is);
            let tid = two.works_for(two.a);
            tid_is.send(tid).unwrap();
            starts.recv().unwrap();
            let last = case.calls.len() - 1;
            for (n, op) in case.calls.iter().enumerate() {
                let said = op.run(&root, &|nr, args| {
                    take(tid, nr, args);
                    stand(b"", Moment::Answered);
                    if n == last {
                        make_late();
                    }
                });
                saw.lock().unwrap().push((op.clone(), said));
            }
            make_late();
            over(tid);
            if let Some(hold) = holder.get() {
                hold.over();
            }
        });
        let tid = tid_of.recv().unwrap();
        // While a look stands, the change comes, unless it waits for the lock: then it comes after the look.
        let overtakes = |hold: &Hold| {
            let is_locked = two.world.st.try_lock().is_err();
            let (done, is_done) = mpsc::channel();
            let changes = scope.spawn(|| {
                let done = done;
                make_late();
                change(&case.now, case.ends_now);
                let _ = done.send(());
            });
            let limit = if is_locked && case.by != Changer::Stranger { Duration::from_millis(100) } else { LIMIT };
            let came = is_done.recv_timeout(limit).is_ok() && hold.still_stands();
            hold.go();
            (came, changes)
        };
        let mut changes = None;
        if case.moment != Moment::Facts {
            let _ = holder.set(Hold::on(tid, case.passing, case.moment));
        }
        start.send(()).unwrap();
        if let Some(hold) = holder.get()
            && hold.stands()
        {
            let (came, those) = overtakes(hold);
            (held, changes) = (came, Some(those));
        }
        looks.join().unwrap();
        match changes {
            Some(changes) => changes.join().unwrap(),
            None if case.moment != Moment::Facts => change(&case.now, case.ends_now),
            None => {}
        }
        if case.moment != Moment::Facts {
            change(&case.later, case.ends_later);
            return two.record();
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
        start.send(()).unwrap();
        let (came, changes) = if hold.stands() { overtakes(&hold) } else { (false, scope.spawn(|| {})) };
        held = came;
        let seen = records.join().unwrap();
        changes.join().unwrap();
        change(&case.later, case.ends_later);
        seen
    });
    let left = files(&root);
    Outcome { held, ..judge(&seen, &saw.into_inner().unwrap(), [&first, &left], &root, alone) }
}

/// Judges a record by the rule of `tests/pairs.rs`, with what the unit saw, on the files as they were before and as they were left.
fn judge(
    seen: &Seen,
    saw: &[(Op, String)],
    [first, left]: [&BTreeMap<PathBuf, What>; 2],
    root: &Path,
    alone: &Path,
) -> Outcome {
    let mut outcome = Outcome { kept: seen.missing().is_none(), ..Outcome::default() };
    if !outcome.kept {
        return outcome;
    }
    let facts: Vec<Fact> = seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts)).cloned().collect();
    // A move of a file to another name of it does nothing, and whether two names are of one file is no question.
    let moves = saw.iter().any(|(op, _)| matches!(op, Op::Rename(..)));
    for (on, state) in [first, left].into_iter().enumerate() {
        if on == 1 && moves && names_of_one(state) != names_of_one(first) {
            continue;
        }
        put_back(alone, state);
        if !facts.iter().all(|fact| holds(root, alone, fact)) {
            continue;
        }
        outcome.judged = true;
        let again: Vec<(Op, String)> = saw.iter().map(|(op, _)| (op.clone(), op.run(alone, &|_, _| {}))).collect();
        if again != saw {
            let of_case = root.to_str().expect("a text");
            let facts: Vec<&Fact> = facts.iter().filter(|fact| format!("{fact:?}").contains(of_case)).collect();
            let state = if on == 0 { "before" } else { "as left" };
            outcome.wrong = Some(format!("saw {saw:?}\nalone on the files {state}: {again:?}\nfacts {facts:?}"));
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
    let (mut done, mut limit, mut wrong) = (0, 0, Vec::new());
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
        let outcome = play(&case, &alone);
        done += 1;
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
        if let Some(what) = outcome.wrong {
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
